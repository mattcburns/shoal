// SPDX-License-Identifier: AGPL-3.0-or-later

package primitives

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/mattcburns/shoal/internal/agent"
	agentcc "github.com/mattcburns/shoal/internal/agent/cc"
	"github.com/mattcburns/shoal/internal/agent/tpm"
	"github.com/mattcburns/shoal/internal/common/audit"
	"github.com/mattcburns/shoal/internal/common/auth"
	"github.com/mattcburns/shoal/internal/common/eventlog"
	"github.com/mattcburns/shoal/internal/common/redfish"
	"github.com/mattcburns/shoal/internal/primitives/attest"
	"github.com/mattcburns/shoal/internal/primitives/cc"
	"github.com/mattcburns/shoal/internal/primitives/sanitize"
)

type RedfishSecureBootRequest struct {
	Action        string `json:"action"`
	ResetKeysType string `json:"reset_keys_type,omitempty"`
	Database      string `json:"database,omitempty"`
	CertPEM       string `json:"cert_pem,omitempty"`
	CertID        string `json:"cert_id,omitempty"`
	SignatureType string `json:"signature_type,omitempty"`
}

type RedfishSecureBootResult struct {
	Action           string   `json:"action"`
	ResourceURI      string   `json:"resource_uri"`
	SecureBootEnable bool     `json:"secure_boot_enable"`
	CurrentBoot      string   `json:"current_boot,omitempty"`
	SecureBootMode   string   `json:"secure_boot_mode,omitempty"`
	Databases        []string `json:"databases,omitempty"`
	StatusCode       int      `json:"status_code"`
	TaskURI          string   `json:"task_uri,omitempty"`
	Raw              any      `json:"raw,omitempty"`
	LatestSeq        uint64   `json:"latest_seq"`
}

type AttestTPMRequest struct {
	PolicyID      string              `json:"policy_id,omitempty"`
	TrustBundleID string              `json:"trust_bundle_id,omitempty"`
	PCRBank       string              `json:"pcr_bank,omitempty"`
	PCRs          []int               `json:"pcrs,omitempty"`
	AKAlg         string              `json:"ak_alg,omitempty"`
	SerialTarget  string              `json:"serial_target,omitempty"`
	Evidence      *tpm.AttestEvidence `json:"evidence,omitempty"`
	NonceHex      string              `json:"nonce_hex,omitempty"`
}

type GuestSanitizeRequest struct {
	Targets         []string `json:"targets,omitempty"`
	Level           string   `json:"level,omitempty"`
	Method          string   `json:"method,omitempty"`
	PSIDSecretBlob  string   `json:"psid_secret_blob,omitempty"`
	IncludePlatform bool     `json:"include_platform,omitempty"`
	SampleCount     int      `json:"sample_count,omitempty"`
	SampleSizeBytes int      `json:"sample_size_bytes,omitempty"`
	SerialTarget    string   `json:"serial_target,omitempty"`
}

type RedfishSanitizeRequest struct {
	DriveURIs       []string `json:"drive_uris,omitempty"`
	Level           string   `json:"level,omitempty"`
	IncludePlatform bool     `json:"include_platform,omitempty"`
}

type SanitizeResult struct {
	Certificate sanitize.Certificate `json:"certificate"`
	LatestSeq   uint64               `json:"latest_seq"`
}

type CCConfigureRequest struct {
	Technology string         `json:"technology"`
	Attributes map[string]any `json:"attributes,omitempty"`
	Reboot     bool           `json:"reboot,omitempty"`
}

type CCConfigureResult struct {
	Technology string         `json:"technology"`
	Attributes map[string]any `json:"attributes"`
	BIOSURI    string         `json:"bios_uri"`
	StatusCode int            `json:"status_code"`
	TaskURI    string         `json:"task_uri,omitempty"`
	Rebooted   bool           `json:"rebooted,omitempty"`
	LatestSeq  uint64         `json:"latest_seq"`
}

type CCAttestRequest struct {
	TrustBundleID string             `json:"trust_bundle_id,omitempty"`
	NonceHex      string             `json:"nonce_hex,omitempty"`
	Evidence      *cc.EvidenceBundle `json:"evidence,omitempty"`
	SerialTarget  string             `json:"serial_target,omitempty"`
}

type VerifyConfidentialComputeRequest struct {
	PolicyID          string              `json:"policy_id,omitempty"`
	TrustBundleID     string              `json:"trust_bundle_id,omitempty"`
	RequireSecureBoot bool                `json:"require_secure_boot,omitempty"`
	TPMEvidence       *tpm.AttestEvidence `json:"tpm_evidence,omitempty"`
	CCEvidence        *cc.EvidenceBundle  `json:"cc_evidence,omitempty"`
	NonceHex          string              `json:"nonce_hex,omitempty"`
}

type VerifyConfidentialComputeResult struct {
	Assertion VerificationAssertion `json:"assertion"`
	Receipt   attest.Receipt        `json:"receipt"`
	LatestSeq uint64                `json:"latest_seq"`
}

