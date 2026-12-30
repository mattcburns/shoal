# Implementation Guide: BMC TLS & Password Rotation, `shoal doctor`, and OpenAPI 3.1

**Status:** Implemented (Phases 1–4 complete on `feat/phase1-errors-openapi`; live KVM lab verification pending)

This guide specifies the architecture, data models, API/CLI/MCP surfaces, security boundaries, `repoaudit` gates, and phased rollout plan for three initiatives promoted from [docs/napkins/](../napkins/):

1. **BMC TLS Certificate & Password Rotation** (including **Emergency Bulk Rotation** for credential-breach response).
2. **`shoal doctor`** (unified preflight and live operational diagnostics).
3. **Unified Error Handling & OpenAPI 3.1 Specification** (single `ErrorEnvelope`, exported sentinels & `redfish.HTTPError`, swallowed-error/CLI/MCP fixes, zero-dependency schema generation, committed `docs/openapi.json`, and `repoaudit` parity enforcement).

---

## Design Invariants Checklist

Every track must uphold Shoal's existing hard invariants:

- **Single `CGO_ENABLED=0` binary** across Linux, macOS, and Windows with **zero new Go third-party dependencies** (stdlib + existing `golang.org/x/crypto`, `golang.org/x/sys`, `modernc.org/sqlite`).
- **Full-surface parity** across HTTP JSON API (`/v1/*`), CLI (`internal/cli/` + `printUsage`), `shoal guide` / `primitives.Catalog()`, MCP (`POST /mcp` + `shoal mcp`), `docs/api.md`, `docs/primitives-kernel.md`, `README.md`, and `scripts/repoaudit`.
- **Zero secrets in SQLite, events, audit logs, HTTP responses, or trace spans** (use `internal/common/redact` and opaque `secret_ref` handles; secret blobs stay RAM-only or in `secrets.Backend`).
- **Hardware safety:** preserve `flash_lock`, `hold_state=rescue`, `maintenance_mode` gates, active device leases, and `allow_credential_mutation` capability ceilings.
- **No prose comments or `//nolint` in `.go` files** (only `// SPDX-License-Identifier: AGPL-3.0-or-later` and standard Go compiler directives).
- **Windows CI hygiene:** no `:` or illegal filename characters in fixtures; close handles and cancel jobs before `httptest.Server.Close()` / `t.TempDir()` cleanup.

---

## Track 1: BMC TLS Certificate & Password Rotation (+ Emergency Bulk Rotation)

### 1.1 Vendor-Behavior-as-Data Extension (`CertificateConfig`)

Extend `Profile` in `internal/common/redfish/profiles/types.go` with declarative `CertificateConfig` so vendor Redfish `CertificateService` quirks stay in JSON data rather than Go branches:

```go
type Profile struct {
	Schema        string                    `json:"$schema,omitempty"`
	SchemaVersion int                       `json:"schema_version"`
	ID            string                    `json:"id"`
	Version       string                    `json:"version"`
	Priority      int                       `json:"priority"`
	VendorHint    string                    `json:"vendor_hint,omitempty"`
	Description   string                    `json:"description,omitempty"`
	Match         MatchRules                `json:"match,omitzero"`
	Boot          BootConfig                `json:"boot,omitzero"`
	SOL           SOLConfig                 `json:"sol,omitzero"`
	Screenshot    ScreenshotConfig          `json:"screenshot,omitzero"`
	SecureBoot    SecureBootConfig          `json:"secure_boot,omitzero"`
	Certificate   CertificateConfig         `json:"certificate,omitzero"`
	BIOSProfiles  map[string]map[string]any `json:"bios_profiles,omitempty"`
	Sanitize      SanitizeConfig            `json:"sanitize,omitzero"`
}

type CertificateConfig struct {
	CertificateServicePaths  []string `json:"certificate_service_paths,omitempty"`
	HTTPSCertCollectionPaths []string `json:"https_cert_collection_paths,omitempty"`
	GenerateCSRAction        string   `json:"generate_csr_action,omitempty"`
	ReplaceCertificateAction string   `json:"replace_certificate_action,omitempty"`
	CertTypes                []string `json:"cert_types,omitempty"`
	RequiresBMCReset         bool     `json:"requires_bmc_reset,omitempty"`
	RestartGraceSeconds      int      `json:"restart_grace_seconds,omitempty"`
}
```

Populate builtin profiles under `internal/common/redfish/profiles/builtins/`:
- `generic-redfish.json`: `/redfish/v1/CertificateService`, `CertificateService.GenerateCSR`, `CertificateService.ReplaceCertificate`, `/redfish/v1/Managers/{manager}/NetworkProtocol/HTTPS/Certificates`.
- `dell-idrac.json`: iDRAC HTTPS cert collection + `requires_bmc_reset` / grace window where firmware requires web server restart.
- `hpe-ilo.json`: iLO HTTPS certificate paths and CSR/replace action overrides.
- `supermicro.json`: Supermicro `CertificateService` / manager cert collection paths and `CertificateType` (`PEM`).
- `openbmc.json`: OpenBMC `/redfish/v1/Managers/bmc/NetworkProtocol/HTTPS/Certificates`.

