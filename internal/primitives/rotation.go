// SPDX-License-Identifier: AGPL-3.0-or-later

package primitives

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"net"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/mattcburns/shoal/internal/common/eventlog"
	"github.com/mattcburns/shoal/internal/common/models"
	"github.com/mattcburns/shoal/internal/common/observability"
	"github.com/mattcburns/shoal/internal/common/redact"
	"github.com/mattcburns/shoal/internal/common/redfish"
	"github.com/mattcburns/shoal/internal/common/secrets"
)

const (
	RotationKindPassword = "password"
	RotationKindCert     = "cert"
	RotationKindBoth     = "both"

	RotationModeCanary    = "canary"
	RotationModeEmergency = "emergency"

	RotationRunPending               = "pending"
	RotationRunCanary                = "canary_running"
	RotationRunRunning               = "running"
	RotationRunPaused                = "paused"
	RotationRunCompleted             = "completed"
	RotationRunCompletedWithFailures = "completed_with_failures"
	RotationRunFailed                = "failed"
	RotationRunCancelled             = "cancelled"

	RotationItemPending        = "pending"
	RotationItemLeased         = "leased"
	RotationItemStaging        = "staging"
	RotationItemMutating       = "mutating"
	RotationItemVerifying      = "verifying"
	RotationItemSucceeded      = "succeeded"
	RotationItemFailed         = "failed"
	RotationItemSkippedOffline = "skipped_offline"
	RotationItemDeferredBusy   = "deferred_busy"
	RotationItemCancelled      = "cancelled"

	RotationErrBMCUnreachable   = "bmc_unreachable"
	RotationErrLeaseConflict    = "lease_conflict"
	RotationErrFlashLockActive  = "flash_lock_active"
	RotationErrAuthFailed       = "auth_failed"
	RotationErrRedfish          = "redfish_error"
	RotationErrInterrupted      = "interrupted"
	RotationErrRecoveryRequired = "recovery_required"
	RotationErrValidation       = "validation_error"
)

type APIKeyRevoker interface {
	RevokeKeysBefore(ctx context.Context, cutoff time.Time) ([]string, error)
}

type CreateRotationRequest struct {
	Kind                   string            `json:"kind"`
	Mode                   string            `json:"mode"`
	DeviceIDs              []string          `json:"device_ids,omitempty"`
	Selector               map[string]string `json:"selector,omitempty"`
	SplitSharedRefs        *bool             `json:"split_shared_refs,omitempty"`
	RefTemplate            string            `json:"ref_template,omitempty"`
	MaxConcurrency         int               `json:"max_concurrency,omitempty"`
	CanaryCount            int               `json:"canary_count,omitempty"`
	MaxFailures            *int              `json:"max_failures,omitempty"`
	VerifyLogin            *bool             `json:"verify_login,omitempty"`
	FromSecretBlob         string            `json:"from_secret_blob,omitempty"`
	PasswordLength         int               `json:"password_length,omitempty"`
	Username               string            `json:"username,omitempty"`
	Reason                 string            `json:"reason,omitempty"`
	IdempotencyKey         string            `json:"idempotency_key,omitempty"`
	DryRun                 bool              `json:"dry_run,omitempty"`
	CertCommonNameTemplate string            `json:"cert_common_name_template,omitempty"`
	CertSANs               []string          `json:"cert_sans,omitempty"`
	CertOrganization       string            `json:"cert_organization,omitempty"`
	CertCountry            string            `json:"cert_country,omitempty"`
	CertAutoSign           *bool             `json:"cert_auto_sign,omitempty"`
	CertVerifyTLS          *bool             `json:"cert_verify_tls,omitempty"`
	RevokeAPIKeysBefore    *time.Time        `json:"revoke_api_keys_before,omitempty"`
	EmitRekeyReminder      bool              `json:"emit_rekey_reminder,omitempty"`
	ExportAuditSince       *time.Time        `json:"export_audit_since,omitempty"`
}

type RotationRun struct {
	ID                     string            `json:"id"`
	Kind                   string            `json:"kind"`
	Mode                   string            `json:"mode"`
	State                  string            `json:"state"`
	DeviceIDs              []string          `json:"device_ids,omitempty"`
	Selector               map[string]string `json:"selector,omitempty"`
	SplitSharedRefs        bool              `json:"split_shared_refs"`
	RefTemplate            string            `json:"ref_template,omitempty"`
	MaxConcurrency         int               `json:"max_concurrency"`
	CanaryCount            int               `json:"canary_count"`
	MaxFailures            int               `json:"max_failures"`
	VerifyLogin            bool              `json:"verify_login"`
	FromSecretBlob         string            `json:"from_secret_blob,omitempty"`
	PasswordLength         int               `json:"password_length,omitempty"`
	Username               string            `json:"username,omitempty"`
	Reason                 string            `json:"reason,omitempty"`
	IdempotencyKey         string            `json:"idempotency_key,omitempty"`
	CertCommonNameTemplate string            `json:"cert_common_name_template,omitempty"`
	CertSANs               []string          `json:"cert_sans,omitempty"`
	CertOrganization       string            `json:"cert_organization,omitempty"`
	CertCountry            string            `json:"cert_country,omitempty"`
	CertAutoSign           bool              `json:"cert_auto_sign"`
	CertVerifyTLS          bool              `json:"cert_verify_tls"`
	RevokedAPIKeyIDs       []string          `json:"revoked_api_key_ids,omitempty"`
	RemediationChecklist   []string          `json:"remediation_checklist,omitempty"`
	AuditQueryPath         string            `json:"audit_query_path,omitempty"`
	TotalDevices           int               `json:"total_devices"`
	CreatedAt              time.Time         `json:"created_at"`
	UpdatedAt              time.Time         `json:"updated_at"`
	CompletedAt            *time.Time        `json:"completed_at,omitempty"`
}

type RotationItem struct {
	RunID            string     `json:"run_id"`
	DeviceID         string     `json:"device_id"`
	Order            int        `json:"order"`
	IsCanary         bool       `json:"is_canary,omitempty"`
	State            string     `json:"state"`
	AttemptCount     int        `json:"attempt_count"`
	JobID            string     `json:"job_id,omitempty"`
	OldCredentialRef string     `json:"old_credential_ref,omitempty"`
	NewCredentialRef string     `json:"new_credential_ref,omitempty"`
	OldCertFP        string     `json:"old_cert_fp,omitempty"`
	NewCertFP        string     `json:"new_cert_fp,omitempty"`
	VerifyLoginOK    bool       `json:"verify_login_ok,omitempty"`
	Error            string     `json:"error,omitempty"`
	ErrorCode        string     `json:"error_code,omitempty"`
	Retryable        bool       `json:"retryable,omitempty"`
	LastAttemptAt    *time.Time `json:"last_attempt_at,omitempty"`
	UpdatedAt        time.Time  `json:"updated_at"`
}

