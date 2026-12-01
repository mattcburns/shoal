// SPDX-License-Identifier: AGPL-3.0-or-later

package primitives

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/mattcburns/shoal/internal/common/eventlog"
	"github.com/mattcburns/shoal/internal/common/models"
	"github.com/mattcburns/shoal/internal/common/redfish"
	"github.com/mattcburns/shoal/internal/common/secrets"
)

const (
	defaultRotatePasswordLength = 20
	minRotatePasswordLength     = 12
	maxRotatePasswordLength     = 64

	pwUpper   = "ABCDEFGHIJKLMNOPQRSTUVWXYZ"
	pwLower   = "abcdefghijklmnopqrstuvwxyz"
	pwDigits  = "0123456789"
	pwSymbols = "-_.~"
	pwAll     = pwUpper + pwLower + pwDigits + pwSymbols
)

var defaultRotateBackoffs = []time.Duration{
	5 * time.Second,
	10 * time.Second,
	20 * time.Second,
}

// RotatePassword atomically rotates the leased BMC account's password and
// persists the new credential in secrets.Backend. Passwords never appear in
// results, events, PlanLedger, traces, or logs.
func (k *Kernel) RotatePassword(ctx context.Context, jobID string, opts RotatePasswordOptions) (_ RotatePasswordResult, retErr error) {
	sp := k.startSpan(jobID, "redfish.rotate_password", "CLIENT", nil)
	defer func() { sp.End(retErr) }()

	// 1. Pre-check lease, capability gate, durable credential ref, and options.
	k.mu.Lock()
	j, err := k.requireActiveJobLocked(jobID)
	if err != nil {
		k.mu.Unlock()
		return RotatePasswordResult{}, err
	}
	if !j.AllowCredentialMutation {
		devID := j.DeviceID
		k.mu.Unlock()
		_, _ = k.events.Append(ctx, eventlog.Event{
			DeviceID: devID,
			JobID:    jobID,
			Source:   "lease",
			Type:     "policy.blocked",
			Severity: eventlog.SeverityWarn,
			Summary:  "redfish.rotate-password requires allow_credential_mutation",
		})
		return RotatePasswordResult{}, fmt.Errorf("%w: redfish.rotate-password requires allow_credential_mutation", ErrPolicyBlocked)
	}
	if j.RotationPending != nil {
		k.mu.Unlock()
		return RotatePasswordResult{}, fmt.Errorf("%w: password rotation already pending for job %q", ErrPolicyBlocked, jobID)
	}
	ref := strings.TrimSpace(j.CredentialRef)
	if ref == "" || strings.HasPrefix(ref, "agcred-") {
		k.mu.Unlock()
		return RotatePasswordResult{}, fmt.Errorf("%w: register a durable device credential before rotating password", ErrValidation)
	}
	jobCopy := cloneJob(j)
	k.mu.Unlock()

	newPass, err := k.resolveRotatePassword(jobID, opts)
	if err != nil {
		return RotatePasswordResult{}, err
	}

	oldCred, err := k.secrets.Get(ctx, ref)
	if err != nil {
		if errors.Is(err, secrets.ErrNotFound) {
			return RotatePasswordResult{}, fmt.Errorf("%w: stored credential %q not found", ErrNotFound, ref)
		}
		return RotatePasswordResult{}, fmt.Errorf("resolve stored credential: %w", err)
	}
	if strings.TrimSpace(oldCred.Username) == "" {
		return RotatePasswordResult{}, fmt.Errorf("%w: stored credential %q has empty username", ErrValidation, ref)
	}

	bmc, err := k.openJobBMC(ctx, jobCopy)
	if err != nil {
		return RotatePasswordResult{}, fmt.Errorf("%w: %v", ErrHardware, err)
	}
	ac, ok := bmc.(redfish.AccountClient)
	if !ok {
		_ = bmc.Close(context.Background())
		return RotatePasswordResult{}, fmt.Errorf("%w: BMC client does not implement AccountClient", ErrHardware)
	}
	acct, err := ac.FindAccount(ctx, oldCred.Username)
	if err != nil {
		_ = bmc.Close(context.Background())
		return RotatePasswordResult{}, fmt.Errorf("%w: find account: %v", ErrHardware, err)
	}

	// 2. Write pending credential and persist RotationPending marker before PATCH.
	pendingRef := ref + ".pending"
	newCred := secrets.Credential{
		Username: oldCred.Username,
		Password: newPass,
	}
	if err := k.secrets.Put(ctx, pendingRef, newCred); err != nil {
		_ = bmc.Close(context.Background())
		if errors.Is(err, secrets.ErrNotImplemented) {
			return RotatePasswordResult{}, err
		}
		k.deletePendingBestEffort(ctx, pendingRef)
		return RotatePasswordResult{}, fmt.Errorf("store pending credential: %w", err)
	}

	rp := &RotationPending{
		Ref:        ref,
		PendingRef: pendingRef,
		AccountURI: acct.URI,
		StartedAt:  time.Now().UTC(),
	}
	k.mu.Lock()
	live, ok := k.jobs[jobCopy.ID]
	if !ok || live.State != JobStateActive {
		k.mu.Unlock()
		_ = bmc.Close(context.Background())
		k.deletePendingBestEffort(ctx, pendingRef)
		return RotatePasswordResult{}, fmt.Errorf("%w: job %q is no longer active", ErrPolicyBlocked, jobCopy.ID)
	}
	live.RotationPending = rp
	live.UpdatedAt = time.Now().UTC()
	persistErr := k.persistJobLocked(live)
	if persistErr != nil {
		live.RotationPending = nil
	}
	k.mu.Unlock()
	if persistErr != nil {
		_ = bmc.Close(context.Background())
		k.deletePendingBestEffort(ctx, pendingRef)
		return RotatePasswordResult{}, fmt.Errorf("persist rotation marker: %w", persistErr)
	}

	// 3. PATCH the BMC account password using the old credential.
	patchErr := ac.SetAccountPassword(ctx, acct.URI, acct.ETag, newPass)
	_ = bmc.Close(context.Background())

	// 4. Verify & branch (Cases B, C, E, or Happy Path).
	if patchErr != nil {
		// Case B: PATCH failed / timed out / dropped. Probe old once, then new once.
		if oldErr := k.probeAccount(ctx, jobCopy.BMCEndpoint, oldCred, acct.URI); oldErr == nil {
			k.rollbackRotation(ctx, jobCopy.ID, pendingRef)
			return RotatePasswordResult{}, fmt.Errorf("%w: password update failed; old credential still works: %v", ErrHardware, patchErr)
		}
		if newErr := k.probeAccount(ctx, jobCopy.BMCEndpoint, newCred, acct.URI); newErr == nil {
			return k.commitRotation(ctx, jobCopy.ID, jobCopy.DeviceID, ref, pendingRef, acct.URI, newCred)
		}
		return RotatePasswordResult{}, k.failRotationUnknown(ctx, jobCopy.ID, jobCopy.DeviceID, ref, pendingRef, acct.URI)
	}

	// PATCH returned 2xx. Probe new credential immediately; on failure retry with backoff (Case C).
	if err := k.probeAccount(ctx, jobCopy.BMCEndpoint, newCred, acct.URI); err == nil {
		return k.commitRotation(ctx, jobCopy.ID, jobCopy.DeviceID, ref, pendingRef, acct.URI, newCred)
	}

	backoffs := k.rotateBackoffs
	if len(backoffs) == 0 {
		backoffs = defaultRotateBackoffs
	}
	for _, wait := range backoffs {
		if wait > 0 {
			timer := time.NewTimer(wait)
			select {
			case <-ctx.Done():
				timer.Stop()
				// Probe old once with a bounded background context before deciding Case A vs Case E.
				pctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				oldErr := k.probeAccount(pctx, jobCopy.BMCEndpoint, oldCred, acct.URI)
				cancel()
				if oldErr == nil {
					k.rollbackRotation(context.Background(), jobCopy.ID, pendingRef)
					return RotatePasswordResult{}, fmt.Errorf("%w: rotation verification canceled; old credential still works", ErrTimeout)
				}
				return RotatePasswordResult{}, k.failRotationUnknown(context.Background(), jobCopy.ID, jobCopy.DeviceID, ref, pendingRef, acct.URI)
			case <-timer.C:
			}
		}
		if err := k.probeAccount(ctx, jobCopy.BMCEndpoint, newCred, acct.URI); err == nil {
			return k.commitRotation(ctx, jobCopy.ID, jobCopy.DeviceID, ref, pendingRef, acct.URI, newCred)
		}
	}

	// All 4 new-credential probes failed. Probe old once (5th attempt max).
	if oldErr := k.probeAccount(ctx, jobCopy.BMCEndpoint, oldCred, acct.URI); oldErr == nil {
		k.rollbackRotation(ctx, jobCopy.ID, pendingRef)
		return RotatePasswordResult{}, fmt.Errorf("%w: new password did not take effect after retries; old credential still works", ErrHardware)
	}
	return RotatePasswordResult{}, k.failRotationUnknown(ctx, jobCopy.ID, jobCopy.DeviceID, ref, pendingRef, acct.URI)
}