### 1.2 Single-Device BMC TLS Certificate Primitives (`redfish.cert.*`)

Follow the exact leased-job pattern used by `redfish.rotate-password` and `redfish.push-firmware` (`internal/api/primitives.go`):

| Primitive | HTTP Endpoint | CLI | Purpose & Safety |
|---|---|---|---|
| `redfish.cert.inspect` | `GET /v1/agent/jobs/{id}/redfish/cert` | `shoal redfish cert inspect -job <id>` | Queries Redfish `CertificateService` collection AND performs a live TLS handshake via `internal/common/tlsutil`. Returns `subject`, `sans`, `issuer`, `sha256_fingerprint`, `not_before`, `not_after`, `days_remaining`, `chain_valid`, `self_signed`, and `certificate_uri`. Read-only; no mutation cap required. |
| `redfish.cert.csr` | `POST /v1/agent/jobs/{id}/redfish/cert/csr` | `shoal redfish cert csr -job <id> ...` | Calls Redfish `GenerateCSR` (keeping private keys strictly inside the BMC). Accepts `common_name`, `alternative_names`, `organization`, `country`, `key_pair_algorithm`, `key_bit_length`. Returns `csr_pem` and `certificate_collection_uri`. Requires `allow_credential_mutation` + `PermDeviceAuthWrite`. |
| `redfish.cert.install` | `POST /v1/agent/jobs/{id}/redfish/cert/install` | `shoal redfish cert install -job <id> ...` | Installs signed PEM cert (via `cert_pem` or `cert_blob_id`, plus optional `chain_pem` and RAM-only `private_key_secret_blob` for BMCs without `GenerateCSR`). Calls `ReplaceCertificate` (or `POST` collection fallback). Engages `flash_lock` when `requires_bmc_reset` is true, waits for HTTPS readiness (`wait_ready_timeout`), and executes a post-install TLS probe verifying the new SHA-256 fingerprint before clearing `flash_lock`. Requires `allow_credential_mutation` + `PermDeviceAuthWrite`. |

#### Optional External CA Signer Hook (`SHOAL_CERT_SIGNER_CMD`)
Mirror the exec-plugin contract in `internal/common/secrets/exec.go` (zero ACME/PKI Go dependencies; compatible with `step ca`, HashiCorp Vault PKI, CFSSL, and ADCS wrappers):

- **Env vars:**
  - `SHOAL_CERT_SIGNER_CMD` — command + args parsed via `secrets.ParseExecCommand`-style tokenizer (no shell invocation).
  - `SHOAL_CERT_SIGNER_TIMEOUT` — default `30s`.
- **Stdin JSON:** `{"device_id":"...","bmc_ip":"...","vendor":"...","csr_pem":"...","sans":["..."],"profile":"default"}`
- **Stdout JSON:** `{"cert_pem":"...","chain_pem":"..."}`
- **Non-zero exit:** redacted stderr snippet surfaced as `ErrHardware` / signer error (never logs key material or bearer tokens).

### 1.3 Hardened Two-Phase Single-Device Password Rotation

Extend `Kernel.RedfishRotatePassword` (`internal/primitives/kernel.go:1747`) to eliminate lockout windows on crash or partial failure:

1. **Validate & resolve target:** check `j.AllowCredentialMutation`, `k.secrets != nil`, `secrets.ValidateRef(credRef)`, and mutually exclusive `generate` / `from_secret_blob`.
2. **Stage recovery credential BEFORE patching BMC:**
   - Generate or load `newPass`.
   - Write candidate credential to a temporary recovery ref: `<credRef>.pending.<run_id>` (or `<newRef>.pending.<run_id>` when splitting a shared ref).
   - If staging fails, abort immediately — BMC is untouched.
3. **Patch BMC account:** call `PATCH` on resolved `accountURI` with `If-Match: <etag>` when provided.
4. **Verify login (`verify_login`, default `true`):** open a fresh Redfish client authenticated with `(targetUser, newPass)` and hit `/redfish/v1/` (or `SessionService` when auth is required) to prove the BMC accepted the new password before committing.
5. **Commit & invalidate cache:**
   - Persist final credential via `k.secrets.Put(ctx, finalRef, cred)`.
   - If `finalRef != credRef` (shared-ref split), atomically update `DeviceIdentity.CredentialRef` in `shoal.db`.
   - If `k.secrets` implements `secrets.Invalidator`, call `Invalidate(credRef)` (and `Invalidate(finalRef)`) so `secrets.Cached` immediately drops stale/breached passwords.
   - Delete `<finalRef>.pending.<run_id>`.
