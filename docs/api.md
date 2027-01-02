# Shoal HTTP API Reference

`shoal serve` exposes its control plane and Virtual Media server from a single stdlib `net/http` listener (default `:8088`):

| Path Prefix | Purpose | Auth (`SHOAL_API_TOKEN`, API keys, OIDC) |
|---|---|---|
| `/v1/*` | JSON API (Primitives Kernel, Events, Devices, Discovery, Observe, Auth, Audit) | Scoped RBAC (`auth.Principal`: API key, OIDC JWT, or `SHOAL_API_TOKEN`) |
| `/mcp` | Streamable HTTP MCP endpoint (`POST /mcp`, JSON-RPC 2.0) | Scoped RBAC (`auth.Principal`: API key, OIDC JWT, or `SHOAL_API_TOKEN`) |
| `/iso/*`, `/v1/boot/*`, `/v1/guest/*` | Built-in HTTP ISO, `VirtualISO`, capability blobs, and guest bootstrap endpoints | **Open** for `/iso/*` (capability tokens on `/iso/blobs/<tok>`) |
| `/healthz`, `/readyz` | Liveness and readiness probes | Open |
| `/metrics` | Prometheus-style counters | RBAC when auth is enabled unless `SHOAL_METRICS_PUBLIC=true` |

---

## Health, Readiness, Metrics & Admin

- **`GET /healthz`** → `200 {"status":"ok"}`
- **`GET /readyz`** → `200 {"status":"ok","store":"local"}` (returns `503 {"status":"draining","active_jobs":N}` while draining)
- **`GET /metrics`** → Plain-text Prometheus `0.0.4` metrics (`shoal_http_requests_total{method,route,status_class}`, `shoal_jobs_started_total`, `shoal_jobs_cancel_total`, `shoal_agent_jobs_active`, `shoal_agent_jobs_total{outcome}`, `shoal_devices_by_state{state}`, `shoal_devices_maintenance_mode`, `shoal_devices_cleanup_pending`, `shoal_virtual_isos_active`, `shoal_iso_bytes_served_total{kind}`, `shoal_iso_requests_total{kind,method,status_class}`, `shoal_blob_cache_bytes`, `shoal_blob_pulls_total{outcome}`, `shoal_internal_persistence_errors_total{kind}`, `shoal_redfish_requests_total{op,vendor,outcome}`, `shoal_redfish_request_duration_seconds`, `shoal_sol_sessions_active{kind}`, `shoal_sol_reconnects_total`, `shoal_sol_nack_retransmits_total`, `shoal_draining`, `shoal_tls_handshakes_total`, `go_goroutines`, `go_memstats_heap_inuse_bytes`, `process_uptime_seconds`)
- **`GET /v1/admin/doctor[?category=<csv>&probe_bmcs=true]`** → Preflight and live operational diagnostics (`config`, `storage`, `security`, `media`, `runtime`, `network`; CLI `shoal doctor`; MCP `doctor_check`). Never exposes secrets. Requires `observe:read` (plus `observe:poll` when `probe_bmcs=true`).
- **`POST /v1/admin/drain`** → Enter graceful drain mode (reject new job leases with `503` + `Retry-After: 30` while allowing active jobs and `/iso/mounts/*` streams to finish)
- **`POST /v1/admin/db/backup`** → Online `VACUUM INTO` backup of `shoal.db` and durable `telemetry.db` (`{"dest_dir":"<dir>"}`; CLI `shoal db backup -out <dir>`; MCP `doctor_check` with `action=backup`). `dest_dir` must resolve inside `SHOAL_BACKUP_DIR` (default `$SHOAL_DATA_DIR/backups`). Requires `admin:drain`.
- **`GET /debug/pprof/*`** → Optional Go pprof profiling endpoints (only mounted when `SHOAL_PPROF_ENABLED=true`; protected by RBAC when auth is enabled and restricted to loopback when auth is disabled)

---