func (k *Kernel) probeAccount(ctx context.Context, endpoint string, cred secrets.Credential, accountURI string) error {
	return k.probeLogin(ctx, redfish.Config{
		BaseURL:  endpoint,
		Username: cred.Username,
		Password: cred.Password,
		AuthMode: k.authMode,
		TLSMode:  k.tlsMode,
		CAFile:   k.caFile,
	}, accountURI)
}

func (k *Kernel) commitRotation(ctx context.Context, jobID, deviceID, ref, pendingRef, accountURI string, newCred secrets.Credential) (RotatePasswordResult, error) {
	if err := k.secrets.Put(ctx, ref, newCred); err != nil {
		// Keep pendingRef and RotationPending so the new credential is never lost.
		return RotatePasswordResult{}, fmt.Errorf("commit rotated credential: %w", err)
	}
	k.deletePendingBestEffort(ctx, pendingRef)
	k.clearRotationPending(jobID)
	k.invalidateSecret(ref)

	ev, _ := k.events.Append(ctx, eventlog.Event{
		DeviceID: deviceID,
		JobID:    jobID,
		Source:   "redfish",
		Type:     "credential.rotated",
		Summary:  fmt.Sprintf("rotated BMC password for %s", accountURI),
		Data: map[string]any{
			"credential_ref": ref,
			"account_uri":    accountURI,
		},
	})
	k.mu.Lock()
	if live, ok := k.jobs[jobID]; ok {
		live.LatestSeq = ev.Seq
		live.UpdatedAt = time.Now().UTC()
		_ = k.persistJobLocked(live)
	}
	k.mu.Unlock()
	return RotatePasswordResult{Rotated: true, LatestSeq: ev.Seq}, nil
}