type RetiredRefStatus struct {
	CredentialRef    string `json:"credential_ref"`
	RemainingDevices int    `json:"remaining_devices"`
	ReadyToRetire    bool   `json:"ready_to_retire"`
}

type SharedRefGroup struct {
	CredentialRef string   `json:"credential_ref"`
	DeviceCount   int      `json:"device_count"`
	DeviceIDs     []string `json:"device_ids"`
	WillSplit     bool     `json:"will_split"`
}

type DryRunSplitPlan struct {
	TotalDevices    int              `json:"total_devices"`
	SharedRefGroups []SharedRefGroup `json:"shared_ref_groups,omitempty"`
	PlannedItems    []RotationItem   `json:"planned_items"`
}

type RotationRunSummary struct {
	Run                  RotationRun        `json:"run"`
	DryRun               bool               `json:"dry_run,omitempty"`
	CountsByState        map[string]int     `json:"counts_by_state"`
	RetryableCount       int                `json:"retryable_count"`
	RetryHint            string             `json:"retry_hint,omitempty"`
	RetiredRefs          []RetiredRefStatus `json:"retired_refs,omitempty"`
	SplitPlan            *DryRunSplitPlan   `json:"split_plan,omitempty"`
	RevokedAPIKeyIDs     []string           `json:"revoked_api_key_ids,omitempty"`
	RemediationChecklist []string           `json:"remediation_checklist,omitempty"`
	AuditQueryPath       string             `json:"audit_query_path,omitempty"`
}

func isActiveRotationRunState(state string) bool {
	switch state {
	case RotationRunPending, RotationRunCanary, RotationRunRunning:
		return true
	default:
		return false
	}
}

func isInFlightRotationItemState(state string) bool {
	switch state {
	case RotationItemStaging, RotationItemMutating, RotationItemVerifying:
		return true
	default:
		return false
	}
}

func isRetryableRotationItemState(state string) bool {
	switch state {
	case RotationItemFailed, RotationItemSkippedOffline, RotationItemDeferredBusy:
		return true
	default:
		return false
	}
}

func isTerminalRotationItemState(state string) bool {
	switch state {
	case RotationItemSucceeded, RotationItemFailed, RotationItemSkippedOffline, RotationItemDeferredBusy, RotationItemCancelled:
		return true
	default:
		return false
	}
}

func newRotationRunID() string {
	var buf [6]byte
	_, _ = rand.Read(buf[:])
	return "rot-" + hex.EncodeToString(buf[:])
}

func sanitizeRefPart(raw string) string {
	var b strings.Builder
	for _, r := range raw {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' || r == '.' {
			b.WriteRune(r)
		} else {
			b.WriteByte('-')
		}
	}
	out := strings.Trim(b.String(), "-.")
	if out == "" {
		return "device"
	}
	return out
}

func expandRefTemplate(tpl, deviceID, oldRef, runID string) string {
	if strings.TrimSpace(tpl) == "" {
		return "bmc-" + sanitizeRefPart(deviceID)
	}
	repl := strings.NewReplacer(
		"{device_id}", sanitizeRefPart(deviceID),
		"{old_ref}", sanitizeRefPart(oldRef),
		"{run_id}", sanitizeRefPart(runID),
	)
	return repl.Replace(strings.TrimSpace(tpl))
}

func expandCNTemplate(tpl string, dev models.DeviceIdentity) string {
	if strings.TrimSpace(tpl) == "" {
		if strings.TrimSpace(dev.Name) != "" {
			return strings.TrimSpace(dev.Name)
		}
		if strings.TrimSpace(dev.BMCIP) != "" {
			return strings.TrimSpace(dev.BMCIP)
		}
		return dev.ID
	}
	repl := strings.NewReplacer(
		"{device_id}", dev.ID,
		"{name}", dev.Name,
		"{bmc_ip}", dev.BMCIP,
	)
	return repl.Replace(strings.TrimSpace(tpl))
}

func (k *Kernel) ResolveRotationTargets(ctx context.Context, req CreateRotationRequest) ([]models.DeviceIdentity, error) {
	if k.dir == nil {
		return nil, fmt.Errorf("%w: device directory not configured", ErrValidation)
	}
	seen := make(map[string]models.DeviceIdentity)
	for _, id := range req.DeviceIDs {
		trimmed := strings.TrimSpace(id)
		if trimmed == "" {
			continue
		}
		dev, found, err := k.lookupDevice(ctx, trimmed)
		if err != nil {
			return nil, fmt.Errorf("lookup device %q: %w", trimmed, err)
		}
		if !found {
			return nil, fmt.Errorf("%w: device %q not found", ErrNotFound, trimmed)
		}
		seen[dev.ID] = dev
	}
	if len(req.Selector) > 0 || len(req.DeviceIDs) == 0 {
		all, err := k.dir.ListDevices(ctx)
		if err != nil {
			return nil, fmt.Errorf("list devices: %w", err)
		}
		for _, dev := range all {
			if len(req.Selector) == 0 && len(req.DeviceIDs) > 0 {
				continue
			}
			if selectorMatches(dev.Labels, req.Selector) {
				seen[dev.ID] = dev
			}
		}
	}
	out := make([]models.DeviceIdentity, 0, len(seen))
	for _, dev := range seen {
		out = append(out, dev)
	}
	slices.SortFunc(out, func(a, b models.DeviceIdentity) int {
		return strings.Compare(a.ID, b.ID)
	})
	return out, nil
}

func selectorMatches(labels, selector map[string]string) bool {
	if len(selector) == 0 {
		return true
	}
	for k, v := range selector {
		if labels[k] != v {
			return false
		}
	}
	return true
}