6. **Record non-secret metadata:** append `redfish.password_rotated` event (no password values) and update device labels/metadata (`credential_compromised` cleared, `last_password_rotated_at` updated).

### 1.4 Bulk Rotation Engine & Emergency Breach Response (`/v1/security/rotations`)

#### Threat Model: Credential / DB Breach Scenario
When a secrets store, backup, or shared BMC credential leaks:
1. An attacker may hold current BMC passwords — often **shared** across a rack or fleet via one `credential_ref`.
2. Some BMCs will be powered off, unreachable, or mid-firmware-flash (`flash_lock` / active job lease).
3. Overwriting a shared `credential_ref` in place after rotating node 1 **breaks authentication to nodes 2..N** mid-wave.

#### Shared `credential_ref` Splitting (Critical Invariant)
- During pre-flight, group all targeted devices by `DeviceIdentity.CredentialRef`.
- **`split_shared_refs: true` (default for `mode: "emergency"`, opt-in for `mode: "canary"`):**
  - Every device sharing a ref receives a fresh, unique ref (`bmc-<device_id>`, or configurable `ref_template`) with its own cryptographically generated password.
  - Each device's `CredentialRef` in `shoal.db` switches atomically only after its individual two-phase BMC `PATCH` + `verify_login` + `secrets.Put` succeeds.
  - The breached shared ref is flagged `retired_pending` and only deleted/rotated after **zero** devices still point to it (or explicitly purged with `force_retire_old_ref: true` after review).
- **`split_shared_refs: false` with `from_secret_blob`:**
  - Stages a new versioned ref (`<ref>-v<N>`), patches all targeted devices against the staged ref, switches `DeviceIdentity.CredentialRef` together only for succeeded devices, and leaves failed/offline devices on the old ref flagged `credential_compromised=true`.

#### Execution Modes

| Mode | Use Case | Defaults | Behavior on Failure / Offline |
|---|---|---|---|
| `canary` | Routine scheduled password/cert rotation | `canary_count: 1`, `max_concurrency: 8`, `max_failures: 1` | Runs canary subset first; halts/pauses wave if canary fails or `max_failures` is reached. |
| `emergency` | Suspected DB / vault / credential breach | `max_concurrency: 16` (max `32`), `split_shared_refs: true`, `max_failures: 0` (unlimited) | **Best-effort, non-halting.** Rotates every reachable unleased BMC immediately. Unreachable/offline BMCs are marked `skipped_offline` and tagged with device label `credential_compromised=true`. Busy/locked BMCs are marked `deferred_busy`. Retry is **explicit only** via `POST /v1/security/rotations/{id}/retry` (no background auto-retry loop). |

Optional **Breach Containment Bundle** (explicitly opt-in flags on `mode: "emergency"` — never implicit):
- `revoke_api_keys_before: <RFC3339>` — list/optionally revoke Shoal API keys created before breach timestamp via `auth.Store`.
- `emit_rekey_reminder: true` — emits high-severity event & checklist item reminding operators to run `shoal secrets rekey` and rotate `SHOAL_API_TOKEN` / `SHOAL_RECEIPT_SIGNING_KEY` (which remain outside SQLite).
- `export_audit_since: <RFC3339>` — links audit query filter in the run summary.

#### SQLite Persistence (`shoal.db` Migration v2)
Currently `shoal.db` is at `user_version = 1` (`internal/common/sqlite/schema.go`). Add migration `version: 2`:

```sql
CREATE TABLE rotation_runs (
	id TEXT PRIMARY KEY,
	kind TEXT NOT NULL,
	mode TEXT NOT NULL,
	state TEXT NOT NULL,
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL,
	data_json TEXT NOT NULL
);
CREATE INDEX rotation_runs_state_created ON rotation_runs(state, created_at DESC, id DESC);
CREATE INDEX rotation_runs_created_id ON rotation_runs(created_at DESC, id DESC);

CREATE TABLE rotation_items (
	run_id TEXT NOT NULL,
	device_id TEXT NOT NULL,
	state TEXT NOT NULL,
	attempt_count INTEGER NOT NULL DEFAULT 0,
	updated_at TEXT NOT NULL,
	data_json TEXT NOT NULL,
	PRIMARY KEY (run_id, device_id),
	FOREIGN KEY (run_id) REFERENCES rotation_runs(id) ON DELETE CASCADE
);
CREATE INDEX rotation_items_run_state ON rotation_items(run_id, state);
```

