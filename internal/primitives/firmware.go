// SPDX-License-Identifier: AGPL-3.0-or-later

package primitives

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/mattcburns/shoal/internal/common/eventlog"
	"github.com/mattcburns/shoal/internal/common/redfish"
	"github.com/mattcburns/shoal/internal/common/secrets"
)

// PushFirmwareResult is the task created by a streamed firmware push.
type PushFirmwareResult struct {
	TaskURI   string `json:"task_uri,omitempty"`
	LatestSeq uint64 `json:"latest_seq"`
}

// RotatePasswordInput selects the new BMC password. Exactly one of Generate
// or FromSecret must be set. The password is never returned.
type RotatePasswordInput struct {
	Generate   bool
	FromSecret string
	AccountID  string
}

// RotatePasswordResult names the credential ref that now holds the new password.
type RotatePasswordResult struct {
	CredentialRef string `json:"credential_ref"`
	AccountID     string `json:"account_id,omitempty"`
	LatestSeq     uint64 `json:"latest_seq"`
}

// PushFirmware streams a cached blob to the leased BMC and engages flash_lock.
func (k *Kernel) PushFirmware(ctx context.Context, jobID, blobID string, targets []string) (PushFirmwareResult, error) {
	k.mu.Lock()
	j, err := k.requireActiveJobLocked(jobID)
	if err != nil {
		k.mu.Unlock()
		return PushFirmwareResult{}, err
	}
	if !j.AllowDisruptive {
		k.mu.Unlock()
		return PushFirmwareResult{}, fmt.Errorf("%w: redfish.push-firmware requires allow_disruptive", ErrPolicyBlocked)
	}
	if j.FlashLock {
		k.mu.Unlock()
		return PushFirmwareResult{}, fmt.Errorf("%w: flash_lock is already active (%s)", ErrPolicyBlocked, j.FlashTaskURI)
	}
	jobCopy := cloneJob(j)
	k.mu.Unlock()

	blobID = strings.TrimSpace(blobID)
	if blobID == "" {
		return PushFirmwareResult{}, fmt.Errorf("%w: blob_id is required", ErrValidation)
	}
	res, err := k.blobs.Resolve(blobID)
	if err != nil {
		return PushFirmwareResult{}, fmt.Errorf("%w: %v", ErrNotFound, err)
	}
	var reader io.ReadCloser
	var size int64
	if res.DiskPath != "" {
		f, err := os.Open(res.DiskPath)
		if err != nil {
			return PushFirmwareResult{}, fmt.Errorf("%w: open blob: %v", ErrHardware, err)
		}
		reader = f
		size = res.Meta.SizeBytes
	} else {
		reader = io.NopCloser(bytes.NewReader(res.RAMData))
		size = int64(len(res.RAMData))
	}
	defer reader.Close()
	k.blobs.Pin(jobID, res.Meta.ID)

	bmc, err := k.openJobBMC(ctx, jobCopy)
	if err != nil {
		return PushFirmwareResult{}, fmt.Errorf("%w: %v", ErrHardware, err)
	}
	defer func() { _ = bmc.Close(context.Background()) }()
	pusher, ok := bmc.(redfish.FirmwarePushClient)
	if !ok {
		return PushFirmwareResult{}, fmt.Errorf("%w: BMC client does not support firmware push", ErrHardware)
	}
	name := res.Meta.Filename
	taskURI, err := pusher.PushFirmware(ctx, reader, size, name, redfishTargets(targets))
	if err != nil {
		return PushFirmwareResult{}, fmt.Errorf("%w: %v", ErrHardware, err)
	}

	k.mu.Lock()
	if live, ok := k.jobs[jobID]; ok {
		live.FlashLock = true
		live.FlashTaskURI = taskURI
		live.UpdatedAt = time.Now().UTC()
		_ = k.persistJobLocked(live)
	}
	k.mu.Unlock()
	ev, _ := k.events.Append(ctx, eventlog.Event{
		DeviceID: jobCopy.DeviceID,
		JobID:    jobCopy.ID,
		Source:   "lease",
		Type:     "lease.flash_lock_changed",
		Summary:  "engaged anti-bricking flash_lock during firmware push",
		Data: map[string]any{
			"flash_lock": true,
			"task_uri":   taskURI,
			"blob_id":    res.Meta.ID,
		},
	})
	return PushFirmwareResult{TaskURI: taskURI, LatestSeq: ev.Seq}, nil
}

