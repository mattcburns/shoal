// SPDX-License-Identifier: AGPL-3.0-or-later

package script

import "time"

const (
	SchemaURI     = "shoal://schemas/script.v1.json"
	SchemaVersion = 1

	LayerBuiltin = "builtin"
	LayerBundle  = "bundle"
	LayerLocal   = "local"
)

type Script struct {
	Schema              string               `json:"$schema,omitempty"`
	SchemaVersion       int                  `json:"schema_version"`
	ID                  string               `json:"id"`
	Version             string               `json:"version"`
	Title               string               `json:"title"`
	Description         string               `json:"description,omitempty"`
	DerivedFromGuidance string               `json:"derived_from_guidance,omitempty"`
	VerifiedJobs        []string             `json:"verified_jobs,omitempty"`
	Tags                []string             `json:"tags,omitempty"`
	Capabilities        Capabilities         `json:"capabilities,omitzero"`
	Params              map[string]ParamSpec `json:"params,omitempty"`
	FilesSHA256         map[string]string    `json:"files_sha256,omitempty"`
	Steps               []Step               `json:"steps"`
	OnError             string               `json:"on_error,omitempty"`
}

type Capabilities struct {
	AllowDisruptive         bool `json:"allow_disruptive,omitempty"`
	AllowDestructive        bool `json:"allow_destructive,omitempty"`
	AllowCredentialMutation bool `json:"allow_credential_mutation,omitempty"`
	AllowSanitize           bool `json:"allow_sanitize,omitempty"`
	RequireAttestation      bool `json:"require_attestation,omitempty"`
}

type ParamSpec struct {
	Type        string `json:"type,omitempty"`
	Required    bool   `json:"required,omitempty"`
	Default     any    `json:"default,omitempty"`
	Pattern     string `json:"pattern,omitempty"`
	Description string `json:"description,omitempty"`
	Secret      bool   `json:"secret,omitempty"`
}

type Step struct {
	ID                 string            `json:"id"`
	Title              string            `json:"title"`
	When               string            `json:"when,omitempty"`
	RequireAttestation bool              `json:"require_attestation,omitempty"`
	Primitive          string            `json:"primitive"`
	With               map[string]any    `json:"with,omitempty"`
	Register           map[string]string `json:"register,omitempty"`
}

type Package struct {
	Script    Script            `json:"script"`
	Files     map[string]string `json:"files,omitempty"`
	Layer     string            `json:"layer,omitempty"`
	UpdatedAt time.Time         `json:"updated_at,omitzero"`
}

type Summary struct {
	ID           string       `json:"id"`
	Version      string       `json:"version"`
	Title        string       `json:"title"`
	Description  string       `json:"description,omitempty"`
	Tags         []string     `json:"tags,omitempty"`
	Capabilities Capabilities `json:"capabilities"`
	StepCount    int          `json:"step_count"`
	FileCount    int          `json:"file_count"`
	Layer        string       `json:"layer"`
}

type RunRequest struct {
	ScriptID            string         `json:"script_id"`
	DeviceID            string         `json:"device_id"`
	BMCEndpoint         string         `json:"bmc_endpoint,omitempty"`
	SystemID            string         `json:"system_id,omitempty"`
	SerialTarget        string         `json:"serial_target,omitempty"`
	Params              map[string]any `json:"params,omitempty"`
	OnError             string         `json:"on_error,omitempty"`
	MaintenanceOverride bool           `json:"maintenance_override,omitempty"`
	IdempotencyKey      string         `json:"idempotency_key,omitempty"`
	DryRun              bool           `json:"dry_run,omitempty"`
	Async               bool           `json:"async,omitempty"`
}

type RunResult struct {
	JobID      string            `json:"job_id,omitempty"`
	ScriptID   string            `json:"script_id"`
	Version    string            `json:"version"`
	Status     string            `json:"status"`
	FailedStep string            `json:"failed_step,omitempty"`
	Error      string            `json:"error,omitempty"`
	Vars       map[string]string `json:"vars,omitempty"`
	StepsRun   int               `json:"steps_run"`
}