- Item states: `pending`, `leased`, `staging`, `mutating`, `verifying`, `succeeded`, `failed`, `skipped_offline`, `deferred_busy`, `cancelled`.
- Run states: `pending`, `canary_running`, `running`, `paused`, `completed`, `completed_with_failures`, `failed`, `cancelled`.
- `data_json` holds only non-secret fields (`old_credential_ref`, `new_credential_ref`, `old_cert_fp`, `new_cert_fp`, `error`, `error_code`, `retryable`, `last_attempt_at`, `verify_login_ok`).
- Standard `error_code` values make retry decisions explicit for operators and agents: `bmc_unreachable` (`retryable: true`), `lease_conflict` (`retryable: true`), `flash_lock_active` (`retryable: true`), `auth_failed` (`retryable: false` until credentials are corrected), and `redfish_error` (`retryable` set from HTTP status: `5xx`/`429` retryable, `4xx` non-retryable).

#### Startup Crash Recovery (`ReconcileOrphans`)
Extend `Kernel.ReconcileOrphans` (`internal/primitives/kernel.go:495`):
- Scan `rotation_items` left in `staging`, `mutating`, or `verifying`.
- If `<newRef>.pending.<run_id>` exists in `secrets.Backend`:
  - `staging`: BMC was never patched — delete pending ref, reset item to `pending`.
  - `mutating` / `verifying`: probe BMC login with pending password, then old password:
    - Pending works → promote pending to `finalRef`, update `DeviceIdentity.CredentialRef`, invalidate cache, mark `succeeded`.
    - Old works → delete pending ref, mark `failed` (eligible for retry).
    - Neither works → keep pending ref intact for operator recovery, mark `failed` with explicit remediation message.

#### Full CRUD & Lifecycle HTTP API (`/v1/security/rotations*`)

| Method & Path | Purpose |
|---|---|
| `POST /v1/security/rotations` | Create & start rotation run (or preview with `dry_run: true`). Accepts `kind` (`password` \| `cert` \| `both`), `mode` (`canary` \| `emergency`), `device_ids` / `selector` labels, `split_shared_refs`, `ref_template`, `max_concurrency`, `canary_count`, `max_failures`, `verify_login`, `reason`, `idempotency_key`, and cert/password options. Returns shared-ref split plan on `dry_run: true`. |
| `GET /v1/security/rotations` | Cursor-paginated list of rotation runs (`state`, `kind`, `mode`, `limit`, `cursor`). |
| `GET /v1/security/rotations/{id}` | Run summary including aggregated item counts by state, `retryable_count`, `retry_hint` (explicitly naming `POST /v1/security/rotations/{id}/retry` when any item is retryable), and retired-ref readiness. |
| `GET /v1/security/rotations/{id}/items` | Cursor-paginated per-device status, attempt count, `error`, `error_code`, `retryable`, old/new ref names, and cert fingerprints (never secrets). |
| `POST /v1/security/rotations/{id}/pause` | Pause scheduling new items (lets in-flight items finish cleanly). |
| `POST /v1/security/rotations/{id}/resume` | Resume a paused run. |
| `POST /v1/security/rotations/{id}/cancel` | Cancel pending items; terminalize run once in-flight items finish. |
| `POST /v1/security/rotations/{id}/retry` | Retry `failed`, `skipped_offline`, and `deferred_busy` items (optional `device_ids` filter). |
| `DELETE /v1/security/rotations/{id}` | Delete a terminal run record (returns `409 Conflict` if active). |

#### RBAC, Audit & Safety Gates
- **Required permission:** `auth.PermDeviceAuthWrite` (`device:credentials:write`).
- **Required capability ceiling:** `auth.CapBMCAuthMutation` (`allow_credential_mutation`).
- **Device label scoping:** Check `principal.MatchesDevice(dev.Labels)` across **every** resolved target device before starting; fail closed with `403` reporting the out-of-scope count (never partially leak device IDs).
- **Read endpoints (`GET`):** `auth.PermDeviceAuthRead` (`device:credentials:read`) or `auth.PermAuditRead` for metadata-only inspection (no secret material ever returned).
- **Audit & events:** Record run creation, state transitions, item mutations, failures, and retries in `audit_log` and `eventlog`.
- **Lease & `flash_lock` safety:** Acquire a per-device kernel lease for each item; if a device is busy or holds `flash_lock`, mark `deferred_busy` rather than preempting an active firmware flash or OS install.

#### CLI, MCP & Lab Scenario
- **CLI:**
  - `shoal redfish cert inspect|csr|install -job <id> [...]`
  - `shoal rotate passwords|certs|list|get|items|pause|resume|cancel|retry|delete [...]`
  - Example emergency invocation:
    ```bash
    shoal rotate passwords --selector env=prod --mode emergency --dry-run -json
    shoal rotate passwords --selector env=prod --mode emergency --split-shared-refs \
      --max-concurrency 16 --reason "incident-2026-12-30-db-leak"
    shoal rotate retry <run_id>
    ```
