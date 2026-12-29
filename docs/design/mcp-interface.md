# Design: Streamable HTTP MCP Interface (`/mcp`) for Remote AI Agents

**Status:** Implemented  
**Related:** [../primitives-kernel.md](../primitives-kernel.md), [../api.md](../api.md), [primitives-foundation-and-playbooks.md](./primitives-foundation-and-playbooks.md)  
**Scope:** Exposing a pure-Go, zero-dependency **Model Context Protocol (MCP) Streamable HTTP** endpoint (`POST /mcp`) directly on `shoal serve` so remote, hosted, or sandboxed AI agents can operate bare-metal servers without installing the `shoal` CLI or writing custom REST glue.

---

## 1. Three Interfaces, One Kernel

Shoal keeps the **Primitives Kernel** (`internal/primitives`) as the single source of truth behind three thin surfaces:

| Surface | Best Audience | Why |
|---|---|---|
| **HTTP JSON API (`/v1/*`)** | CI/CD, Ansible, CMDBs, Go/Python services | Canonical REST/JSON contract |
| **CLI (`shoal <group> <verb>`)** | Humans & local coding agents with bash (Claude Code, Gemini CLI, Codex) | Zero upfront context token cost; pipes/files; deterministic exit codes |
| **Streamable HTTP MCP (`/mcp`)** | **Remote / hosted / sandboxed AI agents** (IDE agents, web agents, ADK / LangGraph / Bedrock / enterprise MCP clients) | Standard network tool protocol; zero client binary install; native tool/resource discovery over HTTPS + Bearer token |

---

## 2. Transport & Protocol (Pure-Go Stdlib, Zero New `go.mod` Deps)

MCP **Streamable HTTP** (the current standard replacing deprecated SSE-only transport) is plain **JSON-RPC 2.0 over HTTP `POST /mcp`**:

- **Mounted directly on `shoal serve`** behind existing `withAPIAuth` (scoped API keys, OIDC/JWT Bearer tokens, or bootstrap `SHOAL_API_TOKEN`) — no separate sidecar or proxy daemon.
- **Stateless-friendly by default:** Every `POST /mcp` carries a JSON-RPC 2.0 request and returns `application/json` (or `202 Accepted` for notifications). Optional `Mcp-Session-Id` header supported for clients that track sessions.
- **Supported JSON-RPC methods:**
  - `initialize` / `notifications/initialized` / `ping`
  - `tools/list` / `tools/call`
  - `resources/list` / `resources/templates/list` / `resources/read`
- **Optional local stdio bridge (`shoal mcp -api http://...`):** A ~50 LOC stdin/stdout line reader that forwards JSON-RPC frames to `POST /mcp` for desktop MCP clients that only speak stdio.

---

## 3. Curated Tool Surface (Avoiding Schema Bloat)

Naive 1:1 REST-to-MCP generation dumps 40+ tool schemas into every prompt, burning context tokens and degrading model tool selection. Instead, `/mcp` exposes a **tight, high-leverage 25-tool surface** backed directly by the Kernel and Script Runner:

### Fleet & Scripts (Fast Path)
1. `whoami` — Return the authenticated caller's principal ID, effective roles, device label scopes, permissions, and capability ceilings.
2. `device_list` — List known servers filtered by the caller's `device_selector` (`id`, `vendor`, `model`, `labels`, `lifecycle_state`, `maintenance_mode`, `cleanup_pending`) with `limit`/`cursor` pagination.
3. `device_set_state` — Update resting state (`enroll|manageable|available|active|rescue`) or toggle `maintenance_mode`.
4. `script_list` — List available Layer 0/1/2 operator scripts (supports `tag` or `match_job`).
5. `script_run` — Execute a validated operator script (supports `params`, `on_error: "pause"|"cleanup_and_fail"`, `dry_run`, `async`).