func (k *Kernel) CreateRotationRun(ctx context.Context, req CreateRotationRequest) (RotationRunSummary, error) {
	kind := strings.ToLower(strings.TrimSpace(req.Kind))
	if kind == "" {
		kind = RotationKindPassword
	}
	if kind != RotationKindPassword && kind != RotationKindCert && kind != RotationKindBoth {
		return RotationRunSummary{}, fmt.Errorf("%w: kind must be password, cert, or both", ErrValidation)
	}
	mode := strings.ToLower(strings.TrimSpace(req.Mode))
	if mode == "" {
		mode = RotationModeCanary
	}
	if mode != RotationModeCanary && mode != RotationModeEmergency {
		return RotationRunSummary{}, fmt.Errorf("%w: mode must be canary or emergency", ErrValidation)
	}
	if (kind == RotationKindCert || kind == RotationKindBoth) && !req.DryRun && k.certSignerCmd == "" {
		return RotationRunSummary{}, fmt.Errorf("%w: bulk certificate rotation requires SHOAL_CERT_SIGNER_CMD", ErrValidation)
	}
	if key := strings.TrimSpace(req.IdempotencyKey); key != "" && !req.DryRun {
		if existing, found, err := k.rotations.GetRunByIdempotency(ctx, key); err == nil && found {
			return k.buildRotationSummary(ctx, existing)
		}
	}

	targets, err := k.ResolveRotationTargets(ctx, req)
	if err != nil {
		return RotationRunSummary{}, err
	}
	if len(targets) == 0 {
		return RotationRunSummary{}, fmt.Errorf("%w: selector matched no devices", ErrValidation)
	}

	maxConc := req.MaxConcurrency
	if maxConc <= 0 {
		if mode == RotationModeEmergency {
			maxConc = 16
		} else {
			maxConc = 8
		}
	}
	if maxConc > 32 {
		return RotationRunSummary{}, fmt.Errorf("%w: max_concurrency must be between 1 and 32", ErrValidation)
	}

	splitShared := mode == RotationModeEmergency
	if req.SplitSharedRefs != nil {
		splitShared = *req.SplitSharedRefs
	}
	canaryCount := req.CanaryCount
	if mode == RotationModeCanary {
		if canaryCount <= 0 {
			canaryCount = 1
		}
		if canaryCount > len(targets) {
			canaryCount = len(targets)
		}
	} else {
		canaryCount = 0
	}
	maxFailures := 0
	if mode == RotationModeCanary {
		maxFailures = 1
	}
	if req.MaxFailures != nil {
		maxFailures = *req.MaxFailures
		if maxFailures < 0 {
			return RotationRunSummary{}, fmt.Errorf("%w: max_failures must be >= 0", ErrValidation)
		}
	}
	verifyLogin := true
	if req.VerifyLogin != nil {
		verifyLogin = *req.VerifyLogin
	}
	certAutoSign := true
	if req.CertAutoSign != nil {
		certAutoSign = *req.CertAutoSign
	}
	certVerifyTLS := true
	if req.CertVerifyTLS != nil {
		certVerifyTLS = *req.CertVerifyTLS
	}

	now := time.Now().UTC()
	runID := newRotationRunID()
	allDevs, err := k.dir.ListDevices(ctx)
	if err != nil {
		return RotationRunSummary{}, fmt.Errorf("list devices for ref plan: %w", err)
	}
	refMembers := make(map[string][]string)
	for _, dev := range allDevs {
		ref := strings.TrimSpace(dev.CredentialRef)
		if ref != "" {
			refMembers[ref] = append(refMembers[ref], dev.ID)
		}
	}
	for ref := range refMembers {
		slices.Sort(refMembers[ref])
	}

	fromBlob := strings.TrimSpace(req.FromSecretBlob)
	versionSuffix := fmt.Sprintf("-v%d", now.Unix())
	items := make([]RotationItem, 0, len(targets))
	targetIDs := make([]string, 0, len(targets))
	sharedSet := make(map[string]bool)
	for idx, dev := range targets {
		targetIDs = append(targetIDs, dev.ID)
		oldRef := strings.TrimSpace(dev.CredentialRef)
		newRef := oldRef
		if kind == RotationKindPassword || kind == RotationKindBoth {
			isShared := oldRef != "" && len(refMembers[oldRef]) > 1
			if isShared {
				sharedSet[oldRef] = true
			}
			if splitShared && (isShared || strings.TrimSpace(req.RefTemplate) != "") {
				newRef = expandRefTemplate(req.RefTemplate, dev.ID, oldRef, runID)
				if err := secrets.ValidateRef(newRef); err != nil {
					return RotationRunSummary{}, fmt.Errorf("%w: generated credential_ref %q: %w", ErrValidation, newRef, err)
				}
			} else if !splitShared && fromBlob != "" && oldRef != "" {
				newRef = oldRef + versionSuffix
				if err := secrets.ValidateRef(newRef); err != nil {
					return RotationRunSummary{}, fmt.Errorf("%w: versioned credential_ref %q: %w", ErrValidation, newRef, err)
				}
			}
		}
		items = append(items, RotationItem{
			RunID:            runID,
			DeviceID:         dev.ID,
			Order:            idx,
			IsCanary:         mode == RotationModeCanary && idx < canaryCount,
			State:            RotationItemPending,
			OldCredentialRef: oldRef,
			NewCredentialRef: newRef,
			UpdatedAt:        now,
		})
	}

	sharedGroups := make([]SharedRefGroup, 0, len(sharedSet))
	sharedKeys := make([]string, 0, len(sharedSet))
	for kRef := range sharedSet {
		sharedKeys = append(sharedKeys, kRef)
	}
	slices.Sort(sharedKeys)
	for _, ref := range sharedKeys {
		ids := refMembers[ref]
		sharedGroups = append(sharedGroups, SharedRefGroup{
			CredentialRef: ref,
			DeviceCount:   len(ids),
			DeviceIDs:     slices.Clone(ids),
			WillSplit:     splitShared,
		})
	}

	selectorCopy := make(map[string]string, len(req.Selector))
	maps.Copy(selectorCopy, req.Selector)

	run := RotationRun{
		ID:                     runID,
		Kind:                   kind,
		Mode:                   mode,
		State:                  RotationRunPending,
		DeviceIDs:              targetIDs,
		Selector:               selectorCopy,
		SplitSharedRefs:        splitShared,
		RefTemplate:            strings.TrimSpace(req.RefTemplate),
		MaxConcurrency:         maxConc,
		CanaryCount:            canaryCount,
		MaxFailures:            maxFailures,
		VerifyLogin:            verifyLogin,
		FromSecretBlob:         fromBlob,
		PasswordLength:         req.PasswordLength,
		Username:               strings.TrimSpace(req.Username),
		Reason:                 strings.TrimSpace(req.Reason),
		IdempotencyKey:         strings.TrimSpace(req.IdempotencyKey),
		CertCommonNameTemplate: strings.TrimSpace(req.CertCommonNameTemplate),
		CertSANs:               slices.Clone(req.CertSANs),
		CertOrganization:       strings.TrimSpace(req.CertOrganization),
		CertCountry:            strings.TrimSpace(req.CertCountry),
		CertAutoSign:           certAutoSign,
		CertVerifyTLS:          certVerifyTLS,
		TotalDevices:           len(items),
		CreatedAt:              now,
		UpdatedAt:              now,
	}

	if req.DryRun {
		counts := map[string]int{RotationItemPending: len(items)}
		return RotationRunSummary{
			Run:           run,
			DryRun:        true,
			CountsByState: counts,
			SplitPlan: &DryRunSplitPlan{
				TotalDevices:    len(items),
				SharedRefGroups: sharedGroups,
				PlannedItems:    items,
			},
		}, nil
	}

	if mode == RotationModeEmergency {
		if req.RevokeAPIKeysBefore != nil && k.keyRevoker != nil {
			revoked, rerr := k.keyRevoker.RevokeKeysBefore(ctx, req.RevokeAPIKeysBefore.UTC())
			if rerr != nil {
				return RotationRunSummary{}, fmt.Errorf("revoke API keys before cutoff: %w", rerr)
			}
			run.RevokedAPIKeyIDs = revoked
		}
		if req.EmitRekeyReminder {
			run.RemediationChecklist = []string{
				"Run shoal secrets rekey to rotate the encrypted secrets backend master key",
				"Rotate SHOAL_API_TOKEN and restart shoal serve if static tokens may have been exposed",
				"Rotate SHOAL_RECEIPT_SIGNING_KEY_FILE if attestation/sanitization signing keys may have been exposed",
				"Verify retired shared credential_ref entries have remaining_devices=0 before deleting them",
			}
			_, _ = k.events.Append(ctx, eventlog.Event{
				Source:   "rotation",
				Type:     "rotation.rekey_reminder",
				Severity: eventlog.SeverityCritical,
				Summary:  fmt.Sprintf("emergency rotation %s requires out-of-band secrets rekey and token rotation", run.ID),
				Data: map[string]any{
					"run_id": run.ID,
					"reason": run.Reason,
				},
			})
		}
		if req.ExportAuditSince != nil {
			run.AuditQueryPath = "/v1/audit?since=" + url.QueryEscape(req.ExportAuditSince.UTC().Format(time.RFC3339))
		}
	}

	if err := k.rotations.SaveRun(ctx, run); err != nil {
		return RotationRunSummary{}, err
	}
	for _, it := range items {
		if err := k.rotations.SaveItem(ctx, it); err != nil {
			return RotationRunSummary{}, err
		}
	}
	_, _ = k.events.Append(ctx, eventlog.Event{
		Source:   "rotation",
		Type:     "rotation.started",
		Severity: eventlog.SeverityInfo,
		Summary:  fmt.Sprintf("started %s %s rotation run %s across %d device(s)", run.Mode, run.Kind, run.ID, len(items)),
		Data: map[string]any{
			"run_id":            run.ID,
			"kind":              run.Kind,
			"mode":              run.Mode,
			"total_devices":     len(items),
			"split_shared_refs": run.SplitSharedRefs,
			"reason":            run.Reason,
		},
	})

	k.startRotationWorker(context.WithoutCancel(ctx), run.ID)
	return k.buildRotationSummary(ctx, run)
}

