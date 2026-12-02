# Shoal HTTP API Reference

`shoal serve` exposes its control plane and Virtual Media server from a single stdlib `net/http` listener (default `:8088`):

| Path Prefix | Purpose | Auth (`SHOAL_API_TOKEN`) |
|---|---|---|
| `/v1/*` | JSON API (Primitives Kernel, Events, Devices, Discovery, Observe) | Optional `Authorization: Bearer <token>` |
| `/`, `/ui/*` | Embedded zero-build Web UI (`GET /{$}`, `GET /ui/config.json`, static ES modules/CSS; opt-out via `SHOAL_UI_ENABLED=false`) | **Open** (UI prompts for `SHOAL_API_TOKEN` in `sessionStorage` when `/v1/*` returns `401`) |
| `/iso/*` | Built-in HTTP ISO, `VirtualISO`, and capability-blob server (`GET`/`HEAD`/`Range`) | **Open** (so BMCs can mount Redfish Virtual Media directly) |
| `/healthz`, `/readyz`, `/metrics` | Liveness, readiness, Prometheus-style counters | Open |

---

## Health, Readiness, Metrics & Admin

- **`GET /healthz`** → `200 {"status":"ok"}`
- **`GET /readyz`** → `200 {"status":"ok","store":"local"}` (returns `503 {"status":"draining","active_jobs":N}` while draining)
- **`GET /metrics`** → Plain-text Prometheus-style metrics (`shoal_http_requests_total`, `shoal_jobs_started_total`, `shoal_jobs_cancel_total`, `shoal_draining`, `shoal_agent_jobs_active`, `shoal_blob_cache_bytes`, `go_goroutines`)
- **`POST /v1/admin/drain`** → Enter graceful drain mode (reject new job leases with `503` + `Retry-After: 30` while allowing active jobs and `/iso/mounts/*` streams to finish)
- **`GET /debug/pprof/*`** → Optional Go pprof profiling endpoints (only mounted when `SHOAL_PPROF_ENABLED=true`, protected by `SHOAL_API_TOKEN`)

---

## Built-in ISO & Zero-Copy VirtualISO Server (`/iso/*`)

Enabled when `SHOAL_ISO_DIR` (`-iso-dir`) or `SHOAL_LIVE_IMAGE_DIR` is configured:

- **`GET /iso/`** → JSON list of static files in `SHOAL_ISO_DIR` and active zero-copy VirtualISOs (`{"files":[{"name":"...","size":...,"mod_time":"...","virtual":true}]}`).
- **`GET /iso/<path>`** / **`HEAD /iso/<path>`** → Streams static files, composed VirtualISOs (`/iso/mounts/<mount-id>.iso`, instrumented to emit `media.first_byte_read` and `media.progress` events at 25%/50%/75%/100%), or capability-scoped blobs (`/iso/blobs/<token>/<filename>`) with `Content-Type: application/octet-stream`, `Accept-Ranges: bytes`, and full `206 Partial Content` HTTP Range support.

---

## Primitives Kernel, Causal Event Stream & Guidance (`/v1/primitives*`, `/v1/events/*`, `/v1/agent/*`)

See **[docs/primitives-kernel.md](primitives-kernel.md)** for full architecture, safety invariants, and CLI usage (`shoal <group> <verb>`). Error responses return structured JSON (`{"code":"...","error":"..."}`) mapped deterministically to HTTP status codes (`400`/`404` → CLI exit `2`, `401`/`403` → exit `3`, `409` → exit `4`, `408`/`504` → exit `5`, `502`/`503` → exit `6`).

### Self-Discovery
- **`GET /v1/primitives[?group=<group>]`** — Machine-readable catalog of all primitives, CLI flags, capability gates, and examples.
- **`GET /v1/primitives/{name}`** — Detailed specification for a single primitive (e.g. `guest.boot-live`, `verify.inband`).

