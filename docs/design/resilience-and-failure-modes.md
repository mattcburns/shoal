# Design: Failure Modes, Crash Recovery, Artifact Cache Hygiene & Upgrade Resilience

**Status:** Core Safety Gates Implemented (`deviceLeases`, `flash_lock`, `eventlog` Tail Recovery, `SHOAL_NACK`); Startup Drain/Sweeper Tracked in [primitives-foundation-and-playbooks.md](./primitives-foundation-and-playbooks.md)  
**Related:** [../primitives-kernel.md](../primitives-kernel.md), [primitives-foundation-and-playbooks.md](./primitives-foundation-and-playbooks.md), [firmware-and-config.md](./firmware-and-config.md), [app-observability.md](./app-observability.md)  
**Scope:** Systematically covering failure modes across Shoal's single-binary `Primitives Kernel` — daemon crashes, zero-disruption binary/live-image upgrades, flaky BMC/SOL links, anti-bricking firmware guards, zombie Virtual Media cleanup, local store crash safety, and `blobstore` disk/SSRF guardrails.

---

## 1. Failure Mode Matrix

| # | Failure Mode | Blast Radius Without Mitigation | Shoal Mitigation on `Primitives Kernel` |
|---|---|---|---|
| **1** | `shoal serve` crashes / OOMs mid-job | In-RAM `/iso/mounts/*.iso` disappears (`404`); server left leased with Virtual CD inserted | **Startup orphan reconciliation (`Kernel.ReconcileOrphans`):** Re-attach persisted `redfish_task_uri` for OOB flashes; respect `flash_lock`; otherwise run `CleanupMediaAndBoot`, append `lease.orphan_recovered` + `job.failed`, and sweep `.tmp-*` blobs |
| **2** | Upgrading `shoal` binary or `live-image` while jobs are active | Kills active multi-GiB `VirtualISO` HTTP `Range` streams & open `shoal-guestd` SOL sessions | **Graceful Drain (`SIGTERM` / `POST /v1/admin/drain` + `503 /readyz`)** keeping `/iso/mounts/*` & active leases running until `active_jobs == 0` + **symlink-versioned `SHOAL_LIVE_IMAGE_DIR`** (`EvalSymlinks` per job) |
| **3** | Host hangs in BIOS POST, GRUB, or installer prompt | Server sits stuck indefinitely with no progress | **`media.first_byte_read` ground-truth event** + `console.expect -stall-timeout` + `console.screenshot -ocr` + `EnsureCleanExit` |
| **4** | SOL drops across host resets or corrupts UART bytes | Dropped RPC commands or corrupted `lsblk`/file transfers | Automatic SOL session reconnect + `<80`-col `CRC32` + `SHA-256` framing with **`SHOAL_NACK` / `RPC_NACK`** selective retransmit *(implemented)* |
| **5** | BMC temporarily unreachable at `job cancel` / `complete` | Zombie Virtual Media stays inserted on BMC and hijacks a future reboot | Persistent **`cleanup_pending: true`** flag on `DeviceIdentity` retried every 60s by background sweeper until BMC confirms media ejected |
| **6** | Cancel, timeout, or crash during BIOS/NIC/BMC flash | Issuing `ForceOff` mid-SPI flash permanently bricks hardware | **`flash_lock` (`kernel.go`, *implemented*):** Blocks `ForceOff`, `ForceRestart`, and `PowerCycle` across API calls, `job cancel`, and crash recovery + `-bmc-reboot-expected` tolerance |
| **7** | `SIGKILL` mid-write to local stores or disk exhaustion on pull | Torn JSON/JSONL files; partial multi-GiB downloads filling disk | Atomic `.tmp` + `fsync` + `os.Rename` on JSON stores; `eventlog` torn-tail truncation on startup *(implemented)*; pre-download free-space check + LRU eviction of unpinned `blobstore` items |
| **8** | Client/agent retries `job start` or `script run` on network blip | Confusing duplicate-lease errors | Exclusive `deviceLeases` (`409 Conflict` / CLI exit `4`, *implemented*) + optional `Idempotency-Key` header |

---

## 2. Daemon Crash & Startup Orphan Recovery (`Kernel.ReconcileOrphans`)