func (k *Kernel) RedfishSecureBoot(ctx context.Context, jobID string, req RedfishSecureBootRequest) (RedfishSecureBootResult, error) {
	j, err := k.getActiveOrPausedJob(ctx, jobID)
	if err != nil {
		return RedfishSecureBootResult{}, err
	}
	action := strings.ToLower(strings.TrimSpace(req.Action))
	if action == "" {
		action = "status"
	}
	mutating := action != "status"
	keyMutation := action == "reset-keys" || action == "enroll-key" || action == "delete-key"
	if mutating {
		if j.FlashLock {
			return RedfishSecureBootResult{}, fmt.Errorf("%w: blocked by flash_lock", ErrPolicyBlocked)
		}
		if !j.AllowDisruptive {
			return RedfishSecureBootResult{}, fmt.Errorf("%w: redfish.secure-boot %s requires allow_disruptive", ErrPolicyBlocked, action)
		}
	}
	if keyMutation {
		if p, ok := auth.PrincipalFromContext(ctx); ok {
			if !p.HasPermission(auth.PermSecurityTrustWrite) {
				return RedfishSecureBootResult{}, fmt.Errorf("%w: principal lacks %s", ErrPolicyBlocked, auth.PermSecurityTrustWrite)
			}
			if allowed, reason := p.AllowsCapabilities(k.deviceLabels(ctx, j.DeviceID), []string{auth.CapTrustWrite}); !allowed {
				return RedfishSecureBootResult{}, fmt.Errorf("%w: %s", ErrPolicyBlocked, reason)
			}
		}
	}

	bmc, err := k.openJobBMC(ctx, j)
	if err != nil {
		return RedfishSecureBootResult{}, fmt.Errorf("%w: %w", ErrHardware, err)
	}
	defer func() { _ = bmc.Close(context.WithoutCancel(ctx)) }()
	rc, ok := bmc.(redfish.RawClient)
	if !ok {
		return RedfishSecureBootResult{}, fmt.Errorf("%w: BMC client lacks RawClient", ErrHardware)
	}

	sysID := k.resolveSystemID(ctx, j, rc)
	sysURI := "/redfish/v1/Systems/" + sysID
	mgrURI := "/redfish/v1/Managers/1"
	sbURI := sysURI + "/SecureBoot"
	dbURI := sbURI + "/SecureBootDatabases"
	resetActionURI := sbURI + "/Actions/SecureBoot.ResetKeys"

	if k.vendorProfiles != nil && j.MatchedVendorProfile != nil {
		if rec, gErr := k.vendorProfiles.Get(j.MatchedVendorProfile.ID); gErr == nil {
			if len(rec.Profile.SecureBoot.ResourcePaths) > 0 {
				sbURI = expandRedfishTemplate(rec.Profile.SecureBoot.ResourcePaths[0], sysURI, mgrURI, sysID)
			}
			if len(rec.Profile.SecureBoot.DatabasesPaths) > 0 {
				dbURI = expandRedfishTemplate(rec.Profile.SecureBoot.DatabasesPaths[0], sysURI, mgrURI, sysID)
			}
			if rec.Profile.SecureBoot.ResetKeysAction != "" {
				resetActionURI = expandRedfishTemplate(rec.Profile.SecureBoot.ResetKeysAction, sysURI, mgrURI, sysID)
			}
		}
	}

	res := RedfishSecureBootResult{
		Action:      action,
		ResourceURI: sbURI,
		Databases:   []string{"PK", "KEK", "db", "dbx"},
	}

	var rfResp redfish.RawHTTPResponse
	switch action {
	case "status":
		rfResp, err = rc.RawRequest(ctx, redfish.RawHTTPRequest{Method: http.MethodGet, Path: sbURI})
	case "enable", "disable":
		body, _ := json.Marshal(map[string]any{"SecureBootEnable": action == "enable"})
		rfResp, err = rc.RawRequest(ctx, redfish.RawHTTPRequest{Method: http.MethodPatch, Path: sbURI, Body: body})
		res.SecureBootEnable = action == "enable"
	case "reset-keys":
		rkType := strings.TrimSpace(req.ResetKeysType)
		if rkType == "" {
			rkType = "ResetAllKeysToDefault"
		}
		body, _ := json.Marshal(map[string]any{"ResetKeysType": rkType})
		rfResp, err = rc.RawRequest(ctx, redfish.RawHTTPRequest{Method: http.MethodPost, Path: resetActionURI, Body: body})
	case "enroll-key":
		db := strings.TrimSpace(req.Database)
		if db == "" || strings.TrimSpace(req.CertPEM) == "" {
			return RedfishSecureBootResult{}, fmt.Errorf("%w: database and cert_pem are required for enroll-key", ErrValidation)
		}
		sigType := strings.TrimSpace(req.SignatureType)
		if sigType == "" {
			sigType = "PEM"
		}
		body, _ := json.Marshal(map[string]any{"CertificateString": req.CertPEM, "CertificateType": sigType})
		rfResp, err = rc.RawRequest(ctx, redfish.RawHTTPRequest{Method: http.MethodPost, Path: dbURI + "/" + db + "/Certificates", Body: body})
	case "delete-key":
		db := strings.TrimSpace(req.Database)
		cid := strings.TrimSpace(req.CertID)
		if db == "" || cid == "" {
			return RedfishSecureBootResult{}, fmt.Errorf("%w: database and cert_id are required for delete-key", ErrValidation)
		}
		rfResp, err = rc.RawRequest(ctx, redfish.RawHTTPRequest{Method: http.MethodDelete, Path: dbURI + "/" + db + "/Certificates/" + cid})
	default:
		return RedfishSecureBootResult{}, fmt.Errorf("%w: unsupported secure-boot action %q", ErrValidation, req.Action)
	}
	if err != nil {
		return RedfishSecureBootResult{}, fmt.Errorf("%w: %w", ErrHardware, err)
	}
	res.StatusCode = rfResp.StatusCode
	res.TaskURI = rfResp.TaskURI
	res.Raw = rfResp.BodyJSON
	if m, ok := rfResp.BodyJSON.(map[string]any); ok {
		if v, ok := m["SecureBootEnable"].(bool); ok {
			res.SecureBootEnable = v
		}
		if v, ok := m["SecureBootCurrentBoot"].(string); ok {
			res.CurrentBoot = v
		}
		if v, ok := m["SecureBootMode"].(string); ok {
			res.SecureBootMode = v
		}
	}
	ev, _ := k.events.Append(ctx, eventlog.Event{
		DeviceID: j.DeviceID,
		JobID:    jobID,
		Source:   "redfish",
		Type:     "redfish.secure_boot",
		Summary:  fmt.Sprintf("redfish.secure-boot %s (HTTP %d)", action, rfResp.StatusCode),
		Data:     map[string]any{"action": action, "resource_uri": sbURI, "status_code": rfResp.StatusCode},
	})
	res.LatestSeq = ev.Seq
	return res, nil
}

