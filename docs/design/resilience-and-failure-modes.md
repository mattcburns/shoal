# Design: Failure Modes, Crash Recovery, Upgrades & Resilience

**Status:** Approved — Aligned with Architecture Suite  
**Related:** [virtual-iso-overlay.md](./virtual-iso-overlay.md), [lifecycle-workflows.md](./lifecycle-workflows.md), [firmware-and-config.md](./firmware-and-config.md), [artifact-delivery.md](./artifact-delivery.md)  
**Scope:** Systematically analyzing what can go wrong across Shoal's single-binary, zero-copy `VirtualISO` + Redfish + SOL architecture — service crashes, binary/live-image upgrades, mid-provision failures, flaky SOL/BMCs, dangerous firmware flash interruptions, and local disk corruption — and specifying concrete, lightweight mitigations for each.

---

## 1. Failure Mode Matrix (At a Glance)

| # | Failure Mode | Blast Radius Without Mitigation | Shoal Solution |
|---|---|---|---|
| **1** | `shoal serve` crashes / OOMs mid-provision | In-memory `VirtualISO` returns `404`; host hangs; device stuck in `deploying` with CD mounted | Startup orphan reconciliation: **resume** OOB Redfish tasks; **eject media + mark `failed`** for lost `VirtualISO`/SOL stages; sweep `.tmp-*` downloads |
| **2** | Upgrading `shoal` binary or live image while jobs run | Abruptly kills active 5 GB Windows streams & mid-flight SOL sessions | **Graceful Drain mode** (`POST /v1/admin/drain` / `SIGTERM` + `503 /readyz`) + **symlink-versioned `SHOAL_LIVE_IMAGE_DIR`** |
| **3** | Provisioning hangs or fails on host | Host stuck at BIOS/installer error screen indefinitely | Activity-based **SOL stall watcher** + `stage_timeout` + optional **Redfish KVM screenshot** on failure + mandatory `CleanupMediaAndBoot` → `failed` |
| **4** | SOL drops or corrupts bytes | False job failures during reboots; corrupted deep-inspect JSON | Exponential-backoff SOL reconnect across reboots + **CRC32/SHA-256 `SHOAL_ACK`/`SHOAL_NACK`** framing for `DATA` |
| **5** | BMC unreachable during cleanup | Zombie Virtual Media stays mounted and hijacks a future reboot | Persistent **`cleanup_pending: true`** flag retried by background sweeper & next `manage` action |
| **6** | Cancel / crash during firmware flash | Issuing `ForceOff` mid-BIOS/BMC flash can **brick** the motherboard | **`no_power_kill` flash guard**: never force-power-off during firmware flash stages; BMC self-reboot tolerance (`bmc_reconnect_timeout`) |
| **7** | Crash mid-write to local JSON stores or disk full | Corrupted `jobs.json`/`devices.json`; partial 5 GB cached images | **Atomic temp + `fsync` + `os.Rename`** on all stores; pre-download free-space check + LRU eviction of unpinned cache |
| **8** | External caller retries API request after timeout | Duplicate jobs or confusing errors | Per-device exclusive lock (`409 Conflict`) + optional **`Idempotency-Key`** header on action endpoints |

---

## 2. Service Crash & Restart Recovery

Because Shoal keeps `VirtualISO` instances, SOL streams, and sensitive per-host configs (`kickstart`, `config_drive`, `ignition`) **strictly in RAM**, a hard crash (`SIGKILL`, OOM, host power loss) cannot transparently resume a lost `VirtualISO` stream. Instead, Shoal guarantees **deterministic, safe recovery on startup**:

### 2.1 Startup Orphan Reconciliation (`Orchestrator.ReconcileOrphans`)
On startup, `Orchestrator` scans `jobs.json` for every job still in a non-terminal transitional state (`inspecting`, `cleaning`, `deploying`, `maintaining`) and handles each by stage engine:

1. **OOB `redfish` stage with persisted `redfish_task_uri` (Resumable!):**
   - Because `redfish_task_uri` is non-secret and persisted on the durable `JobStage`, Shoal **re-attaches** to the in-flight Redfish `Task` (e.g. an iLO/iDRAC `SimpleUpdate` firmware flash) and polls it to completion — zero lost progress and zero risk of interrupting a firmware flash!
