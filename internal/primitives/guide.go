// SPDX-License-Identifier: AGPL-3.0-or-later

package primitives

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/mattcburns/shoal/internal/common/redfish/profiles"
)

const GuideSchemaVersion = "shoal.guide/v1"

const (
	GuideSectionOverview  = "overview"
	GuideSectionWorkflow  = "workflow"
	GuideSectionSafety    = "safety"
	GuideSectionExitCodes = "exit_codes"
	GuideSectionConfig    = "config"
	GuideSectionPrims     = "primitives"
	GuideSectionScripts   = "scripts"
	GuideSectionGuidance  = "guidance"
	GuideSectionDevices   = "devices"
	GuideSectionJob       = "job"
	GuideSectionRuntime   = "runtime"
)

var allGuideSections = []string{
	GuideSectionOverview,
	GuideSectionWorkflow,
	GuideSectionSafety,
	GuideSectionExitCodes,
	GuideSectionConfig,
	GuideSectionPrims,
	GuideSectionScripts,
	GuideSectionGuidance,
	GuideSectionDevices,
	GuideSectionJob,
	GuideSectionRuntime,
}

func ValidGuideSections() []string {
	return slices.Clone(allGuideSections)
}

type ConfigEnvSpec struct {
	Name    string `json:"name"`
	Default string `json:"default,omitempty"`
	Purpose string `json:"purpose"`
}

type GuideScriptSummary struct {
	ID                      string   `json:"id"`
	Version                 string   `json:"version"`
	Title                   string   `json:"title"`
	Description             string   `json:"description,omitempty"`
	Layer                   string   `json:"layer"`
	Tags                    []string `json:"tags,omitempty"`
	StepCount               int      `json:"step_count"`
	AllowDisruptive         bool     `json:"allow_disruptive,omitempty"`
	AllowDestructive        bool     `json:"allow_destructive,omitempty"`
	AllowCredentialMutation bool     `json:"allow_credential_mutation,omitempty"`
}

type GuideMemorySummary struct {
	ID            string   `json:"id"`
	Kind          string   `json:"kind"`
	Title         string   `json:"title,omitempty"`
	Tags          []string `json:"tags,omitempty"`
	VerifiedCount int      `json:"verified_count"`
	Outdated      bool     `json:"outdated,omitempty"`
	Body          string   `json:"body,omitempty"`
}

type GuideDeviceSummary struct {
	ID              string            `json:"id"`
	Name            string            `json:"name,omitempty"`
	Serial          string            `json:"serial,omitempty"`
	Vendor          string            `json:"vendor,omitempty"`
	Model           string            `json:"model,omitempty"`
	LifecycleState  string            `json:"lifecycle_state"`
	MaintenanceMode bool              `json:"maintenance_mode,omitempty"`
	CleanupPending  bool              `json:"cleanup_pending,omitempty"`
	HasBMCIP        bool              `json:"has_bmc_ip,omitempty"`
	Labels          map[string]string `json:"labels,omitempty"`
}

type GuideJobSummary struct {
	ID                      string                 `json:"job_id"`
	DeviceID                string                 `json:"device_id"`
	State                   string                 `json:"state"`
	Intent                  string                 `json:"intent"`
	HoldState               string                 `json:"hold_state,omitempty"`
	AllowDisruptive         bool                   `json:"allow_disruptive,omitempty"`
	AllowDestructive        bool                   `json:"allow_destructive,omitempty"`
	AllowCredentialMutation bool                   `json:"allow_credential_mutation,omitempty"`
	FlashLock               bool                   `json:"flash_lock,omitempty"`
	LatestSeq               uint64                 `json:"latest_seq"`
	FingerprintTags         []string               `json:"fingerprint_tags,omitempty"`
	MatchedVendorProfile    *profiles.MatchSummary `json:"matched_vendor_profile,omitempty"`
	GuestTransport          string                 `json:"guest_transport,omitempty"`
	ActiveTransports        []string               `json:"active_transports,omitempty"`
	PlanRevision            int                    `json:"plan_revision,omitempty"`
	PlanTotal               int                    `json:"plan_total,omitempty"`
	PlanDone                int                    `json:"plan_done,omitempty"`
}