## Built-in ISO & Zero-Copy VirtualISO Server (`/iso/*`)

Enabled when `SHOAL_ISO_DIR` (`-iso-dir`) or `SHOAL_LIVE_IMAGE_DIR` is configured:

- **`GET /iso/`** → JSON list of static files in `SHOAL_ISO_DIR` and active zero-copy VirtualISOs (`{"files":[{"name":"...","size":...,"mod_time":"...","virtual":true}]}`).
- **`GET /iso/<path>`** / **`HEAD /iso/<path>`** → Streams static files, composed VirtualISOs (`/iso/mounts/<mount-id>.iso`, instrumented to emit `media.first_byte_read` and `media.progress` events at 25%/50%/75%/100%; backing files stay open for the mount lifetime), or capability-scoped blobs (`/iso/blobs/<token>/<filename>`) with `Content-Type: application/octet-stream`, `Accept-Ranges: bytes`, and full `206 Partial Content` HTTP Range support.

---

## Primitives Kernel, Causal Event Stream & Guidance (`/v1/primitives*`, `/v1/events/*`, `/v1/*`)

See **[docs/primitives-kernel.md](primitives-kernel.md)** for full architecture, safety invariants, and CLI usage (`shoal <group> <verb>`). Error responses return a unified JSON `ErrorEnvelope` (`{"code":"...","error":"...","retryable":true|false,"trace_id":"...","details":{...},"hint":"..."}`; HTTP `500` responses sanitize raw details and emit a correlated `trace_id`, and `502` responses pass through secret redaction) mapped deterministically to CLI exit codes (`400`/`404` → exit `2`, `401`/`403` → exit `3`, `409` → exit `4`, `408`/`504` → exit `5`, `502`/`503` → exit `6`, `429` → exit `7`).

### Self-Discovery & Agent Context
- **`GET /v1/openapi.json`** — Deterministic OpenAPI `3.1.0` specification (`application/openapi+json`, weak `ETag` + `304 Not Modified`, vendor extensions `x-shoal-permission`, `x-shoal-capability`, `x-shoal-primitive`). Also committed at [`docs/openapi.json`](openapi.json) and exportable/validatable offline via `shoal openapi export|validate`.
- **`GET /v1/guide[?format=json|markdown&sections=<csv>&group=<group>&device=<id>&job=<id>]`** — Single-command AI agent context loader aggregating overview, workflow, safety invariants, exit codes, key `SHOAL_*` configuration, the OpenAPI-derived primitive catalog, devices, active job summary, and runtime status (including `storage_profile`, `telemetry_store`, `split_iso_listener`, `http_vrf`, `iso_http_vrf`, `bmc_vrf`, and `artifact_vrf`). Honors `Accept: text/markdown` and omits secrets/`credential_ref`.
- **`GET /v1/primitives[?group=<group>]`** — Machine-readable catalog derived from `openAPIOperations()`.
- **`GET /v1/primitives/{name}`** — Detailed specification for a single primitive (e.g. `guest.boot-live`, `verify.inband`).

### Unified Causal Event Ledger (`/v1/events/*`)
- **`GET /v1/events/since?job_id=<id>&device_id=<id>&after_seq=<N>&types=<csv>&limit=200`** — Incremental non-blocking catch-up from the in-RAM hot ring / active-job pin.
- **`GET /v1/events/wait?job_id=<id>&after_seq=<N>&until=<csv>&timeout=2m`** — Reactive blocking wait; returns immediately (<1 ms wakeup) when any matching event type arrives (e.g. `media.first_byte_read,guest.ready`). Waiters are scoped by `job_id` and `device_id` so unrelated jobs do not wake each other.
- **`GET /v1/events/history?device_id=<id>&since=24h&types=<csv>&limit=100`** — Cross-job historical query from SQLite `events` in `shoal.db`.

