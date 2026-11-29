// SPDX-License-Identifier: AGPL-3.0-or-later

// Package script implements Shoal's portable, OS-neutral declarative operator
// scripts (script.json + companion files/), two-layer validation, Layer 0/2
// storage, and pure-Go execution on the Primitives Kernel.
package script

import "time"

const (
	// SchemaURI is the canonical $schema identifier for v1 operator scripts.
	SchemaURI = "shoal://schemas/script.v1.json"
	// SchemaVersion is the supported wire schema version.
	SchemaVersion = 1

	LayerBuiltin = "builtin"
	LayerBundle  = "bundle"
	LayerLocal   = "local"
)

// Script is the declarative JSON representation of an operator script.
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
	Capabilities        Capabilities         `json:"capabilities,omitempty"`
	Params              map[string]ParamSpec `json:"params,omitempty"`
	FilesSHA256         map[string]string    `json:"files_sha256,omitempty"`
	Steps               []Step               `json:"steps"`
	OnError             string               `json:"on_error,omitempty"` // cleanup_and_fail (default) | pause
}

// Capabilities declares the lease gates required by this script.
type Capabilities struct {
	AllowDisruptive         bool `json:"allow_disruptive,omitempty"`
	AllowDestructive        bool `json:"allow_destructive,omitempty"`
	AllowCredentialMutation bool `json:"allow_credential_mutation,omitempty"`
}

// ParamSpec describes one typed parameter accepted by a script.
type ParamSpec struct {
	Type        string `json:"type,omitempty"` // string (default) | integer | boolean
	Required    bool   `json:"required,omitempty"`
	Default     any    `json:"default,omitempty"`
	Pattern     string `json:"pattern,omitempty"`
	Description string `json:"description,omitempty"`
	Secret      bool   `json:"secret,omitempty"`
}

// Step is one typed Kernel primitive invocation inside a script.
type Step struct {
	ID        string            `json:"id"`
	Title     string            `json:"title"`
	Primitive string            `json:"primitive"`
	With      map[string]any    `json:"with,omitempty"`
	Register  map[string]string `json:"register,omitempty"`
}

// Package bundles a Script with its companion files/* and storage provenance.
type Package struct {
	Script    Script            `json:"script"`
	Files     map[string]string `json:"files,omitempty"` // rel path ("files/...") -> UTF-8 text content
	Layer     string            `json:"layer,omitempty"` // builtin | local
	UpdatedAt time.Time         `json:"updated_at,omitempty"`
}

// Summary is a lightweight listing entry returned by List.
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

// RunRequest invokes a script against a target device via the Primitives Kernel.
type RunRequest struct {
	ScriptID            string         `json:"script_id"`
	DeviceID            string         `json:"device_id"`
	BMCEndpoint         string         `json:"bmc_endpoint,omitempty"`
	SystemID            string         `json:"system_id,omitempty"`
	SerialTarget        string         `json:"serial_target,omitempty"`
	Params              map[string]any `json:"params,omitempty"`
	OnError             string         `json:"on_error,omitempty"` // overrides script.on_error
	MaintenanceOverride bool           `json:"maintenance_override,omitempty"`
	IdempotencyKey      string         `json:"idempotency_key,omitempty"`
	DryRun              bool           `json:"dry_run,omitempty"`
}

// RunResult reports the outcome of running an operator script.
type RunResult struct {
	JobID      string            `json:"job_id,omitempty"`
	ScriptID   string            `json:"script_id"`
	Version    string            `json:"version"`
	Status     string            `json:"status"` // completed | paused | failed | dry_run
	FailedStep string            `json:"failed_step,omitempty"`
	Error      string            `json:"error,omitempty"`
	Vars       map[string]string `json:"vars,omitempty"`
	StepsRun   int               `json:"steps_run"`
}