### Unified Causal Event Ledger (`/v1/events/*`)
- **`GET /v1/events/since?job_id=<id>&device_id=<id>&after_seq=<N>&types=<csv>&limit=200`** — Incremental non-blocking catch-up from the in-RAM hot ring / active-job pin.
- **`GET /v1/events/wait?job_id=<id>&after_seq=<N>&until=<csv>&timeout=2m`** — Reactive blocking wait; returns immediately (<1 ms wakeup) when any matching event type arrives (e.g. `media.first_byte_read,guest.ready`).
- **`GET /v1/events/history?device_id=<id>&since=24h&types=<csv>&limit=100`** — Cross-job historical query across sealed `seg-*.jsonl` segments.

### Safety Lease, Jobs & Dynamic Plan Ledger (`/v1/agent/jobs*`)
- **`POST /v1/agent/jobs`** — Acquire an exclusive device lease, probe Redfish hardware fingerprint (resolving `system_id` by ID or `Name`), and return Turn-0 `matched_guidance`. Supports `allow_disruptive`, `allow_destructive`, `allow_credential_mutation`, `maintenance_override`, and `Idempotency-Key` header / `idempotency_key` field. Blocks disruptive/destructive leases on `active` devices unless `maintenance_mode: true` or `maintenance_override: true`.
- **`GET /v1/agent/jobs[?device_id=<id>]`** / **`GET /v1/agent/jobs/{id}`** — List or inspect leased jobs, active `plan`, recorded `assertions`, `receipt`, `trace_id`, and `latest_seq`.
- **`GET /v1/agent/jobs/{id}/trace`** — Return the W3C distributed trace waterfall (`trace_id` + `spans[]`) for a job from the in-memory trace ring (also exported to `SHOAL_OTLP_ENDPOINT` when configured).
- **`POST /v1/agent/jobs/{id}/complete`** — Require passing `oob.bmc_hygiene` verification, emit a `VerificationReceipt`, tear down ephemeral VirtualISOs/SOL/RAM secrets, and release the device lease (unless `hold_rescue: true`).
- **`POST /v1/agent/jobs/{id}/cancel`** — Abort job, run best-effort BMC VirtualMedia/BootOverride cleanup (respecting `flash_lock`), and release the lease.
- **`PUT /v1/agent/jobs/{id}/plan`** — Initialize or revise the dynamic `PlanLedger` (`tasks[]` + `rationale`).
- **`POST /v1/agent/jobs/{id}/plan/checkpoint`** — Update a task's status (`pending|in_progress|done|failed|skipped`) and `evidence`.
- **`POST /v1/agent/jobs/{id}/plan/pause`** — Park job in `awaiting_approval` when unexpected hardware/disk state requires operator confirmation.

### Leased Redfish, Blobs, Zero-Copy Media, Console & Interactive Guest (`/v1/agent/*`)
- **`GET /v1/agent/jobs/{id}/redfish/map`** — Fast Redfish topology discovery (`Systems`, `Managers`, `Chassis`, `UpdateService`, `VirtualMedia`, `AllowableValues`).
- **`POST /v1/agent/jobs/{id}/redfish/request`** — Brokered `GET`/`POST`/`PATCH`/`DELETE` pinned to the leased BMC (auto `If-Match` `ETag` retry, secret redaction, `allow_disruptive` & `flash_lock` enforcement).
- **`POST /v1/agent/jobs/{id}/redfish/wait-task`** — Poll a Redfish `Task` URI to terminal state (with optional `bmc_reboot_expected: true` tolerance).
- **`GET /v1/agent/blobs`**, **`GET /v1/agent/blobs/{id}`** (download non-secret CAS/local blob bytes; rejects RAM-only secret blobs with `403`), **`POST /v1/agent/blobs/put`** (`secret: true` for RAM-only secrets + `{{secret:name}}` interpolation), **`POST /v1/agent/blobs/fetch`**, **`POST /v1/agent/blobs/pull-oci`** (surfaces `org.shoal.action.*` OCI labels in `labels`), **`GET /v1/agent/blobs/{id}/inspect-iso[?read_path=...]`**, **`DELETE /v1/agent/blobs/{id}`** (evict unpinned CAS blob), **`POST /v1/agent/blobs/expose`**.
- **`POST /v1/agent/jobs/{id}/media/compose-iso`** (`base: "shoal-live" | "empty" | "<blob_id>"` + `overlays[]`), **`POST /v1/agent/jobs/{id}/media/insert`**, **`POST /v1/agent/jobs/{id}/media/eject`**.
- **`GET /v1/agent/jobs/{id}/console/read`**, **`POST /v1/agent/jobs/{id}/console/expect`**, **`POST /v1/agent/jobs/{id}/console/send`**, **`POST /v1/agent/jobs/{id}/console/screenshot`** (captures raw KVM frame into `blobstore`).
- **`POST /v1/agent/jobs/{id}/guest/boot-live`** — Compose `shoal-live` VirtualISO (with overlays + `shoal/guestd.json`), attach Virtual Media, power on / restart host, and wait for `GUEST_READY` over SOL.
- **`POST /v1/agent/jobs/{id}/guest/rpc`** — Framed full-duplex SOL JSON-RPC to `shoal-guestd` (`ping`, `exec` with optional air-gapped `container_tar`, `stream_image` for `.raw`/`.gz`/`.bz2`/`.zst`, `put_file`, `get_file`).