### Safety Lease & Reactive Events
6. `job_start` — Acquire an exclusive device lease, probe Redfish fingerprint, and return Turn-0 `matched_guidance` (supports `allow_disruptive`, `allow_destructive`, `allow_credential_mutation`, `allow_sanitize`, `allow_trust_write`).
7. `job_status` — Inspect job state, `PlanLedger`, assertions, `receipt`, and `latest_seq`.
8. `job_complete` — Enforce `oob.bmc_hygiene`, emit `VerificationReceipt`, tear down ephemeral mounts/secrets, release lease.
9. `job_cancel` — Abort job, run best-effort BMC cleanup (respecting `flash_lock`), release lease.
10. `events_wait` — Block until matching causal events arrive (`media.first_byte_read`, `guest.ready`, `bmc.sel_entry`, etc.) or return incremental events since `after_seq`.

### Out-of-Band BMC, Media & Interactive Guest
11. `redfish_map` — Fast Redfish topology discovery (`Systems`, `Managers`, `VirtualMedia`, `AllowableValues`).
12. `redfish_request` — Brokered `GET`/`POST`/`PATCH`/`DELETE` on the leased BMC (auto-`ETag`, `flash_lock`, secret redaction).
13. `redfish_push_firmware` — Stream a cached firmware blob directly to `UpdateService` `MultipartHttpPushUri`/`HttpPushUri`, engaging `flash_lock` and returning the Task URI.
13. `blob_stage` — Fetch a local/remote artifact (`blob.fetch`), pull an OCI container (`blob.pull-oci`), or expose a blob (`blob.expose`).
14. `media_manage` — Compose a zero-copy VirtualISO (`compose-iso`), insert VirtualMedia (`insert`), or eject (`eject`).
15. `console_screenshot` — Capture a BMC virtual KVM/POST screenshot into `blobstore` and return structured JSON metadata **plus** a native MCP `image` content block (`type: "image"`, base64 `data`, `mimeType`).
16. `guest_boot_live` — Boot `shoal-live` with zero-copy overlays and wait for `GUEST_READY` over SOL.
17. `guest_rpc` — Run `exec` (with optional air-gapped `container_tar` & `firmware_flash`), `stream_image`, `put_file`, or `get_file` inside `shoal-guestd`.
18. `verify` — Run `bmc_hygiene`, `redfish`, `inband`, or `boot_evidence` OOB proofs.

### Security, Attestation, Sanitization & Confidential Computing
19. `secure_boot` — Query or manage server OS Secure Boot state and keys via Redfish.
20. `attest_verify` — Run TPM 2.0 measured-boot attestation (and TCG event-log replay) against an attestation policy and HW Trust Bundle.
21. `sanitize` — Execute NIST SP 800-88 Clear/Purge sanitization and emit a durable Certificate of Sanitization.
22. `cc_manage` — Configure, probe, attest (forwarding optional `evidence` bundle), and verify AMD SEV-SNP, Intel TDX, PCIe TDISP, and NVIDIA CC environments.
23. `db_backup` — Online `VACUUM INTO` backup of `shoal.db` and durable `telemetry.db` into `dest_dir`.
24. `job_list` — List agent jobs with optional `device_id` filter and `limit`/`cursor` pagination.
25. `audit_query` — Query the append-only security audit log with filters and `limit`/`cursor` pagination.

### On-Demand MCP Resources (Zero Upfront Token Cost)
Read-only context is exposed as **MCP Resources** so remote agents fetch it only when needed:
- `shoal://guide` — Consolidated agent context guide from `GET /v1/guide` / `primitives.BuildGuide`.
- `shoal://scripts/{id}` — Full `script.json` + companion templates.
- `shoal://guidance/{id}` — Markdown hardware quirk or verified runbook.
- `shoal://vendors/{id}` — Declarative `vendor_profile.v1.json` definition and active layer provenance.
- `shoal://jobs/{id}/trace` — W3C distributed trace waterfall from the in-memory trace ring.
- `shoal://primitives/{name}` — Full primitive catalog spec from `primitives.Catalog()`.
- `shoal://trust-bundles/{id}` — Offline HW Trust Bundle JSON definition.
- `shoal://sanitization/{id}` — Durable NIST SP 800-88 Certificate of Sanitization.
- `shoal://attest/receipts/{id}` — Stored TPM 2.0 / Confidential Compute attestation receipt.