func (k *Kernel) AttestTPM(ctx context.Context, jobID string, req AttestTPMRequest) (attest.Receipt, uint64, error) {
	j, err := k.getActiveOrPausedJob(ctx, jobID)
	if err != nil {
		return attest.Receipt{}, 0, err
	}
	if p, ok := auth.PrincipalFromContext(ctx); ok && !p.HasPermission(auth.PermSecurityAttest) {
		return attest.Receipt{}, 0, fmt.Errorf("%w: principal lacks %s", ErrPolicyBlocked, auth.PermSecurityAttest)
	}
	nonceHex := strings.TrimSpace(req.NonceHex)
	if nonceHex == "" {
		nonce := make([]byte, 32)
		_, _ = rand.Read(nonce)
		nonceHex = hex.EncodeToString(nonce)
	}

	var pol attest.Policy
	if strings.TrimSpace(req.PolicyID) != "" {
		pol, err = k.attestStore.GetPolicy(req.PolicyID)
		if err != nil {
			return attest.Receipt{}, 0, fmt.Errorf("%w: %w", ErrNotFound, err)
		}
	}
	tbID := strings.TrimSpace(req.TrustBundleID)
	if tbID == "" {
		tbID = pol.TrustBundleID
	}
	mat, mErr := k.trustBundles.ActiveTrustMaterial(tbID)
	if mErr != nil && tbID != "" {
		return attest.Receipt{}, 0, fmt.Errorf("%w: trust bundle %q: %w", ErrNotFound, tbID, mErr)
	}

	var evData tpm.AttestEvidence
	if req.Evidence != nil {
		evData = *req.Evidence
	} else {
		bank := req.PCRBank
		if bank == "" {
			bank = pol.PCRBank
		}
		if bank == "" {
			bank = "sha256"
		}
		payload, _ := json.Marshal(tpm.AttestRequest{
			NonceHex: nonceHex,
			PCRBank:  bank,
			PCRs:     req.PCRs,
			AKAlg:    req.AKAlg,
		})
		rpcResp, _, rErr := k.CallGuestRPC(ctx, jobID, agent.GuestRPCRequest{
			Method:  "tpm_attest",
			Payload: payload,
		}, false, req.SerialTarget)
		if rErr != nil {
			return attest.Receipt{}, 0, rErr
		}
		if !rpcResp.OK {
			return attest.Receipt{}, 0, fmt.Errorf("%w: guest tpm_attest failed: %s", ErrHardware, rpcResp.Error)
		}
		if err := json.Unmarshal(rpcResp.Data, &evData); err != nil {
			return attest.Receipt{}, 0, fmt.Errorf("%w: decode tpm_attest evidence: %w", ErrHardware, err)
		}
	}

	rec := k.attestVerifier.VerifyTPM(ctx, evData, nonceHex, pol, mat)
	rec.JobID = jobID
	rec.DeviceID = j.DeviceID
	rec.Principal = k.principalID(ctx)
	sig, warnings, sErr := k.receiptSigner.Sign(rec)
	if sErr != nil {
		return attest.Receipt{}, 0, sErr
	}
	rec.Signature = sig
	rec.Warnings = warnings
	saved, err := k.attestStore.SaveReceipt(ctx, rec)
	if err != nil {
		return attest.Receipt{}, 0, err
	}

	k.mu.Lock()
	if live, ok := k.jobs[jobID]; ok {
		if saved.Passed {
			live.Attested = true
		}
		live.AttestationReceiptID = saved.ReceiptID
		live.AttestationPolicyID = pol.ID
		live.UpdatedAt = time.Now().UTC()
		_ = k.persistJobLocked(live)
	}
	k.mu.Unlock()

	k.emitSecurityAudit(ctx, j, "attest.tpm", "/v1/attest/receipts/"+saved.ReceiptID, saved.Passed, warnings)
	ev, _ := k.events.Append(ctx, eventlog.Event{
		DeviceID: j.DeviceID,
		JobID:    jobID,
		Source:   "attest",
		Type:     "attest.tpm",
		Summary:  fmt.Sprintf("TPM attestation receipt %s passed=%v", saved.ReceiptID, saved.Passed),
		Data:     map[string]any{"receipt_id": saved.ReceiptID, "passed": saved.Passed, "policy_id": pol.ID, "warnings": warnings},
	})
	return saved, ev.Seq, nil
}