### OOB Verification, Guidance & Operator Scripts (`/v1/agent/*`)
- **`POST /v1/agent/jobs/{id}/verify/bmc-hygiene`** (`oob.bmc_hygiene`), **`POST /v1/agent/jobs/{id}/verify/redfish`** (`oob.redfish`), **`POST /v1/agent/jobs/{id}/verify/inband`** (`oob.inband_guest`: `file_exists`, `file_sha256`, `file_contains`, `json_valid`, `gpt_or_mbr`, `partlabel_exists`, `cmd_zero`), **`POST /v1/agent/jobs/{id}/verify/boot-evidence`** (`oob.sol`).
- **`GET /v1/agent/jobs/{id}/guidance`**, **`GET /v1/agent/guidance[?q=...&tags=...]`**, **`GET /v1/agent/guidance/{id}`**, **`POST /v1/agent/guidance`** (saves Markdown `quirk` or verified `runbook` under `SHOAL_DATA_DIR/knowledge/`), **`POST /v1/agent/guidance/{id}/feedback`** (`helped` | `outdated`).
- **`GET /v1/agent/scripts/schema`** — Embedded Draft 2020-12 JSON Schema (`script.v1.json`) for operator scripts.
- **`GET /v1/agent/scripts[?tag=...&match_job=<id>]`**, **`GET /v1/agent/scripts/{id}`** — List, rank against a job's hardware fingerprint & intent, or inspect built-in Layer 0 seed packs (`inspect-hardware`, `deprovision-wipe`, `deploy-ubuntu-cloud`, `deploy-flatcar`, `deploy-esx`, `deploy-windows-cloudbase`), Layer 1 bundles, and local Layer 2 overrides (`$SHOAL_DATA_DIR/scripts/`).
- **`POST /v1/agent/scripts/validate`**, **`POST /v1/agent/scripts`**, **`DELETE /v1/agent/scripts/{id}`** — Validate, save, or delete Layer 2 operator scripts + companion `files/`.
- **`POST /v1/agent/scripts/{id}/run`** — Execute a validated script directly on the Primitives Kernel with automatic `PlanLedger` checkpointing, `{{param.*}}`/`{{var.*}}`/`{{secret.*}}` interpolation, and optional `"on_error": "pause"` agent handoff.
- **`GET /v1/agent/bundles`**, **`GET /v1/agent/bundles/schema`**, **`GET /v1/agent/bundles/export[?id=...&version=...&tags=...]`**, **`POST /v1/agent/bundles/import`** (raw `application/gzip` or JSON `{"url":"...","token":"..."}`), **`DELETE /v1/agent/bundles/{ref}`** — Manage unextracted immutable `.tar.gz` content bundles in `$SHOAL_DATA_DIR/bundles/` (Layer 1 RAM overlay for scripts + guidance).