func (k *Kernel) rollbackRotation(ctx context.Context, jobID, pendingRef string) {
	k.deletePendingBestEffort(ctx, pendingRef)
	k.clearRotationPending(jobID)
}

func (k *Kernel) clearRotationPending(jobID string) {
	k.mu.Lock()
	if live, ok := k.jobs[jobID]; ok {
		live.RotationPending = nil
		live.UpdatedAt = time.Now().UTC()
		_ = k.persistJobLocked(live)
	}
	k.mu.Unlock()
}

func (k *Kernel) deletePendingBestEffort(ctx context.Context, pendingRef string) {
	if pendingRef == "" || k.secrets == nil {
		return
	}
	if err := k.secrets.Delete(ctx, pendingRef); err != nil && !errors.Is(err, secrets.ErrNotFound) {
		k.log.Warn("delete pending credential", "pending_ref", pendingRef, "err", err.Error())
	}
}

// failRotationUnknown implements Case E: delete nothing, keep both refs and the
// RotationPending marker, emit critical credential.rotation_unknown, and fail
// the job with reason credential_state_unknown.
func (k *Kernel) failRotationUnknown(ctx context.Context, jobID, deviceID, ref, pendingRef, accountURI string) error {
	_, _ = k.events.Append(ctx, eventlog.Event{
		DeviceID: deviceID,
		JobID:    jobID,
		Source:   "redfish",
		Type:     "credential.rotation_unknown",
		Severity: eventlog.SeverityCritical,
		Summary:  fmt.Sprintf("BMC password state unknown after rotation for %s; both refs preserved", accountURI),
		Data: map[string]any{
			"credential_ref": ref,
			"pending_ref":    pendingRef,
			"account_uri":    accountURI,
			"reason":         "credential_state_unknown",
		},
	})

	now := time.Now().UTC()
	var mounts []MountedVirtualISO
	k.mu.Lock()
	if live, ok := k.jobs[jobID]; ok {
		live.State = JobStateFailed
		live.CompletedAt = &now
		live.UpdatedAt = now
		mounts = append([]MountedVirtualISO(nil), live.Mounts...)
		delete(k.deviceLeases, live.DeviceID)
		_ = k.persistJobLocked(live)
	}
	k.mu.Unlock()

	k.teardownJobEphemeral(jobID, mounts)
	k.setDeviceRestingState(ctx, deviceID, models.StateFailed)
	_, _ = k.events.Append(ctx, eventlog.Event{
		DeviceID: deviceID,
		JobID:    jobID,
		Source:   "lease",
		Type:     "job.failed",
		Severity: eventlog.SeverityCritical,
		Summary:  "credential_state_unknown: neither old nor new BMC credential verified",
		Data:     map[string]any{"reason": "credential_state_unknown"},
	})
	_, _ = k.events.Append(ctx, eventlog.Event{
		DeviceID: deviceID,
		JobID:    jobID,
		Source:   "lease",
		Type:     "lease.released",
		Summary:  fmt.Sprintf("released device lease on %s", deviceID),
	})
	k.events.UnpinJob(jobID)
	return fmt.Errorf("%w: credential_state_unknown: neither old nor new credential works; both %s and %s preserved", ErrHardware, ref, pendingRef)
}