func (k *Kernel) GuestSanitize(ctx context.Context, jobID string, req GuestSanitizeRequest) (SanitizeResult, error) {
	j, err := k.getActiveOrPausedJob(ctx, jobID)
	if err != nil {
		return SanitizeResult{}, err
	}
	if !j.AllowDestructive || !j.AllowSanitize {
		return SanitizeResult{}, fmt.Errorf("%w: guest.sanitize requires allow_destructive and allow_sanitize", ErrPolicyBlocked)
	}
	if j.FlashLock {
		return SanitizeResult{}, fmt.Errorf("%w: blocked by flash_lock", ErrPolicyBlocked)
	}
	if p, ok := auth.PrincipalFromContext(ctx); ok {
		if !p.HasPermission(auth.PermSecuritySanitize) {
			return SanitizeResult{}, fmt.Errorf("%w: principal lacks %s", ErrPolicyBlocked, auth.PermSecuritySanitize)
		}
		if allowed, reason := p.AllowsCapabilities(k.deviceLabels(ctx, j.DeviceID), []string{auth.CapSanitize, auth.CapDestructive}); !allowed {
			return SanitizeResult{}, fmt.Errorf("%w: %s", ErrPolicyBlocked, reason)
		}
	}

	psid := ""
	if strings.TrimSpace(req.PSIDSecretBlob) != "" {
		psid, err = k.readSecretBlobText(req.PSIDSecretBlob)
		if err != nil {
			return SanitizeResult{}, err
		}
	}
	level := strings.ToLower(strings.TrimSpace(req.Level))
	if level == "" {
		level = "clear"
	}
	started := time.Now().UTC()
	payload, _ := json.Marshal(agent.SanitizeRequest{
		Targets:         req.Targets,
		Level:           level,
		Method:          req.Method,
		PSIDSecret:      psid,
		IncludePlatform: req.IncludePlatform,
		SampleCount:     req.SampleCount,
		SampleSizeBytes: req.SampleSizeBytes,
	})
	rpcResp, _, err := k.CallGuestRPC(ctx, jobID, agent.GuestRPCRequest{
		Method:  "sanitize",
		Payload: payload,
	}, false, req.SerialTarget)
	if err != nil {
		return SanitizeResult{}, err
	}
	var sResp agent.SanitizeResponse
	if len(rpcResp.Data) > 0 {
		_ = json.Unmarshal(rpcResp.Data, &sResp)
	}
	media := make([]sanitize.MediaRecord, 0, len(sResp.Media))
	for _, m := range sResp.Media {
		media = append(media, sanitize.MediaRecord{
			Path:                   m.Path,
			Model:                  m.Model,
			Serial:                 m.Serial,
			WWN:                    m.WWN,
			SizeBytes:              m.SizeBytes,
			BusType:                m.BusType,
			Level:                  m.Level,
			Method:                 m.Method,
			HardwareStatusVerified: m.HardwareStatusVerified,
			HardwareStatusDetail:   m.HardwareStatusDetail,
			SamplesChecked:         m.SamplesChecked,
			SampleSizeBytes:        m.SampleSizeBytes,
			NonZeroSamples:         m.NonZeroSamples,
			OffsetsHex:             m.OffsetsHex,
			Passed:                 m.Passed,
			Error:                  m.Error,
		})
	}
	cert := sanitize.Certificate{
		JobID:       jobID,
		Device:      k.deviceMetadata(ctx, j),
		Level:       level,
		Plane:       "inband",
		StartedAt:   started,
		CompletedAt: time.Now().UTC(),
		Media:       media,
		Platform: sanitize.PlatformRecord{
			Requested:  sResp.Platform.Requested,
			TPMCleared: sResp.Platform.TPMCleared,
			TPMDetail:  sResp.Platform.TPMDetail,
			UEFIReset:  sResp.Platform.UEFIReset,
			UEFIDetail: sResp.Platform.UEFIDetail,
		},
		Passed:    sResp.Passed,
		Principal: k.principalID(ctx),
	}
	sig, warnings, sErr := k.receiptSigner.Sign(cert)
	if sErr != nil {
		return SanitizeResult{}, sErr
	}
	cert.Signature = sig
	cert.Warnings = warnings
	saved, err := k.sanitizeStore.Save(ctx, cert)
	if err != nil {
		return SanitizeResult{}, err
	}
	k.emitSecurityAudit(ctx, j, "guest.sanitize", "/v1/sanitization/certificates/"+saved.CertID, saved.Passed, warnings)
	ev, _ := k.events.Append(ctx, eventlog.Event{
		DeviceID: j.DeviceID,
		JobID:    jobID,
		Source:   "sanitize",
		Type:     "sanitize.completed",
		Summary:  fmt.Sprintf("NIST SP 800-88 %s sanitization cert %s passed=%v", level, saved.CertID, saved.Passed),
		Data:     map[string]any{"cert_id": saved.CertID, "level": level, "passed": saved.Passed, "warnings": warnings},
	})
	return SanitizeResult{Certificate: saved, LatestSeq: ev.Seq}, nil
}

