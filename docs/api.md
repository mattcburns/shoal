# Shoal HTTP API & Built-in Web UI Reference

`shoal serve` exposes three surfaces from one stdlib `net/http` server (default `:8088`):

| Path Prefix | Purpose | Auth (`SHOAL_API_TOKEN`) |
|---|---|---|
| `/v1/*` | JSON API | Optional `Authorization: Bearer <token>` |
| `/ui/*` | Built-in server-rendered Web UI | Optional cookie login using `SHOAL_API_TOKEN` |
| `/iso/*` | Built-in HTTP ISO / VirtualISO server (`GET`/`HEAD`/`Range`) | **Open** (so BMCs can mount Redfish Virtual Media directly) |
| `/healthz`, `/readyz`, `/metrics` | Liveness, readiness, Prometheus-style counters | Open |

---

## Health, Readiness & Metrics

- **`GET /healthz`** → `200 {"status":"ok"}`
- **`GET /readyz`** → `200 {"status":"ok","store":"local"}`
- **`GET /metrics`** → Plain-text Prometheus-style metrics (HTTP request counts, jobs started, etc.)

---

## Built-in ISO & Zero-Copy VirtualISO Server (`/iso/*`)

Enabled when `SHOAL_ISO_DIR` (`-iso-dir`) or `SHOAL_LIVE_IMAGE_DIR` is configured:

- **`GET /iso/`** → JSON list of static files in `SHOAL_ISO_DIR` and active zero-copy VirtualISOs (`{"files":[{"name":"...","size":...,"mod_time":"...","virtual":true}]}`).
- **`GET /iso/<path>`** / **`HEAD /iso/<path>`** → Streams static files, job VirtualISOs (`/iso/jobs/<job-id>.iso`), agent-composed VirtualISOs (`/iso/mounts/<mount-id>.iso`, instrumented to emit `media.first_byte_read` and `media.progress` events at 25%/50%/75%/100%), or capability-scoped blobs (`/iso/blobs/<token>/<filename>`) with `Content-Type: application/octet-stream`, `Accept-Ranges: bytes`, and full `206 Partial Content` HTTP Range support.

---

## Devices & Credentials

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
- **`GET /v1/devices/{id}/credentials`** — Non-secret view (`username`, `has_password`, `credential_ref`, `bmc_ip`). Never returns passwords.
- **`PUT /v1/devices/{id}/credentials`** — Store or update BMC username/password in the local secrets store (`~/.shoal/secrets/`). Omitting `password` on update keeps the existing stored password.

---

## Discovery (`/v1/discover/*`)

- **`POST /v1/discover/ingest`** — Run hybrid discovery (deterministic Redfish JSON / CSV adapter → confidence gate → optional AI reconciliation → local secrets & directory). Also supports `"kind": "photo"` with `"photo_base64"` when AI vision is configured.
- **`POST /v1/discover/confirm`** — Record an operator-confirmed normalization result into the local JSONL few-shot store (`SHOAL_FEWSHOT_DIR`) to improve future AI reconciliations. Rejects payloads containing secret-shaped keys.

---

## Monitoring / Observe (`/v1/devices/{id}/*`)

- **`GET /v1/devices/{id}/status`** — Aggregated device status (latest job lifecycle state, phase, percent, active job ID, last power state, most recent event).
- **`GET /v1/devices/{id}/events?limit=50`** — Recent normalized SEL and OCR events (newest first, max 200).
- **`GET /v1/devices/{id}/sensors?limit=100`** — Latest thermal/power sensor poll snapshot (or time-series when `since=<RFC3339>` is set).
- **`GET /v1/devices/{id}/firmware?limit=200`** — Latest Redfish `UpdateService/FirmwareInventory` snapshot.
- **`GET /v1/devices/{id}/jobs?limit=50`** — Provisioning/deprovisioning job history for the device.
- **`POST /v1/devices/{id}/poll`** — Trigger an immediate Redfish poll (SEL, sensors, firmware, power).
  ```json
  { "bmc_endpoint": "https://192.168.1.100", "system_id": "" }
  ```
- **`POST /v1/devices/{id}/power`** — Execute a Redfish `ComputerSystem.Reset` action (`On`, `ForceOff`, `ForceRestart`, `GracefulRestart`, `GracefulShutdown`).
  ```json
  { "bmc_endpoint": "https://192.168.1.100", "reset_type": "ForceRestart" }
  ```

---

## Provisioning / Jobs (`/v1/jobs*`)