// reconcileInterruptedRotation resolves a non-terminal orphaned job's
// RotationPending marker before cleanupJobBMC runs. Returns true when neither
// credential works (Case E), signaling ReconcileOrphans to skip cleanupJobBMC
// and preserve both refs and the marker.
func (k *Kernel) reconcileInterruptedRotation(ctx context.Context, orig AgentJob) bool {
	rp := orig.RotationPending
	if rp == nil || k.secrets == nil {
		return false
	}
	curCred, curErr := k.secrets.Get(ctx, rp.Ref)
	pendCred, pendErr := k.secrets.Get(ctx, rp.PendingRef)

	// Crash mid-commit (after Put(ref, newCred) succeeded): refs hold identical credentials.
	if curErr == nil && pendErr == nil && curCred == pendCred {
		k.deletePendingBestEffort(ctx, rp.PendingRef)
		k.clearRotationPending(orig.ID)
		k.invalidateSecret(rp.Ref)
		return false
	}

	// Probe pending credential once; if it works, commit.
	if pendErr == nil {
		if err := k.probeAccount(ctx, orig.BMCEndpoint, pendCred, rp.AccountURI); err == nil {
			if _, cerr := k.commitRotation(ctx, orig.ID, orig.DeviceID, rp.Ref, rp.PendingRef, rp.AccountURI, pendCred); cerr == nil {
				return false
			}
		}
	}

	// Otherwise probe old credential once; if it works, roll back pending.
	if curErr == nil {
		if err := k.probeAccount(ctx, orig.BMCEndpoint, curCred, rp.AccountURI); err == nil {
			k.rollbackRotation(ctx, orig.ID, rp.PendingRef)
			return false
		}
	}

	// Neither works (Case E): delete nothing, keep both refs and marker.
	_, _ = k.events.Append(ctx, eventlog.Event{
		DeviceID: orig.DeviceID,
		JobID:    orig.ID,
		Source:   "redfish",
		Type:     "credential.rotation_unknown",
		Severity: eventlog.SeverityCritical,
		Summary:  fmt.Sprintf("interrupted BMC password rotation state unknown for %s; both refs preserved", rp.AccountURI),
		Data: map[string]any{
			"credential_ref": rp.Ref,
			"pending_ref":    rp.PendingRef,
			"account_uri":    rp.AccountURI,
			"reason":         "credential_state_unknown",
		},
	})
	return true
}