func (k *Kernel) RedfishSanitize(ctx context.Context, jobID string, req RedfishSanitizeRequest) (SanitizeResult, error) {
	j, err := k.getActiveOrPausedJob(ctx, jobID)
	if err != nil {
		return SanitizeResult{}, err
	}
	if !j.AllowDestructive || !j.AllowSanitize {
		return SanitizeResult{}, fmt.Errorf("%w: redfish.sanitize requires allow_destructive and allow_sanitize", ErrPolicyBlocked)
	}
	if j.FlashLock {
		return SanitizeResult{}, fmt.Errorf("%w: blocked by flash_lock", ErrPolicyBlocked)
	}
	if p, ok := auth.PrincipalFromContext(ctx); ok {
		if !p.HasPermission(auth.PermSecuritySanitize) {
			return SanitizeResult{}, fmt.Errorf("%w: principal lacks %s", ErrPolicyBlocked, auth.PermSecuritySanitize)
		}
		if allowed, reason := p.AllowsCapabilities(k.deviceLabels(ctx, j.DeviceID), []string{auth.CapSanitize, auth.CapDestructive}); !allowed {
			return SanitizeResult{}, fmt.Errorf("%w: %s", ErrPolicyBlocked, reason)
		}
	}

	bmc, err := k.openJobBMC(ctx, j)
	if err != nil {
		return SanitizeResult{}, fmt.Errorf("%w: %w", ErrHardware, err)
	}
	defer func() { _ = bmc.Close(context.WithoutCancel(ctx)) }()
	rc, ok := bmc.(redfish.RawClient)
	if !ok {
		return SanitizeResult{}, fmt.Errorf("%w: BMC client lacks RawClient", ErrHardware)
	}

	started := time.Now().UTC()
	drives := req.DriveURIs
	if len(drives) == 0 {
		sysID := k.resolveSystemID(ctx, j, rc)
		if stResp, gErr := rc.RawRequest(ctx, redfish.RawHTTPRequest{Method: http.MethodGet, Path: "/redfish/v1/Systems/" + sysID + "/Storage"}); gErr == nil {
			if m, ok := stResp.BodyJSON.(map[string]any); ok {
				if members, ok := m["Members"].([]any); ok {
					for _, mem := range members {
						if mm, ok := mem.(map[string]any); ok {
							if sURI, _ := mm["@odata.id"].(string); sURI != "" {
								if ctrlResp, cErr := rc.RawRequest(ctx, redfish.RawHTTPRequest{Method: http.MethodGet, Path: sURI}); cErr == nil {
									if cm, ok := ctrlResp.BodyJSON.(map[string]any); ok {
										if dList, ok := cm["Drives"].([]any); ok {
											for _, dItem := range dList {
												if dm, ok := dItem.(map[string]any); ok {
													if dURI, _ := dm["@odata.id"].(string); dURI != "" {
														drives = append(drives, dURI)
													}
												}
											}
										}
									}
								}
							}
						}
					}
				}
			}
		}
	}

	level := strings.ToLower(strings.TrimSpace(req.Level))
	if level == "" {
		level = "purge"
	}
	actionTmpl := "{drive}/Actions/Drive.SecureErase"
	if k.vendorProfiles != nil && j.MatchedVendorProfile != nil {
		if rec, gErr := k.vendorProfiles.Get(j.MatchedVendorProfile.ID); gErr == nil {
			if len(rec.Profile.Sanitize.DriveSecureEraseActions) > 0 {
				actionTmpl = rec.Profile.Sanitize.DriveSecureEraseActions[0]
			}
		}
	}

	var media []sanitize.MediaRecord
	allOK := len(drives) > 0
	for _, dURI := range drives {
		actPath := strings.ReplaceAll(actionTmpl, "{drive}", strings.TrimRight(dURI, "/"))
		resp, rErr := rc.RawRequest(ctx, redfish.RawHTTPRequest{Method: http.MethodPost, Path: actPath, Body: []byte(`{}`)})
		okDrive := rErr == nil && resp.StatusCode >= 200 && resp.StatusCode < 300
		if !okDrive {
			allOK = false
		}
		detail := fmt.Sprintf("HTTP %d", resp.StatusCode)
		if rErr != nil {
			detail = rErr.Error()
		}
		media = append(media, sanitize.MediaRecord{
			Path:                   dURI,
			Level:                  level,
			Method:                 "redfish.Drive.SecureErase",
			HardwareStatusVerified: okDrive,
			HardwareStatusDetail:   detail,
			Passed:                 okDrive,
		})
	}
	cert := sanitize.Certificate{
		JobID:       jobID,
		Device:      k.deviceMetadata(ctx, j),
		Level:       level,
		Plane:       "oob_redfish",
		StartedAt:   started,
		CompletedAt: time.Now().UTC(),
		Media:       media,
		Platform:    sanitize.PlatformRecord{Requested: req.IncludePlatform},
		Passed:      allOK,
		Principal:   k.principalID(ctx),
	}
	sig, warnings, sErr := k.receiptSigner.Sign(cert)
	if sErr != nil {
		return SanitizeResult{}, sErr
	}
	cert.Signature = sig
	cert.Warnings = warnings
	saved, err := k.sanitizeStore.Save(ctx, cert)
	if err != nil {
		return SanitizeResult{}, err
	}
	k.emitSecurityAudit(ctx, j, "redfish.sanitize", "/v1/sanitization/certificates/"+saved.CertID, saved.Passed, warnings)
	ev, _ := k.events.Append(ctx, eventlog.Event{
		DeviceID: j.DeviceID,
		JobID:    jobID,
		Source:   "sanitize",
		Type:     "sanitize.redfish_completed",
		Summary:  fmt.Sprintf("Redfish sanitization cert %s passed=%v", saved.CertID, saved.Passed),
		Data:     map[string]any{"cert_id": saved.CertID, "passed": saved.Passed, "warnings": warnings},
	})
	return SanitizeResult{Certificate: saved, LatestSeq: ev.Seq}, nil
}

