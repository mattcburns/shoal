// SPDX-License-Identifier: AGPL-3.0-or-later

// Package primitives implements the experimental agentic bare-metal capability
// kernel: exclusive device leases, safety interceptors, dynamic plan ledgers,
// composable media/blob/Redfish actions, OOB verification receipts (with an
// explicit non-BMC extension seam), and self-describing primitive schemas.
package primitives

import (
	"context"
	"errors"
	"time"

	"github.com/mattcburns/shoal/internal/primitives/guidance"
)

// Sentinel error classifications mapped cleanly to HTTP status codes & CLI exit codes.
var (
	ErrValidation    = errors.New("validation_error") // HTTP 400, CLI exit 2
	ErrPolicyBlocked = errors.New("policy_blocked")   // HTTP 403, CLI exit 3
	ErrLeaseConflict = errors.New("lease_conflict")   // HTTP 409, CLI exit 4
	ErrNotFound      = errors.New("not_found")        // HTTP 404, CLI exit 2
	ErrTimeout       = errors.New("timeout")          // HTTP 504, CLI exit 5
	ErrHardware      = errors.New("hardware_error")   // HTTP 502, CLI exit 6
	ErrDraining      = errors.New("draining")         // HTTP 503, CLI exit 6
	ErrUnauthorized  = errors.New("unauthorized")     // HTTP 401
)

// GuestTransport names identify how Shoal communicates with in-band shoal-guestd.
const (
	GuestTransportSOL  = "sol"
	GuestTransportHTTP = "http"
)

// ControlTransport identifies how Shoal reaches a target machine.
// Phase 1 implements ControlTransportOOBBMC exclusively; future non-BMC
// provisioning paths plug into this explicit transport seam.
type ControlTransport string

const (
	ControlTransportOOBBMC = ControlTransport("oob_bmc")

	// Reserved architectural markers for future non-BMC expansion (not implemented in v1):
	ControlTransportPXENetboot = ControlTransport("pxe_netboot")
	ControlTransportDirectSSH  = ControlTransport("direct_ssh")
)

// VerifierScheme identifies the verification family in VerificationAssertion.
const (
	SchemeOOBBMCHygiene  = "oob.bmc_hygiene"
	SchemeOOBRedfish     = "oob.redfish"
	SchemeOOBSOL         = "oob.sol"
	SchemeOOBKVM         = "oob.kvm"
	SchemeOOBInbandGuest = "oob.inband_guest"

	// Reserved future workload-network verification schemes (architectural seam):
	SchemeNetTCPProbe  = "net.tcp_probe"
	SchemeNetSSHBanner = "net.ssh_banner"
)

// VerifierProvider is the pluggable extension seam for verification checks.
// Phase 1 registers strictly out-of-band (oob.*) providers; future workload-VLAN
// or non-BMC verifiers register additional schemes without changing VerificationReceipt.
type VerifierProvider interface {
	Scheme() string
	Verify(ctx context.Context, job *AgentJob, params map[string]any) (VerificationAssertion, error)
}

// Job states for AgentJob.
const (
	JobStateActive           = "active"
	JobStateAwaitingApproval = "awaiting_approval"
	JobStateCompleted        = "completed"
	JobStateFailed           = "failed"
	JobStateCanceled         = "canceled"
)

// PlanTask represents one step in the agent's dynamic Plan Ledger.
type PlanTask struct {
	ID          string    `json:"id"`
	Title       string    `json:"title"`
	Status      string    `json:"status"` // pending | in_progress | done | failed | skipped
	Destructive bool      `json:"destructive,omitempty"`
	Evidence    string    `json:"evidence,omitempty"`
	UpdatedAt   time.Time `json:"updated_at,omitempty"`
}

// ReplanEntry logs why the agent revised its task list mid-execution.
type ReplanEntry struct {
	Revision  int       `json:"revision"`
	At        time.Time `json:"at"`
	Rationale string    `json:"rationale"`
}

// ApprovalPrompt records an agent-initiated pause awaiting human operator confirmation.
type ApprovalPrompt struct {
	Prompt        string    `json:"prompt"`
	DetectedState string    `json:"detected_state,omitempty"`
	RequestedAt   time.Time `json:"requested_at"`
	Approved      *bool     `json:"approved,omitempty"`
	OperatorNote  string    `json:"operator_note,omitempty"`
}

// PlanLedger holds the mutable, audited checklist for an AgentJob.
type PlanLedger struct {
	Revision        int             `json:"revision"`
	Tasks           []PlanTask      `json:"tasks"`
	ReplanLog       []ReplanEntry   `json:"replan_log,omitempty"`
	PendingApproval *ApprovalPrompt `json:"pending_approval,omitempty"`
}

// VerificationAssertion is one machine-checked proof attached to an AgentJob.
type VerificationAssertion struct {
	ID        string         `json:"id"`
	Scheme    string         `json:"scheme"` // e.g. "oob.bmc_hygiene", "oob.redfish", "oob.sol"
	Passed    bool           `json:"passed"`
	Summary   string         `json:"summary"`
	Details   map[string]any `json:"details,omitempty"`
	EventSeq  uint64         `json:"event_seq"`
	CheckedAt time.Time      `json:"checked_at"`
}