type GuideRuntimeStatus struct {
	LiveImageConfigured    bool   `json:"live_image_configured"`
	ISODirConfigured       bool   `json:"iso_dir_configured"`
	ISOBaseURLConfigured   bool   `json:"iso_base_url_configured"`
	GuestBaseURLConfigured bool   `json:"guest_base_url_configured"`
	GuestTransport         string `json:"guest_transport,omitempty"`
	StorageProfile         string `json:"storage_profile,omitempty"`
	TelemetryStore         string `json:"telemetry_store,omitempty"`
	SplitISOListener       bool   `json:"split_iso_listener,omitempty"`
	HTTPVRF                string `json:"http_vrf,omitempty"`
	ISOHTTPVRF             string `json:"iso_http_vrf,omitempty"`
	BMCVRF                 string `json:"bmc_vrf,omitempty"`
	ArtifactVRF            string `json:"artifact_vrf,omitempty"`
	Draining               bool   `json:"draining"`
	AuthEnabled            bool   `json:"auth_enabled"`
	TLSEnabled             bool   `json:"tls_enabled"`
	MCPEnabled             bool   `json:"mcp_enabled"`
	ReceiptSigningEnabled  bool   `json:"receipt_signing_enabled"`
	TrustBundleCount       int    `json:"trust_bundle_count,omitempty"`
	ActiveJobs             int    `json:"active_jobs"`
	TLSPQCMode             string `json:"tls_pqc_mode,omitempty"`
	BMCTLSPQCMode          string `json:"bmc_tls_pqc_mode,omitempty"`
	SecretsBackend         string `json:"secrets_backend,omitempty"`
}

type GuideDocument struct {
	SchemaVersion   string               `json:"schema_version"`
	ShoalVersion    string               `json:"shoal_version,omitempty"`
	Mode            string               `json:"mode"`
	Sections        []string             `json:"sections"`
	Overview        string               `json:"overview,omitempty"`
	Workflow        []string             `json:"workflow,omitempty"`
	SafetyRules     []string             `json:"safety_rules,omitempty"`
	ExitCodes       map[int]string       `json:"exit_codes,omitempty"`
	ConfigEnv       []ConfigEnvSpec      `json:"config_env,omitempty"`
	PrimitiveGroups []string             `json:"primitive_groups,omitempty"`
	Primitives      []PrimitiveSpec      `json:"primitives,omitempty"`
	Scripts         []GuideScriptSummary `json:"scripts,omitempty"`
	Guidance        []GuideMemorySummary `json:"guidance,omitempty"`
	Devices         []GuideDeviceSummary `json:"devices,omitempty"`
	ActiveJob       *GuideJobSummary     `json:"active_job,omitempty"`
	Runtime         *GuideRuntimeStatus  `json:"runtime,omitempty"`
}

type GuideBuildInput struct {
	ShoalVersion string
	Mode         string
	Sections     []string
	Group        string
	Scripts      []GuideScriptSummary
	Guidance     []GuideMemorySummary
	Devices      []GuideDeviceSummary
	ActiveJob    *GuideJobSummary
	Runtime      *GuideRuntimeStatus
}