func (k *Kernel) CCConfigure(ctx context.Context, jobID string, req CCConfigureRequest) (CCConfigureResult, error) {
	j, err := k.getActiveOrPausedJob(ctx, jobID)
	if err != nil {
		return CCConfigureResult{}, err
	}
	if j.FlashLock {
		return CCConfigureResult{}, fmt.Errorf("%w: blocked by flash_lock", ErrPolicyBlocked)
	}
	if !j.AllowDisruptive {
		return CCConfigureResult{}, fmt.Errorf("%w: cc.configure requires allow_disruptive", ErrPolicyBlocked)
	}
	techKey := normalizeCCTechKey(req.Technology)
	attrs := make(map[string]any)
	if k.vendorProfiles != nil && j.MatchedVendorProfile != nil {
		if rec, gErr := k.vendorProfiles.Get(j.MatchedVendorProfile.ID); gErr == nil {
			if profAttrs, ok := rec.Profile.BIOSProfiles[techKey]; ok {
				maps.Copy(attrs, profAttrs)
			}
		}
	}
	maps.Copy(attrs, req.Attributes)
	if len(attrs) == 0 {
		return CCConfigureResult{}, fmt.Errorf("%w: no BIOS attributes found for technology %q", ErrValidation, req.Technology)
	}

	bmc, err := k.openJobBMC(ctx, j)
	if err != nil {
		return CCConfigureResult{}, fmt.Errorf("%w: %w", ErrHardware, err)
	}
	defer func() { _ = bmc.Close(context.WithoutCancel(ctx)) }()
	rc, ok := bmc.(redfish.RawClient)
	if !ok {
		return CCConfigureResult{}, fmt.Errorf("%w: BMC client lacks RawClient", ErrHardware)
	}
	sysID := k.resolveSystemID(ctx, j, rc)
	biosURI := "/redfish/v1/Systems/" + sysID + "/Bios/Settings"
	body, _ := json.Marshal(map[string]any{"Attributes": attrs})
	rfResp, err := rc.RawRequest(ctx, redfish.RawHTTPRequest{Method: http.MethodPatch, Path: biosURI, Body: body})
	if err != nil {
		return CCConfigureResult{}, fmt.Errorf("%w: %w", ErrHardware, err)
	}
	rebooted := false
	if req.Reboot && rfResp.StatusCode >= 200 && rfResp.StatusCode < 300 {
		if pErr := bmc.Power(ctx, sysID, "ForceRestart"); pErr == nil {
			rebooted = true
		}
	}
	ev, _ := k.events.Append(ctx, eventlog.Event{
		DeviceID: j.DeviceID,
		JobID:    jobID,
		Source:   "cc",
		Type:     "cc.configure",
		Summary:  fmt.Sprintf("cc.configure %s applied %d BIOS attribute(s)", techKey, len(attrs)),
		Data:     map[string]any{"technology": techKey, "bios_uri": biosURI, "status_code": rfResp.StatusCode, "rebooted": rebooted},
	})
	return CCConfigureResult{
		Technology: techKey,
		Attributes: attrs,
		BIOSURI:    biosURI,
		StatusCode: rfResp.StatusCode,
		TaskURI:    rfResp.TaskURI,
		Rebooted:   rebooted,
		LatestSeq:  ev.Seq,
	}, nil
}

func (k *Kernel) CCProbe(ctx context.Context, jobID, serialTarget string) (agentcc.ProbeReport, uint64, error) {
	if _, err := k.getActiveOrPausedJob(ctx, jobID); err != nil {
		return agentcc.ProbeReport{}, 0, err
	}
	if p, ok := auth.PrincipalFromContext(ctx); ok && !p.HasPermission(auth.PermSecurityAttest) {
		return agentcc.ProbeReport{}, 0, fmt.Errorf("%w: principal lacks %s", ErrPolicyBlocked, auth.PermSecurityAttest)
	}
	rpcResp, seq, err := k.CallGuestRPC(ctx, jobID, agent.GuestRPCRequest{
		Method: "cc_probe",
	}, false, serialTarget)
	if err != nil {
		return agentcc.ProbeReport{}, seq, err
	}
	var report agentcc.ProbeReport
	if len(rpcResp.Data) > 0 {
		if err := json.Unmarshal(rpcResp.Data, &report); err != nil {
			return agentcc.ProbeReport{}, seq, fmt.Errorf("decode cc_probe report: %w", err)
		}
	}
	return report, seq, nil
}