---

## Devices & Credentials (`/v1/devices*`)

- **`GET /v1/devices`** — List all devices in the local directory (`~/.shoal/devices/devices.json`).
- **`POST /v1/devices`** — Create or update a device identity record.
  ```json
  {
    "name": "r750-01",
    "serial": "C784MH3",
    "vendor": "Dell Inc.",
    "model": "PowerEdge R750",
    "bmc_ip": "192.168.1.100"
  }
  ```
- **`PATCH /v1/devices/{id}/state`** — Update a device's resting lifecycle state (`enroll` | `manageable` | `available` | `active` | `rescue`) and/or `maintenance_mode` / `maintenance_reason`.
- **`GET /v1/devices/{id}/credentials`** — Non-secret view (`username`, `has_password`, `credential_ref`, `bmc_ip`). Never returns passwords.
- **`PUT /v1/devices/{id}/credentials`** — Store or update BMC username/password in the local secrets store (`~/.shoal/secrets/`). Omitting `password` on update keeps the existing stored password.

---

## Discovery (`/v1/discover/*`)

- **`POST /v1/discover/ingest`** — Run deterministic discovery (Redfish JSON / CSV adapter → confidence gate → local secrets & directory).

---

## Monitoring / Observe (`/v1/devices/{id}/*`)

- **`GET /v1/devices/{id}/status`** — Aggregated device status (active/latest job state, active task/intent, active `job_id`, last power state, most recent event).
- **`GET /v1/devices/{id}/events?limit=50`** — Recent normalized SEL events (newest first, max 200).
- **`GET /v1/devices/{id}/jobs?limit=50[&state=active]`** — Primitives Kernel job history for the device (newest first, max 200).
- **`GET /v1/devices/{id}/sensors?limit=100`** — Latest thermal/power sensor poll snapshot (or time-series when `since=<RFC3339>` is set).
- **`GET /v1/devices/{id}/firmware?limit=200`** — Latest Redfish `UpdateService/FirmwareInventory` snapshot.
- **`POST /v1/devices/{id}/poll`** — Trigger an immediate Redfish poll (SEL, sensors, firmware, power).
  ```json
  { "bmc_endpoint": "https://192.168.1.100", "system_id": "" }
  ```
- **`POST /v1/devices/{id}/power`** — Execute a Redfish `ComputerSystem.Reset` action (`On`, `ForceOff`, `ForceRestart`, `GracefulRestart`, `GracefulShutdown`).
  ```json
  { "bmc_endpoint": "https://192.168.1.100", "reset_type": "ForceRestart" }
  ```

---

## Streamable HTTP MCP (`/mcp`) & Stdio Bridge (`shoal mcp`)

`shoal serve` mounts a pure-Go, stateless **Model Context Protocol (MCP) Streamable HTTP** endpoint at **`POST /mcp`** behind the same `Authorization: Bearer $SHOAL_API_TOKEN` auth middleware as `/v1/*`. It is enabled by default whenever the Primitives Kernel is active (disable with `SHOAL_MCP_ENABLED=false`; configure cross-origin browser clients with `SHOAL_MCP_ALLOWED_ORIGINS`).