### Safety Lease & Jobs (`/v1/jobs*`)
- **`POST /v1/jobs`** — Acquire an exclusive device lease, probe Redfish hardware fingerprint (resolving `system_id` by ID or `Name`), and return `matched_vendor_profile` (`id`, `version`, `layer`, `match_reason`). `intent` is optional. Supports `allow_disruptive`, `allow_destructive`, `allow_credential_mutation`, `maintenance_override`, and `Idempotency-Key` header / `idempotency_key` field. Blocks disruptive/destructive leases on `active` devices unless `maintenance_mode: true` or `maintenance_override: true`.
- **`GET /v1/jobs[?device_id=<id>&limit=&cursor=]`** / **`GET /v1/jobs/{id}`** — List or inspect leased jobs, recorded `assertions`, `receipt`, `trace_id`, and `latest_seq`. List responses use keyset cursor pagination and include `next_cursor` when more rows remain.
- **`GET /v1/jobs/{id}/trace`** — Return the W3C distributed trace waterfall (`trace_id` + `spans[]`) for a job from the in-memory trace ring (also exported to `SHOAL_OTLP_ENDPOINT` when configured).
- **`POST /v1/jobs/{id}/complete`** — Require passing `oob.bmc_hygiene` verification only after a media or boot mutation, emit a `VerificationReceipt`, tear down ephemeral VirtualISOs/SOL/RAM secrets, and release the device lease (unless `hold_rescue: true`).
- **`POST /v1/jobs/{id}/cancel`** — Abort job, run best-effort BMC VirtualMedia/BootOverride cleanup (respecting `flash_lock`), and release the lease.