---

## 4. Safety, Long-Running Calls & Error Semantics

- **Zero-trust credentials:** MCP callers only pass `device_id`. Plaintext BMC passwords never cross `/mcp` in either direction.
- **All Kernel gates & RBAC enforced identically:** Exclusive `deviceLeases`, active-host `maintenance_mode`, `allow_disruptive` / `allow_destructive` / `allow_credential_mutation` / `allow_sanitize` / `allow_trust_write`, `flash_lock`, `SHOAL_ARTIFACT_ALLOWED_HOSTS`, per-tool and per-resource RBAC permission checks (including read/write split for `attest_verify`/`sanitize` and all 9 `resources/read` URIs), label-scoped `device_selector` / `AuthorizeJob` / `AuthorizeDevice` filtering (covering `job_status`, `script_list` `match_job`, `events_wait`, `blob_stage` `expose`, `attest_verify`, `sanitize`, and `shoal://jobs/{id}/trace`, `shoal://attest/receipts/{id}`, `shoal://sanitization/{id}`), capability ceilings, and append-only audit logging (with `device_id`, `job_id`, and `trace_id`, plus `resources/read` denials) apply uniformly because `/mcp` calls `primitives.Kernel`, `script.Runner`, and `server.recordAudit` directly.
- **Long-running operations:** Tool calls that block (`guest_boot_live`, `events_wait`, `script_run`) honor the HTTP request context timeout and return structured JSON results. For multi-minute waits, agents can poll with `events_wait` (e.g., 30–60s slices) to stay well under reverse-proxy timeouts.
- **Structured errors:** Kernel errors return MCP `CallToolResult{IsError: true}` with `{"code":"policy_blocked|lease_conflict|timeout|hardware_error|draining","error":"..."}` so agents can branch cleanly (e.g., pausing or requesting `maintenance_mode`).

---

## 5. Implementation Summary

- **`internal/api/mcp.go` + `internal/api/mcp_tools.go`:**
  - Pure-Go stdlib JSON-RPC 2.0 dispatcher + Streamable HTTP handler registered at `POST /mcp` (enabled by default whenever `Primitives` is enabled; opt out via `SHOAL_MCP_ENABLED=false`).
  - Reuses `Server.primitives`, `Server.scriptStore`, `Server.scriptRunner`, `Server.directory`, `buildGuideDocument`, and `withAPIAuth`.
- **`internal/cli/mcp_cmd.go`:**
  - `shoal mcp [-api <url>] [-token <tok>] [-timeout 5m]` stdio-to-HTTP bridge for local stdio-only MCP clients.
- **Tests (`internal/api/mcp_test.go`, `internal/cli/mcp_cmd_test.go`):**
  - Verifies `initialize`, `notifications/initialized`, `ping`, `tools/list`, `tools/call` (26 curated tools including `whoami`, `redfish_push_firmware`, `console_screenshot`, `secure_boot`, `attest_verify`, `sanitize`, `cc_manage`, `db_backup`, `job_list`, `audit_query`, and `policy_blocked` `isError` mapping), `resources/list`, `resources/templates/list`, `resources/read` (`shoal://guide`, `scripts`, `guidance`, `vendors`, `trace`, `primitives`, `trust-bundles`, `sanitization`, `attest/receipts`, `devices/{id}/inventory/{kind}`), Bearer/RBAC auth + audit logging, `SHOAL_MCP_ENABLED=false`, and the `shoal mcp` stdio bridge.