func defaultGuideWorkflow() []string {
	return []string{
		"Inspect fleet devices, runtime status, and available scripts/guidance (shoal guide or shoal guide -device <id>).",
		"Check for an existing Layer 0/1/2 operator script (shoal script list -match-job <id>) and relevant hardware quirks/runbooks (shoal guidance match -job <id>).",
		"Start an exclusive job lease with minimal capability flags (shoal job start -device <id> -intent \"...\" [-allow-disruptive] [-allow-destructive]).",
		"Map the BMC Redfish topology (shoal redfish map -job <id>) and initialize the plan ledger (shoal plan set -job <id> -tasks-json '[...]').",
		"Execute via a validated script (shoal script run) or compose atomic primitives (redfish, blob, media, console, guest) while checkpointing tasks and watching events.",
		"Run mandatory BMC hygiene proof (shoal verify bmc-hygiene -job <id>) plus any relevant OOB assertions (redfish, inband, boot-evidence).",
		"Complete the job (shoal job complete -job <id> -summary \"...\") and persist newly discovered quirks or verified runbooks with shoal guidance save.",
	}
}

func defaultGuideSafetyRules() []string {
	return []string{
		"Exclusive device lease: only one active or awaiting_approval job may hold a device at a time (exit 4 / HTTP 409 on conflict).",
		"Least-privilege capability gates: allow_disruptive permits power/boot/BIOS/storage/VirtualMedia writes; allow_destructive permits wipes/volume deletes/stream_image; allow_credential_mutation permits AccountService and CertificateService (BMC TLS certificate CSR/install) writes.",
		"Maintenance gate: disruptive or destructive leases on active devices are blocked unless maintenance_mode=true or -maintenance-override is explicitly supplied.",
		"Anti-bricking flash_lock: power-off, reset, and media eject actions are blocked while a firmware flash or UpdateService task is in progress (including on job cancel).",
		"Zero-trust secrets: BMC passwords never cross the API/CLI/guide in plaintext; ephemeral customer secrets use shoal blob put -secret (RAM-only) and {{secret:name}} server-side interpolation.",
		"Guest transport isolation: single-use gtok bootstrap tokens burn on POST /v1/guest/ready into in-memory job-scoped gsess tokens valid only on /v1/guest/* (never /v1/agent/* or /mcp) and revoked on job end.",
		"Mandatory cleanup proof: job complete requires a passing verify.bmc-hygiene assertion after the last media or boot mutation (unless -hold-rescue is requested).",
		"Switch pass-through invariant: under SHOAL_STORAGE_PROFILE=switch, local OS/ISO disk caching is disabled; large images and VirtualISO assets must stream over HTTP Range pass-through with zero flash writes.",
		"SQLite operational stores: devices, jobs, events, telemetry, audit, auth, attest, sanitization, and rotation runs/items persist in shoal.db and telemetry.db; BMC passwords and other secrets stay in secrets/ and never enter SQLite. Take an online backup with shoal db backup -out <dir> into SHOAL_BACKUP_DIR.",
		"Bulk rotation & breach response: use POST /v1/security/rotations (shoal rotate passwords|certs) with mode=canary or mode=emergency. Emergency mode splits shared credential_ref entries by default, skips unreachable BMCs as skipped_offline with label credential_compromised=true, defers leased/flash_lock devices as deferred_busy, and requires explicit POST /v1/security/rotations/{id}/retry to re-run failed/offline items.",
		"SQL cursor pagination: list devices, jobs, audit records, attestation receipts, and sanitization certificates with ?limit=&cursor= and follow next_cursor. Kernel.jobs keeps lease-holding jobs plus a bounded LRU of recent terminal jobs; older completed jobs load on demand from SQLite.",
		"Async scripts and admission: POST /v1/agent/scripts/{id}/run with async=true returns 202 Accepted and job_id; background script goroutines stay counted during /readyz drain. Optional SHOAL_MAX_CONCURRENT_JOBS and SHOAL_MAX_CONCURRENT_BOOTS reject excess waves with HTTP 429.",
		"Composable configuration: prefer SHOAL_* environment variables, CLI flags, API request fields, and script params over hardcoded paths or assumptions.",
	}
}