- **`POST /v1/jobs`** — Start an asynchronous provisioning or deprovisioning job. Returns `201 Created` as soon as the job is durable; BMC bring-up continues in the background (poll `GET /v1/jobs/{id}` for progress).
  ```json
  {
    "device_id": "C784MH3",
    "bmc_endpoint": "https://192.168.1.100",
    "serial_transport": "redfish_sol",
    "agent_plan": {
      "kind": "install",
      "steps": [
        { "name": "raid", "phase": "RAID_CONFIG", "image": "nexus.local/shoal/perccli:1.2", "args": ["/c0", "set", "jbod=on"] },
        { "name": "wipe", "phase": "DISK_PREP", "builtin": "wipe", "target": "/dev/sda", "wipe_level": "discard" }
      ]
    },
    "debug_save_iso": false
  }
  ```
  Key optional fields:
  - `kind`: `"install"` (default) or `"deprovision"` (requires `prep: "wipe_only"`, `wipe_level: "discard"|"zero"`, `approve_destruct: true`, transitions device to `ready` and powers host off on completion).
  - `iso_url`: Explicit BMC-reachable ISO URL (optional when `agent_plan` + `SHOAL_LIVE_IMAGE_DIR` or a stored `profile_ref` + `SHOAL_ISO_BASE_URL` is used).
  - `serial_transport`: `"redfish_sol"` (default) or `"tcp_sol"` (requires `serial_target: "<host>:<port>"` for QEMU/KVM lab VMs).
  - `install_strategy`: `"image_write"` (default), `"simulate"`, `"scripted_iso"` (Ubuntu/Flatcar + seed), or `"operator_iso"` (ESXi/Windows coarse timeout).
  - `debug_save_iso`: When `true`, writes the generated per-job ISO and `.layout.txt` sector map to `SHOAL_ISO_DEBUG_DIR` (off by default).
- **`GET /v1/jobs/{id}`** — Poll current job state, phase, percent, stages, and error text.
- **`GET /v1/jobs/{id}/log?limit=100`** — Chronological `SHOAL|1|...` SOL marker log lines persisted for the job.
- **`POST /v1/jobs/{id}/cancel`** — Cancel an active job, trigger mandatory BMC cleanup (eject Virtual Media + clear boot override), and unregister/remove ephemeral job media.

---

## Profiles (`/v1/profiles`)

- **`GET /v1/profiles`** — List stored provisioning profiles from `SHOAL_PROFILE_DIR` (generated/approved via `shoal profile ...`).

---

## Agentic Primitives, Causal Event Stream & Guidance (`/v1/primitives*`, `/v1/events/*`, `/v1/agent/*`)

See **[docs/design/agentic-primitives-experiment.md](design/agentic-primitives-experiment.md)** for full architecture and CLI usage (`shoal <group> <verb> -json`). Error responses return structured JSON (`{"code":"...","error":"..."}`) mapped deterministically to HTTP status codes (`400`/`404` → CLI exit `2`, `401`/`403` → exit `3`, `409` → exit `4`, `408`/`504` → exit `5`, `502`/`503` → exit `6`).

### Self-Discovery
- **`GET /v1/primitives[?group=<group>]`** — Machine-readable catalog of all agentic primitives, CLI flags, capability gates, and examples.
- **`GET /v1/primitives/{name}`** — Detailed specification for a single primitive (e.g. `guest.boot-live`, `verify.inband`).

### Unified Causal Event Ledger (`/v1/events/*`)
- **`GET /v1/events/since?job_id=<id>&device_id=<id>&after_seq=<N>&types=<csv>&limit=200`** — Incremental non-blocking catch-up from the in-RAM hot ring / active-job pin.
- **`GET /v1/events/wait?job_id=<id>&after_seq=<N>&until=<csv>&timeout=2m`** — Reactive blocking wait; returns immediately (<1 ms wakeup) when any matching event type arrives (e.g. `media.first_byte_read,guest.ready`).
- **`GET /v1/events/history?device_id=<id>&since=24h&types=<csv>&limit=100`** — Cross-job historical query across sealed `seg-*.jsonl` segments.

### Safety Lease, Jobs & Dynamic Plan Ledger (`/v1/agent/jobs*`)
- **`POST /v1/agent/jobs`** — Acquire an exclusive device lease, probe Redfish hardware fingerprint (resolving `system_id` by ID or `Name`), and return Turn-0 `matched_guidance`. Supports `allow_disruptive`, `allow_destructive`, and `allow_credential_mutation` gates.
- **`GET /v1/agent/jobs[?device_id=<id>]`** / **`GET /v1/agent/jobs/{id}`** — List or inspect leased agent jobs, active `plan`, recorded `verifications`, and `latest_seq`.
- **`POST /v1/agent/jobs/{id}/complete`** — Require passing `oob.bmc_hygiene` verification, emit a `VerificationReceipt`, tear down ephemeral VirtualISOs/SOL/RAM secrets, and release the device lease (unless `hold_rescue: true`).
- **`POST /v1/agent/jobs/{id}/cancel`** — Abort job, run best-effort BMC VirtualMedia/BootOverride cleanup (respecting `flash_lock`), and release the lease.
- **`PUT /v1/agent/jobs/{id}/plan`** — Initialize or revise the dynamic `PlanLedger` (`tasks[]` + `rationale`).
- **`POST /v1/agent/jobs/{id}/plan/checkpoint`** — Update a task's status (`pending|in_progress|done|failed|skipped`) and `evidence`.
- **`POST /v1/agent/jobs/{id}/plan/pause`** — Park job in `awaiting_approval` when unexpected hardware/disk state requires operator confirmation.