### Leased Redfish, Blobs, Zero-Copy Media, Console & Interactive Guest (`/v1/*`)
- **`GET /v1/jobs/{id}/redfish/map`** — Fast Redfish topology discovery (`Systems`, `Managers`, `Chassis`, `UpdateService`, `VirtualMedia`, `AllowableValues`).
- **`GET /v1/jobs/{id}/redfish/capabilities[?bios_attributes=a,b]`** — Read-only probe of BIOS `Bios/Settings` writability (including HTTP `403` license-block detection), Storage controller volume actions, `BiosSetup` boot target support, and matched vendor-profile `firmware_menu` metadata.
- **`POST /v1/jobs/{id}/redfish/request`** — Brokered `GET`/`POST`/`PATCH`/`DELETE` pinned to the leased BMC (auto `If-Match` `ETag` retry, secret redaction, `allow_disruptive` & `flash_lock` enforcement).
- **`POST /v1/jobs/{id}/redfish/power`** — Execute a leased Redfish `ComputerSystem.Reset` action (`reset_type`: `On`, `ForceOff`, `GracefulShutdown`, `GracefulRestart`, `ForceRestart`, `Nmi`, `ForceOn`, `PushPowerButton`, `PowerCycle`) enforcing `allow_disruptive`, `maintenance_mode`, and `flash_lock`.
- **`POST /v1/jobs/{id}/redfish/boot-override`** — Set or clear the leased Redfish `BootSourceOverride` (`target`: `cd|pxe|hdd|bios-setup|none`, optional `enabled`: `Once|Continuous|Disabled`) enforcing `allow_disruptive`, `maintenance_mode`, and `flash_lock`. Non-`none` mutations require `verify.bmc-hygiene` before `job.complete`.
- **`POST /v1/jobs/{id}/redfish/wait-task`** — Poll a Redfish `Task` URI to terminal state (with optional `bmc_reboot_expected: true` tolerance).
- **`POST /v1/jobs/{id}/redfish/rotate-password`** — Two-phase rotate of a BMC `AccountService` account password (`generate`, `from_secret_blob`, or `from_credential_ref` rollback; optional `verify_login` default `true`, optional `new_credential_ref`). By default allocates a versioned `credential_ref` so the previous password stays preserved in `previous_credentials` (last 3 rotations), stages `<ref>.pending.<suffix>`, patches BMC, verifies login, commits to secrets backend, clears `credential_compromised`, and invalidates cache (requires `allow_credential_mutation`).
- **`GET /v1/jobs/{id}/redfish/cert`** — Inspect live BMC HTTPS TLS certificate (`subject`, `sans`, `issuer`, `sha256_fingerprint`, `not_before`/`not_after`, `days_remaining`, `chain_valid`, `self_signed` — returning full metadata even on untrusted/self-signed certs) and Redfish `CertificateService` collection.
- **`POST /v1/jobs/{id}/redfish/cert/csr`** — Generate a CSR via Redfish `CertificateService.GenerateCSR` (private key stays on the BMC; sign externally and install via `redfish/cert/install`). Requires `allow_credential_mutation` + `device:credentials:write`.
- **`POST /v1/jobs/{id}/redfish/cert/install`** — Install a signed PEM certificate (`cert_pem` / `cert_blob_id`, optional `chain_pem` and RAM-only `private_key_secret_blob`) with `flash_lock` when `requires_bmc_reset` is set and post-install live TLS fingerprint check (`verify_tls` defaults to `true`). Requires `allow_credential_mutation` + `device:credentials:write`.
- **`POST /v1/jobs/{id}/redfish/push-firmware`** — Stream a cached firmware blob (`blob_id`) directly from daemon disk/RAM to the BMC's `UpdateService` `MultipartHttpPushUri` (or raw `HttpPushUri` with `force_raw=true`), engaging `flash_lock` and returning `task_uri`. Requires `allow_disruptive` unless all `targets` are under `/redfish/v1/Managers/`.
- **`GET /v1/blobs`**, **`POST /v1/blobs/put`** (`secret: true` for RAM-only secrets + `{{secret:name}}` interpolation), **`POST /v1/blobs/fetch`** (`passthrough: true` registers an HTTP Range `io.ReaderAt` with zero disk writes; mandatory for HTTP(S) sources under `SHOAL_STORAGE_PROFILE=switch`), **`GET /v1/blobs/{id}/inspect-iso[?read_path=...]`**, **`DELETE /v1/blobs/{id}`** (evict unpinned CAS or pass-through blob), **`POST /v1/blobs/expose`**. Stage OCI images externally (`oras`/`skopeo`) into `blob.put` or `blob.fetch`.
- **`POST /v1/jobs/{id}/media/compose-iso`** (`base: "shoal-live" | "empty" | "<blob_id>"` + `overlays[]`), **`POST /v1/jobs/{id}/media/insert`**, **`POST /v1/jobs/{id}/media/eject`**.
- **`GET /v1/jobs/{id}/console/read`**, **`GET /v1/jobs/{id}/console/screen[?cols=&rows=&serial_target=]`** (deterministic 2D VT100/ANSI screen grid, `screen_hash`, cursor, and highlighted selection regions), **`GET /v1/jobs/{id}/console/trace[?format=json|markdown&include_screens=&after_step=&limit=]`** (scrubbed menu session debug/replay trace), **`POST /v1/jobs/{id}/console/expect`**, **`POST /v1/jobs/{id}/console/send`** (supports `text`, `key`, paced `keys[]`, `delay_ms`, `terminal_mode`, RAM-only `secret_blob_id` with echo scrubbing, `append_enter`, `expect_screen_hash` returning HTTP `409 screen_changed` on drift, `wait_settle_ms`, `destructive` gated by `allow_destructive`, `fallback_reason`, `force_menu`, `target_bios_attributes`), **`POST /v1/jobs/{id}/console/screenshot`** (`inline: true` or `?inline=true` returns `image_base64`; `ephemeral: true` or `?ephemeral=true` skips blob persistence).
- **`POST /v1/jobs/{id}/guest/boot-live`** — Compose `shoal-live` VirtualISO (with overlays + `shoal/guestd.json`), attach Virtual Media, power on / restart host, and wait for `GUEST_READY` over SOL.
- **`POST /v1/jobs/{id}/guest/rpc`** — Framed full-duplex SOL JSON-RPC to `shoal-guestd` (`ping`, `exec` with optional air-gapped `container_tar`, `stream_image` for `.raw`/`.gz`/`.bz2`/`.zst`, `put_file`, `get_file`).