func (k *Kernel) startRotationWorker(baseCtx context.Context, runID string) {
	k.rotationMu.Lock()
	if k.rotationCancels == nil {
		k.rotationCancels = make(map[string]context.CancelFunc)
	}
	if _, already := k.rotationCancels[runID]; already {
		k.rotationMu.Unlock()
		return
	}
	ctx, cancel := context.WithCancel(baseCtx)
	k.rotationCancels[runID] = cancel
	k.rotationWG.Add(1)
	k.rotationMu.Unlock()

	go func() {
		defer k.rotationWG.Done()
		defer func() {
			k.rotationMu.Lock()
			delete(k.rotationCancels, runID)
			k.rotationMu.Unlock()
			cancel()
		}()
		k.runRotationCoordinator(ctx, runID)
	}()
}

func (k *Kernel) StopRotations() {
	k.rotationMu.Lock()
	cancels := make([]context.CancelFunc, 0, len(k.rotationCancels))
	for _, c := range k.rotationCancels {
		cancels = append(cancels, c)
	}
	k.rotationMu.Unlock()
	for _, c := range cancels {
		c()
	}
	k.rotationWG.Wait()
}

func (k *Kernel) WaitRotations() {
	k.rotationWG.Wait()
}

func (k *Kernel) runRotationCoordinator(ctx context.Context, runID string) {
	run, err := k.rotations.GetRun(ctx, runID)
	if err != nil {
		return
	}
	items, err := k.rotations.ListItems(ctx, runID)
	if err != nil {
		return
	}

	var canaryItems, mainItems []RotationItem
	for _, it := range items {
		if it.State != RotationItemPending {
			continue
		}
		if run.Mode == RotationModeCanary && it.IsCanary {
			canaryItems = append(canaryItems, it)
		} else {
			mainItems = append(mainItems, it)
		}
	}

	if len(canaryItems) > 0 {
		run.State = RotationRunCanary
		run.UpdatedAt = time.Now().UTC()
		k.saveRunWarn(ctx, run)
		failed := k.executeRotationBatch(ctx, run, canaryItems)
		if ctx.Err() != nil {
			k.finalizeRotationState(context.WithoutCancel(ctx), runID, true)
			return
		}
		cur, gerr := k.rotations.GetRun(ctx, runID)
		if gerr != nil || cur.State == RotationRunPaused || cur.State == RotationRunCancelled {
			k.finalizeRotationState(context.WithoutCancel(ctx), runID, false)
			return
		}
		if failed > 0 {
			cur.State = RotationRunPaused
			cur.UpdatedAt = time.Now().UTC()
			k.saveRunWarn(ctx, cur)
			_, _ = k.events.Append(ctx, eventlog.Event{
				Source:   "rotation",
				Type:     "rotation.paused",
				Severity: eventlog.SeverityWarn,
				Summary:  fmt.Sprintf("paused rotation run %s after %d canary failure(s)", runID, failed),
				Data:     map[string]any{"run_id": runID, "canary_failures": failed},
			})
			return
		}
	}

	if len(mainItems) > 0 {
		cur, gerr := k.rotations.GetRun(ctx, runID)
		if gerr != nil || cur.State == RotationRunPaused || cur.State == RotationRunCancelled {
			k.finalizeRotationState(context.WithoutCancel(ctx), runID, false)
			return
		}
		cur.State = RotationRunRunning
		cur.UpdatedAt = time.Now().UTC()
		k.saveRunWarn(ctx, cur)
		k.executeRotationBatch(ctx, cur, mainItems)
	}
	k.finalizeRotationState(context.WithoutCancel(ctx), runID, ctx.Err() != nil)
}

