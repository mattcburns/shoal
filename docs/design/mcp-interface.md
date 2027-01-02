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

Naive 1:1 REST-to-MCP generation dumps 40+ tool schemas into every prompt, burning context tokens and degrading model tool selection. Instead, `/mcp` exposes a **tight, high-leverage 23-tool surface** backed directly by the Kernel:

1. `whoami` — Return the authenticated caller's principal ID, effective roles, device label scopes, permissions, and capability ceilings.
2. `doctor_check` — Run operational diagnostics, or `action=backup` for an online SQLite backup.
3. `device_manage` — `list|get|upsert|delete|set_state|inventory|credentials_get|credentials_put|poll` for bare-metal servers without returning plaintext passwords.
4. `vendor_manage` — `list|get|schema|validate|match|put|delete` declarative vendor behavior profiles across Layer 0 builtin and Layer 2 local overlays.
5. `audit_query` — Query the append-only security audit log with filters and `limit`/`cursor` pagination.
6. `job_manage` — `list|start|status|complete|cancel` exclusive device leases (`intent` optional on start).
7. `events_wait` — Block until matching causal events arrive or return incremental events since `after_seq`.
8. `redfish_request` — Map Redfish topology, broker `GET`/`POST`/`PATCH`/`DELETE`, or wait on `task_uri`.
9. `redfish_power` — Leased host power action enforcing `flash_lock`, `maintenance_mode`, and `allow_disruptive`.
10. `redfish_boot_override` — Set or clear leased Redfish boot override.
11. `redfish_push_firmware` — Stream a cached firmware blob to UpdateService, engaging `flash_lock`.
12. `redfish_rotate_password` — Single-device BMC password rotation with versioned `credential_ref` and no plaintext secrets.
13. `redfish_cert` — Inspect, CSR, or install a BMC TLS certificate.
14. `blob_stage` — Fetch, put, expose, list, inspect ISO, or evict blobs.
15. `media_manage` — Compose, insert, or eject Virtual Media.
16. `console` — SOL `read|expect|send` plus KVM screenshot with a native MCP `image` block.
17. `guest_boot_live` — Boot `shoal-live` and wait for `GUEST_READY`.
18. `guest_rpc` — `exec`, `stream_image`, `put_file`, or `get_file` inside `shoal-guestd`.
19. `verify` — Run `bmc_hygiene`, `redfish`, `inband`, or `boot_evidence` OOB proofs.
20. `secure_boot` — Query or manage server OS Secure Boot state and keys via Redfish.
21. `attest_verify` — TPM 2.0 or composite confidential-computing attestation and receipt query.
22. `sanitize` — NIST SP 800-88 Clear/Purge sanitization and Certificate of Sanitization query.
23. `cc_manage` — Configure, probe, and attest AMD SEV-SNP, Intel TDX, PCIe TDISP, and NVIDIA CC.

### On-Demand MCP Resources (Zero Upfront Token Cost)
Read-only context is exposed as **MCP Resources** so remote agents fetch it only when needed:
- `shoal://guide` — Consolidated agent context guide from `GET /v1/guide` / `primitives.BuildGuide`.
- `shoal://openapi.json` — OpenAPI 3.1 specification.
- `shoal://vendors/{id}` — Declarative `vendor_profile.v1.json` definition and active layer provenance.
- `shoal://jobs/{id}/trace` — W3C distributed trace waterfall from the in-memory trace ring.
- `shoal://jobs/{id}/console/trace` — Scrubbed firmware menu session debug and replay trace JSON.
- `shoal://primitives/{name}` — OpenAPI-derived primitive catalog spec.
- `shoal://sanitization/{id}` — Durable NIST SP 800-88 Certificate of Sanitization.
- `shoal://attest/receipts/{id}` — Stored TPM 2.0 / Confidential Compute attestation receipt.
- `shoal://devices/{id}/inventory/{kind}` — Cached firmware/bios/storage/network/bmc inventory.

---

## 4. Safety, Long-Running Calls & Error Semantics

- **Zero-trust credentials:** Plaintext BMC passwords are never returned over `/mcp` (`device_manage` `credentials_put` is write-only and never echoes or logs plaintext passwords, and all other tools accept only `device_id`).
- **All Kernel gates & RBAC enforced identically:** Exclusive `deviceLeases`, active-host `maintenance_mode`, `allow_disruptive` / `allow_destructive` / `allow_credential_mutation` / `allow_sanitize` / `allow_trust_write`, `flash_lock`, `SHOAL_ARTIFACT_ALLOWED_HOSTS`, per-tool and per-resource RBAC permission checks (including read/write split for `attest_verify`/`sanitize` and all 9 `resources/read` URIs), label-scoped `device_selector` / `AuthorizeJob` / `AuthorizeDevice` filtering (covering `job_manage` status, `events_wait`, `blob_stage` `expose`, `attest_verify`, `sanitize`, and `shoal://jobs/{id}/trace`, `shoal://attest/receipts/{id}`, `shoal://sanitization/{id}`), capability ceilings, and append-only audit logging (with `device_id`, `job_id`, and `trace_id`, plus `resources/read` denials) apply uniformly because `/mcp` calls `primitives.Kernel` and `server.recordAudit` directly.
- **Long-running operations:** Tool calls that block (`guest_boot_live`, `events_wait`) honor the HTTP request context timeout and return structured JSON results. For multi-minute waits, agents can poll with `events_wait` (e.g., 30–60s slices) to stay well under reverse-proxy timeouts.
- **Structured errors:** Kernel errors return MCP `CallToolResult{IsError: true}` with `{"code":"policy_blocked|lease_conflict|timeout|hardware_error|draining","error":"..."}` so agents can branch cleanly (e.g., pausing or requesting `maintenance_mode`).

---

## 5. Implementation Summary

- **`internal/api/mcp.go` + `internal/api/mcp_tools.go`:**
  - Pure-Go stdlib JSON-RPC 2.0 dispatcher + Streamable HTTP handler registered at `POST /mcp` (enabled by default whenever `Primitives` is enabled; opt out via `SHOAL_MCP_ENABLED=false`).
  - Reuses `Server.primitives`, `Server.directory`, `buildGuideDocument`, and `withAPIAuth`.
- **`internal/cli/mcp_cmd.go`:**
  - `shoal mcp [-api <url>] [-token <tok>] [-timeout 5m]` stdio-to-HTTP bridge for local stdio-only MCP clients.
- **Tests (`internal/api/mcp_test.go`, `internal/cli/mcp_cmd_test.go`):**
  - Verifies `initialize`, `notifications/initialized`, `ping`, `tools/list`, `tools/call` (22 domain-grouped tools including `whoami`, `job_manage`, `redfish_rotate_password`, `redfish_cert`, `console`, `secure_boot`, `attest_verify`, `sanitize`, `cc_manage`, `doctor_check`, `audit_query`, and `policy_blocked` `isError` mapping), `resources/list`, `resources/templates/list`, `resources/read` (`shoal://guide`, `openapi.json`, `vendors`, `trace`, `primitives`, `sanitization`, `attest/receipts`, `devices/{id}/inventory/{kind}`), Bearer/RBAC auth + audit logging, `SHOAL_MCP_ENABLED=false`, and the `shoal mcp` stdio bridge.
