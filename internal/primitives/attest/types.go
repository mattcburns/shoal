// SPDX-License-Identifier: AGPL-3.0-or-later

package attest

import (
	"time"

	"github.com/mattcburns/shoal/internal/common/security"
)

type Policy struct {
	ID                 string            `json:"id"`
	Description        string            `json:"description,omitempty"`
	PCRBank            string            `json:"pcr_bank,omitempty"`
	ExpectedPCRs       map[string]string `json:"expected_pcrs,omitempty"`
	RequireSecureBoot  bool              `json:"require_secure_boot,omitempty"`
	RequireEKCert      bool              `json:"require_ek_cert,omitempty"`
	MinFirmwareVersion string            `json:"min_firmware_version,omitempty"`
	AllowedEKVendors   []string          `json:"allowed_ek_vendors,omitempty"`
	TrustBundleID      string            `json:"trust_bundle_id,omitempty"`
	UpdatedAt          time.Time         `json:"updated_at,omitzero"`
}

type CheckDetail struct {
	Name   string `json:"name"`
	Passed bool   `json:"passed"`
	Detail string `json:"detail"`
}

type ExternalVerdict struct {
	Verifier string `json:"verifier"`
	Passed   bool   `json:"passed"`
	Detail   string `json:"detail,omitempty"`
}

type Receipt struct {
	ReceiptID          string                      `json:"receipt_id"`
	Kind               string                      `json:"kind"`
	JobID              string                      `json:"job_id,omitempty"`
	DeviceID           string                      `json:"device_id,omitempty"`
	PolicyID           string                      `json:"policy_id,omitempty"`
	TrustBundleID      string                      `json:"trust_bundle_id,omitempty"`
	NonceHex           string                      `json:"nonce_hex,omitempty"`
	Passed             bool                        `json:"passed"`
	Checks             []CheckDetail               `json:"checks"`
	PCRs               map[int]string              `json:"pcrs,omitempty"`
	EventLogReplayed   bool                        `json:"event_log_replayed,omitempty"`
	EventLogCount      int                         `json:"event_log_count,omitempty"`
	SecureBootVerified bool                        `json:"secure_boot_verified,omitempty"`
	EKVerified         bool                        `json:"ek_verified,omitempty"`
	EKSubject          string                      `json:"ek_subject,omitempty"`
	ExternalVerdict    *ExternalVerdict            `json:"external_verdict,omitempty"`
	Principal          string                      `json:"principal,omitempty"`
	IssuedAt           time.Time                   `json:"issued_at"`
	Signature          *security.SignatureEnvelope `json:"signature,omitempty"`
	Warnings           []string                    `json:"warnings,omitempty"`
}