### OOB Verification & Vendor Profiles (`/v1/*`)
- **`POST /v1/jobs/{id}/verify/bmc-hygiene`** (`oob.bmc_hygiene`), **`POST /v1/jobs/{id}/verify/redfish`** (`oob.redfish`), **`POST /v1/jobs/{id}/verify/inband`** (`oob.inband_guest`: `file_exists`, `file_sha256`, `file_contains`, `json_valid`, `gpt_or_mbr`, `partlabel_exists`, `cmd_zero`), **`POST /v1/jobs/{id}/verify/boot-evidence`** (`oob.sol`).
- **`GET /v1/vendors/schema`** — Embedded Draft 2020-12 JSON Schema (`vendor_profile.v1.json`) for declarative BMC vendor behavior profiles.
- **`GET /v1/vendors[?layer=0|2|builtin|local]`**, **`POST /v1/vendors`**, **`GET /v1/vendors/{id}`**, **`PUT /v1/vendors/{id}`**, **`DELETE /v1/vendors/{id}`** — Full CRUD for the vendor behavior profile overlay (`Layer 2 local $SHOAL_VENDORS_DIR > Layer 0 embedded builtins`: `dell-idrac`, `hpe-ilo`, `supermicro`, `openbmc`, `generic-redfish`). Deleting a Layer 2 override falls back cleanly to Layer 0 (`403` for read-only builtins).
- **`POST /v1/vendors/validate`**, **`POST /v1/vendors/match`** — Strictly validate a `vendor_profile.v1.json` document without saving, or evaluate deterministic matching (`model_regex > oem_keys_any > manager_any > manufacturer_any`, then `priority`, `layer`, `id`) against a supplied hardware fingerprint.

---

## Devices & Credentials (`/v1/devices*`)

- **`GET /v1/devices[?label=k=v&limit=&cursor=]`** — List devices matching optional repeatable `label=k=v` filters and scoped to the caller's `device_selector`. Responses include `next_cursor` for the next keyset page.
- **`POST /v1/devices`** — Create or update a device identity record (including optional `labels`).
  ```json
  {
    "name": "r750-01",
    "serial": "C784MH3",
    "vendor": "Dell Inc.",
    "model": "PowerEdge R750",
    "bmc_ip": "192.168.1.100",
    "labels": {"site": "iad1", "env": "staging"}
  }
  ```
- **`GET /v1/devices/{id}`** — Fetch a single device identity record by ID, serial, or name (enforces principal scope).
- **`DELETE /v1/devices/{id}`** — Delete a device identity record from the local directory (enforces principal scope).
- **`PATCH /v1/devices/{id}/state`** — Update a device's resting lifecycle state (`enroll` | `manageable` | `available` | `active` | `rescue`), `maintenance_mode` / `maintenance_reason`, `labels`, and/or `remove_labels`.
- **`GET /v1/devices/{id}/credentials`** — Non-secret view (`username`, `has_password`, `credential_ref`, `bmc_ip`, `previous_credentials` metadata for the last 3 rotations). Never returns passwords.
- **`PUT /v1/devices/{id}/credentials`** — Store or update BMC username/password in the local secrets store (`~/.shoal/secrets/`), or pass `{"credential_ref":"<prev_ref>"}` (with empty `username`/`password`) for a pointer-swap rollback to an existing secret ref. Omitting `password` on update keeps the existing stored password.

---

## Discovery (`/v1/discover/*`)

- **`POST /v1/discover/ingest`** — Run deterministic discovery (`redfish_json` or `csv` adapter → confidence gate → local secrets & directory). Returns HTTP `422` with `missing_fields`, `partial`, and `redacted_input` when required fields are absent.