Because `VirtualISO` mounts (`/iso/mounts/*`), open SOL sessions, and `-secret` blobs live strictly in `shoal serve` RAM, a hard process crash (`SIGKILL`, host power loss) cannot resume an interrupted `VirtualISO` stream — instead, `shoal serve` guarantees **safe, deterministic recovery on startup**:

1. **In-Flight OOB Redfish Task (`redfish_task_uri` persisted on `AgentJob`):**
   - Re-attaches to `/redfish/v1/TaskService/Tasks/{id}` (e.g. an iLO/iDRAC `SimpleUpdate`) and polls it to completion without interrupting the BMC.
2. **Interrupted `flash_lock: true` Job:**
   - Marks the job `failed` (`"shoal service restarted during firmware flash; host power left untouched"`), transitions the device to `failed`, and **never** issues a power reset.
3. **Interrupted `VirtualISO` / `shoal-guestd` Job (`flash_lock: false`):**
   - Runs `CleanupMediaAndBoot` on the BMC (or sets `cleanup_pending: true` if the BMC is unreachable), appends `lease.orphan_recovered` and `job.failed` to `eventlog`, transitions the device to `failed`, and releases the in-memory lease.
4. **`-hold-rescue` Sessions:**
   - Because stock rescue mode carries zero RAM secrets, `shoal serve` can either re-register the base `shoal-live` `VirtualISO` or release cleanly on operator `job cancel`.

---

## 3. Zero-Disruption Upgrades (Daemon Binary & Live-Image Symlinks)

### 3.1 Graceful Drain (`SIGTERM` / `POST /v1/admin/drain`)
1. First `SIGTERM` (or `POST /v1/admin/drain`, bounded by `SHOAL_DRAIN_TIMEOUT`, default `30m`) flips `draining = true`:
   - `GET /readyz` returns `503 Service Unavailable` (`{"status":"draining","active_jobs":N}`).
   - New `POST /v1/agent/jobs` and `shoal script run` calls return `503` (`Retry-After: 30`), while **existing leased jobs** (`redfish.*`, `guest.*`, `verify.*`, `job complete`) and active `/iso/mounts/*` HTTP `Range` streams continue uninterrupted!
2. Once `active_jobs == 0`, `shoal serve` flushes `eventlog` and exits `0`. A second `SIGTERM`/`SIGINT` forces immediate exit.

### 3.2 Atomic Live-Image Upgrades (`SHOAL_LIVE_IMAGE_DIR`)
- `rebuild-shoal.yml` extracts each live-image build into a content-hashed directory (`live-images/containers-<hash>/`) and atomically swaps the `live-image-current` symlink.
- Resolving `filepath.EvalSymlinks(liveImageDir)` when composing each `VirtualISO` ensures in-flight jobs keep reading from their original immutable directory while new jobs pick up the upgraded kernel/squashfs immediately.

---

## 4. `blobstore` Pull Cache, Disk Space & SSRF Guardrails (`internal/common/blobstore`)

Shoal acts as a **pull-and-cache broker**, never a general-purpose file-hosting/RBAC server:
- **Zero-Copy Local + Singleflight Remote Pulls *(Implemented)*:** `shoal blob fetch` references `SHOAL_ISO_DIR` files in place (`0` copied bytes) and deduplicates concurrent remote HTTP(S) / S3 presigned URL downloads via singleflight into `.tmp-*`, verifying `sha256` on the fly before atomic `os.Rename` and redacting query-string signatures (`?X-Amz-Signature=...`) from metadata and logs.
- **Active-Job Pinning & Bounded LRU Eviction:** Running jobs pin referenced blobs (`ReleaseJob` unpins on lease exit). Setting `SHOAL_ARTIFACT_CACHE_MAX_GB` (plus a pre-download free-disk-space reserve check, e.g. `2 GiB`) evicts unpinned remote blobs in LRU order before pulling large OS images, and `DELETE /v1/agent/blobs/{id}` (`shoal blob evict`) allows manual eviction (`409` if pinned; never deletes operator files in `SHOAL_ISO_DIR`).
- **Outbound Auth, Custom CA & SSRF Allowlist:** Optional `SHOAL_ARTIFACT_USER`/`PASS`/`BEARER_TOKEN`, `SHOAL_ARTIFACT_CA_FILE`, and `SHOAL_ARTIFACT_ALLOWED_HOSTS` (hostname/suffix allowlist) lock down remote pulls when `shoal serve` runs in shared environments.