func (k *Kernel) CCAttest(ctx context.Context, jobID string, req CCAttestRequest) (attest.Receipt, uint64, error) {
	j, err := k.getActiveOrPausedJob(ctx, jobID)
	if err != nil {
		return attest.Receipt{}, 0, err
	}
	if p, ok := auth.PrincipalFromContext(ctx); ok && !p.HasPermission(auth.PermSecurityAttest) {
		return attest.Receipt{}, 0, fmt.Errorf("%w: principal lacks %s", ErrPolicyBlocked, auth.PermSecurityAttest)
	}
	mat, mErr := k.trustBundles.ActiveTrustMaterial(req.TrustBundleID)
	if mErr != nil && strings.TrimSpace(req.TrustBundleID) != "" {
		return attest.Receipt{}, 0, fmt.Errorf("%w: %w", ErrNotFound, mErr)
	}
	nonceHex := strings.TrimSpace(req.NonceHex)
	var nonce []byte
	if nonceHex == "" {
		nonce = make([]byte, 32)
		_, _ = rand.Read(nonce)
		nonceHex = hex.EncodeToString(nonce)
	} else {
		nonce, err = hex.DecodeString(nonceHex)
		if err != nil {
			return attest.Receipt{}, 0, fmt.Errorf("%w: invalid nonce_hex", ErrValidation)
		}
	}
	if req.Evidence == nil {
		return attest.Receipt{}, 0, fmt.Errorf("%w: evidence bundle is required for cc.attest", ErrValidation)
	}
	rec := attest.Receipt{
		Kind:      "cc",
		JobID:     jobID,
		DeviceID:  j.DeviceID,
		NonceHex:  nonceHex,
		Passed:    true,
		Principal: k.principalID(ctx),
		IssuedAt:  time.Now().UTC(),
	}
	if len(mat.BundleIDs) > 0 {
		rec.TrustBundleID = mat.BundleIDs[0]
	}
	add := func(cr cc.CheckResult) {
		rec.Checks = append(rec.Checks, attest.CheckDetail{Name: cr.Component, Passed: cr.Passed, Detail: cr.Detail})
		if !cr.Passed {
			rec.Passed = false
		}
	}
	if req.Evidence.SEVSNP != nil {
		add(cc.VerifySEVSNP(*req.Evidence.SEVSNP, nonce, mat.AMDSEV, mat.AMDMinTCB))
	}
	if req.Evidence.TDX != nil {
		add(cc.VerifyTDX(*req.Evidence.TDX, nonce, mat.IntelTDX, mat.IntelTCBInfo))
	}
	for _, td := range req.Evidence.TDISP {
		add(cc.VerifyTDISP(td, nonce, mat.TDISP))
	}
	for _, nv := range req.Evidence.NVIDIACC {
		add(cc.VerifyNVIDIACC(nv, nonce, mat.NVIDIACC, mat.NVIDIAGolden))
	}
	if len(rec.Checks) == 0 {
		rec.Passed = false
		rec.Checks = append(rec.Checks, attest.CheckDetail{Name: "cc_evidence", Passed: false, Detail: "no confidential computing evidence components provided"})
	}
	sig, warnings, sErr := k.receiptSigner.Sign(rec)
	if sErr != nil {
		return attest.Receipt{}, 0, sErr
	}
	rec.Signature = sig
	rec.Warnings = warnings
	saved, err := k.attestStore.SaveReceipt(ctx, rec)
	if err != nil {
		return attest.Receipt{}, 0, err
	}
	k.emitSecurityAudit(ctx, j, "cc.attest", "/v1/attest/receipts/"+saved.ReceiptID, saved.Passed, warnings)
	ev, _ := k.events.Append(ctx, eventlog.Event{
		DeviceID: j.DeviceID,
		JobID:    jobID,
		Source:   "cc",
		Type:     "cc.attest",
		Summary:  fmt.Sprintf("CC attestation receipt %s passed=%v", saved.ReceiptID, saved.Passed),
		Data:     map[string]any{"receipt_id": saved.ReceiptID, "passed": saved.Passed, "warnings": warnings},
	})
	return saved, ev.Seq, nil
}

func (k *Kernel) VerifyConfidentialCompute(ctx context.Context, jobID string, req VerifyConfidentialComputeRequest) (VerifyConfidentialComputeResult, error) {
	j, err := k.getActiveOrPausedJob(ctx, jobID)
	if err != nil {
		return VerifyConfidentialComputeResult{}, err
	}
	if p, ok := auth.PrincipalFromContext(ctx); ok && !p.HasPermission(auth.PermSecurityAttest) {
		return VerifyConfidentialComputeResult{}, fmt.Errorf("%w: principal lacks %s", ErrPolicyBlocked, auth.PermSecurityAttest)
	}
	nonceHex := strings.TrimSpace(req.NonceHex)
	if nonceHex == "" {
		nonce := make([]byte, 32)
		_, _ = rand.Read(nonce)
		nonceHex = hex.EncodeToString(nonce)
	}
	var checks []attest.CheckDetail
	allOK := true
	if req.TPMEvidence != nil {
		tpmRec, _, tErr := k.AttestTPM(ctx, jobID, AttestTPMRequest{
			PolicyID:      req.PolicyID,
			TrustBundleID: req.TrustBundleID,
			Evidence:      req.TPMEvidence,
			NonceHex:      nonceHex,
		})
		if tErr != nil {
			checks = append(checks, attest.CheckDetail{Name: "tpm", Passed: false, Detail: tErr.Error()})
			allOK = false
		} else {
			checks = append(checks, tpmRec.Checks...)
			if !tpmRec.Passed {
				allOK = false
			}
			if req.RequireSecureBoot && !tpmRec.SecureBootVerified {
				checks = append(checks, attest.CheckDetail{Name: "secure_boot", Passed: false, Detail: "secure boot not verified"})
				allOK = false
			}
		}
	}
	if req.CCEvidence != nil {
		ccRec, _, cErr := k.CCAttest(ctx, jobID, CCAttestRequest{
			TrustBundleID: req.TrustBundleID,
			Evidence:      req.CCEvidence,
			NonceHex:      nonceHex,
		})
		if cErr != nil {
			checks = append(checks, attest.CheckDetail{Name: "cc", Passed: false, Detail: cErr.Error()})
			allOK = false
		} else {
			checks = append(checks, ccRec.Checks...)
			if !ccRec.Passed {
				allOK = false
			}
		}
	}
	if len(checks) == 0 {
		allOK = false
		checks = append(checks, attest.CheckDetail{Name: "composite", Passed: false, Detail: "no TPM or CC evidence supplied"})
	}
	comp := attest.Receipt{
		Kind:          "composite",
		JobID:         jobID,
		DeviceID:      j.DeviceID,
		PolicyID:      req.PolicyID,
		TrustBundleID: req.TrustBundleID,
		NonceHex:      nonceHex,
		Passed:        allOK,
		Checks:        checks,
		Principal:     k.principalID(ctx),
		IssuedAt:      time.Now().UTC(),
	}
	sig, warnings, sErr := k.receiptSigner.Sign(comp)
	if sErr != nil {
		return VerifyConfidentialComputeResult{}, sErr
	}
	comp.Signature = sig
	comp.Warnings = warnings
	saved, err := k.attestStore.SaveReceipt(ctx, comp)
	if err != nil {
		return VerifyConfidentialComputeResult{}, err
	}
	ev, _ := k.events.Append(ctx, eventlog.Event{
		DeviceID: j.DeviceID,
		JobID:    jobID,
		Source:   "verify",
		Type:     "verify.confidential_compute",
		Summary:  fmt.Sprintf("composite confidential compute receipt %s passed=%v", saved.ReceiptID, saved.Passed),
		Data:     map[string]any{"receipt_id": saved.ReceiptID, "passed": saved.Passed, "warnings": warnings},
	})
	assertion := VerificationAssertion{
		ID:        "asrt_" + randToken(6),
		Scheme:    SchemeOOBConfidentialCompute,
		Passed:    saved.Passed,
		Summary:   fmt.Sprintf("confidential compute attestation receipt %s passed=%v", saved.ReceiptID, saved.Passed),
		Details:   map[string]any{"receipt_id": saved.ReceiptID, "checks": len(saved.Checks), "warnings": warnings},
		EventSeq:  ev.Seq,
		CheckedAt: time.Now().UTC(),
	}
	k.mu.Lock()
	if live, ok := k.jobs[jobID]; ok {
		live.Assertions = append(live.Assertions, assertion)
		if saved.Passed {
			live.Attested = true
			live.AttestationReceiptID = saved.ReceiptID
		}
		live.LatestSeq = ev.Seq
		live.UpdatedAt = time.Now().UTC()
		_ = k.persistJobLocked(live)
	}
	k.mu.Unlock()
	k.emitSecurityAudit(ctx, j, "verify.confidential-compute", "/v1/attest/receipts/"+saved.ReceiptID, saved.Passed, warnings)
	return VerifyConfidentialComputeResult{Assertion: assertion, Receipt: saved, LatestSeq: ev.Seq}, nil
}