// RotatePassword writes the new BMC password to a pending secret, PATCHes the
// account, points the device and the job at that ref, then deletes the old secret.
// A BMC failure deletes the pending secret and leaves the old ref in place.
func (k *Kernel) RotatePassword(ctx context.Context, jobID string, in RotatePasswordInput) (RotatePasswordResult, error) {
	k.mu.Lock()
	j, err := k.requireActiveJobLocked(jobID)
	if err != nil {
		k.mu.Unlock()
		return RotatePasswordResult{}, err
	}
	if !j.AllowCredentialMutation {
		k.mu.Unlock()
		return RotatePasswordResult{}, fmt.Errorf("%w: redfish.rotate-password requires allow_credential_mutation", ErrPolicyBlocked)
	}
	jobCopy := cloneJob(j)
	k.mu.Unlock()

	if k.secrets == nil {
		return RotatePasswordResult{}, fmt.Errorf("%w: secrets backend not configured", ErrValidation)
	}
	if in.Generate == (strings.TrimSpace(in.FromSecret) != "") {
		return RotatePasswordResult{}, fmt.Errorf("%w: set exactly one of generate or from_secret", ErrValidation)
	}
	newPass, err := k.resolveNewPassword(ctx, in)
	if err != nil {
		return RotatePasswordResult{}, err
	}
	oldRef := strings.TrimSpace(jobCopy.CredentialRef)
	old, err := k.secrets.Get(ctx, oldRef)
	if err != nil {
		return RotatePasswordResult{}, fmt.Errorf("%w: current BMC credential: %v", ErrValidation, scrubPassword(err, newPass))
	}
	if strings.TrimSpace(old.Username) == "" {
		return RotatePasswordResult{}, fmt.Errorf("%w: current BMC credential has no username", ErrValidation)
	}

	pending, err := newPendingRef()
	if err != nil {
		return RotatePasswordResult{}, err
	}
	if err := k.secrets.Put(ctx, pending, secrets.Credential{Username: old.Username, Password: newPass}); err != nil {
		return RotatePasswordResult{}, fmt.Errorf("%w: store pending credential: %v", ErrHardware, scrubPassword(err, newPass))
	}

	bmc, err := k.openJobBMC(ctx, jobCopy)
	if err != nil {
		_ = k.secrets.Delete(ctx, pending)
		return RotatePasswordResult{}, fmt.Errorf("%w: %v", ErrHardware, scrubPassword(err, newPass))
	}
	defer func() { _ = bmc.Close(context.Background()) }()
	updater, ok := bmc.(redfish.AccountPasswordClient)
	if !ok {
		_ = k.secrets.Delete(ctx, pending)
		return RotatePasswordResult{}, fmt.Errorf("%w: BMC client does not support account password updates", ErrHardware)
	}
	if err := updater.SetAccountPassword(ctx, strings.TrimSpace(in.AccountID), old.Username, newPass); err != nil {
		_ = k.secrets.Delete(ctx, pending)
		return RotatePasswordResult{}, fmt.Errorf("%w: %v", ErrHardware, scrubPassword(err, newPass))
	}

	k.pointJobCredential(jobID, pending)
	if k.dir != nil {
		if dev, found, derr := k.lookupDevice(ctx, jobCopy.DeviceID); derr != nil {
			return RotatePasswordResult{}, fmt.Errorf("%w: device record: %v", ErrHardware, scrubPassword(derr, newPass))
		} else if found {
			dev.CredentialRef = pending
			if _, uerr := k.dir.UpsertDevice(ctx, dev); uerr != nil {
				return RotatePasswordResult{}, fmt.Errorf("%w: device credential_ref not updated; pending ref %s still holds the new password: %v", ErrHardware, pending, scrubPassword(uerr, newPass))
			}
		}
	}

	if oldRef != "" && oldRef != pending {
		if err := k.secrets.Delete(ctx, oldRef); err != nil && !errors.Is(err, secrets.ErrNotFound) {
			return RotatePasswordResult{}, fmt.Errorf("%w: new credential_ref is %s; delete old ref failed: %v", ErrHardware, pending, scrubPassword(err, newPass))
		}
	}
	ev, _ := k.events.Append(ctx, eventlog.Event{
		DeviceID: jobCopy.DeviceID,
		JobID:    jobCopy.ID,
		Source:   "redfish",
		Type:     "credential.rotated",
		Summary:  "rotated BMC account password",
		Data: map[string]any{
			"credential_ref": pending,
			"previous_ref":   oldRef,
			"account_id":     strings.TrimSpace(in.AccountID),
		},
	})
	return RotatePasswordResult{
		CredentialRef: pending,
		AccountID:     strings.TrimSpace(in.AccountID),
		LatestSeq:     ev.Seq,
	}, nil
}

func (k *Kernel) resolveNewPassword(ctx context.Context, in RotatePasswordInput) (string, error) {
	if in.Generate {
		return generateBMCPassword()
	}
	id := strings.TrimSpace(in.FromSecret)
	res, err := k.blobs.Resolve(id)
	if err != nil {
		return "", fmt.Errorf("%w: from_secret: %v", ErrNotFound, err)
	}
	var raw []byte
	if res.DiskPath != "" {
		raw, err = os.ReadFile(res.DiskPath)
		if err != nil {
			return "", fmt.Errorf("%w: read from_secret", ErrHardware)
		}
	} else {
		raw = res.RAMData
	}
	pass := strings.TrimSpace(string(raw))
	if pass == "" {
		return "", fmt.Errorf("%w: from_secret blob is empty", ErrValidation)
	}
	return pass, nil
}

func (k *Kernel) pointJobCredential(jobID, ref string) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if live, ok := k.jobs[jobID]; ok {
		live.CredentialRef = ref
		live.UpdatedAt = time.Now().UTC()
		_ = k.persistJobLocked(live)
	}
}

func newPendingRef() (string, error) {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("secrets: pending ref: %w", err)
	}
	return "pend-" + hex.EncodeToString(b[:]), nil
}

func generateBMCPassword() (string, error) {
	const (
		lower   = "abcdefghijkmnopqrstuvwxyz"
		upper   = "ABCDEFGHJKLMNPQRSTUVWXYZ"
		digits  = "23456789"
		special = "!@#%*-_"
		all     = lower + upper + digits + special
	)
	buf := make([]byte, 24)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("secrets: generate password: %w", err)
	}
	out := make([]byte, len(buf))
	sets := []string{upper, lower, digits, special}
	for i := range out {
		alphabet := all
		if i < len(sets) {
			alphabet = sets[i]
		}
		out[i] = alphabet[int(buf[i])%len(alphabet)]
	}
	return string(out), nil
}

func redfishTargets(in []string) []string {
	var out []string
	for _, t := range in {
		t = strings.TrimSpace(t)
		if strings.HasPrefix(t, "/redfish/") {
			out = append(out, t)
		}
	}
	return out
}

func scrubPassword(err error, password string) error {
	if err == nil || password == "" || !strings.Contains(err.Error(), password) {
		return err
	}
	return fmt.Errorf("redfish: account update failed")
}