func (k *Kernel) executeRotationBatch(ctx context.Context, run RotationRun, batch []RotationItem) int {
	conc := min(max(1, run.MaxConcurrency), len(batch))
	jobs := make(chan RotationItem, len(batch))
	for _, it := range batch {
		jobs <- it
	}
	close(jobs)

	var (
		mu       sync.Mutex
		failures int
		halted   bool
		wg       sync.WaitGroup
	)
	for range conc {
		wg.Go(func() {
			for it := range jobs {
				if ctx.Err() != nil {
					return
				}
				mu.Lock()
				stop := halted
				mu.Unlock()
				if stop {
					return
				}
				curRun, gerr := k.rotations.GetRun(ctx, run.ID)
				if gerr != nil || curRun.State == RotationRunPaused || curRun.State == RotationRunCancelled {
					mu.Lock()
					halted = true
					mu.Unlock()
					return
				}
				res := k.executeRotationItem(ctx, curRun, it)
				if res.State == RotationItemFailed || res.State == RotationItemSkippedOffline || res.State == RotationItemDeferredBusy {
					mu.Lock()
					failures++
					if curRun.MaxFailures > 0 && failures >= curRun.MaxFailures {
						halted = true
					}
					mu.Unlock()
				}
			}
		})
	}
	wg.Wait()
	return failures
}

func (k *Kernel) executeRotationItem(ctx context.Context, run RotationRun, item RotationItem) RotationItem {
	now := time.Now().UTC()
	item.AttemptCount++
	item.LastAttemptAt = &now
	item.UpdatedAt = now
	item.Error = ""
	item.ErrorCode = ""
	item.Retryable = false
	item.State = RotationItemLeased
	k.saveItemWarn(ctx, item)

	if k.hasActiveFlashLock(item.DeviceID) {
		item.UpdatedAt = time.Now().UTC()
		item.State = RotationItemDeferredBusy
		item.ErrorCode = RotationErrFlashLockActive
		item.Retryable = true
		item.Error = "device holds active flash_lock"
		k.saveItemWarn(ctx, item)
		return item
	}

	startRes, err := k.StartJob(ctx, StartJobInput{
		DeviceID:                item.DeviceID,
		Intent:                  fmt.Sprintf("rotation:%s:%s", run.ID, run.Kind),
		AllowCredentialMutation: true,
		MaintenanceOverride:     true,
	})
	if err != nil {
		item.UpdatedAt = time.Now().UTC()
		switch {
		case errors.Is(err, ErrLeaseConflict):
			item.State = RotationItemDeferredBusy
			item.ErrorCode = RotationErrLeaseConflict
			item.Retryable = true
		case errors.Is(err, ErrFlashLocked):
			item.State = RotationItemDeferredBusy
			item.ErrorCode = RotationErrFlashLockActive
			item.Retryable = true
		default:
			code, retryable, offline := classifyRotationError(err)
			item.ErrorCode = code
			item.Retryable = retryable
			if offline && run.Mode == RotationModeEmergency {
				item.State = RotationItemSkippedOffline
				k.markCredentialCompromised(ctx, item.DeviceID)
			} else {
				item.State = RotationItemFailed
			}
		}
		item.Error = redact.Text(err.Error())
		k.saveItemWarn(ctx, item)
		return item
	}

	jobID := startRes.Job.ID
	item.JobID = jobID
	finishState := JobStateFailed
	finishSummary := "rotation failed"
	defer func() {
		k.finishInternalJob(context.WithoutCancel(ctx), jobID, finishState, finishSummary)
	}()

	dev, _, _ := k.lookupDevice(ctx, item.DeviceID)
	if run.Kind == RotationKindCert || run.Kind == RotationKindBoth {
		if insp, ierr := k.RedfishCertInspect(ctx, jobID); ierr == nil {
			item.OldCertFP = insp.SHA256Fingerprint
		}
	}

	item.State = RotationItemStaging
	item.UpdatedAt = time.Now().UTC()
	k.saveItemWarn(ctx, item)

	if run.Kind == RotationKindPassword || run.Kind == RotationKindBoth {
		item.State = RotationItemMutating
		item.UpdatedAt = time.Now().UTC()
		k.saveItemWarn(ctx, item)

		verifyLogin := run.VerifyLogin
		rotReq := RedfishRotatePasswordRequest{
			Username:         run.Username,
			FromSecretBlob:   run.FromSecretBlob,
			Generate:         run.FromSecretBlob == "",
			Length:           run.PasswordLength,
			VerifyLogin:      &verifyLogin,
			NewCredentialRef: item.NewCredentialRef,
			RunID:            run.ID,
		}
		rotRes, rerr := k.RedfishRotatePassword(ctx, jobID, rotReq)
		if rerr != nil {
			item = k.failRotationItem(ctx, run, item, rerr)
			finishSummary = item.Error
			return item
		}
		item.NewCredentialRef = rotRes.CredentialRef
		item.VerifyLoginOK = rotRes.VerifiedLogin
	}

	if run.Kind == RotationKindCert || run.Kind == RotationKindBoth {
		item.State = RotationItemMutating
		item.UpdatedAt = time.Now().UTC()
		k.saveItemWarn(ctx, item)

		cn := expandCNTemplate(run.CertCommonNameTemplate, dev)
		sans := slices.Clone(run.CertSANs)
		if len(sans) == 0 && strings.TrimSpace(dev.BMCIP) != "" {
			sans = []string{strings.TrimSpace(dev.BMCIP)}
		}
		csrRes, cerr := k.RedfishCertCSR(ctx, jobID, RedfishCertCSRRequest{
			CommonName:       cn,
			AlternativeNames: sans,
			Organization:     run.CertOrganization,
			Country:          run.CertCountry,
			AutoSign:         run.CertAutoSign,
		})
		if cerr != nil {
			item = k.failRotationItem(ctx, run, item, cerr)
			finishSummary = item.Error
			return item
		}
		if strings.TrimSpace(csrRes.CertPEM) == "" {
			err = fmt.Errorf("%w: CSR auto-sign did not return cert_pem", ErrValidation)
			item = k.failRotationItem(ctx, run, item, err)
			finishSummary = item.Error
			return item
		}

		item.State = RotationItemVerifying
		item.UpdatedAt = time.Now().UTC()
		k.saveItemWarn(ctx, item)

		verifyTLS := run.CertVerifyTLS
		instRes, ierr := k.RedfishCertInstall(ctx, jobID, RedfishCertInstallRequest{
			CertPEM:   csrRes.CertPEM,
			ChainPEM:  csrRes.ChainPEM,
			VerifyTLS: &verifyTLS,
		})
		if ierr != nil {
			item = k.failRotationItem(ctx, run, item, ierr)
			finishSummary = item.Error
			return item
		}
		item.NewCertFP = instRes.SHA256Fingerprint
	}

	item.State = RotationItemSucceeded
	item.Error = ""
	item.ErrorCode = ""
	item.Retryable = false
	item.UpdatedAt = time.Now().UTC()
	k.saveItemWarn(ctx, item)
	finishState = JobStateCompleted
	finishSummary = fmt.Sprintf("rotation %s succeeded", run.ID)
	return item
}