---

## Monitoring / Observe (`/v1/devices/{id}/*`)

- **`GET /v1/devices/{id}/status`** — Aggregated device status (active/latest job state, active task/intent, active `job_id`, last power state, most recent event).
- **`GET /v1/devices/{id}/events?limit=50`** — Recent normalized SEL events (newest first, max 200).
- **`GET /v1/devices/{id}/jobs?limit=50[&state=active][&cursor=]`** — Primitives Kernel job history for the device (newest first) with `next_cursor` pagination.
- **`GET /v1/devices/{id}/sensors?limit=100`** — Latest thermal/power sensor poll snapshot (or time-series when `since=<RFC3339>` is set).
- **`GET /v1/devices/{id}/inventory`** — Cached firmware/bios/storage/network/bmc snapshots.
- **`GET /v1/devices/{id}/inventory/{kind}`** — One cached inventory snapshot (`kind`: `firmware|bios|storage|network|bmc`). Firmware accepts `?limit=`.
- **`POST /v1/devices/{id}/poll`** — Trigger an immediate Redfish poll (SEL, sensors, firmware, power).
  ```json
  { "bmc_endpoint": "https://192.168.1.100", "system_id": "" }
  ```

---

## Access Control, Scoped RBAC & Auditing (`/v1/auth/*`, `/v1/audit`)

- **`GET /v1/auth/whoami`** — Return the authenticated principal identity, roles, device-label scopes, permissions, and capability ceilings.
- **`GET /v1/auth/keys`**, **`POST /v1/auth/keys`**, **`GET /v1/auth/keys/{id}`**, **`PUT /v1/auth/keys/{id}`**, **`DELETE /v1/auth/keys/{id}`**, **`POST /v1/auth/keys/{id}/revoke`** — Full CRUD and immediate revocation for salted Argon2id scoped API keys (`shoal_ak_<key_id>_<secret>` returned once on creation). Successful verifications are cached briefly by `(key_id, HMAC-SHA256(secret))` with a process-local MAC key and invalidated immediately on update, revoke, or delete.
- **`GET /v1/auth/roles`**, **`GET /v1/auth/roles/{id}`** — List or inspect built-in roles (`readonly`, `operator`, `admin`). Custom-role CRUD is not exposed.
- **`GET /v1/auth/oidc-mappings`**, **`GET /v1/auth/oidc-mappings/{id}`** — List or inspect static OIDC claim-to-role/scope mappings loaded from `SHOAL_OIDC_MAPPINGS`. Dynamic mapping CRUD is not exposed.
- **`GET /v1/audit[?principal=&device=&job=&action=&decision=&since=&until=&limit=&cursor=]`** — Query the dedicated append-only audit log in `shoal.db` (separate from operational `eventlog`) with `next_cursor` pagination.

---

## Model Context Protocol (`POST /mcp`)

Mounted on `shoal serve` behind `withAPIAuth` (`SHOAL_API_TOKEN`, scoped API keys, or OIDC JWT) and enabled by default whenever the Primitives Kernel is active (disable with `SHOAL_MCP_ENABLED=false`). Echoes or generates `Mcp-Session-Id` on `initialize`. Local stdio-only MCP clients can connect via `shoal mcp [-api <url>] [-token <tok>] [-timeout 5m]`.