2. **`live_agent`, `iso_overlay`, or `static_iso` stage (Non-Resumable — Safe Cleanup):**
   - The in-memory `VirtualISO` and SOL session are gone.
   - Shoal runs `CleanupMediaAndBoot` against the BMC (eject Virtual Media, clear one-time boot override), marks the job and device **`failed`** with `last_error: "shoal service restarted mid-stage; virtual media ejected"`, and preserves `failed_from_state` so the operator can cleanly `retry` or `manage`.
   - *(If the interrupted stage was flagged `firmware_flash: true`, Shoal ejects Virtual Media ONLY if safe and **never** issues `ForceOff`/`ForceRestart`; see §6.)*
3. **`rescue` state (Stable State):**
   - Since `rescue` boots the stock live image with no per-host secrets, Shoal either re-registers the static `rescue` `VirtualISO` at `/iso/jobs/<job-id>.iso` on startup (keeping the live session alive!) or marks it `failed` if the live-image directory is unavailable.
4. **Artifact Cache Sweep:**
   - Delete any leftover `~/.shoal/artifact-cache/.tmp-*` partial download files and clear stale in-memory job pins.

---

## 3. Zero-Disruption Upgrades (Binary & Live Image)

### 3.1 Graceful Drain for `shoal` Binary Upgrades
To upgrade the single `shoal` binary without killing active installs:
1. Operator (or systemd `ExecStop`) triggers drain via **`POST /v1/admin/drain`** or **`SIGTERM`** (with configurable `SHOAL_DRAIN_TIMEOUT`, default `30m`).
2. While draining:
   - `GET /readyz` immediately returns **`503 Service Unavailable`** (`{"status":"draining","active_jobs":3}`).
   - All new mutating action requests (`POST /v1/devices/*/actions/*`) return **`503 Service Unavailable`** with `Retry-After: 30`.
   - Read endpoints (`GET /v1/*`, `/ui/*`), `/iso/jobs/*`, `/iso/cache/*`, active SOL watches, and in-flight jobs continue running normally until completion. *(Note for `internal/cli/cli.go`: the first `SIGTERM` must enter drain mode and keep `httpSrv` serving `/iso/*` until `Orchestrator.Drain` finishes, calling `httpSrv.Shutdown` only after `active_jobs == 0`.)*
3. As soon as `active_jobs == 0`, Shoal flushes all stores and exits `0` cleanly so systemd/supervisor starts the new binary.
4. A **second `SIGTERM` / `SIGINT`** (or `SHOAL_DRAIN_TIMEOUT` expiry) forces immediate exit; the new binary's startup orphan reconciler cleans up any remaining jobs safely.

### 3.2 Live-Image Bundle Upgrades (`SHOAL_LIVE_IMAGE_DIR`)
**Never overwrite files inside `SHOAL_LIVE_IMAGE_DIR` in place** while `VirtualISO` jobs are active (existing `File.ReadAt` readers would read mismatched sectors from a replaced `filesystem.squashfs`).
- Deploy live-image bundles into versioned directories (e.g. `live-image-2026.11.1/`, `live-image-2026.11.2/`) and point `SHOAL_LIVE_IMAGE_DIR` at a symlink (`live-image-current`).
- `Orchestrator` resolves `filepath.EvalSymlinks(liveImageDir)` at **job start**, so in-flight jobs finish reading `live-image-2026.11.1/` while new jobs immediately use `live-image-2026.11.2/`.

---

## 4. Provisioning & Boot Failure Handling

### 4.1 Pre-Flight Verification Before Rebooting the Host
Before issuing `ForceRestart` on a server, `Orchestrator` verifies:
1. All workflow parameters pass primitive schema validation (`GET /v1/primitives`).
2. All `ArtifactRef`s (`base_iso`, `disk_image`, `payloads`, `firmware`) are downloaded, SHA-256 verified, and pinned in `artifact-cache`.
3. All required OCI container images are pulled and cached in `oci-cache`.
4. `VirtualISO` is registered and `Redfish InsertMedia` succeeds (polling `Inserted == true` on BMCs that attach asynchronously).
- If any pre-flight step fails, the host is **never rebooted** and the job fails fast in seconds.