func defaultGuideConfigEnv() []ConfigEnvSpec {
	return []ConfigEnvSpec{
		{Name: "SHOAL_API_URL", Default: "http://localhost:8088", Purpose: "Base URL for shoal CLI commands talking to shoal serve"},
		{Name: "SHOAL_API_TOKEN", Purpose: "Bearer token for /v1/* API authentication"},
		{Name: "SHOAL_MCP_ENABLED", Default: "true", Purpose: "Enable Streamable HTTP MCP endpoint at POST /mcp"},
		{Name: "SHOAL_HTTP_ADDR", Default: ":8088", Purpose: "Listen address for shoal serve"},
		{Name: "SHOAL_HTTP_VRF", Purpose: "Linux VRF interface binding for northbound /v1/* and /mcp listener"},
		{Name: "SHOAL_ISO_HTTP_ADDR", Purpose: "Optional dedicated listen address for BMC-facing /iso/* traffic"},
		{Name: "SHOAL_ISO_HTTP_VRF", Purpose: "Linux VRF interface binding for dedicated /iso/* listener (requires SHOAL_ISO_HTTP_ADDR)"},
		{Name: "SHOAL_BMC_VRF", Purpose: "Linux VRF interface binding for outbound Redfish, IPMI, WebSocket SOL, SSH SOL, and TCP SOL dialers"},
		{Name: "SHOAL_ARTIFACT_VRF", Purpose: "Linux VRF interface binding for outbound HTTP Range pass-through and OCI fetches"},
		{Name: "SHOAL_STORAGE_PROFILE", Default: "standard", Purpose: "Storage profile: standard or switch (flash-sparing, in-memory SQLite telemetry, pass-through-only ISOs)"},
		{Name: "SHOAL_EPHEMERAL_DIR", Purpose: "Optional tmpfs directory (e.g., /run/shoal) for ephemeral scratch files such as SOL raw logs and OCI cache"},
		{Name: "SHOAL_TELEMETRY_STORE", Default: "sqlite", Purpose: "Telemetry backend: sqlite (telemetry.db, or in-memory SQLite under switch profile) or memory (bounded RAM ring)"},
		{Name: "SHOAL_PASSTHROUGH_BUFFER_MB", Default: "4", Purpose: "Per-stream bounded RAM multi-slot block cache (1-64 MiB) for HTTP Range pass-through VirtualISOs"},
		{Name: "SHOAL_MAX_CONCURRENT_POLLS", Default: "32", Purpose: "Max concurrent background BMC polls (defaults to 8 under switch profile); unreachable BMCs back off up to 15 minutes"},
		{Name: "SHOAL_MAX_CONCURRENT_JOBS", Default: "0", Purpose: "Optional admission limit for concurrent lease-holding jobs (0 disables the limit)"},
		{Name: "SHOAL_MAX_CONCURRENT_BOOTS", Default: "0", Purpose: "Optional admission limit for concurrent guest.boot-live / VirtualISO boot waves (0 disables the limit)"},
		{Name: "SHOAL_HOT_JOB_CACHE", Default: "500", Purpose: "Max recent terminal jobs kept hot in Kernel.jobs; older completed jobs load on demand from SQLite"},
		{Name: "SHOAL_DATA_DIR", Default: "~/.shoal", Purpose: "Root directory for shoal.db, telemetry.db, jobs/*.sol.raw, blobs, scripts, bundles, vendors, knowledge, and secrets"},
		{Name: "SHOAL_BACKUP_DIR", Default: "$SHOAL_DATA_DIR/backups", Purpose: "Root directory that online VACUUM INTO backups must stay inside"},
		{Name: "SHOAL_VENDORS_DIR", Default: "$SHOAL_DATA_DIR/vendors", Purpose: "Directory for Layer 2 local vendor_profile.v1.json overrides"},
		{Name: "SHOAL_AUTH_REQUIRED", Default: "false", Purpose: "Fail closed when no API token, API keys, or OIDC issuer are configured"},
		{Name: "SHOAL_METRICS_PUBLIC", Default: "false", Purpose: "Allow unauthenticated Prometheus scrapes on /metrics when auth is enabled"},
		{Name: "SHOAL_OIDC_ISSUER", Purpose: "OIDC issuer URL enabling pure-Go JWT Bearer verification and JWKS discovery"},
		{Name: "SHOAL_OIDC_ALLOWED_ALGS", Purpose: "Optional comma-separated allowlist of accepted OIDC JWT algorithms (e.g., ES384,ES512,PS384,PS512)"},
		{Name: "SHOAL_AUDIT_RETENTION_DAYS", Default: "365", Purpose: "Audit log retention days (0 disables pruning)"},
		{Name: "SHOAL_RECEIPT_SIGNING_KEY_FILE", Purpose: "Optional FIPS 204 ML-DSA-87 (CNSA 2.0) or ML-DSA-65 private key file for signing attestation receipts and sanitization certificates (warns when unset)"},
		{Name: "SHOAL_TRUST_BUNDLES_DIR", Default: "$SHOAL_DATA_DIR/trust-bundles", Purpose: "Directory for offline HW Trust Bundle .tar.gz archives"},
		{Name: "SHOAL_ATTEST_VERIFIER_URL", Purpose: "Optional external attestation verifier endpoint"},
		{Name: "SHOAL_ATTEST_VERIFIER_CMD", Purpose: "Optional external attestation verifier exec helper"},
		{Name: "SHOAL_CERT_SIGNER_CMD", Purpose: "Optional external exec hook for signing BMC CSRs during redfish.cert.csr -auto-sign"},
		{Name: "SHOAL_CERT_SIGNER_TIMEOUT", Default: "30s", Purpose: "Timeout for the external BMC certificate signer command"},
		{Name: "SHOAL_ISO_DIR", Purpose: "Directory of static ISOs served at /iso/ and referenced zero-copy by blob.fetch"},
		{Name: "SHOAL_ISO_BASE_URL", Purpose: "BMC-reachable HTTP base URL for /iso/ Virtual Media mounts"},
		{Name: "SHOAL_GUEST_TRANSPORT", Default: "sol", Purpose: "Default shoal-guestd transport: sol (primary), dual (SOL + HTTPS side-channel), or https"},
		{Name: "SHOAL_GUEST_BASE_URL", Purpose: "Distinct in-band HTTPS base URL reachable from the host transit NIC (falls back to SHOAL_ISO_BASE_URL origin)"},
		{Name: "SHOAL_GUEST_RPC_MAX_BYTES", Default: "16777216", Purpose: "Max HTTP request body size for POST /v1/guest/rpc/{id}/result (bytes)"},
		{Name: "SHOAL_LIVE_IMAGE_DIR", Purpose: "Directory containing shoal-live kernel/initramfs/squashfs assets for guest.boot-live"},
		{Name: "SHOAL_SECRETS_BACKEND", Default: "encrypted_file", Purpose: "Secrets backend: encrypted_file, vault, or exec"},
		{Name: "SHOAL_REDFISH_TLS_MODE", Default: "off", Purpose: "BMC Redfish TLS verification mode"},
		{Name: "SHOAL_TLS_PQC_MODE", Default: "hybrid", Purpose: "PQC TLS policy for shoal serve and non-BMC clients (hybrid, strict_pq, or cnsa2)"},
		{Name: "SHOAL_BMC_TLS_PQC_MODE", Default: "hybrid", Purpose: "PQC TLS policy for outbound BMC Redfish/WebSocket/SSH clients (hybrid, strict_pq, or cnsa2)"},
		{Name: "SHOAL_BMC_SSH_STRICT_HOST_KEY", Default: "false", Purpose: "Fail closed when BMC SSH host key pinning is not verified"},
	}
}