- **Methods:** `initialize`, `notifications/initialized` (`202`), `ping`, `tools/list`, `tools/call`, `resources/list`, `resources/templates/list`, `resources/read`.
- **23 domain-grouped tools:** `whoami`, `doctor_check` (`action=check|backup`), `device_manage` (`list|get|upsert|delete|set_state|inventory|credentials_get|credentials_put|poll`), `vendor_manage` (`list|get|schema|validate|match|put|delete`), `audit_query`, `job_manage` (`list|start|status|complete|cancel`), `events_wait`, `redfish_request` (`map|request|wait_task`), `redfish_power`, `redfish_boot_override`, `redfish_push_firmware`, `redfish_rotate_password`, `redfish_cert`, `blob_stage`, `media_manage`, `console` (`screenshot|read|expect|send`), `guest_boot_live`, `guest_rpc`, `verify`, `secure_boot`, `attest_verify`, `sanitize`, `cc_manage`.
- **Resources & templates:** `shoal://guide` (`text/markdown`), `shoal://openapi.json` (`application/openapi+json`), `shoal://jobs/{id}/trace` (`application/json`), `shoal://jobs/{id}/console/trace` (`application/json`), `shoal://primitives/{name}` (`application/json`), `shoal://vendors/{id}` (`application/json`), `shoal://sanitization/{id}` (`application/json`), `shoal://attest/receipts/{id}` (`application/json`), `shoal://devices/{id}/inventory/{kind}` (`application/json`).
- **Errors & RBAC:** Kernel/policy errors return `CallToolResult{isError: true}` containing `{"code":"...","error":"..."}`; plaintext BMC passwords never cross `/mcp`. All tools and `resources/read` URIs enforce RBAC permissions, `device_selector` / `AuthorizeJob` / `AuthorizeDevice` scoping, and audit logging (`device_id`, `job_id`, `trace_id`). `job_manage` `action=start` supports `allow_sanitize` and `cc_manage` forwards optional `evidence`.

## Guest Transport (`/v1/guest/*`) & BYO-iPXE Boot (`/v1/boot/*`)

Isolated from operator RBAC (`Authorization: Bearer gtok_...` on `ready`, `gsess_...` on all other `/v1/guest/*` routes; never accepted on `/v1/*`, `/v1/devices/*`, `/v1/auth/*`, `/v1/audit`, or `/mcp`).

| Method | Path | Purpose |
|---|---|---|
| `POST` | `/v1/guest/ready` | Exchange single-use `gtok_...` bootstrap token (15m TTL, burned immediately) for an in-memory job-scoped `gsess_...` session token and emit `guest.ready` with `transport: "https"`. |
| `GET` | `/v1/guest/poll` | Outbound long-poll (`30s`) returning the next `GuestRPCRequest` JSON (`200`) or `204 No Content` to re-poll (`401` once revoked). |
| `POST` | `/v1/guest/rpc/{id}/result` | Upload untruncated `GuestRPCResponse` JSON (max size `SHOAL_GUEST_RPC_MAX_BYTES`, default `16 MiB`; returns `413` if exceeded). |
| `GET` | `/v1/guest/blobs/{blob_id}` | Stream a CAS/local blob (supports HTTP `Range` and sets `X-Shoal-Filename`) for `blob:<id>` `stream_image` / `container_tar` calls. Cross-job ephemeral RAM blobs are blocked (`403`). |
| `PUT` | `/v1/guest/blobs/{upload_id}` | Stream a large guest-produced artifact (evidence bundles, firmware dumps, logs) into `blobstore` pinned to the active job (`201 Created`). |
| `GET` | `/v1/boot/ipxe` | Dynamic iPXE script matched by `?mac=...&uuid=...` against armed active jobs; returns `#!ipxe\nexit\n` when idle. |
| `GET` | `/v1/boot/kernel` | Serve `vmlinuz` from `SHOAL_LIVE_IMAGE_DIR`. |
| `GET` | `/v1/boot/initrd` | Serve `initrd.gz` from `SHOAL_LIVE_IMAGE_DIR`. |

`POST /v1/jobs/{id}/guest/boot-live` accepts optional `base` (`shoal-live` default, or a local/pass-through blob ID), `transport` (`sol` default, `dual`, `https`), `boot_delivery` (`virtual-media` default, `ipxe`), and `network` (`{mode, interface, address, gateway, vlan}`), returning `transport`, `boot_delivery`, and `transports`. Job responses (`GET /v1/jobs[/{id}]`) include `guest_transport`, `boot_delivery`, and `active_transports`. When `SHOAL_ISO_HTTP_ADDR` is set, `/iso/*` is served exclusively on that dedicated listener (and optional `SHOAL_ISO_HTTP_VRF`), keeping `/v1/*` and `/mcp` isolated on `SHOAL_HTTP_ADDR` / `SHOAL_HTTP_VRF`.