- **Protocol:** JSON-RPC 2.0 single requests (`initialize`, `notifications/initialized` → `202 Accepted`, `ping`, `tools/list`, `tools/call`, `resources/list`, `resources/templates/list`, `resources/read`). Negotiates protocol versions `2025-11-25`, `2025-06-18`, and `2025-03-26`.
- **16 Curated Tools:** `device_list`, `device_set_state`, `script_list`, `script_run`, `job_start`, `job_status`, `job_complete`, `job_cancel`, `events_wait`, `redfish_map`, `redfish_request` (`request|wait_task|rotate_password|push_firmware`), `blob_stage` (`fetch|pull_oci|expose`), `media_manage` (`compose_iso|insert|eject`), `guest_boot_live`, `guest_rpc` (`exec|stream_image|put_file|get_file`), and `verify` (`bmc_hygiene|redfish|inband|boot_evidence`). Plaintext BMC passwords never cross `/mcp`.
- **On-Demand Resources:** `shoal://scripts/{id}`, `shoal://guidance/{id}`, `shoal://jobs/{id}/trace`, and `shoal://primitives/{name}`.
- **Local Stdio Bridge:** For desktop MCP clients that speak stdio instead of Streamable HTTP:
  ```bash
  shoal mcp -api http://127.0.0.1:8088 -token "$SHOAL_API_TOKEN"
  ```

---

## In-Band HTTP Guest Transport (`/v1/guest/*`) & BYO-iPXE (`/v1/boot/*`)

`shoal serve` supports optional native TLS (`SHOAL_TLS_CERT_FILE`, `SHOAL_TLS_KEY_FILE`, or `-tls-cert` / `-tls-key`), explicit guest reachability URL (`SHOAL_GUEST_URL`), and pinned TLS verification (`SHOAL_GUEST_CA_SHA256`, auto-derived from `SHOAL_TLS_CERT_FILE` when unset).

### Guest Transport Endpoints (`/v1/guest/*`)

Exempt from operator `SHOAL_API_TOKEN` and authenticated strictly by ephemeral in-memory per-job guest tokens (`gtok_` bootstrap / `gsess_` session, never persisted or logged):

- **`POST /v1/guest/ready`** (`Authorization: Bearer gtok_...`) — Exchanges a single-use bootstrap token + `GuestHello` JSON for an in-memory `{"session_token": "gsess_..."}` and immediately burns `gtok_`.
- **`GET /v1/guest/poll?wait=25s`** (`Authorization: Bearer gsess_...`) — Long-polls (clamped `1s`–`30s`) for the next `GuestRPCRequest` JSON (`200`), idle timeout (`204 No Content`), or revoked/ended job (`401`).
- **`POST /v1/guest/rpc/{id}/result`** (`Authorization: Bearer gsess_...`) — Submits the `GuestRPCResponse` JSON for in-flight RPC `{id}`.
- **`GET /v1/guest/blobs/{blob_id}`** (`Authorization: Bearer gsess_...`) — Streams a job-pinned blob from `blobstore` with full HTTP `Range` / `Content-Length` support (used by `blob://<blob_id>` in `guest.stream-image` and `guest.exec` `container_tar`). Cross-job and unpinned blob requests return `403`.

### Bring-Your-Own-Netboot Endpoints (`/v1/boot/*`)

Exempt from operator `SHOAL_API_TOKEN` so host iPXE firmware can chain without static credentials:

- **`GET /v1/boot/ipxe?mac=<mac>&uuid=<uuid>`** — Returns a dynamic `#!ipxe` script booting `shoal-live` with a single-use `shoal.token=gtok_...` when an active leased job is armed for that MAC or SMBIOS UUID; otherwise returns `#!ipxe\nexit\n` (`Cache-Control: no-store`).
- **`GET /v1/boot/kernel`**, **`GET /v1/boot/initrd`**, **`GET /v1/boot/squashfs`** — Serves `vmlinuz`, `initrd.gz`, and `filesystem.squashfs` from `SHOAL_LIVE_IMAGE_DIR` (resolving symlinks, with `Range` support).

### `POST /v1/agent/jobs/{id}/guest/boot-live` Transport & Network Fields

`guest.boot-live` accepts optional `boot_delivery` (`"virtual_media"` default | `"ipxe"`), `guest_transport` (`"sol"` default | `"http"`), and `net` (`mode`: `"dhcp"` | `"static"`, `address` CIDR, `gateway`, `dns`, `interface`, `mac`, `vlan` 1–4094). Devices registered via `POST /v1/devices` may also carry default `smbios_uuid`, `macs`, and `guest_net` fields.