func (k *Kernel) failRotationItem(ctx context.Context, run RotationRun, item RotationItem, err error) RotationItem {
	code, retryable, offline := classifyRotationError(err)
	item.Error = redact.Text(err.Error())
	item.ErrorCode = code
	item.Retryable = retryable
	item.UpdatedAt = time.Now().UTC()
	if offline && run.Mode == RotationModeEmergency {
		item.State = RotationItemSkippedOffline
		k.markCredentialCompromised(ctx, item.DeviceID)
	} else {
		item.State = RotationItemFailed
		if run.Mode == RotationModeEmergency {
			k.markCredentialCompromised(ctx, item.DeviceID)
		}
	}
	k.saveItemWarn(ctx, item)
	return item
}

func classifyRotationError(err error) (code string, retryable, offline bool) {
	if errors.Is(err, ErrLeaseConflict) {
		return RotationErrLeaseConflict, true, false
	}
	if errors.Is(err, ErrFlashLocked) {
		return RotationErrFlashLockActive, true, false
	}
	if errors.Is(err, ErrValidation) {
		return RotationErrValidation, false, false
	}
	if rfErr, ok := errors.AsType[*redfish.HTTPError](err); ok {
		if rfErr.StatusCode == 401 || rfErr.StatusCode == 403 {
			return RotationErrAuthFailed, false, false
		}
		return RotationErrRedfish, rfErr.Retryable(), false
	}
	if errors.Is(err, ErrTimeout) || errors.Is(err, context.DeadlineExceeded) {
		return RotationErrBMCUnreachable, true, true
	}
	if _, ok := errors.AsType[net.Error](err); ok {
		return RotationErrBMCUnreachable, true, true
	}
	if errors.Is(err, ErrHardware) {
		return RotationErrBMCUnreachable, true, true
	}
	return RotationErrRedfish, true, false
}

func (k *Kernel) markCredentialCompromised(ctx context.Context, deviceID string) {
	if k.dir == nil {
		return
	}
	dev, found, err := k.lookupDevice(ctx, deviceID)
	if err != nil || !found {
		return
	}
	if dev.Labels == nil {
		dev.Labels = make(map[string]string)
	}
	if dev.Labels["credential_compromised"] == "true" {
		return
	}
	dev.Labels["credential_compromised"] = "true"
	if _, uerr := k.dir.UpsertDevice(ctx, dev); uerr != nil {
		observability.IncPersistenceError("device_compromised_label")
		k.log.Warn("mark credential_compromised failed", "device_id", deviceID, "err", uerr.Error())
	}
}

func (k *Kernel) finalizeRotationState(ctx context.Context, runID string, interrupted bool) {
	run, err := k.rotations.GetRun(ctx, runID)
	if err != nil {
		return
	}
	if run.State == RotationRunPaused || run.State == RotationRunCancelled {
		return
	}
	items, err := k.rotations.ListItems(ctx, runID)
	if err != nil {
		return
	}
	var succeeded, failed, pending, cancelled int
	for _, it := range items {
		switch it.State {
		case RotationItemSucceeded:
			succeeded++
		case RotationItemFailed, RotationItemSkippedOffline, RotationItemDeferredBusy:
			failed++
		case RotationItemCancelled:
			cancelled++
		default:
			pending++
		}
	}
	now := time.Now().UTC()
	run.UpdatedAt = now
	switch {
	case interrupted && pending > 0:
		run.State = RotationRunPaused
	case cancelled > 0 && pending == 0 && succeeded == 0 && failed == 0:
		run.State = RotationRunCancelled
		run.CompletedAt = &now
	case pending > 0:
		run.State = RotationRunPaused
	case failed == 0 && cancelled == 0:
		run.State = RotationRunCompleted
		run.CompletedAt = &now
	case succeeded > 0:
		run.State = RotationRunCompletedWithFailures
		run.CompletedAt = &now
	default:
		run.State = RotationRunFailed
		run.CompletedAt = &now
	}
	k.saveRunWarn(ctx, run)
	evType := "rotation.completed"
	sev := eventlog.SeverityInfo
	switch run.State {
	case RotationRunPaused:
		evType = "rotation.paused"
		sev = eventlog.SeverityWarn
	case RotationRunFailed, RotationRunCompletedWithFailures:
		sev = eventlog.SeverityWarn
	}
	_, _ = k.events.Append(ctx, eventlog.Event{
		Source:   "rotation",
		Type:     evType,
		Severity: sev,
		Summary:  fmt.Sprintf("rotation run %s entered state %s (succeeded=%d failed=%d pending=%d)", run.ID, run.State, succeeded, failed, pending),
		Data: map[string]any{
			"run_id":    run.ID,
			"state":     run.State,
			"succeeded": succeeded,
			"failed":    failed,
			"pending":   pending,
		},
	})
}

func (k *Kernel) GetRotationRun(ctx context.Context, id string) (RotationRunSummary, error) {
	run, err := k.rotations.GetRun(ctx, strings.TrimSpace(id))
	if err != nil {
		return RotationRunSummary{}, err
	}
	return k.buildRotationSummary(ctx, run)
}

func (k *Kernel) ListRotationRuns(ctx context.Context, q RotationRunListQuery) (RotationRunPage, error) {
	return k.rotations.ListRunsPage(ctx, q)
}

func (k *Kernel) ListRotationItems(ctx context.Context, q RotationItemListQuery) (RotationItemPage, error) {
	if _, err := k.rotations.GetRun(ctx, strings.TrimSpace(q.RunID)); err != nil {
		return RotationItemPage{}, err
	}
	q.RunID = strings.TrimSpace(q.RunID)
	return k.rotations.ListItemsPage(ctx, q)
}