func (k *Kernel) readSecretBlobText(blobID string) (string, error) {
	res, err := k.blobs.Resolve(strings.TrimSpace(blobID))
	if err != nil {
		return "", fmt.Errorf("%w: secret blob %q: %w", ErrNotFound, blobID, err)
	}
	if len(res.RAMData) > 0 {
		return strings.TrimRight(string(res.RAMData), "\r\n"), nil
	}
	if res.DiskPath != "" {
		root, oErr := os.OpenRoot(filepath.Dir(res.DiskPath))
		if oErr != nil {
			return "", fmt.Errorf("%w: open secret blob dir: %w", ErrValidation, oErr)
		}
		data, rErr := root.ReadFile(filepath.Base(res.DiskPath))
		_ = root.Close()
		if rErr != nil {
			return "", fmt.Errorf("%w: read secret blob: %w", ErrValidation, rErr)
		}
		return strings.TrimRight(string(data), "\r\n"), nil
	}
	return "", fmt.Errorf("%w: secret blob %q is empty", ErrValidation, blobID)
}

func (k *Kernel) resolveSystemID(ctx context.Context, j AgentJob, rc redfish.RawClient) string {
	if j.SystemID != "" {
		return j.SystemID
	}
	if rm, err := rc.DiscoverMap(ctx); err == nil && len(rm.Systems) > 0 {
		return rm.Systems[0].ID
	}
	return "1"
}

func (k *Kernel) deviceMetadata(ctx context.Context, j AgentJob) sanitize.DeviceMetadata {
	dm := sanitize.DeviceMetadata{DeviceID: j.DeviceID}
	if k.dir != nil && j.DeviceID != "" {
		if dev, err := k.dir.GetDevice(ctx, j.DeviceID); err == nil {
			dm.Vendor = dev.Vendor
			dm.Model = dev.Model
			dm.Serial = dev.Serial
			dm.Labels = maps.Clone(dev.Labels)
		}
	}
	return dm
}

func (k *Kernel) principalID(ctx context.Context) string {
	if p, ok := auth.PrincipalFromContext(ctx); ok && p.ID != "" {
		return p.ID
	}
	return "anonymous"
}

func (k *Kernel) emitSecurityAudit(ctx context.Context, j AgentJob, action, resource string, passed bool, warnings []string) {
	if k.auditStore == nil {
		return
	}
	p, ok := auth.PrincipalFromContext(ctx)
	if !ok {
		p = auth.Principal{ID: "anonymous", Type: "none"}
	}
	decision := audit.DecisionAllow
	if !passed {
		decision = audit.DecisionDeny
	}
	_, _ = k.auditStore.Append(ctx, audit.Record{
		TS:            time.Now().UTC(),
		PrincipalID:   p.ID,
		PrincipalType: p.Type,
		Roles:         slices.Clone(p.Roles),
		Surface:       "kernel",
		Action:        action,
		Resource:      resource,
		DeviceID:      j.DeviceID,
		JobID:         j.ID,
		TraceID:       j.TraceID,
		Decision:      decision,
		Warnings:      slices.Clone(warnings),
	})
}

func normalizeCCTechKey(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "amd-sev-snp", "sev-snp", "sev_snp", "sev":
		return "sev_snp"
	case "intel-tdx", "tdx":
		return "tdx"
	case "pcie-tdisp", "pcie_tdisp", "tdisp":
		return "pcie_tdisp"
	case "nvidia-cc", "nvidia_cc", "nvidia":
		return "nvidia_cc"
	default:
		return strings.ToLower(strings.TrimSpace(raw))
	}
}

func expandRedfishTemplate(tmpl, sysURI, mgrURI, sysID string) string {
	r := strings.NewReplacer(
		"{system}", strings.TrimRight(sysURI, "/"),
		"{manager}", strings.TrimRight(mgrURI, "/"),
		"{system_id}", sysID,
	)
	return r.Replace(tmpl)
}
