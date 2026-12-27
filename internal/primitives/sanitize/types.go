// SPDX-License-Identifier: AGPL-3.0-or-later

package sanitize

import (
	"time"

	"github.com/mattcburns/shoal/internal/common/security"
)

type DeviceMetadata struct {
	DeviceID string            `json:"device_id"`
	Vendor   string            `json:"vendor,omitempty"`
	Model    string            `json:"model,omitempty"`
	Serial   string            `json:"serial,omitempty"`
	AssetID  string            `json:"asset_id,omitempty"`
	Labels   map[string]string `json:"labels,omitempty"`
}

type MediaRecord struct {
	Path                   string   `json:"path"`
	Model                  string   `json:"model,omitempty"`
	Serial                 string   `json:"serial,omitempty"`
	WWN                    string   `json:"wwn,omitempty"`
	SizeBytes              int64    `json:"size_bytes"`
	BusType                string   `json:"bus_type,omitempty"`
	Level                  string   `json:"level"`
	Method                 string   `json:"method"`
	HardwareStatusVerified bool     `json:"hardware_status_verified"`
	HardwareStatusDetail   string   `json:"hardware_status_detail,omitempty"`
	SamplesChecked         int      `json:"samples_checked"`
	SampleSizeBytes        int      `json:"sample_size_bytes"`
	NonZeroSamples         int      `json:"non_zero_samples"`
	OffsetsHex             []string `json:"offsets_hex,omitempty"`
	Passed                 bool     `json:"passed"`
	Error                  string   `json:"error,omitempty"`
}

type PlatformRecord struct {
	Requested         bool   `json:"requested"`
	TPMCleared        bool   `json:"tpm_cleared"`
	TPMDetail         string `json:"tpm_detail,omitempty"`
	UEFIReset         bool   `json:"uefi_reset"`
	UEFIDetail        string `json:"uefi_detail,omitempty"`
	BMCHygienePassed  bool   `json:"bmc_hygiene_passed"`
	BMCHygieneSummary string `json:"bmc_hygiene_summary,omitempty"`
}

type Certificate struct {
	CertID      string                      `json:"cert_id"`
	Standard    string                      `json:"standard"`
	JobID       string                      `json:"job_id,omitempty"`
	Device      DeviceMetadata              `json:"device"`
	Level       string                      `json:"level"`
	Plane       string                      `json:"plane"`
	StartedAt   time.Time                   `json:"started_at"`
	CompletedAt time.Time                   `json:"completed_at"`
	Media       []MediaRecord               `json:"media"`
	Platform    PlatformRecord              `json:"platform"`
	Passed      bool                        `json:"passed"`
	Principal   string                      `json:"principal,omitempty"`
	Signature   *security.SignatureEnvelope `json:"signature,omitempty"`
	Warnings    []string                    `json:"warnings,omitempty"`
}
