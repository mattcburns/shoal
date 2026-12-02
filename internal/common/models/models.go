// SPDX-License-Identifier: AGPL-3.0-or-later

// Package models holds shared data structs only (no business logic).
package models

import "time"

// NormalizedAsset is identity + access metadata only.
// BMC username/password are NEVER stored here and NEVER sent to an LLM.
type NormalizedAsset struct {
	Serial        string `json:"serial"`
	Model         string `json:"model"`
	Vendor        string `json:"vendor"`
	BMCIP         string `json:"bmc_ip"`
	CredentialRef string `json:"credential_ref"`
}

// FieldConfidence records how a normalized field was sourced and how sure we are.
type FieldConfidence struct {
	Field      string  `json:"field"`
	Confidence float64 `json:"confidence"` // 0.0–1.0
	Source     string  `json:"source"`     // "deterministic" | "ai"
	Evidence   string  `json:"evidence,omitempty"`
}

// NormalizationResult is the output of hybrid (or AI-only) asset normalization.
type NormalizationResult struct {
	Asset       NormalizedAsset   `json:"asset"`
	Confidences []FieldConfidence `json:"confidences"`
	NeedsReview bool              `json:"needs_review"`
}

// NormalizedEvent is a telemetry/event record correlated to a device.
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

// SOLMarker is the parsed SHOAL|... protocol record (shared DTO).
type SOLMarker struct {
	SchemaVer int       `json:"schema_ver"`
	Seq       int       `json:"seq"`
	Timestamp time.Time `json:"timestamp"`
	Phase     string    `json:"phase"`
	Percent   *int      `json:"percent,omitempty"` // nil when "-"
	State     string    `json:"state"`             // OK | WARN | ERROR | HEARTBEAT
	Detail    string    `json:"detail,omitempty"`
}

// LifecycleState represents a device's resting or active lifecycle state.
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

// IsValidRestingState reports whether s is a recognized fleet resting state.
func IsValidRestingState(s LifecycleState) bool {
	switch s {
	case StateEnroll, StateManageable, StateAvailable, StateActive, StateRescue, StateFailed,
		StateDiscovered, StateReady, StateProvisioned:
		return true
	default:
		return false
	}
}

// RawAssetInput is Discover ingest (API/CLI).
type RawAssetInput struct {
	Kind string `json:"kind"` // "redfish_json" | "csv" | "photo"

	RedfishJSON map[string]any    `json:"redfish_json,omitempty"`
	CSVRow      map[string]string `json:"csv_row,omitempty"`
	PhotoBase64 string            `json:"photo_base64,omitempty"`

	BMCUsername string `json:"bmc_username,omitempty"`
	BMCPassword string `json:"bmc_password,omitempty"` // accepted once; not logged; not returned
	BMCIP       string `json:"bmc_ip,omitempty"`
}

// RawEventInput is Observe -> Core event reconciliation input.
type RawEventInput struct {
	DeviceID  string         `json:"device_id"`
	Source    string         `json:"source"` // "sel" | "sensor" | "sol" | "ocr"
	Timestamp time.Time      `json:"timestamp"`
	Message   string         `json:"message"`
	Raw       map[string]any `json:"raw,omitempty"` // redact before LLM
}

// DeviceStatus is the Observe aggregate view.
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

// WatchSession configures a Serial-over-LAN transport session (`redfish_sol` or `tcp_sol`).
type WatchSession struct {
	ID              string        `json:"id"`
	JobID           string        `json:"job_id"`
	DeviceID        string        `json:"device_id"`
	Transport       string        `json:"transport"` // "redfish_sol" | "tcp_sol"
	Target          string        `json:"target"`    // BMC base URL (redfish_sol) or host:port (tcp_sol)
	StartedAt       time.Time     `json:"started_at"`
	StallTimeout    time.Duration `json:"stall_timeout"`
	StallDisabled   bool          `json:"stall_disabled,omitempty"`
	RedfishSystemID string        `json:"redfish_system_id,omitempty"`
	CredentialRef   string        `json:"credential_ref,omitempty"`
}

// GuestNetConfig specifies how shoal-live configures its transit NIC for HTTP transport.
type GuestNetConfig struct {
	Mode      string   `json:"mode,omitempty"`      // "dhcp" (default) | "static"
	Address   string   `json:"address,omitempty"`   // CIDR, e.g. "10.20.30.40/24" (required when mode=="static")
	Gateway   string   `json:"gateway,omitempty"`   // optional default gateway, e.g. "10.20.30.1"
	DNS       []string `json:"dns,omitempty"`       // optional nameservers written to /etc/resolv.conf
	Interface string   `json:"interface,omitempty"` // optional NIC name (e.g. "eth0", "ens3f0")
	MAC       string   `json:"mac,omitempty"`       // optional NIC MAC match (case-insensitive; preferred over Interface)
	VLAN      int      `json:"vlan,omitempty"`      // optional 802.1Q VLAN ID (1..4094)
}

// DeviceIdentity holds local directory identity fields for a managed server.
type DeviceIdentity struct {
	ID                string          `json:"id,omitempty"`
	Name              string          `json:"name,omitempty"`
	Serial            string          `json:"serial"`
	Vendor            string          `json:"vendor,omitempty"`
	Model             string          `json:"model,omitempty"`
	LifecycleState    LifecycleState  `json:"lifecycle_state"`
	MaintenanceMode   bool            `json:"maintenance_mode,omitempty"`
	MaintenanceReason string          `json:"maintenance_reason,omitempty"`
	CleanupPending    bool            `json:"cleanup_pending,omitempty"`
	CleanupReason     string          `json:"cleanup_reason,omitempty"`
	CredentialRef     string          `json:"credential_ref"`
	BMCIP             string          `json:"bmc_ip"`
	SMBIOSUUID        string          `json:"smbios_uuid,omitempty"`
	MACs              []string        `json:"macs,omitempty"`
	GuestNet          *GuestNetConfig `json:"guest_net,omitempty"`
}
