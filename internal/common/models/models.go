// Package models holds shared data structs only (no business logic).
package models

import (
	"encoding/json"
	"time"
)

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
	// ID is the durable events.id primary key. Empty on write → Store assigns one.
	ID        string    `json:"id,omitempty"`
	DeviceID  string    `json:"device_id"` // required for telemetry.events.device_id correlation
	EventType string    `json:"event_type"`
	Severity  string    `json:"severity"`
	Component string    `json:"component"`
	Message   string    `json:"message"`
	Timestamp time.Time `json:"timestamp"`
	// Raw must be redacted before any LLM call; may be empty in API responses.
	// Telemetry Store does not persist Raw by default (use raw_ref only if needed later).
	Raw map[string]any `json:"raw,omitempty"`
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

// LifecycleState is the device/job lifecycle enum written only by Deploy Orchestrator.
type LifecycleState string

const (
	StateDiscovered   LifecycleState = "discovered"
	StateReady        LifecycleState = "ready"
	StateProvisioning LifecycleState = "provisioning"
	StateProvisioned  LifecycleState = "provisioned"
	StateFailed       LifecycleState = "failed"
)

// Install strategy values (multi-stage design; M1 uses image_write / simulate).
const (
	InstallStrategySimulate    = "simulate"
	InstallStrategyImageWrite  = "image_write"
	InstallStrategyScriptedISO = "scripted_iso" // M4: Flatcar/Ubuntu installer + offline seed
	InstallStrategyOperatorISO = "operator_iso" // M5: ESXi/Windows operator media
)

// OS families for install / seed paths.
const (
	OSFamilyUbuntu  = "ubuntu"
	OSFamilyFlatcar = "flatcar"
	OSFamilyESXi    = "esxi"
	OSFamilyWindows = "windows"
)

// Progress policies (how a stage reaches terminal success).
const (
	// ProgressPolicyMarkers requires SHOAL|… SOL markers (default for image_write/simulate/prep).
	ProgressPolicyMarkers = "markers"
	// ProgressPolicyCoarse completes on stage deadline without SOL markers (operator_iso).
	ProgressPolicyCoarse = "coarse"
)

// Seed delivery modes (multi-stage M3 offline NoCloud). Never guest HTTP.
const (
	SeedDeliveryNone        = "none"
	SeedDeliveryAuto        = "auto"
	SeedDeliverySecondMedia = "second_media"
	SeedDeliveryConfigDrive = "config_drive"
	// SeedDeliverySingleISO reserved (preference #3 remaster).
	SeedDeliverySingleISO = "single_iso"
)

// Job stage kinds.
const (
	JobStageKindPrep      = "prep"
	JobStageKindOSInstall = "os_install"
	JobStageKindVerify    = "verify"
)

// Job kinds (docs/deprovision-design.md Key Decision 5). Empty/JobKindInstall
// is every job before this field existed and is the default when omitted --
// existing callers are unaffected. JobKindDeprovision selects a single-stage
// prep=wipe_only job (see expandStages) that writes lifecycle_state=ready
// instead of provisioned on success, rather than inferring that from which
// install fields happen to be empty.
const (
	JobKindInstall     = "install"
	JobKindDeprovision = "deprovision"
)

// Job stage runtime states.
const (
	JobStageStatePending = "pending"
	JobStageStateRunning = "running"
	JobStageStateDone    = "done"
	JobStageStateFailed  = "failed"
)

// JobStage is one step in a multi-stage provisioning job (design M1+).
type JobStage struct {
	ID           string `json:"id"`
	Kind         string `json:"kind"` // prep | os_install | verify
	Strategy     string `json:"strategy,omitempty"`
	Family       string `json:"family,omitempty"`
	MediaURL     string `json:"media_url,omitempty"`
	SeedMediaURL string `json:"seed_media_url,omitempty"`
	SeedDelivery string `json:"seed_delivery,omitempty"`
	State        string `json:"state"` // pending | running | done | failed
	Phase        string `json:"phase,omitempty"`
	Error        string `json:"error,omitempty"`
}