- **MCP:**
  - Curated tool `bmc_rotate` (actions: `cert_inspect`, `cert_csr`, `cert_install`, `run_create`, `run_get`, `run_retry`, `run_cancel`).
  - Resource `shoal://security/rotations/{id}`.
- **KVM Lab (`lab/ansible/playbooks/rotation-test.yml`):**
  - Single-device cert inspect → CSR → sign via local test CA script (`SHOAL_CERT_SIGNER_CMD`) → install → verify fingerprint via `tlsutil`.
  - Emergency bulk password rotation across multiple KVM `sushy-tools` BMCs sharing one initial `credential_ref`, with one BMC intentionally stopped: verify shared ref splits cleanly, reachable BMCs rotate and authenticate with new unique creds, stopped BMC is marked `skipped_offline` + `credential_compromised=true`, restart stopped BMC, call `retry`, confirm all succeed and old shared ref has 0 dependents.

---

## Track 2: `shoal doctor` (Preflight & Live Operational Diagnostics)

### 2.1 Architecture (`internal/doctor/`)

Create a pure-Go diagnostics package `internal/doctor/` runnable both **locally** (inspecting files/config/DB without a running server) and **in-server** (adding live kernel/poller/lease state behind `GET /v1/admin/doctor`):

```go
type Status string

const (
	StatusPass Status = "pass"
	StatusWarn Status = "warn"
	StatusFail Status = "fail"
	StatusSkip Status = "skip"
)

type CheckResult struct {
	ID          string         `json:"id"`
	Category    string         `json:"category"`
	Status      Status         `json:"status"`
	Summary     string         `json:"summary"`
	Details     map[string]any `json:"details,omitempty"`
	Remediation string         `json:"remediation,omitempty"`
	DurationMS  int64          `json:"duration_ms"`
}

type Report struct {
	Status    Status         `json:"status"`
	Mode      string         `json:"mode"`
	Version   string         `json:"version,omitempty"`
	CheckedAt time.Time      `json:"checked_at"`
	Counts    map[string]int `json:"counts"`
	Checks    []CheckResult  `json:"checks"`
}
```

Roll-up status: `fail` if any check is `fail`; else `warn` if any check is `warn`; else `pass`.

### 2.2 Check Catalog

| Category | Check ID | What It Checks |
|---|---|---|
| `config` | `iso_base_url` | `SHOAL_ISO_BASE_URL` parses, is non-empty, warns on loopback-only URL (`127.0.0.1`/`localhost`) when BMCs must fetch ISOs over the network. |
| `config` | `data_dir_perms` | `SHOAL_DATA_DIR` exists, is writable, and reports permissions (warns if world-readable/writable). |
| `config` | `backup_dir` | `SHOAL_BACKUP_DIR` (when configured) resolves cleanly and is writable. |
| `config` | `storage_profile` | Validates `SHOAL_STORAGE_PROFILE` (`default` \| `switch`) invariants. |
| `config` | `pprof_guard` | Warns/fails if `SHOAL_PPROF_ENABLED=true` while auth is disabled on non-loopback bind. |
| `storage` | `sqlite_shoal_db` | Opens `shoal.db` read-only, runs `PRAGMA quick_check`, verifies `user_version` matches compiled schema, checks WAL size threshold. |
| `storage` | `sqlite_telemetry_db` | Same for `telemetry.db` (skipped in `switch` in-memory mode). |
| `storage` | `disk_headroom` | Checks free disk bytes vs `blobstore` reserve threshold (warns `<20%` or `<2 GiB`, fails below reserve). |
| `security` | `auth_mode` | Warns when running without `SHOAL_API_TOKEN`, API keys, or OIDC. |
| `security` | `secrets_backend` | Verifies configured `secrets.Backend` responds (no secret values printed) and `encrypted_file` permissions are `0600`. |
| `security` | `receipt_signing_key` | Checks `SHOAL_RECEIPT_SIGNING_KEY` validity; warns if unset (`receipt_signing_disabled`). |
| `security` | `server_tls_cert` | Parses server TLS cert/key if configured; warns `<30d` to expiry, fails `<7d` or expired. |
| `security` | `trust_bundles` | Validates stored trust bundles and checks CRL / QE Identity expiry freshness. |
| `media` | `live_image` | Local mode: verifies `SHOAL_LIVE_IMAGE_DIR` manifest/kernel/initrd/ISO hashes. Switch pass-through URL: HTTP `HEAD` verifying `200` + `Accept-Ranges: bytes`. |
| `runtime` | `drain_state` | Reports `/readyz` draining state and active job count. |
| `runtime` | `cleanup_pending` | Counts devices with `cleanup_pending=true` and orphaned active jobs. |
| `runtime` | `compromised_creds` | Counts devices labeled `credential_compromised=true` (ties directly into Track 1!). |
| `runtime` | `poller_freshness` | Warns if background Redfish poller has not completed a cycle within `3×` poll interval. |
| `runtime` | `store_validation` | Reports any schema/validation errors in local vendor profiles, scripts, or bundles. |
| `network` | `vrf_interfaces` | On Linux when `SHOAL_VRF_*` is configured, verifies each named VRF netdevice exists. |
| `network` | `bmc_probes` | **Opt-in (`--probe-bmcs` / `?probe_bmcs=true`)**, bounded concurrency & timeout: probes Redfish root reachability and live BMC TLS cert expiry (`<30d` warn, `<7d`/expired fail, self-signed warn). |

