// SPDX-License-Identifier: AGPL-3.0-or-later

package primitives

import (
	"context"
	"errors"
	"time"

	"github.com/mattcburns/shoal/internal/common/redfish/profiles"
	"github.com/mattcburns/shoal/internal/primitives/guidance"
)

var (
	ErrValidation       = errors.New("validation_error")
	ErrPolicyBlocked    = errors.New("policy_blocked")
	ErrLeaseConflict    = errors.New("lease_conflict")
	ErrFlashLocked      = errors.New("flash_lock_active")
	ErrNotFound         = errors.New("not_found")
	ErrTimeout          = errors.New("timeout")
	ErrHardware         = errors.New("hardware_error")
	ErrDraining         = errors.New("draining")
	ErrUnauthorized     = errors.New("unauthorized")
	ErrAdmissionLimited = errors.New("admission_limited")
)

type ControlTransport string

const (
	ControlTransportOOBBMC = ControlTransport("oob_bmc")

	ControlTransportPXENetboot = ControlTransport("pxe_netboot")
	ControlTransportDirectSSH  = ControlTransport("direct_ssh")
)

const (
	SchemeOOBBMCHygiene          = "oob.bmc_hygiene"
	SchemeOOBRedfish             = "oob.redfish"
	SchemeOOBSOL                 = "oob.sol"
	SchemeOOBInbandGuest         = "oob.inband_guest"
	SchemeOOBConfidentialCompute = "oob.confidential_compute"

	SchemeNetTCPProbe  = "net.tcp_probe"
	SchemeNetSSHBanner = "net.ssh_banner"
)

type VerifierProvider interface {
	Scheme() string
	Verify(ctx context.Context, job *AgentJob, params map[string]any) (VerificationAssertion, error)
}

const (
	JobStateActive           = "active"
	JobStateAwaitingApproval = "awaiting_approval"
	JobStateCompleted        = "completed"
	JobStateFailed           = "failed"
	JobStateCanceled         = "canceled"
)

type PlanTask struct {
	ID          string    `json:"id"`
	Title       string    `json:"title"`
	Status      string    `json:"status"`
	Destructive bool      `json:"destructive,omitempty"`
	Evidence    string    `json:"evidence,omitempty"`
	UpdatedAt   time.Time `json:"updated_at,omitzero"`
}

type ReplanEntry struct {
	Revision  int       `json:"revision"`
	At        time.Time `json:"at"`
	Rationale string    `json:"rationale"`
}

type ApprovalPrompt struct {
	Prompt        string    `json:"prompt"`
	DetectedState string    `json:"detected_state,omitempty"`
	RequestedAt   time.Time `json:"requested_at"`
	Approved      *bool     `json:"approved,omitempty"`
	OperatorNote  string    `json:"operator_note,omitempty"`
}

type PlanLedger struct {
	Revision        int             `json:"revision"`
	Tasks           []PlanTask      `json:"tasks"`
	ReplanLog       []ReplanEntry   `json:"replan_log,omitempty"`
	PendingApproval *ApprovalPrompt `json:"pending_approval,omitempty"`
}

type VerificationAssertion struct {
	ID        string         `json:"id"`
	Scheme    string         `json:"scheme"`
	Passed    bool           `json:"passed"`
	Summary   string         `json:"summary"`
	Details   map[string]any `json:"details,omitempty"`
	EventSeq  uint64         `json:"event_seq"`
	CheckedAt time.Time      `json:"checked_at"`
}

type VerificationReceipt struct {
	CompletedAt      time.Time               `json:"completed_at"`
	Summary          string                  `json:"summary"`
	HygieneAssertion string                  `json:"hygiene_assertion_id"`
	Assertions       []VerificationAssertion `json:"assertions"`
}

type MountedVirtualISO struct {
	MountID          string    `json:"mount_id"`
	RelPath          string    `json:"rel_path"`
	BMCURL           string    `json:"bmc_url"`
	Base             string    `json:"base"`
	SizeBytes        int64     `json:"size_bytes"`
	FirstByteRead    bool      `json:"first_byte_read"`
	BytesServed      int64     `json:"bytes_served"`
	LastMilestonePct int       `json:"last_milestone_pct"`
	CreatedAt        time.Time `json:"created_at"`
}