### 4.2 Detecting & Diagnosing Mid-Boot Failures
| Failure | How Shoal Detects It | Automatic Response |
|---|---|---|
| `shoal-agent` step fails (`select_disk` 0 matches, `wipe` I/O error, `perccli` non-zero) | `SHOAL\|1\|...\|ERROR\|-1\|ERROR\|<detail>` on SOL | `CleanupMediaAndBoot` → `failed` with exact step name, exit code, and full SOL marker log (`GET /v1/jobs/{id}/log`) |
| Host hangs in POST, BIOS, or ESXi `weasel` error screen | **SOL Stall Watcher** (no byte/marker activity for `stall_timeout`, e.g. 5m) or overall `stage_timeout` (e.g. 45m) | Best-effort **Redfish KVM screenshot capture** (on Dell/Supermicro) saved to job diagnostics → `CleanupMediaAndBoot` → `failed` |
| ESXi / ESX 9 `KS.CFG` bad syntax or missing `ks=cdrom` | `logPort=com1` surfaces installer text on SOL; stall watcher fires if it drops to interactive prompt | Screenshot (if supported) + last N lines of raw SOL tail recorded in job error → `CleanupMediaAndBoot` → `failed` |
| Multi-boot `reboot_after: true` fails to come back | Post-reboot boot watchdog timer (e.g. 10m for `SHOAL\|1\|...\|BOOT`) | `CleanupMediaAndBoot` → `failed` with `failed_stage` & `failed_step` preserved |

---

## 5. SOL & BMC Network Flakiness

1. **SOL Reconnect Across Reboots & Transient Drops:**
   - BMC SSH SOL (`vsp` on HPE iLO, `console com2` on iDRAC, `cd /system1/sol1` on Supermicro) frequently drops momentarily when a server resets or switches from UEFI → Linux kernel.
   - `Orchestrator` retries SOL stream reconnects with bounded exponential backoff (`1s → 2s → 4s → 8s`, up to `maxSOLReopens`) during expected reboot windows (stage start, intermediate stage `DONE` → `stages[i+1]`, and `REBOOT_REQUIRED` multi-boot resume) before declaring `ReasonTransport`.
2. **Reliable Deep-Inspect `DATA` Framing:**
   - Covered in [lifecycle-workflows.md](./lifecycle-workflows.md) §5: `printk` quieting, ≤64-char paced lines, per-chunk CRC32, whole-payload SHA-256, and `SHOAL_ACK`/`SHOAL_NACK` selective retransmit.
3. **Zombie Virtual Media Prevention (`cleanup_pending: true`):**
   - If the BMC is temporarily unreachable during `HandleTerminal` (`CleanupMediaAndBoot` fails after retries over `CleanupTimeout = 45s`), Shoal persists **`cleanup_pending: true`** on the device record.
   - A lightweight background sweeper (every 60s) and the next `manage` action retry `CleanupMediaAndBoot` until the BMC confirms Virtual Media is ejected and boot override is cleared — preventing an old ISO from hijacking a future reboot.

---

## 6. Firmware Flash & Power-Cycle Safety (Anti-Bricking Rules)

Firmware flashing is the one operation where naive error recovery can permanently brick hardware. Shoal enforces three strict rules:

1. **Never Force Power-Off During Firmware Flash (`no_power_kill`):**
   - Any `redfish` `firmware_update` stage or `live_agent` step marked `"firmware_flash": true` disables forceful power actions (`ForceOff`, `ForceRestart`, `PowerCycle`) on **cancel**, **timeout**, or **crash recovery**.
   - If canceled or stalled mid-flash, Shoal marks the job `failed` with an explicit warning (`"interrupted during firmware flash — host power left untouched to prevent bricking; verify BMC/host status before power cycling"`) and requires operator confirmation (`manage`).