// Job is durable job state (JobStore / Postgres jobs table).
type Job struct {
	ID            string         `json:"id"`
	DeviceID      string         `json:"device_id"`
	ProfileRef    string         `json:"profile_ref"`
	State         LifecycleState `json:"state"`
	Attempt       int            `json:"attempt"`
	Phase         string         `json:"phase,omitempty"`
	Percent       *int           `json:"percent,omitempty"`
	LastMarkerSeq int            `json:"last_marker_seq"`
	StartedAt     *time.Time     `json:"started_at,omitempty"`
	UpdatedAt     *time.Time     `json:"updated_at,omitempty"`
	Error         string         `json:"error,omitempty"`
	SOLSessionID  string         `json:"sol_session_id,omitempty"`
	ISOURL        string         `json:"iso_url,omitempty"`
	BMCEndpoint   string         `json:"bmc_endpoint,omitempty"`
	// SystemID is the Redfish computer system id (for cleanup after restart/cancel).
	SystemID string `json:"system_id,omitempty"`
	// CredentialRef is the secrets-backend key (never a password). Required for
	// out-of-process cancel/orphan cleanup when SHOAL_SECRETS_DIR is shared.
	CredentialRef string `json:"credential_ref,omitempty"`
	// CurrentStage is the active stage id (multi-stage design M1+).
	CurrentStage string `json:"current_stage,omitempty"`
	// InstallStrategy is the primary OS install strategy for the job.
	InstallStrategy string `json:"install_strategy,omitempty"`
	// Stages is the expanded stage list (derived at Start; durable snapshot).
	Stages []JobStage `json:"stages,omitempty"`
	// Kind is install (default, empty for every job before this field existed)
	// or deprovision. See JobKindInstall/JobKindDeprovision.
	Kind string `json:"kind,omitempty"`
}

// RawAssetInput is Discover ingest (API/CLI).
type RawAssetInput struct {
	Kind string `json:"kind"` // "redfish_json" | "csv" | "photo"

	// Exactly one payload depending on Kind:
	RedfishJSON map[string]any    `json:"redfish_json,omitempty"`
	CSVRow      map[string]string `json:"csv_row,omitempty"`
	// PhotoBase64 is JPEG/PNG; max decoded size 4 MiB.
	PhotoBase64 string `json:"photo_base64,omitempty"`

	// Optional operator-supplied BMC access for first ingest (stored in secrets,
	// never copied into NormalizedAsset password fields).
	BMCUsername string `json:"bmc_username,omitempty"`
	BMCPassword string `json:"bmc_password,omitempty"` // accepted once; not logged; not returned
	BMCIP       string `json:"bmc_ip,omitempty"`
}

// RawEventInput is Observe → Core event reconciliation input.
type RawEventInput struct {
	DeviceID  string         `json:"device_id"`
	Source    string         `json:"source"` // "sel" | "sensor" | "sol" | "ocr"
	Timestamp time.Time      `json:"timestamp"`
	Message   string         `json:"message"`
	Raw       map[string]any `json:"raw,omitempty"` // redact before LLM
}

// ProfileRequirements is non-secret operator intent for profile generation.
type ProfileRequirements struct {
	OSFamily      string            `json:"os_family"` // e.g. "ubuntu"
	OSVersion     string            `json:"os_version,omitempty"`
	Hostname      string            `json:"hostname,omitempty"`
	Extra         map[string]string `json:"extra,omitempty"` // no password keys allowed
	AllowDestruct bool              `json:"allow_destruct"`  // human gate
}