func (k *Kernel) PauseRotationRun(ctx context.Context, id string) (RotationRunSummary, error) {
	run, err := k.rotations.GetRun(ctx, strings.TrimSpace(id))
	if err != nil {
		return RotationRunSummary{}, err
	}
	if !isActiveRotationRunState(run.State) && run.State != RotationRunPaused {
		return RotationRunSummary{}, fmt.Errorf("%w: cannot pause rotation run in state %s", ErrLeaseConflict, run.State)
	}
	run.State = RotationRunPaused
	run.UpdatedAt = time.Now().UTC()
	if err := k.rotations.SaveRun(ctx, run); err != nil {
		return RotationRunSummary{}, err
	}
	_, _ = k.events.Append(ctx, eventlog.Event{
		Source:   "rotation",
		Type:     "rotation.paused",
		Severity: eventlog.SeverityInfo,
		Summary:  fmt.Sprintf("paused rotation run %s", run.ID),
		Data:     map[string]any{"run_id": run.ID},
	})
	return k.buildRotationSummary(ctx, run)
}

func (k *Kernel) ResumeRotationRun(ctx context.Context, id string) (RotationRunSummary, error) {
	run, err := k.rotations.GetRun(ctx, strings.TrimSpace(id))
	if err != nil {
		return RotationRunSummary{}, err
	}
	if run.State != RotationRunPaused {
		return RotationRunSummary{}, fmt.Errorf("%w: cannot resume rotation run in state %s", ErrLeaseConflict, run.State)
	}
	run.State = RotationRunRunning
	run.UpdatedAt = time.Now().UTC()
	if err := k.rotations.SaveRun(ctx, run); err != nil {
		return RotationRunSummary{}, err
	}
	k.startRotationWorker(context.WithoutCancel(ctx), run.ID)
	return k.buildRotationSummary(ctx, run)
}

func (k *Kernel) CancelRotationRun(ctx context.Context, id string) (RotationRunSummary, error) {
	run, err := k.rotations.GetRun(ctx, strings.TrimSpace(id))
	if err != nil {
		return RotationRunSummary{}, err
	}
	if !isActiveRotationRunState(run.State) && run.State != RotationRunPaused {
		return RotationRunSummary{}, fmt.Errorf("%w: cannot cancel rotation run in state %s", ErrLeaseConflict, run.State)
	}
	now := time.Now().UTC()
	run.State = RotationRunCancelled
	run.UpdatedAt = now
	run.CompletedAt = &now
	if err := k.rotations.SaveRun(ctx, run); err != nil {
		return RotationRunSummary{}, err
	}
	k.rotationMu.Lock()
	cancel := k.rotationCancels[run.ID]
	k.rotationMu.Unlock()
	if cancel != nil {
		cancel()
	}
	items, _ := k.rotations.ListItems(ctx, run.ID)
	for _, it := range items {
		if it.State == RotationItemPending {
			it.State = RotationItemCancelled
			it.UpdatedAt = now
			k.saveItemWarn(ctx, it)
		}
	}
	_, _ = k.events.Append(ctx, eventlog.Event{
		Source:   "rotation",
		Type:     "rotation.cancelled",
		Severity: eventlog.SeverityInfo,
		Summary:  fmt.Sprintf("cancelled rotation run %s", run.ID),
		Data:     map[string]any{"run_id": run.ID},
	})
	return k.buildRotationSummary(ctx, run)
}

func (k *Kernel) RetryRotationRun(ctx context.Context, id string, deviceIDs []string) (RotationRunSummary, error) {
	run, err := k.rotations.GetRun(ctx, strings.TrimSpace(id))
	if err != nil {
		return RotationRunSummary{}, err
	}
	if isActiveRotationRunState(run.State) {
		return RotationRunSummary{}, fmt.Errorf("%w: rotation run %s is still active", ErrLeaseConflict, run.ID)
	}
	filter := make(map[string]bool, len(deviceIDs))
	for _, d := range deviceIDs {
		if trimmed := strings.TrimSpace(d); trimmed != "" {
			filter[trimmed] = true
		}
	}
	items, err := k.rotations.ListItems(ctx, run.ID)
	if err != nil {
		return RotationRunSummary{}, err
	}
	now := time.Now().UTC()
	resetCount := 0
	for _, it := range items {
		if !isRetryableRotationItemState(it.State) {
			continue
		}
		if len(filter) > 0 && !filter[it.DeviceID] {
			continue
		}
		it.State = RotationItemPending
		it.Error = ""
		it.ErrorCode = ""
		it.Retryable = false
		it.UpdatedAt = now
		if err := k.rotations.SaveItem(ctx, it); err != nil {
			return RotationRunSummary{}, err
		}
		resetCount++
	}
	if resetCount == 0 {
		return RotationRunSummary{}, fmt.Errorf("%w: no retryable rotation items matched", ErrValidation)
	}
	run.State = RotationRunRunning
	run.CompletedAt = nil
	run.UpdatedAt = now
	if err := k.rotations.SaveRun(ctx, run); err != nil {
		return RotationRunSummary{}, err
	}
	_, _ = k.events.Append(ctx, eventlog.Event{
		Source:   "rotation",
		Type:     "rotation.retried",
		Severity: eventlog.SeverityInfo,
		Summary:  fmt.Sprintf("retrying %d item(s) in rotation run %s", resetCount, run.ID),
		Data:     map[string]any{"run_id": run.ID, "reset_count": resetCount},
	})
	k.startRotationWorker(context.WithoutCancel(ctx), run.ID)
	return k.buildRotationSummary(ctx, run)
}

func (k *Kernel) DeleteRotationRun(ctx context.Context, id string) error {
	run, err := k.rotations.GetRun(ctx, strings.TrimSpace(id))
	if err != nil {
		return err
	}
	if isActiveRotationRunState(run.State) {
		return fmt.Errorf("%w: cannot delete active rotation run %s", ErrLeaseConflict, run.ID)
	}
	return k.rotations.DeleteRun(ctx, run.ID)
}