func (k *Kernel) resolveRotatePassword(jobID string, opts RotatePasswordOptions) (string, error) {
	fromSecret := strings.TrimSpace(opts.FromSecret)
	if opts.Generate && fromSecret != "" {
		return "", fmt.Errorf("%w: specify either generate or from_secret, not both", ErrValidation)
	}
	if fromSecret != "" {
		if opts.Length != 0 {
			return "", fmt.Errorf("%w: length cannot be combined with from_secret", ErrValidation)
		}
		res, err := k.blobs.Resolve(fromSecret)
		if err != nil {
			return "", fmt.Errorf("%w: resolve from_secret blob: %v", ErrNotFound, err)
		}
		if !res.Meta.EphemeralRAM {
			return "", fmt.Errorf("%w: from_secret must reference a RAM-only secret blob created with blob put -secret", ErrValidation)
		}
		if res.Meta.JobID != "" && res.Meta.JobID != jobID {
			return "", fmt.Errorf("%w: from_secret blob belongs to another job", ErrPolicyBlocked)
		}
		var doc struct {
			Password string `json:"password"`
		}
		if err := json.Unmarshal(res.RAMData, &doc); err != nil {
			return "", fmt.Errorf("%w: from_secret blob must be JSON {\"password\":\"...\"}", ErrValidation)
		}
		if doc.Password == "" {
			return "", fmt.Errorf("%w: from_secret password cannot be empty", ErrValidation)
		}
		return doc.Password, nil
	}

	length := opts.Length
	if length == 0 {
		length = defaultRotatePasswordLength
	}
	if length < minRotatePasswordLength || length > maxRotatePasswordLength {
		return "", fmt.Errorf("%w: password length must be between %d and %d", ErrValidation, minRotatePasswordLength, maxRotatePasswordLength)
	}
	return generatePassword(length)
}

// generatePassword returns a random password of length n from pwAll using
// rejection sampling (no modulo bias), containing at least one uppercase,
// lowercase, digit, and symbol.
func generatePassword(n int) (string, error) {
	if n < minRotatePasswordLength || n > maxRotatePasswordLength {
		return "", fmt.Errorf("%w: password length must be between %d and %d", ErrValidation, minRotatePasswordLength, maxRotatePasswordLength)
	}
	buf := make([]byte, n)
	classes := []string{pwUpper, pwLower, pwDigits, pwSymbols}
	for i, cls := range classes {
		idx, err := randIndex(len(cls))
		if err != nil {
			return "", err
		}
		buf[i] = cls[idx]
	}
	for i := len(classes); i < n; i++ {
		idx, err := randIndex(len(pwAll))
		if err != nil {
			return "", err
		}
		buf[i] = pwAll[idx]
	}
	// Fisher-Yates shuffle with rejection sampling.
	for i := n - 1; i > 0; i-- {
		j, err := randIndex(i + 1)
		if err != nil {
			return "", err
		}
		buf[i], buf[j] = buf[j], buf[i]
	}
	pw := string(buf)
	for i := range buf {
		buf[i] = 0
	}
	return pw, nil
}

// randIndex returns a uniform random int in [0, max) using rejection sampling.
// max must be in [1, 256].
func randIndex(max int) (int, error) {
	if max <= 1 {
		return 0, nil
	}
	limit := 256 - (256 % max)
	var b [1]byte
	for {
		if _, err := rand.Read(b[:]); err != nil {
			return 0, fmt.Errorf("crypto/rand: %w", err)
		}
		v := int(b[0])
		if v < limit {
			return v % max, nil
		}
	}
}