### 2.3 Surface Parity

- **HTTP API:** `GET /v1/admin/doctor?category=<csv>&probe_bmcs=true`
  - **RBAC:** Reuses existing permissions — `auth.PermObserveRead` for read-only non-probing checks, plus `auth.PermObservePoll` when `probe_bmcs=true`. No new permission constant is added.
  - Never returns secret values, passwords, tokens, or raw key material.
- **CLI:**
  ```bash
  shoal doctor [--local] [--category config,storage,security,media,runtime,network] [--probe-bmcs] [--strict] [-json]
  ```
  - Exit codes: `0` (`pass`, or `warn` without `--strict`), `1` (`fail`), `2` (`warn` when `--strict` is set).
  - Supports running automatically against the configured server URL, falling back to `--local` when explicitly requested (e.g., before starting `shoal serve`).
- **MCP:** Curated tool `doctor_check` (accepts optional `categories`, `probe_bmcs`).
- **`shoal guide` & Docs:** Update `internal/primitives/guide.go`, `internal/primitives/spec.go`, `docs/api.md`, `docs/primitives-kernel.md`, `README.md`.

---

## Track 3: Unified Error Handling & OpenAPI 3.1 Specification

### 3.0 Unified Error Handling & Propagation

Ship error-handling cleanup directly alongside OpenAPI 3.1 so the published `ErrorEnvelope` schema matches every endpoint from day one:

- **Single HTTP `ErrorEnvelope` & mapper (`internal/api/errors.go`):**
  - Define `ErrorEnvelope` with `code`, `error`, `retryable`, `trace_id`, `details`, and `hint`.
  - Replace the 6 separate mappers (`writePrimitiveErr`, `writeBundleErr`, `writeVendorErr`, `writeAuthErr`, `writeScriptErr`, plus inline switches in `security_handlers.go` and `credentials.go`) with one centralized `writeAPIError(w, r, log, err)`.
  - Ensure all 62 `writeJSON` error sites that currently omit `"code"` emit a full `ErrorEnvelope`, and convert `internal/api/boot_handlers.go:86` from plain-text `http.Error` to JSON.
  - Sanitize HTTP `500` responses (`"internal server error"` + correlated `trace_id`, logging redacted raw error server-side) and pass `502` upstream errors through `internal/common/redact`.
- **Exported sentinels & structured Redfish error:**
  - Export `sqlite.ErrInvalidCursor` (eliminating all 6 `strings.Contains(err.Error(), "cursor")` sites across `audit_handlers.go:63`, `devices.go:131`, `directory.go:90`, `primitives.go:323`, and `security_handlers.go:307,397`).
  - Export a shared `ErrNotConfigured` sentinel (eliminating `internal/api/errors.go:40`).
  - Export `redfish.HTTPError` from `internal/common/redfish/rfclient.go:195-211`, parse Redfish `@Message.ExtendedInfo` (`MessageId`, `Message`, `Resolution`), and expose `Retryable() bool` (`5xx`/`429` retryable, `4xx` non-retryable).
  - Wrap `console.expect` timeouts in `internal/primitives/script/runner.go:649` with `primitives.ErrTimeout`.
- **Eliminate silent swallows (`_ =`):**
  - Return the error from `k.secrets.Put(...)` at `internal/primitives/kernel.go:841`.
  - Log structured warnings and increment a low-cardinality Prometheus counter when best-effort `persistJobLocked`, `events.Append`, `guidance` feedback save (`guidance/store.go:148,336`), or async `script/runner.go` plan/checkpoint/cancel calls (`runner.go:97,126-199`) fail.
- **CLI & MCP alignment:**
  - Add a shared `writeCLIError` helper using `json.Marshal` (fixing unescaped `%s` JSON formatting at `internal/cli/primitives_cmd.go:197` and standardizing stderr JSON across non-`primClient` commands).
  - Map HTTP `429 Too Many Requests` (`admission_limited`) to explicit CLI exit code `7` in `mapStatusToExitCode`.
  - Fix `internal/api/mcp.go:305-315` so `audit.DecisionDeny` is only recorded on auth/policy denials (keeping operational tool errors as `audit.DecisionAllow` with non-200 status), and include `retryable` + `details` in MCP tool error JSON.