func (k *Kernel) buildRotationSummary(ctx context.Context, run RotationRun) (RotationRunSummary, error) {
	items, err := k.rotations.ListItems(ctx, run.ID)
	if err != nil {
		return RotationRunSummary{}, err
	}
	counts := make(map[string]int)
	retryable := 0
	oldRefs := make(map[string]bool)
	for _, it := range items {
		counts[it.State]++
		if isRetryableRotationItemState(it.State) && it.Retryable {
			retryable++
		}
		if it.OldCredentialRef != "" && it.NewCredentialRef != "" && it.OldCredentialRef != it.NewCredentialRef {
			oldRefs[it.OldCredentialRef] = true
		}
	}
	var retired []RetiredRefStatus
	if len(oldRefs) > 0 && k.dir != nil {
		refCounts := make(map[string]int)
		if allDevs, derr := k.dir.ListDevices(ctx); derr == nil {
			for _, dev := range allDevs {
				if ref := strings.TrimSpace(dev.CredentialRef); ref != "" {
					refCounts[ref]++
				}
			}
		}
		keys := make([]string, 0, len(oldRefs))
		for ref := range oldRefs {
			keys = append(keys, ref)
		}
		slices.Sort(keys)
		for _, ref := range keys {
			n := refCounts[ref]
			retired = append(retired, RetiredRefStatus{
				CredentialRef:    ref,
				RemainingDevices: n,
				ReadyToRetire:    n == 0,
			})
		}
	}
	retryHint := ""
	if retryable > 0 {
		retryHint = fmt.Sprintf("Retry %d item(s) explicitly via POST /v1/security/rotations/%s/retry", retryable, run.ID)
	}
	return RotationRunSummary{
		Run:                  run,
		CountsByState:        counts,
		RetryableCount:       retryable,
		RetryHint:            retryHint,
		RetiredRefs:          retired,
		RevokedAPIKeyIDs:     slices.Clone(run.RevokedAPIKeyIDs),
		RemediationChecklist: slices.Clone(run.RemediationChecklist),
		AuditQueryPath:       run.AuditQueryPath,
	}, nil
}

func (k *Kernel) reconcileRotationOrphans(ctx context.Context) int {
	if k.rotations == nil {
		return 0
	}
	inFlight, err := k.rotations.ListInFlightItems(ctx)
	if err != nil {
		return 0
	}
	recovered := 0
	for _, it := range inFlight {
		recovered++
		finalRef := strings.TrimSpace(it.NewCredentialRef)
		if finalRef == "" {
			finalRef = strings.TrimSpace(it.OldCredentialRef)
		}
		pendingRef := ""
		if finalRef != "" {
			pendingRef = finalRef + ".pending." + it.RunID
		}
		now := time.Now().UTC()
		if it.State == RotationItemStaging {
			if pendingRef != "" && k.secrets != nil {
				_ = k.secrets.Delete(ctx, pendingRef)
			}
			it.State = RotationItemPending
			it.UpdatedAt = now
			k.saveItemWarn(ctx, it)
			continue
		}

		pendingCred, hasPending := secrets.Credential{}, false
		if pendingRef != "" && k.secrets != nil {
			if c, cerr := k.secrets.Get(ctx, pendingRef); cerr == nil {
				pendingCred = c
				hasPending = true
			}
		}
		dev, found, _ := k.lookupDevice(ctx, it.DeviceID)
		endpoint := ""
		if found && dev.BMCIP != "" {
			endpoint = dev.BMCIP
			if !strings.HasPrefix(endpoint, "http://") && !strings.HasPrefix(endpoint, "https://") {
				endpoint = "https://" + endpoint
			}
		}

		if hasPending && endpoint != "" && k.newBMC != nil {
			if bmc, berr := k.openBMCOnce(ctx, endpoint, pendingCred.Username, pendingCred.Password); berr == nil {
				_ = bmc.Close(context.WithoutCancel(ctx))
				if err := k.secrets.Put(ctx, finalRef, pendingCred); err == nil {
					if inv, ok := k.secrets.(secrets.Invalidator); ok {
						inv.Invalidate(it.OldCredentialRef)
						if finalRef != it.OldCredentialRef {
							inv.Invalidate(finalRef)
						}
					}
					if found && k.dir != nil {
						dev.CredentialRef = finalRef
						delete(dev.Labels, "credential_compromised")
						_, _ = k.dir.UpsertDevice(ctx, dev)
					}
					_ = k.secrets.Delete(ctx, pendingRef)
					it.State = RotationItemSucceeded
					it.VerifyLoginOK = true
					it.Error = ""
					it.ErrorCode = ""
					it.Retryable = false
					it.UpdatedAt = now
					k.saveItemWarn(ctx, it)
					continue
				}
			}
		}

		oldWorks := false
		if it.OldCredentialRef != "" && endpoint != "" && k.secrets != nil && k.newBMC != nil {
			if oldCred, oerr := k.secrets.Get(ctx, it.OldCredentialRef); oerr == nil {
				if bmc, berr := k.openBMCOnce(ctx, endpoint, oldCred.Username, oldCred.Password); berr == nil {
					_ = bmc.Close(context.WithoutCancel(ctx))
					oldWorks = true
				}
			}
		}
		if oldWorks {
			if pendingRef != "" && k.secrets != nil {
				_ = k.secrets.Delete(ctx, pendingRef)
			}
			it.State = RotationItemFailed
			it.ErrorCode = RotationErrInterrupted
			it.Error = "rotation interrupted by restart; old credential still valid"
			it.Retryable = true
			it.UpdatedAt = now
			k.saveItemWarn(ctx, it)
			continue
		}

		it.State = RotationItemFailed
		it.ErrorCode = RotationErrRecoveryRequired
		it.Error = fmt.Sprintf("rotation interrupted by restart; neither pending (%s) nor old credential verified", pendingRef)
		it.Retryable = false
		it.UpdatedAt = now
		k.saveItemWarn(ctx, it)
	}

	activeRuns, err := k.rotations.ListActiveRuns(ctx)
	if err == nil {
		for _, run := range activeRuns {
			items, lerr := k.rotations.ListItems(ctx, run.ID)
			if lerr != nil {
				continue
			}
			hasPending := false
			for _, it := range items {
				if !isTerminalRotationItemState(it.State) {
					hasPending = true
					break
				}
			}
			if hasPending {
				run.State = RotationRunPaused
				run.UpdatedAt = time.Now().UTC()
				k.saveRunWarn(ctx, run)
			} else {
				k.finalizeRotationState(ctx, run.ID, false)
			}
		}
	}
	return recovered
}

func (k *Kernel) hasActiveFlashLock(deviceID string) bool {
	k.mu.Lock()
	defer k.mu.Unlock()
	jobID, ok := k.deviceLeases[deviceID]
	if !ok {
		return false
	}
	j := k.jobs[jobID]
	return j != nil && j.FlashLock
}

func (k *Kernel) saveRunWarn(ctx context.Context, run RotationRun) {
	if err := k.rotations.SaveRun(ctx, run); err != nil {
		observability.IncPersistenceError("rotation_run_save")
		k.log.Warn("save rotation run failed", "run_id", run.ID, "err", err.Error())
	}
}

func (k *Kernel) saveItemWarn(ctx context.Context, item RotationItem) {
	if err := k.rotations.SaveItem(ctx, item); err != nil {
		observability.IncPersistenceError("rotation_item_save")
		k.log.Warn("save rotation item failed", "run_id", item.RunID, "device_id", item.DeviceID, "err", err.Error())
	}
}