func resolveGuideSections(requested []string) (ordered []string, selected map[string]bool, err error) {
	selected = make(map[string]bool, len(allGuideSections))
	if len(requested) == 0 {
		for _, s := range allGuideSections {
			selected[s] = true
		}
		return slices.Clone(allGuideSections), selected, nil
	}
	for _, raw := range requested {
		s := strings.ToLower(strings.TrimSpace(raw))
		if s == "" {
			continue
		}
		if !slices.Contains(allGuideSections, s) {
			return nil, nil, fmt.Errorf("%w: unknown guide section %q (valid: %s)", ErrValidation, raw, strings.Join(allGuideSections, ", "))
		}
		if !selected[s] {
			selected[s] = true
			ordered = append(ordered, s)
		}
	}
	if len(ordered) == 0 {
		for _, s := range allGuideSections {
			selected[s] = true
		}
		return slices.Clone(allGuideSections), selected, nil
	}
	return ordered, selected, nil
}

func BuildGuide(in GuideBuildInput) (GuideDocument, error) {
	ordered, selected, err := resolveGuideSections(in.Sections)
	if err != nil {
		return GuideDocument{}, err
	}
	mode := strings.TrimSpace(in.Mode)
	if mode == "" {
		mode = "offline"
	}
	doc := GuideDocument{
		SchemaVersion: GuideSchemaVersion,
		ShoalVersion:  strings.TrimSpace(in.ShoalVersion),
		Mode:          mode,
		Sections:      ordered,
	}
	if selected[GuideSectionOverview] {
		doc.Overview = "Shoal is a single-binary (CGO_ENABLED=0) bare-metal lifecycle capability kernel with Virtual Media + Serial-over-LAN (SOL) as its primary default transport and optional outbound-only HTTPS (dual or https mode) plus BYO-iPXE boot delivery for line-rate blob streaming and large RPC payloads. Deterministic safety leases, Redfish/SOL/guest transports, and zero-copy VirtualISO overlays live in shoal serve; AI agents and operators compose atomic primitives (/v1/*, shoal <group> <verb>), portable Operator Scripts (shoal script), and hardware/OS memory (shoal guidance)."
	}
	if selected[GuideSectionWorkflow] {
		doc.Workflow = defaultGuideWorkflow()
	}
	if selected[GuideSectionSafety] {
		doc.SafetyRules = defaultGuideSafetyRules()
	}
	if selected[GuideSectionExitCodes] {
		doc.ExitCodes = maps.Clone(stdExitCodes)
	}
	if selected[GuideSectionConfig] {
		doc.ConfigEnv = defaultGuideConfigEnv()
	}
	if selected[GuideSectionPrims] {
		all := Catalog()
		groupFilter := strings.ToLower(strings.TrimSpace(in.Group))
		var filtered []PrimitiveSpec
		seenGroups := make(map[string]struct{})
		var groups []string
		for _, sp := range all {
			if groupFilter != "" && !strings.EqualFold(sp.Group, groupFilter) {
				continue
			}
			filtered = append(filtered, sp)
			if _, ok := seenGroups[sp.Group]; !ok {
				seenGroups[sp.Group] = struct{}{}
				groups = append(groups, sp.Group)
			}
		}
		slices.Sort(groups)
		doc.Primitives = filtered
		doc.PrimitiveGroups = groups
	}
	if selected[GuideSectionScripts] && len(in.Scripts) > 0 {
		doc.Scripts = slices.Clone(in.Scripts)
	}
	if selected[GuideSectionGuidance] && len(in.Guidance) > 0 {
		doc.Guidance = slices.Clone(in.Guidance)
	}
	if selected[GuideSectionDevices] && len(in.Devices) > 0 {
		doc.Devices = slices.Clone(in.Devices)
	}
	if selected[GuideSectionJob] && in.ActiveJob != nil {
		j := *in.ActiveJob
		doc.ActiveJob = &j
	}
	if selected[GuideSectionRuntime] && in.Runtime != nil {
		rt := *in.Runtime
		doc.Runtime = &rt
	}
	return doc, nil
}