### 3.1 Zero-Dependency Architecture

Build a pure-Go OpenAPI 3.1.0 generator inside `internal/api/` with zero external libraries:

- **`internal/api/openapi_schema.go`:** Pure-Go `reflect` JSON Schema builder producing OpenAPI **3.1.0** (`"openapi": "3.1.0"`):
  - Maps Go primitives to JSON Schema types (`string`, `integer`, `number`, `boolean`, `array`, `object`).
  - Handles `json:"name,omitempty"` / `omitzero` / `json:"-"` tags accurately, adding non-optional fields to `required`.
  - Maps `time.Time` → `{"type":"string","format":"date-time"}`, `map[string]T` → `additionalProperties`, slices → `items`, pointers → `["<type>","null"]`.
  - Deduplicates named structs into `#/components/schemas/<Pkg>_<Type>` (handling recursive structs via a visited-type guard).
- **`internal/api/openapi_spec.go`:** Declarative `[]OperationSpec` catalog describing every HTTP route:
  - `Method`, `Path`, `OperationID`, `Summary`, `Tags`, `PathParams`, `QueryParams`, `RequestType`, `ResponseType`, `StatusCode`, `ErrorCodes`, `Permission`, `Capability`, `Primitive`, `Actionless`.
  - Emits vendor extensions `x-shoal-permission`, `x-shoal-capability`, and `x-shoal-primitive` directly from `auth` constants and `primitives.Catalog()`.
  - Standard reusable components: `ErrorEnvelope`, `PageMeta` (`next_cursor`, `limit`), and `BearerAuth` (`type: http, scheme: bearer`).
- **`internal/api/openapi.go`:**
  - Builds and caches the deterministic, key-sorted JSON document once per process (`sync.Once`), computes a weak `ETag` (SHA-256 prefix), and serves `GET /v1/openapi.json` with `Content-Type: application/openapi+json; charset=utf-8` and `If-None-Match` `304` handling.
  - Auth policy: matches `GET /v1/guide` and `GET /v1/primitives` (requires valid auth token when auth is active, with no extra permission beyond authentication).
  - Includes a self-validator `ValidateOpenAPI(doc []byte) error` checking `openapi == "3.1.0"`, unique `operationId`, non-empty `summary`/`tags`, valid `$ref` targets, matching `{param}` path parameters, and `requestBody` presence on mutating endpoints.

### 3.2 CLI Surface

```bash
shoal openapi export [-out openapi.json]
shoal openapi validate
```

Both subcommands run **offline** directly against `api.BuildOpenAPISpec()` (no running server required), making CI checks and SDK generation (`oapi-codegen`, `openapi-typescript`, Terraform/OpenTofu provider codegen) effortless.

Commit the deterministic generated file at **`docs/openapi.json`** so external repos can reference it directly from GitHub (`raw.githubusercontent.com/mattcburns/shoal/master/docs/openapi.json`). Enforce zero drift in CI via `shoal openapi validate` + a unit test comparing `api.BuildOpenAPISpec()` byte-for-byte against `docs/openapi.json`.

### 3.3 `scripts/repoaudit` Hard Parity Gate

Extend `scripts/repoaudit/parity.go` (or add `scripts/repoaudit/openapi_parity.go`) plus `internal/api/openapi_test.go` so routes and specs can never drift:

1. **1:1 Route Coverage:** Every route registered in `internal/api/*.go` under `/v1/*` (plus explicitly documented `/healthz`, `/readyz`, `/metrics`) must have a matching `METHOD /path` in `openapi_spec.go`, and no stale paths may remain in the spec.
2. **Path Parameters:** Every `{param}` in a route path must exist in `parameters` with `in: "path"` and `required: true`.
3. **Mutating Request Bodies:** Every `POST`, `PUT`, and `PATCH` route must declare a `requestBody` schema unless explicitly marked `Actionless: true` (e.g., `/drain`, `/pause`, `/resume`, `/cancel`, `/retry`).
4. **Dangling `$ref`s:** Every `$ref` matching `#/components/schemas/<Name>` must resolve.
5. **Metadata Completeness:** Unique `operationId`, non-empty `summary`, at least one `tag`, and at least one `2xx` response plus standard error responses (`400`/`401`/`403`/`404` as applicable).
6. **Zero-Diff Committed Artifact:** `internal/api/openapi_test.go` asserts `docs/openapi.json` matches `api.BuildOpenAPISpec()` byte-for-byte (update with `shoal openapi export -out docs/openapi.json`).
7. **Error-Handling Hygiene:** Ban `strings.Contains(err.Error(), ...)` in production code and ban raw `writeJSON` error responses missing `"code"` inside `internal/api/`.