type AgentJob struct {
	ID                      string                  `json:"job_id"`
	DeviceID                string                  `json:"device_id"`
	Transport               ControlTransport        `json:"transport"`
	BMCEndpoint             string                  `json:"bmc_endpoint"`
	SystemID                string                  `json:"system_id,omitempty"`
	SystemUUID              string                  `json:"system_uuid,omitempty"`
	SystemMACs              []string                `json:"system_macs,omitempty"`
	SerialTarget            string                  `json:"serial_target,omitempty"`
	GuestTransport          string                  `json:"guest_transport,omitempty"`
	BootDelivery            string                  `json:"boot_delivery,omitempty"`
	ActiveTransports        []string                `json:"active_transports,omitempty"`
	CredentialRef           string                  `json:"credential_ref,omitempty"`
	Intent                  string                  `json:"intent"`
	State                   string                  `json:"state"`
	HoldState               string                  `json:"hold_state,omitempty"`
	AllowDisruptive         bool                    `json:"allow_disruptive"`
	AllowDestructive        bool                    `json:"allow_destructive"`
	AllowCredentialMutation bool                    `json:"allow_credential_mutation"`
	AllowSanitize           bool                    `json:"allow_sanitize,omitempty"`
	RequireAttestation      bool                    `json:"require_attestation,omitempty"`
	Attested                bool                    `json:"attested,omitempty"`
	AttestationReceiptID    string                  `json:"attestation_receipt_id,omitempty"`
	AttestationPolicyID     string                  `json:"attestation_policy_id,omitempty"`
	MaintenanceOverride     bool                    `json:"maintenance_override,omitempty"`
	CreatedBy               string                  `json:"created_by,omitempty"`
	IdempotencyKey          string                  `json:"idempotency_key,omitempty"`
	TraceID                 string                  `json:"trace_id,omitempty"`
	RootSpanID              string                  `json:"root_span_id,omitempty"`
	ParentSpanID            string                  `json:"parent_span_id,omitempty"`
	FlashLock               bool                    `json:"flash_lock"`
	FlashTaskURI            string                  `json:"flash_task_uri,omitempty"`
	FingerprintTags         []string                `json:"fingerprint_tags,omitempty"`
	MatchedVendorProfile    *profiles.MatchSummary  `json:"matched_vendor_profile,omitempty"`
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
	AllowSanitize           bool             `json:"allow_sanitize,omitempty"`
	RequireAttestation      bool             `json:"require_attestation,omitempty"`
	MaintenanceOverride     bool             `json:"maintenance_override,omitempty"`
	IdempotencyKey          string           `json:"idempotency_key,omitempty"`
	TraceID                 string           `json:"trace_id,omitempty"`
	ParentSpanID            string           `json:"parent_span_id,omitempty"`
}

type StartJobResult struct {
	Job                  AgentJob               `json:"job"`
	MatchedGuidance      []guidance.Entry       `json:"matched_guidance"`
	MatchedVendorProfile *profiles.MatchSummary `json:"matched_vendor_profile,omitempty"`
	LatestSeq            uint64                 `json:"latest_seq"`
	Reused               bool                   `json:"reused,omitempty"`
}

type RedfishPowerRequest struct {
	ResetType string `json:"reset_type"`
}

type RedfishPowerResult struct {
	SystemID   string `json:"system_id"`
	ResetType  string `json:"reset_type"`
	PowerState string `json:"power_state,omitempty"`
	LatestSeq  uint64 `json:"latest_seq"`
}

type RedfishBootOverrideRequest struct {
	Target  string `json:"target"`
	Enabled string `json:"enabled,omitempty"`
}

type RedfishBootOverrideResult struct {
	SystemID  string `json:"system_id"`
	Target    string `json:"target"`
	Enabled   string `json:"enabled"`
	LatestSeq uint64 `json:"latest_seq"`
}

type RedfishRotatePasswordRequest struct {
	Username          string `json:"username,omitempty"`
	AccountURI        string `json:"account_uri,omitempty"`
	FromSecretBlob    string `json:"from_secret_blob,omitempty"`
	FromCredentialRef string `json:"from_credential_ref,omitempty"`
	Generate          bool   `json:"generate,omitempty"`
	Length            int    `json:"length,omitempty"`
	VerifyLogin       *bool  `json:"verify_login,omitempty"`
	NewCredentialRef  string `json:"new_credential_ref,omitempty"`
	RunID             string `json:"run_id,omitempty"`
}