### Leased Redfish, Blobs, Zero-Copy Media, Console & Interactive Guest (`/v1/agent/*`)
- **`GET /v1/agent/jobs/{id}/redfish/map`** — Fast Redfish topology discovery (`Systems`, `Managers`, `Chassis`, `UpdateService`, `VirtualMedia`, `AllowableValues`).
- **`POST /v1/agent/jobs/{id}/redfish/request`** — Brokered `GET`/`POST`/`PATCH`/`DELETE` pinned to the leased BMC (auto `If-Match` `ETag` retry, secret redaction, `allow_disruptive` & `flash_lock` enforcement).
- **`POST /v1/agent/jobs/{id}/redfish/wait-task`** — Poll a Redfish `Task` URI to terminal state (with optional `bmc_reboot_expected: true` tolerance).
- **`GET /v1/agent/blobs`**, **`POST /v1/agent/blobs/put`** (`secret: true` for RAM-only secrets + `{{secret:name}}` interpolation), **`POST /v1/agent/blobs/fetch`**, **`POST /v1/agent/blobs/pull-oci`**, **`GET /v1/agent/blobs/{id}/inspect-iso[?read_path=...]`**, **`POST /v1/agent/blobs/expose`**.
- **`POST /v1/agent/jobs/{id}/media/compose-iso`** (`base: "shoal-live" | "empty" | "<blob_id>"` + `overlays[]`), **`POST /v1/agent/jobs/{id}/media/insert`**, **`POST /v1/agent/jobs/{id}/media/eject`**.
- **`GET /v1/agent/jobs/{id}/console/read`**, **`POST /v1/agent/jobs/{id}/console/expect`**, **`POST /v1/agent/jobs/{id}/console/send`**, **`POST /v1/agent/jobs/{id}/console/screenshot`** (`run_ocr: true`).
- **`POST /v1/agent/jobs/{id}/guest/boot-live`** — Compose `shoal-live` VirtualISO (with overlays + `shoal/guestd.json`), attach Virtual Media, power on / restart host, and wait for `GUEST_READY` over SOL.
- **`POST /v1/agent/jobs/{id}/guest/rpc`** — Framed full-duplex SOL JSON-RPC to `shoal-guestd` (`ping`, `exec` with optional air-gapped `container_tar`, `stream_image` for `.raw`/`.gz`/`.bz2`/`.zst`, `put_file`, `get_file`).

### OOB Verification & Guidance Store (`/v1/agent/*`)
- **`POST /v1/agent/jobs/{id}/verify/bmc-hygiene`** (`oob.bmc_hygiene`), **`POST /v1/agent/jobs/{id}/verify/redfish`** (`oob.redfish`), **`POST /v1/agent/jobs/{id}/verify/inband`** (`oob.inband_guest`: `file_exists`, `file_sha256`, `file_contains`, `json_valid`, `gpt_or_mbr`, `partlabel_exists`, `cmd_zero`), **`POST /v1/agent/jobs/{id}/verify/boot-evidence`** (`oob.sol` / `oob.kvm`).
- **`GET /v1/agent/jobs/{id}/guidance`**, **`GET /v1/agent/guidance[?q=...&tags=...]`**, **`GET /v1/agent/guidance/{id}`**, **`POST /v1/agent/guidance`** (saves Markdown `quirk` or verified `runbook` under `SHOAL_DATA_DIR/knowledge/`), **`POST /v1/agent/guidance/{id}/feedback`** (`helped` | `outdated`).

---

## Built-in Web UI (`/ui/*`)

Open `http://<shoal-host>:8088/ui/` in any browser for:
- **Devices list & Add Device form** (`/ui/devices`)
- **Device Status tab** — live job status, Start/Deprovision/Cancel buttons, Power control, BMC credential editor
- **Events**, **Jobs** (with expandable SOL marker logs), **Sensors**, and **Firmware** tabs (with one-click **Poll BMC**)