---

## Phased Rollout & Verification Matrix

| Phase | Scope | Key Files / Packages | Verification & Lab Gate |
|---|---|---|---|
| **Phase 1: Unified Error Handling & OpenAPI 3.1** | `ErrorEnvelope` + `writeAPIError`, `sqlite.ErrInvalidCursor`, `ErrNotConfigured`, `redfish.HTTPError`, swallowed-error/CLI/MCP fixes, `reflect` JSON Schema builder, `OperationSpec` registry, `GET /v1/openapi.json`, `shoal openapi export\|validate`, committed `docs/openapi.json`, `repoaudit` + CI zero-diff gate | `internal/api/errors.go`, `internal/common/redfish/rfclient.go`, `internal/common/sqlite/`, `internal/primitives/`, `internal/cli/`, `internal/api/mcp.go`, `internal/api/openapi*.go`, `internal/cli/openapi_cmd.go`, `docs/openapi.json`, `scripts/repoaudit/parity.go` | Full unit + HTTP + CLI + MCP tests; `repoaudit` enforces 1:1 route coverage & error-handling rules; CI verifies `docs/openapi.json` matches generator output byte-for-byte. |
| **Phase 2: `shoal doctor`** | `internal/doctor/`, `GET /v1/admin/doctor`, `shoal doctor`, MCP `doctor_check`, `shoal guide` & docs | `internal/doctor/`, `internal/api/doctor.go`, `internal/cli/doctor_cmd.go`, `internal/api/mcp_tools.go` | Unit/HTTP/CLI/MCP tests covering pass/warn/fail/`--strict` exit codes and `--local` mode; live run in KVM lab (`smoke-test.yml`). |
| **Phase 3: Single-Device PKI & Two-Phase Password Rotation** | `CertificateConfig` in `vendor_profile.v1.json`, `redfish.cert.inspect\|csr\|install`, `SHOAL_CERT_SIGNER_CMD`, two-phase `.pending.<run_id>` password rotation + `verify_login` + cache invalidation | `internal/common/redfish/profiles/`, `internal/common/redfish/cert.go`, `internal/primitives/kernel.go`, `internal/api/primitives.go`, `internal/cli/primitives_cmd.go` | Contract tests for Dell/HPE/Supermicro/OpenBMC/generic cert flows, exec signer tests, crash-recovery tests for partial password rotation, zero secret-leak assertions. |
| **Phase 4: Bulk Rotation Engine & Breach Mode** | SQLite `shoal.db` v2 migration (`rotation_runs`, `rotation_items`), shared `credential_ref` splitting, `canary` + `emergency` modes, `ReconcileOrphans` recovery, `/v1/security/rotations*`, `shoal rotate`, MCP `bmc_rotate`, `rotation-test.yml` | `internal/common/sqlite/schema.go`, `internal/primitives/rotation.go`, `internal/api/rotation_handlers.go`, `internal/cli/rotate_cmd.go`, `lab/ansible/playbooks/rotation-test.yml` | Full RBAC/scope-fail-closed tests, offline retry & `flash_lock` deferral tests, live `rotation-test.yml` against multiple KVM `sushy-tools` BMCs (incl. 1 stopped BMC). |

### Standard Verification Commands (Every Phase)

```bash
go run ./scripts/repoaudit
golangci-lint fmt --diff
golangci-lint run ./...
go run golang.org/x/tools/cmd/deadcode@latest -test ./...
govulncheck ./...
go mod tidy -diff
go vet ./...
go test -shuffle=on -count=1 ./...
CGO_ENABLED=1 go test -race -shuffle=on -count=1 ./...
CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build ./...
```

---

## Resolved Decisions

1. **`shoal doctor` RBAC permission:** Reuse existing `auth.PermObserveRead` (+ `auth.PermObservePoll` when `probe_bmcs=true`). No new permission constant.
2. **Explicit retry on `emergency` rotations:** Retry is strictly explicit via `POST /v1/security/rotations/{id}/retry` (no background auto-retry loop). Every failed/offline/busy item returns structured `error`, `error_code`, and `retryable`, and the run summary returns `retryable_count` and `retry_hint` so operators and agents always know to retry.
3. **Committed `docs/openapi.json`:** Generate and commit `docs/openapi.json` via `shoal openapi export -out docs/openapi.json`, with CI checking byte-for-byte parity against `api.BuildOpenAPISpec()` so external repos can reference it directly.
4. **Error-handling conventions:** Map HTTP `429` (`admission_limited`) to CLI exit code `7`; keep non-auth/non-policy MCP tool errors as `audit.DecisionAllow` with non-200 status (reserving `audit.DecisionDeny` for auth/policy denials); sanitize HTTP `500` responses with a correlated `trace_id`; run `502` upstream errors through `redact`.
