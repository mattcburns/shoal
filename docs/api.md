# Shoal HTTP API Reference

`shoal serve` exposes its control plane and Virtual Media server from a single stdlib `net/http` listener (default `:8088`):

| Path Prefix | Purpose | Auth (`SHOAL_API_TOKEN`) |
|---|---|---|
| `/v1/*` | JSON API (Primitives Kernel, Events, Devices, Discovery, Observe) | Optional `Authorization: Bearer <token>` |
| `POST /mcp` | Streamable HTTP MCP (JSON-RPC 2.0) for remote agents | Same bearer token as `/v1/*` |
| `/iso/*` | Built-in HTTP ISO, `VirtualISO`, and capability-blob server (`GET`/`HEAD`/`Range`) | **Open** (so BMCs can mount Redfish Virtual Media directly) |
| `/healthz`, `/readyz`, `/metrics` | Liveness, readiness, Prometheus-style counters | Open |

---

## MCP (`POST /mcp`)

Remote agents speak [Model Context Protocol](design/mcp-interface.md) JSON-RPC to `POST /mcp`. The route is on unless `SHOAL_MCP_ENABLED=false`. Callers pass `device_id`. BMC passwords are rejected. `events_wait` caps at 60 seconds.

`shoal mcp -api http://127.0.0.1:8088 [-token <tok>]` copies newline-delimited JSON-RPC between a desktop client and that endpoint. `GET /mcp` returns 405. There is no server-sent event stream.

Tool names: `device_list`, `device_set_state`, `script_list`, `script_run`, `job_start`, `job_status`, `job_complete`, `job_cancel`, `events_wait`, `redfish_map`, `redfish_request`, `blob_stage`, `media_manage`, `guest_boot_live`, `guest_rpc`, `verify`.

Resources: `shoal://scripts/{id}`, `shoal://guidance/{id}`, `shoal://jobs/{id}/trace`, `shoal://primitives/{name}`.

A kernel failure is a successful JSON-RPC result with `isError: true` and `structuredContent.code` of `policy_blocked`, `lease_conflict`, `timeout`, `hardware_error`, or `draining`.

## Hub (`shoal hub`)

`shoal hub` is a separate HTTPS process. It is not mounted on `shoal serve`. The bearer token is `SHOAL_HUB_API_TOKEN`. `POST /v1/hub/enroll` and `GET /v1/hub/tunnel` do not use that bearer. Enroll requires TLS plus the bootstrap token, or a client certificate whose `shoal://site/<site_id>` URI matches the body. The tunnel requires a hub-issued client certificate. WebSocket subprotocol `shoal.tunnel.v1`.

| Path | Behavior |
|---|---|
| `GET /healthz`, `GET /readyz` | `200 {"status":"ok"}`. Open. |
| `POST /v1/hub/enroll` | `201` with `client_cert_pem`, `client_key_pem`, `ca_pem`, `expires_at`, `site_id`. The key is returned once. |
| `GET /v1/hub/tunnel` | mTLS WebSocket. The relay opens the control stream first. |
| `GET /v1/devices` | Hub inventory. May include `credential_ref`. Query: `site_id`, `region` or `region_id`, `tenant_id`, `lifecycle_state`, `maintenance_mode`, `tag`. A non-admin caller only sees tenants they hold. |
| `GET /v1/agent/jobs` | Projected jobs. Query: `site_id`, `device_id`, `tenant_id`. Filtered the same way as devices. |
| `POST /v1/hub/catalog` | Admin. Body `id`, `version`, `url`, `sha256`, optional `tenant_id`. The hub signs the row and notifies connected sites. It does not download the archive. |
| `GET /v1/hub/catalog` | Catalog rows visible to the caller. |
| `POST /v1/hub/rollouts` | Admin. Body `script_id`, `device_ids`, optional `tenant_id`, `wave_size`, `failure_threshold`, `params`. Runs the site script runner in waves and pauses at the failure threshold. Draining sites are skipped. Status is in memory and is dropped on hub restart. |
| `GET /v1/hub/rollouts/{id}` | Rollout status. |
| `POST /mcp` | Hub MCP. `device_list` is local and omits `credential_ref` and `bmc_ip`. Other tools need `device_id` or `job_id` and run on the owning site. Plaintext password arguments are rejected. |
| `GET /mcp` | `405`. |
| `/iso`, `/iso/*` | `404`. The hub does not open a tunnel stream for media. |
| other `/v1/*` and `/mcp` | Proxied when the body, path, or query names `device_id` or `job_id`. The hub attaches `X-Shoal-Capability`. Site down is `503 {"error":"site unavailable","code":"unavailable"}`. A tenant the caller cannot use is `403`. |