type RedfishRotatePasswordResult struct {
	AccountURI            string    `json:"account_uri"`
	Username              string    `json:"username"`
	CredentialRef         string    `json:"credential_ref"`
	PreviousCredentialRef string    `json:"previous_credential_ref,omitempty"`
	VerifiedLogin         bool      `json:"verified_login,omitempty"`
	StatusCode            int       `json:"status_code"`
	RotatedAt             time.Time `json:"rotated_at"`
	LatestSeq             uint64    `json:"latest_seq"`
}

type RedfishCertInspectResult struct {
	DeviceID           string    `json:"device_id"`
	Subject            string    `json:"subject,omitempty"`
	SANs               []string  `json:"sans,omitempty"`
	Issuer             string    `json:"issuer,omitempty"`
	SHA256Fingerprint  string    `json:"sha256_fingerprint,omitempty"`
	NotBefore          time.Time `json:"not_before,omitzero"`
	NotAfter           time.Time `json:"not_after,omitzero"`
	DaysRemaining      int       `json:"days_remaining"`
	ChainValid         bool      `json:"chain_valid"`
	SelfSigned         bool      `json:"self_signed,omitempty"`
	PublicKeyAlgorithm string    `json:"public_key_algorithm,omitempty"`
	SignatureAlgorithm string    `json:"signature_algorithm,omitempty"`
	TLSVersion         string    `json:"tls_version,omitempty"`
	TLSCurveID         string    `json:"tls_curve_id,omitempty"`
	CryptoWarnings     []string  `json:"crypto_warnings,omitempty"`
	CertificateURI     string    `json:"certificate_uri,omitempty"`
	CollectionURI      string    `json:"collection_uri,omitempty"`
	RedfishCertCount   int       `json:"redfish_cert_count,omitempty"`
	LatestSeq          uint64    `json:"latest_seq"`
}

type RedfishCertCSRRequest struct {
	CommonName         string   `json:"common_name"`
	AlternativeNames   []string `json:"alternative_names,omitempty"`
	Organization       string   `json:"organization,omitempty"`
	OrganizationalUnit string   `json:"organizational_unit,omitempty"`
	City               string   `json:"city,omitempty"`
	State              string   `json:"state,omitempty"`
	Country            string   `json:"country,omitempty"`
	KeyPairAlgorithm   string   `json:"key_pair_algorithm,omitempty"`
	KeyBitLength       int      `json:"key_bit_length,omitempty"`
	CollectionURI      string   `json:"collection_uri,omitempty"`
}

type RedfishCertCSRResult struct {
	CSRPEM                   string `json:"csr_pem"`
	CertificateCollectionURI string `json:"certificate_collection_uri,omitempty"`
	ActionURI                string `json:"action_uri,omitempty"`
	StatusCode               int    `json:"status_code"`
	LatestSeq                uint64 `json:"latest_seq"`
}

type RedfishCertInstallRequest struct {
	CertPEM              string `json:"cert_pem,omitempty"`
	CertBlobID           string `json:"cert_blob_id,omitempty"`
	ChainPEM             string `json:"chain_pem,omitempty"`
	PrivateKeySecretBlob string `json:"private_key_secret_blob,omitempty"`
	CertificateURI       string `json:"certificate_uri,omitempty"`
	CollectionURI        string `json:"collection_uri,omitempty"`
	CertificateType      string `json:"certificate_type,omitempty"`
	WaitReadyTimeout     string `json:"wait_ready_timeout,omitempty"`
	VerifyTLS            *bool  `json:"verify_tls,omitempty"`
}

type RedfishCertInstallResult struct {
	CertificateURI    string `json:"certificate_uri,omitempty"`
	CollectionURI     string `json:"collection_uri,omitempty"`
	ActionURI         string `json:"action_uri,omitempty"`
	Method            string `json:"method"`
	SHA256Fingerprint string `json:"sha256_fingerprint,omitempty"`
	VerifiedTLS       bool   `json:"verified_tls,omitempty"`
	StatusCode        int    `json:"status_code"`
	TaskURI           string `json:"task_uri,omitempty"`
	LatestSeq         uint64 `json:"latest_seq"`
}