// ProvisioningProfile is a schema-validated AI or operator profile.
// Multi-stage M6 fields fill StartJobRequest defaults when the request omits them
// (request wins when non-empty).
type ProvisioningProfile struct {
	Ref              string   `json:"ref"`
	ISOBase          string   `json:"iso_base,omitempty"` // basename or URL; required unless MediaURL set
	EmbeddedPayload  string   `json:"embedded_payload,omitempty"`
	PostInstallSteps []string `json:"post_install_steps,omitempty"`
	// DestructSteps require AllowDestruct + explicit operator approval before Deploy runs them.
	DestructSteps []string `json:"destruct_steps,omitempty"`
	NeedsApproval bool     `json:"needs_approval"`

	// Multi-stage defaults (M6).
	OSFamily        string `json:"os_family,omitempty"`        // ubuntu | flatcar | esxi | windows
	InstallStrategy string `json:"install_strategy,omitempty"` // simulate | image_write | scripted_iso | operator_iso
	SeedDelivery    string `json:"seed_delivery,omitempty"`    // none | auto | second_media | config_drive
	SeedISOBase     string `json:"seed_iso_base,omitempty"`    // resolve via SHOAL_ISO_BASE_URL
	SeedISOURL      string `json:"seed_iso_url,omitempty"`     // full BMC-reachable seed URL
	Prep            string `json:"prep,omitempty"`             // skip | wipe_only
	WipeLevel       string `json:"wipe_level,omitempty"`       // discard | zero
	PrepISOBase     string `json:"prep_iso_base,omitempty"`
	PrepISOURL      string `json:"prep_iso_url,omitempty"`
	MediaURL        string `json:"media_url,omitempty"`    // full install ISO URL (preferred over iso_base resolve)
	ISOHostname     string `json:"iso_hostname,omitempty"` // optional hostname for builds
	// StageTimeout is a Go duration string for coarse paths (e.g. "60m").
	StageTimeout string `json:"stage_timeout,omitempty"`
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

// WatchSession is Observe registration during a job.
type WatchSession struct {
	ID           string        `json:"id"`
	JobID        string        `json:"job_id"`
	DeviceID     string        `json:"device_id"`
	Transport    string        `json:"transport"` // "libvirt" | "redfish_sol"
	Target       string        `json:"target"`    // console path (libvirt) or BMC base URL (redfish_sol)
	StartedAt    time.Time     `json:"started_at"`
	StallTimeout time.Duration `json:"stall_timeout"` // e.g. 90s; 0 = watch default
	// StallDisabled skips the silence stall timer (M5 operator_iso coarse progress).
	// Zero StallTimeout still means default when StallDisabled is false.
	StallDisabled bool `json:"stall_disabled,omitempty"`
	// RedfishSystemID selects the ComputerSystem when Transport == "redfish_sol"
	// (a BMC base URL may host multiple systems). Empty = single-system BMC.
	RedfishSystemID string `json:"redfish_system_id,omitempty"`
	// CredentialRef resolves BMC username/password via the secrets backend when
	// Transport == "redfish_sol". Never the raw secret (Golden Rule 3).
	CredentialRef string `json:"credential_ref,omitempty"`
}

// DeviceIdentity is NetBox-facing identity fields.
type DeviceIdentity struct {
	ID             string         `json:"id,omitempty"`
	Name           string         `json:"name,omitempty"`
	Serial         string         `json:"serial"`
	Vendor         string         `json:"vendor,omitempty"`
	Model          string         `json:"model,omitempty"`
	LifecycleState LifecycleState `json:"lifecycle_state"`
	CredentialRef  string         `json:"credential_ref"`
	BMCIP          string         `json:"bmc_ip"`
}

// StartJobRequest carries Phase 2 binding fields; NetBox-only resolution is post-Phase 3 optional.
type StartJobRequest struct {
	DeviceID    string `json:"device_id"`
	ProfileRef  string `json:"profile_ref,omitempty"`
	ISOURL      string `json:"iso_url"`
	BMCEndpoint string `json:"bmc_endpoint"`           // Redfish base URL
	BMCUsername string `json:"bmc_username,omitempty"` // stored to secrets; not logged
	BMCPassword string `json:"bmc_password,omitempty"` // stored to secrets; never returned
	// SerialTarget is libvirt domain or SOL target. Optional for operator_iso (M5 coarse)
	// and for serial_transport=redfish_sol (target is derived from BMCEndpoint instead).
	SerialTarget string `json:"serial_target"`
	// SerialTransport overrides the orchestrator's default serial transport for this
	// job ("libvirt" | "redfish_sol"). Empty = orchestrator default (SHOAL_SERIAL_TRANSPORT,
	// itself defaulting to "libvirt" so existing lab behavior is unchanged).
	SerialTransport string `json:"serial_transport,omitempty"`
	SystemID        string `json:"system_id,omitempty"`
	CredentialRef   string `json:"credential_ref,omitempty"` // alt: pre-seeded secret (skip user/pass)
	// StallTimeout is the SOL silence window before ReportStall (0 = Orchestrator default).
	// Ignored for operator_iso (stall disabled under coarse progress).
	StallTimeout time.Duration `json:"stall_timeout,omitempty"`
	// StageTimeout is max wait for operator_iso coarse stage (0 = default 60m).
	// Deadline → provisioned (optimistic; not guest verification).
	StageTimeout time.Duration `json:"stage_timeout,omitempty"`
	// ApproveDestruct acknowledges NeedsApproval / DestructSteps on the profile (Phase 5b).
	// Does not bypass a missing profile store entry; only supplies operator consent.
	ApproveDestruct bool `json:"approve_destruct,omitempty"`
	// BuildISO requests a dynamic ISO build+publish before Virtual Media (Phase 6a).
	// Requires orchestrator ISO publish config; resulting URL fills ISOURL when empty.
	BuildISO bool `json:"build_iso,omitempty"`
	// ISOPayloadFile is an optional host path for binary install payload (write mode).
	ISOPayloadFile string `json:"iso_payload_file,omitempty"`
	// ISOInstallMode is simulate|write|autoinstall for dynamic builds (default simulate).
	ISOInstallMode string `json:"iso_install_mode,omitempty"`
	// ISOInstallTarget is optional write target baked into the image (e.g. /dev/vda).
	ISOInstallTarget string `json:"iso_install_target,omitempty"`
	// ISOUbuntuBase is path to official Ubuntu Server live-server ISO (Phase 7a autoinstall).
	ISOUbuntuBase string `json:"iso_ubuntu_base,omitempty"`
	// ISOHostname is the autoinstall identity hostname (Phase 7a).
	ISOHostname string `json:"iso_hostname,omitempty"`
	// InstallStrategy is optional: simulate | image_write | operator_iso (M5). scripted_iso reserved.
	InstallStrategy string `json:"install_strategy,omitempty"`
	// Prep is optional: skip (default) | wipe_only (M2 multi-stage prep).
	Prep string `json:"prep,omitempty"`
	// PrepISOURL is the BMC-reachable prep live ISO (required when prep=wipe_only unless SHOAL_PREP_ISO_URL).
	PrepISOURL string `json:"prep_iso_url,omitempty"`
	// WipeLevel is discard (prefer blkdiscard) or zero (dd first 64MiB). Prep only.
	WipeLevel string `json:"wipe_level,omitempty"`
	// SeedDelivery is none (default) | auto | second_media | config_drive (M3).
	// config_drive is forbidden with install_strategy=image_write (full-disk dd).
	// operator_iso requires none (config baked into operator media).
	SeedDelivery string `json:"seed_delivery,omitempty"`
	// SeedISOURL is BMC-reachable NoCloud/CIDATA ISO for second_media.
	SeedISOURL string `json:"seed_iso_url,omitempty"`
	// OsFamily is ubuntu | esxi | windows (flatcar later). Required for operator_iso.
	OsFamily string `json:"os_family,omitempty"`
	// Kind is install (default, omitted preserves every existing caller) or
	// deprovision (docs/deprovision-design.md). See JobKindInstall/JobKindDeprovision.
	Kind string `json:"kind,omitempty"`
	// AgentPlan is an optional shoal-agent plan.json payload. When provided,
	// Orchestrator generates either a zero-copy single bootable VirtualISO (when
	// SHOAL_LIVE_IMAGE_DIR is configured) or a per-job ISO9660 seed image.
	AgentPlan json.RawMessage `json:"agent_plan,omitempty"`
	// DebugSaveISO writes the generated virtual ISO and sector layout map to
	// SHOAL_ISO_DEBUG_DIR (or <SHOAL_DATA_DIR>/iso-debug) for troubleshooting.
	// Off by default.
	DebugSaveISO bool `json:"debug_save_iso,omitempty"`
}
