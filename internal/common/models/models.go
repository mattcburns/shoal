// SPDX-License-Identifier: AGPL-3.0-or-later

package models

import "time"

type NormalizedAsset struct {
	Serial        string `json:"serial"`
	Model         string `json:"model"`
	Vendor        string `json:"vendor"`
	BMCIP         string `json:"bmc_ip"`
	CredentialRef string `json:"credential_ref"`
}

type FieldConfidence struct {
	Field      string  `json:"field"`
	Confidence float64 `json:"confidence"`
	Source     string  `json:"source"`
	Evidence   string  `json:"evidence,omitempty"`
}

type NormalizationResult struct {
	Asset       NormalizedAsset   `json:"asset"`
	Confidences []FieldConfidence `json:"confidences"`
	NeedsReview bool              `json:"needs_review"`
}

type NormalizedEvent struct {
	ID        string         `json:"id,omitempty"`
	DeviceID  string         `json:"device_id"`
	EventType string         `json:"event_type"`
	Severity  string         `json:"severity"`
	Component string         `json:"component"`
	Message   string         `json:"message"`
	Timestamp time.Time      `json:"timestamp"`
	Raw       map[string]any `json:"raw,omitempty"`
}

type SOLMarker struct {
	SchemaVer int       `json:"schema_ver"`
	Seq       int       `json:"seq"`
	Timestamp time.Time `json:"timestamp"`
	Phase     string    `json:"phase"`
	Percent   *int      `json:"percent,omitempty"`
	State     string    `json:"state"`
	Detail    string    `json:"detail,omitempty"`
}

type LifecycleState string

const (
	StateEnroll       LifecycleState = "enroll"
	StateManageable   LifecycleState = "manageable"
	StateAvailable    LifecycleState = "available"
	StateActive       LifecycleState = "active"
	StateRescue       LifecycleState = "rescue"
	StateFailed       LifecycleState = "failed"
	StateDiscovered   LifecycleState = "discovered"
	StateReady        LifecycleState = "ready"
	StateProvisioning LifecycleState = "provisioning"
	StateProvisioned  LifecycleState = "provisioned"
)

func IsValidRestingState(s LifecycleState) bool {
	switch s {
	case StateEnroll, StateManageable, StateAvailable, StateActive, StateRescue, StateFailed,
		StateDiscovered, StateReady, StateProvisioned:
		return true
	default:
		return false
	}
}

type RawAssetInput struct {
	Kind string `json:"kind"`

	RedfishJSON map[string]any    `json:"redfish_json,omitempty"`
	CSVRow      map[string]string `json:"csv_row,omitempty"`

	BMCUsername string `json:"bmc_username,omitempty"`
	BMCPassword string `json:"bmc_password,omitempty"`
	BMCIP       string `json:"bmc_ip,omitempty"`
}

type DeviceStatus struct {
	DeviceID       string         `json:"device_id"`
	LifecycleState LifecycleState `json:"lifecycle_state"`
	PowerState     string         `json:"power_state,omitempty"`
	LastEvent      string         `json:"last_event,omitempty"`
	ActiveJobID    string         `json:"active_job_id,omitempty"`
	Phase          string         `json:"phase,omitempty"`
	Percent        *int           `json:"percent,omitempty"`
	UpdatedAt      time.Time      `json:"updated_at"`
}

type WatchSession struct {
	ID              string        `json:"id"`
	JobID           string        `json:"job_id"`
	DeviceID        string        `json:"device_id"`
	Transport       string        `json:"transport"`
	Target          string        `json:"target"`
	StartedAt       time.Time     `json:"started_at"`
	StallTimeout    time.Duration `json:"stall_timeout"`
	StallDisabled   bool          `json:"stall_disabled,omitempty"`
	RedfishSystemID string        `json:"redfish_system_id,omitempty"`
	CredentialRef   string        `json:"credential_ref,omitempty"`
}

const MaxPreviousCredentials = 3

type CredentialHistoryEntry struct {
	CredentialRef string    `json:"credential_ref"`
	Username      string    `json:"username,omitempty"`
	RotatedAt     time.Time `json:"rotated_at"`
}

func PushCredentialHistory(existing []CredentialHistoryEntry, entry CredentialHistoryEntry) []CredentialHistoryEntry {
	ref := entry.CredentialRef
	if ref == "" {
		return existing
	}
	out := make([]CredentialHistoryEntry, 0, MaxPreviousCredentials)
	out = append(out, entry)
	for _, item := range existing {
		if item.CredentialRef == "" || item.CredentialRef == ref {
			continue
		}
		out = append(out, item)
		if len(out) >= MaxPreviousCredentials {
			break
		}
	}
	return out
}

type DeviceIdentity struct {
	ID                  string                   `json:"id,omitempty"`
	Name                string                   `json:"name,omitempty"`
	Serial              string                   `json:"serial"`
	Vendor              string                   `json:"vendor,omitempty"`
	Model               string                   `json:"model,omitempty"`
	LifecycleState      LifecycleState           `json:"lifecycle_state"`
	MaintenanceMode     bool                     `json:"maintenance_mode,omitempty"`
	MaintenanceReason   string                   `json:"maintenance_reason,omitempty"`
	CleanupPending      bool                     `json:"cleanup_pending,omitempty"`
	CleanupReason       string                   `json:"cleanup_reason,omitempty"`
	CredentialRef       string                   `json:"credential_ref"`
	PreviousCredentials []CredentialHistoryEntry `json:"previous_credentials,omitempty"`
	BMCIP               string                   `json:"bmc_ip"`
	Labels              map[string]string        `json:"labels,omitempty"`
}