2. **BMC Self-Reset Tolerance (`bmc_reboot_expected: true`):**
   - Flashing iLO, iDRAC, or Supermicro BMC firmware intentionally reboots the BMC for 2–5 minutes. Shoal suppresses connection-refused/502/503 errors up to `bmc_reconnect_timeout` (default `10m`) and verifies `/redfish/v1/` responds cleanly before advancing.
3. **Cold `PowerCycle` Fallback:**
   - When a step requests `reset_type: "PowerCycle"` (required for many NIC/CPLD/BIOS flashes) and the BMC rejects `PowerCycle` (`400`/`501`), Shoal automatically executes: `ForceOff` → poll `PowerState == "Off"` (up to 30s) → 10s capacitor drain → `On`.

---

## 7. Local Storage & Artifact Cache Resilience

Because Shoal runs as a single static binary backed by local files under `SHOAL_DATA_DIR` (`jobs/jobs.json`, `devices/devices.json`, `telemetry/*.jsonl`, `secrets/`, `oci-cache/`, `artifact-cache/`):

1. **Atomic File Persistence with `fsync` (Crash-Safe JSON Stores):**
   - Every write to `devices.json`, `jobs.json`, `power.json`, and `secrets` writes to `<file>.tmp-<rand>` in the same directory, calls **`tmp.Sync()`** before `tmp.Close()`, and atomically `os.Rename`s over the target so a `SIGKILL` or power cut can never leave an empty or half-written JSON file.
2. **Truncated-Tail Tolerance on Append-Only JSONL (`telemetry/*.jsonl`):**
   - On startup, `readJSONL` must tolerate a corrupt or half-written **final** line caused by an unclean crash (log a `WARN`, truncate back to the last valid newline, and continue booting) rather than refusing to start.
3. **Telemetry JSONL Retention & Compaction:**
   - Bound RAM and startup time on long-running instances by compacting `sensors.jsonl`, `events.jsonl`, and `job_logs.jsonl` by age or size (e.g. `SHOAL_TELEMETRY_RETENTION_DAYS`, default `30`, or compacting atomically when a file exceeds 50 MB).
4. **Pre-Download Disk Space Check & Safe Cache Eviction:**
   - Before pulling a remote `ArtifactRef` with known `Content-Length`, `ArtifactCache` checks available free space (keeping a safety reserve, e.g. 2 GB) and evicts LRU **unpinned** cached files first; if space is still insufficient, fails fast before downloading or touching the BMC.
5. **Checksum Gate Before Cache Commit:**
   - Remote artifacts stream to `.tmp-*` while hashing SHA-256; on mismatch or truncated stream, the temp file is deleted immediately and never promoted into the cache.
6. **Backup/Restore & Future Scaling Boundary:**
   - Backing up Shoal is a simple snapshot of `SHOAL_DATA_DIR` (excluding regenerable `oci-cache/` and `artifact-cache/`).
   - All stores (`jobstore.Store`, `directory.Store`, `telemetry.Store`, `secrets.Backend`) sit behind Go interfaces, allowing a future Postgres/SQLite backend for multi-replica HA without modifying `Orchestrator`, workflows, or the API.

---

## 8. API Idempotency & Safe Retries

- **Per-Device Exclusive Lock:** Attempting any second action while a device is in a transitional state (`inspecting`, `cleaning`, `deploying`, `maintaining`) immediately returns `409 Conflict` with the active `job_id`.
- **Optional `Idempotency-Key` Header:** Callers (external orchestrators, CI, Ansible/Terraform) can pass `Idempotency-Key: <uuid>` on `POST /v1/devices/{id}/actions/*`. Retrying the same key within a window (e.g. 24h) returns the existing `Job` (`200 OK` / `201 Created`) instead of failing with `409` or starting a duplicate workflow.
- **Explicit Failure Recovery (`failed` → `manage` or `retry`):**
  - Failed jobs never silently put a half-wiped or half-configured server back into `available`.
  - Operators or higher-level controllers explicitly inspect `GET /v1/jobs/{id}` + `GET /v1/jobs/{id}/log`, then call either `retry` (re-runs from a clean state after verifying media is ejected) or `manage` (acknowledges failure and moves to `manageable` for inspection/cleaning).