The break-glass bearer (`SHOAL_HUB_API_TOKEN`) is an admin. When `SHOAL_HUB_OIDC_ISSUER` is set, other bearers are OIDC access tokens. `shoal_access` maps tenant to `viewer`, `operator`, or `admin`. With neither an API token nor an issuer, the hub API stays open.

`shoal relay` forwards proxied HTTP to `SHOAL_RELAY_API_URL` and replaces `Authorization` with the site token (`SHOAL_API_TOKEN`). It forwards `X-Shoal-Capability`. It refuses `/iso` locally. A bundle frame makes the relay `POST /v1/agent/bundles/import` on the site. The site downloads the archive itself.

On the site, `X-Shoal-Capability` is ignored unless `SHOAL_HUB_CAPABILITY_PUB` is set. A missing header still accepts the local bearer. A bad or mismatched capability is rejected. A signed import checks the sha256 of the downloaded bytes and the catalog signature before `Import`.

`shoal route` listens on `SHOAL_ROUTER_ADDR` (default `:8444`). `SHOAL_ROUTER_UPSTREAMS` is `region=url` pairs. `GET /v1/devices` and `GET /v1/agent/jobs` fan out and merge by id. A call that names `device_id` or `job_id` goes to the hub that owns it. `/iso` is `404` and is not forwarded. `/healthz` is local.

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
- **`GET /v1/agent/blobs`**, **`POST /v1/agent/blobs/put`** (`secret: true` for RAM-only secrets + `{{secret:name}}` interpolation), **`POST /v1/agent/blobs/fetch`**, **`POST /v1/agent/blobs/pull-oci`** (surfaces `org.shoal.action.*` OCI labels in `labels`), **`GET /v1/agent/blobs/{id}/inspect-iso[?read_path=...]`**, **`DELETE /v1/agent/blobs/{id}`** (evict unpinned CAS blob), **`POST /v1/agent/blobs/expose`**.
- **`POST /v1/agent/jobs/{id}/media/compose-iso`** (`base: "shoal-live" | "empty" | "<blob_id>"` + `overlays[]`), **`POST /v1/agent/jobs/{id}/media/insert`**, **`POST /v1/agent/jobs/{id}/media/eject`**.
- **`GET /v1/agent/jobs/{id}/console/read`**, **`POST /v1/agent/jobs/{id}/console/expect`**, **`POST /v1/agent/jobs/{id}/console/send`**, **`POST /v1/agent/jobs/{id}/console/screenshot`** (`run_ocr: true`).
- **`POST /v1/agent/jobs/{id}/guest/boot-live`** — Compose `shoal-live` VirtualISO (with overlays + `shoal/guestd.json`), attach Virtual Media, power on / restart host, and wait for `GUEST_READY` over SOL.
- **`POST /v1/agent/jobs/{id}/guest/rpc`** — Framed full-duplex SOL JSON-RPC to `shoal-guestd` (`ping`, `exec` with optional air-gapped `container_tar`, `stream_image` for `.raw`/`.gz`/`.bz2`/`.zst`, `put_file`, `get_file`).

### OOB Verification, Guidance & Operator Scripts (`/v1/agent/*`)
- **`POST /v1/agent/jobs/{id}/verify/bmc-hygiene`** (`oob.bmc_hygiene`), **`POST /v1/agent/jobs/{id}/verify/redfish`** (`oob.redfish`), **`POST /v1/agent/jobs/{id}/verify/inband`** (`oob.inband_guest`: `file_exists`, `file_sha256`, `file_contains`, `json_valid`, `gpt_or_mbr`, `partlabel_exists`, `cmd_zero`), **`POST /v1/agent/jobs/{id}/verify/boot-evidence`** (`oob.sol` / `oob.kvm`).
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
- **`PUT /v1/devices/{id}/credentials`** — Store or update BMC username/password through `secrets.Backend` (`local` ciphertext in `state.db`, Vault, or `SHOAL_SECRETS_CMD`). Omitting `password` on update keeps the existing stored password. A read-only backend returns 501 and does not echo the password.

---

## Discovery (`/v1/discover/*`)

- **`POST /v1/discover/ingest`** — Run hybrid discovery (deterministic Redfish JSON / CSV adapter → confidence gate → optional AI reconciliation → local secrets & directory). Also supports `"kind": "photo"` with `"photo_base64"` when AI vision is configured.
- **`POST /v1/discover/confirm`** — Record an operator-confirmed normalization result into the local JSONL few-shot store (`SHOAL_FEWSHOT_DIR`) to improve future AI reconciliations. Rejects payloads containing secret-shaped keys.

---

## Monitoring / Observe (`/v1/devices/{id}/*`)

- **`GET /v1/devices/{id}/status`** — Aggregated device status (active/latest job state, active task/intent, active `job_id`, last power state, most recent event).
- **`GET /v1/devices/{id}/events?limit=50`** — Recent normalized SEL and OCR events (newest first, max 200).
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