// VerificationReceipt summarizes all verified proofs when completing a job.
type VerificationReceipt struct {
	CompletedAt      time.Time               `json:"completed_at"`
	Summary          string                  `json:"summary"`
	HygieneAssertion string                  `json:"hygiene_assertion_id"`
	Assertions       []VerificationAssertion `json:"assertions"`
}

// MountedVirtualISO tracks an active zero-copy VirtualISO registered for a job.
type MountedVirtualISO struct {
	MountID          string    `json:"mount_id"`
	RelPath          string    `json:"rel_path"` // "mounts/<mount_id>.iso"
	BMCURL           string    `json:"bmc_url"`
	Base             string    `json:"base"`
	SizeBytes        int64     `json:"size_bytes"`
	FirstByteRead    bool      `json:"first_byte_read"`
	BytesServed      int64     `json:"bytes_served"`
	LastMilestonePct int       `json:"last_milestone_pct"`
	CreatedAt        time.Time `json:"created_at"`
}

// RotationPending records an in-flight BMC password rotation for crash recovery.
// Passwords are never persisted here; only opaque credential refs and account URI.
type RotationPending struct {
	Ref        string    `json:"ref"`
	PendingRef string    `json:"pending_ref"`
	AccountURI string    `json:"account_uri"`
	StartedAt  time.Time `json:"started_at"`
}

// RotatePasswordOptions configures Kernel.RotatePassword.
type RotatePasswordOptions struct {
	Generate   bool   `json:"generate,omitempty"`
	FromSecret string `json:"from_secret,omitempty"`
	Length     int    `json:"length,omitempty"`
}

// RotatePasswordResult reports a completed BMC password rotation.
type RotatePasswordResult struct {
	Rotated   bool   `json:"rotated"`
	LatestSeq uint64 `json:"latest_seq"`
}

// AgentJob is the durable record of a lease-protected agentic bare-metal session.
type AgentJob struct {
	ID                      string                  `json:"job_id"`
	DeviceID                string                  `json:"device_id"`
	Transport               ControlTransport        `json:"transport"`
	GuestTransport          string                  `json:"guest_transport,omitempty"` // "sol" (default) | "http"
	BMCEndpoint             string                  `json:"bmc_endpoint"`
	SystemID                string                  `json:"system_id,omitempty"`
	SerialTarget            string                  `json:"serial_target,omitempty"`
	CredentialRef           string                  `json:"credential_ref,omitempty"`
	RotationPending         *RotationPending        `json:"rotation_pending,omitempty"`
	Intent                  string                  `json:"intent"`
	State                   string                  `json:"state"`
	HoldState               string                  `json:"hold_state,omitempty"` // optional "rescue"
	AllowDisruptive         bool                    `json:"allow_disruptive"`
	AllowDestructive        bool                    `json:"allow_destructive"`
	AllowCredentialMutation bool                    `json:"allow_credential_mutation"`
	MaintenanceOverride     bool                    `json:"maintenance_override,omitempty"`
	IdempotencyKey          string                  `json:"idempotency_key,omitempty"`
	TraceID                 string                  `json:"trace_id,omitempty"`
	RootSpanID              string                  `json:"root_span_id,omitempty"`
	FlashLock               bool                    `json:"flash_lock"`
	FlashTaskURI            string                  `json:"flash_task_uri,omitempty"`
	FingerprintTags         []string                `json:"fingerprint_tags,omitempty"`
	StartSeq                uint64                  `json:"start_seq"`
	LatestSeq               uint64                  `json:"latest_seq"`
	LastMediaBootMutSeq     uint64                  `json:"last_media_boot_mutation_seq,omitempty"`
	HygieneVerifiedSeq      uint64                  `json:"hygiene_verified_seq,omitempty"`
	Plan                    PlanLedger              `json:"plan"`
	Mounts                  []MountedVirtualISO     `json:"mounts,omitempty"`
	Assertions              []VerificationAssertion `json:"assertions,omitempty"`
	Receipt                 *VerificationReceipt    `json:"receipt,omitempty"`
	CreatedAt               time.Time               `json:"created_at"`
	UpdatedAt               time.Time               `json:"updated_at"`
	CompletedAt             *time.Time              `json:"completed_at,omitempty"`
}

// StartJobInput starts a new lease-protected AgentJob.
type StartJobInput struct {
	DeviceID                string           `json:"device_id"`
	Transport               ControlTransport `json:"transport,omitempty"`
	BMCEndpoint             string           `json:"bmc_endpoint,omitempty"`
	BMCUsername             string           `json:"bmc_username,omitempty"`
	BMCPassword             string           `json:"bmc_password,omitempty"`
	SystemID                string           `json:"system_id,omitempty"`
	SerialTarget            string           `json:"serial_target,omitempty"`
	Intent                  string           `json:"intent"`
	AllowDisruptive         bool             `json:"allow_disruptive"`
	AllowDestructive        bool             `json:"allow_destructive"`
	AllowCredentialMutation bool             `json:"allow_credential_mutation"`
	MaintenanceOverride     bool             `json:"maintenance_override,omitempty"`
	IdempotencyKey          string           `json:"idempotency_key,omitempty"`
}

// StartJobResult returns the newly leased AgentJob plus matched in-context guidance.
type StartJobResult struct {
	Job             AgentJob         `json:"job"`
	MatchedGuidance []guidance.Entry `json:"matched_guidance"`
	LatestSeq       uint64           `json:"latest_seq"`
}