---

## Confidential Computing, Secure Boot, TPM 2.0 Attestation & NIST SP 800-88 Sanitization (Phase 5)

Optional FIPS 204 ML-DSA-87 (CNSA 2.0) or ML-DSA-65 receipt signing is controlled by `SHOAL_RECEIPT_SIGNING_KEY_FILE` (generate keys with `shoal security keygen`). When unset, Shoal logs a startup warning and attaches `"warnings": ["receipt_signing_disabled: ..."]` to unsigned attestation receipts, sanitization certificates, and corresponding audit/event entries.

| Method | Path | Purpose |
|---|---|---|
| `GET` | `/v1/security/signing-key` | Return ML-DSA receipt signing public key metadata (or unsigned warning when disabled) |
| `POST` | `/v1/jobs/{id}/redfish/secure-boot` | Manage UEFI Secure Boot (`status`, `enable`, `disable`, `reset-keys`, `enroll-key`, `delete-key`) via Vendor Profile paths |
| `POST` | `/v1/jobs/{id}/attest/tpm` | Collect & verify pure-Go TPM 2.0 quote, EK cert chain, and TCG Crypto Agile event log (`policy_id` from `$SHOAL_TRUST_DIR/policies` or inline `policy`) |
| `GET` | `/v1/attest/receipts` | List persisted TPM 2.0 and CC attestation receipts (`?device_id=&job_id=&limit=&cursor=`) with `next_cursor` |
| `GET` | `/v1/attest/receipts/{id}` | Get an attestation receipt by ID |
| `POST` | `/v1/jobs/{id}/guest/sanitize` | Run NIST SP 800-88 Clear/Purge sanitization in-band with random-sector readback verification |
| `POST` | `/v1/jobs/{id}/redfish/sanitize` | Run Redfish `Drive.SecureErase` sanitization via Vendor Profile actions |
| `GET` | `/v1/sanitization/certificates` | List durable Certificates of Sanitization (`?device_id=&job_id=&limit=&cursor=`) with `next_cursor` |
| `GET` | `/v1/sanitization/certificates/{id}` | Get a Certificate of Sanitization (`?format=json\|markdown`) |
| `POST` | `/v1/jobs/{id}/cc/configure` | Apply Vendor Profile BIOS attributes for `amd-sev-snp`, `intel-tdx`, `pcie-tdisp`, or `nvidia-cc` |
| `POST` | `/v1/jobs/{id}/cc/probe` | Probe in-band SEV-SNP, TDX, PCIe DOE/IDE/TDISP, and NVIDIA CC readiness |
| `POST` | `/v1/jobs/{id}/cc/attest` | Verify SEV-SNP, TDX, PCIe TDISP, and NVIDIA CC evidence against `$SHOAL_TRUST_DIR` |
| `POST` | `/v1/jobs/{id}/verify/confidential-compute` | Emit unified composite Confidential Compute Attestation Receipt |

Trust material is a plain directory at `$SHOAL_TRUST_DIR`: `tpm-cas/*.pem`, `secure-boot/*.pem`, `amd-sev/*.pem`, `intel-tdx/*.pem`, `nvidia-cc/*.pem`, `tdisp/*.pem`, `bmc-cas/*.pem`, `policies/*.json`, and optional `tcb.json`. Changes reload automatically without restarting `shoal serve` (malformed edits keep the last-known-good snapshot). Attestation verification uses `SHOAL_ATTEST_VERIFIER=builtin|http|exec`; `http` and `exec` delegate verification to the external verifier without requiring local trust roots and fail closed on non-JSON output or errors.