func RenderGuideMarkdown(doc GuideDocument) string {
	var b strings.Builder
	b.WriteString("# Shoal Agent Guide\n\n")
	if doc.ShoalVersion != "" {
		fmt.Fprintf(&b, "- **Version:** `%s`\n", doc.ShoalVersion)
	}
	fmt.Fprintf(&b, "- **Mode:** `%s`\n", doc.Mode)
	fmt.Fprintf(&b, "- **Schema:** `%s`\n", doc.SchemaVersion)
	b.WriteString("- **Tip:** Use `shoal primitives describe <name>` for full flags/examples and `shoal guidance get -id <id>` for full quirk/runbook Markdown.\n")

	if doc.Overview != "" {
		b.WriteString("\n## Overview\n\n")
		b.WriteString(doc.Overview)
		b.WriteByte('\n')
	}
	if len(doc.Workflow) > 0 {
		b.WriteString("\n## Workflow\n\n")
		for i, step := range doc.Workflow {
			fmt.Fprintf(&b, "%d. %s\n", i+1, step)
		}
	}
	if len(doc.SafetyRules) > 0 {
		b.WriteString("\n## Safety Invariants\n\n")
		for _, rule := range doc.SafetyRules {
			fmt.Fprintf(&b, "- %s\n", rule)
		}
	}
	if doc.Runtime != nil {
		rt := doc.Runtime
		b.WriteString("\n## Runtime\n\n")
		fmt.Fprintf(&b, "- **Active Jobs:** %d (draining: %t)\n", rt.ActiveJobs, rt.Draining)
		fmt.Fprintf(&b, "- **Media:** live_image=%t, iso_dir=%t, iso_base_url=%t, guest_transport=%s, guest_base_url=%t\n", rt.LiveImageConfigured, rt.ISODirConfigured, rt.ISOBaseURLConfigured, rt.GuestTransport, rt.GuestBaseURLConfigured)
		if rt.StorageProfile != "" || rt.SplitISOListener || rt.HTTPVRF != "" || rt.ISOHTTPVRF != "" || rt.BMCVRF != "" || rt.ArtifactVRF != "" {
			fmt.Fprintf(&b, "- **Switch/VRF:** storage_profile=%s, telemetry_store=%s, split_iso_listener=%t, http_vrf=%q, iso_vrf=%q, bmc_vrf=%q, artifact_vrf=%q\n",
				rt.StorageProfile, rt.TelemetryStore, rt.SplitISOListener, rt.HTTPVRF, rt.ISOHTTPVRF, rt.BMCVRF, rt.ArtifactVRF)
		}
		fmt.Fprintf(&b, "- **Security:** auth=%t, tls=%t, mcp=%t, tls_pqc=%s, bmc_tls_pqc=%s, secrets=%s\n",
			rt.AuthEnabled, rt.TLSEnabled, rt.MCPEnabled, rt.TLSPQCMode, rt.BMCTLSPQCMode, rt.SecretsBackend)
	}
	if doc.ActiveJob != nil {
		j := doc.ActiveJob
		b.WriteString("\n## Active Job\n\n")
		fmt.Fprintf(&b, "- **Job:** `%s` (device: `%s`, state: `%s`, latest_seq: %d)\n", j.ID, j.DeviceID, j.State, j.LatestSeq)
		fmt.Fprintf(&b, "- **Intent:** %s\n", j.Intent)
		fmt.Fprintf(&b, "- **Capabilities:** disruptive=%t, destructive=%t, credential_mutation=%t, flash_lock=%t\n",
			j.AllowDisruptive, j.AllowDestructive, j.AllowCredentialMutation, j.FlashLock)
		if j.GuestTransport != "" || len(j.ActiveTransports) > 0 {
			fmt.Fprintf(&b, "- **Guest Transport:** mode=%s, active=[%s]\n", j.GuestTransport, strings.Join(j.ActiveTransports, ", "))
		}
		if j.PlanTotal > 0 {
			fmt.Fprintf(&b, "- **Plan:** rev %d (%d/%d tasks done)\n", j.PlanRevision, j.PlanDone, j.PlanTotal)
		}
		if len(j.FingerprintTags) > 0 {
			fmt.Fprintf(&b, "- **Fingerprint Tags:** %s\n", strings.Join(j.FingerprintTags, ", "))
		}
	}
	if len(doc.ExitCodes) > 0 {
		b.WriteString("\n## Exit Codes\n\n")
		keys := make([]int, 0, len(doc.ExitCodes))
		for k := range doc.ExitCodes {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		for _, k := range keys {
			fmt.Fprintf(&b, "- `%d` — %s\n", k, doc.ExitCodes[k])
		}
	}
	if len(doc.ConfigEnv) > 0 {
		b.WriteString("\n## Configuration (SHOAL_*)\n\n")
		for _, env := range doc.ConfigEnv {
			if env.Default != "" {
				fmt.Fprintf(&b, "- `%s` (default `%s`) — %s\n", env.Name, env.Default, env.Purpose)
			} else {
				fmt.Fprintf(&b, "- `%s` — %s\n", env.Name, env.Purpose)
			}
		}
	}
	if len(doc.Primitives) > 0 {
		b.WriteString("\n## Primitives & Commands\n")
		grouped := make(map[string][]PrimitiveSpec)
		for _, sp := range doc.Primitives {
			grouped[sp.Group] = append(grouped[sp.Group], sp)
		}
		groups := doc.PrimitiveGroups
		if len(groups) == 0 {
			for g := range grouped {
				groups = append(groups, g)
			}
			slices.Sort(groups)
		}
		for _, g := range groups {
			fmt.Fprintf(&b, "\n### %s\n\n", g)
			for _, sp := range grouped[g] {
				fmt.Fprintf(&b, "- **`%s`** (`%s %s`) — %s\n", sp.Name, sp.HTTPMethod, sp.HTTPPath, sp.Summary)
			}
		}
	}
	if len(doc.Scripts) > 0 {
		b.WriteString("\n## Operator Scripts\n\n")
		for _, sc := range doc.Scripts {
			fmt.Fprintf(&b, "- **`%s`** (`v%s`, layer: `%s`, steps: %d) — %s\n", sc.ID, sc.Version, sc.Layer, sc.StepCount, sc.Title)
		}
	}
	if len(doc.Guidance) > 0 {
		b.WriteString("\n## In-Context Guidance\n\n")
		for _, g := range doc.Guidance {
			title := g.Title
			if title == "" {
				title = g.ID
			}
			fmt.Fprintf(&b, "- **`%s`** (`%s`, verified: %d, outdated: %t) — %s\n", g.ID, g.Kind, g.VerifiedCount, g.Outdated, title)
			if len(g.Tags) > 0 {
				fmt.Fprintf(&b, "  - Tags: %s\n", strings.Join(g.Tags, ", "))
			}
			if strings.TrimSpace(g.Body) != "" {
				b.WriteString("\n")
				for line := range strings.SplitSeq(strings.TrimRight(g.Body, "\n"), "\n") {
					fmt.Fprintf(&b, "  > %s\n", line)
				}
				b.WriteString("\n")
			}
		}
	}
	if len(doc.Devices) > 0 {
		b.WriteString("\n## Devices\n\n")
		for _, d := range doc.Devices {
			label := d.ID
			if d.Name != "" && d.Name != d.ID {
				label += " (" + d.Name + ")"
			}
			fmt.Fprintf(&b, "- **`%s`** — state: `%s`, vendor: %q, model: %q, maintenance: %t, cleanup_pending: %t\n",
				label, d.LifecycleState, d.Vendor, d.Model, d.MaintenanceMode, d.CleanupPending)
		}
	}
	return b.String()
}
