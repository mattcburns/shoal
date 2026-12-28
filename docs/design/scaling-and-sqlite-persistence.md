# Design: Single-Instance Scaling & Embedded SQLite Persistence

**Status:** Phases S1–S4 Implemented  
**Related:** [implementation-roadmap.md](./implementation-roadmap.md), [storage-and-secrets.md](./storage-and-secrets.md), [resilience-and-failure-modes.md](./resilience-and-failure-modes.md), [switch-deployment.md](./switch-deployment.md), [access-control-rbac-audit.md](./access-control-rbac-audit.md), [app-observability.md](./app-observability.md), [testing-strategy-and-e2e.md](./testing-strategy-and-e2e.md)  
**Scope:** Scaling a single `shoal serve` instance by 10x–50x across both pod servers (2,000–10,000+ managed servers, 60–150+ concurrent provisioning waves, 200–500+ concurrent in-band sanitizations) and ToR switches (48–100+ servers, 10–25 concurrent pass-through boots, zero flash writes for telemetry/blobs) via runtime hot-path fixes (Phase S1), clean-cutover embedded pure-Go SQLite persistence via `modernc.org/sqlite` (Phase S2), native SQL cursor pagination/hot-cold jobs/async scripts (Phase S3), and scale benchmarks/stress labs (Phase S4). No backwards-compatibility shims or legacy file migration importers—Shoal is pre-release and cuts over cleanly.

---

## 1. Measured Baseline & Code-Level Bottlenecks (Current State)

SQLite alone will not remove Shoal's immediate scaling walls. Before changing persistence engines, the runtime contains concrete concurrency, locking, syscall, and memory-bound bottlenecks that cap single-instance throughput well ahead of Go runtime or hardware limits.

### 1.1 Current Capacity Envelope (As Built on `master`)

| Dimension | Standard Host (4–8 vCPU, 8–16 GB RAM, 10 Gbps, NVMe) | ToR Switch (`SHOAL_STORAGE_PROFILE=switch`, 2 vCPU, 2 GB RAM, 1 Gbps mgmt) | Primary Limiting Factor Today |
|---|---|---|---|
| **Managed inventory (no telemetry eviction)** | ~60–100 servers *(hard API cap at 200 without label filters)* | ~20–48 servers (1 rack) | Sequential poller + global 4,000-sensor / 2,000-firmware ring + `GET /v1/devices` 200-item cap |
| **Concurrent provisioning (Virtual Media + OS deploy)** | ~15–30 servers | ~3–6 servers | `seediso` open/close per 32 KB read + global `Kernel.mu` lock per chunk + shared `RangeReader` mutex on switch |
| **Concurrent cleaning — in-band (`guest.sanitize`)** | ~20–40 booting in a wave; ~100+ actively erasing | ~4–8 booting in a wave; ~30–48 actively erasing | Boot wave hits VirtualISO hot path; once booted, erase runs locally on target drives |
| **Concurrent cleaning — OOB (`redfish.sanitize`)** | ~100–200+ servers | ~48 servers (full rack) | Minimal Shoal load (1 Redfish POST + task polling) |
| **Control-plane API RPS (with `shoal_ak_*` keys)** | ~100–200 req/s (4 vCPU) | ~25–50 req/s | Uncached Argon2id (`19 MiB` / ~20 ms CPU) on every API-key HTTP/MCP request |
| **Historical jobs before latency stalls** | ~2,000–5,000 total jobs | ~500–1,000 total jobs | All jobs kept in RAM; `seedPollTargets` JSON-clones all jobs every 30s under `Kernel.mu` |

### 1.2 Bottleneck Inventory (Exact Packages & Files)

1. **Sequential Background Poller & Unbounded SEL Dedup (`internal/observe/poll/poller.go`, `internal/common/redfish/client.go`, `internal/cli/cli.go`):**
   - `Poller.Run` calls `p.PollOnce(ctx, t)` one target at a time inside a single `for` loop in `pollAll()`, even though `PollOnce` holds a semaphore sized by `SHOAL_MAX_CONCURRENT_POLLS` (`32` standard / `8` switch).
   - Each `PollOnce` opens a fresh Redfish `http.Transport` and fetches collection members serially (`MaxConcurrent: 1` in `internal/common/redfish/rfclient.go`). Unreachable BMCs block the entire loop up to request timeout.
   - `poller.seenSEL` grows per device without bound and is never evicted in `RemoveTarget`.
   - `seedPollTargets` in `internal/cli/cli.go` calls `jobs.ListJobs("")` every 30 seconds across all historical jobs.
2. **Global Telemetry Ring Eviction & Per-Reading Disk Syscalls (`internal/common/telemetry/memory.go`, `internal/common/telemetry/file.go`):**
   - `Memory` caps `maxSensors = 4000` and `maxFirmware = 2000` globally across all devices combined, and `telemetry.FileStore` serves all reads from this same `Memory` struct. Past ~80–120 servers, newer polls evict older devices' latest sensor and firmware snapshots.
   - `FileStore.appendJSONL` opens, writes, and closes `sensors.jsonl` / `firmware.jsonl` once per individual reading (40+ open/close syscalls per server poll) and rewrites `power.json` on every poll.
3. **200-Item API Cap & Monolithic Directory Rewrite (`internal/api/server.go`, `internal/api/directory.go`, `internal/common/directory/store.go`):**
   - `maxListLimit = 200` and `handleListDevices` slices `filtered[:limit]` with no offset or cursor token.
   - `directory.FileStore` marshals and atomically rewrites the entire `devices.json` map on every single lifecycle/state/label update.
4. **VirtualISO Hot Path & Pass-Through Thrashing (`internal/common/seediso/iso9660.go`, `internal/primitives/kernel.go`, `internal/common/blobstore/range_reader.go`, `internal/common/blobstore/store.go`):**
   - `virtualISOReader.Read` calls `openRootFile(ext.path)` (`os.OpenRoot` + `Open` + `ReadAt` + 2x `Close`) on every ~32 KB `http.ServeContent` read chunk.
   - `Kernel.onMountBytesRead` acquires the global `Kernel.mu` mutex on every 32 KB ISO read chunk to update `j.Mounts[i].BytesServed`, contending with `StartJob`, `GetJob`, `ListJobs`, `CheckpointTask`, and guest RPC operations.
   - Under `SHOAL_STORAGE_PROFILE=switch` (or remote `shoal-live`), concurrent jobs sharing the same remote ISO URL contend on a single `RangeReader` protected by one mutex and one 4 MB cache window (`r.cache`), causing read amplification and serializing concurrent boots.
   - `blobstore.Store.ReleaseJob` unpins blobs and frees RAM/exposures but leaves unpinned `passthroughRefs` in memory.
5. **Uncached Argon2id Verification (`internal/common/auth/store.go`):**
   - `hashKeySecret` runs `argon2.IDKey(..., t=1, m=19*1024, p=1, len=32)` on every `shoal_ak_*` authenticated HTTP/MCP request with no short-TTL verified-digest cache.
   - Static `SHOAL_API_TOKEN`, OIDC JWTs, and guest `gsess_*` tokens do not hit this path.
6. **O(N) Eventlog Ring Shift & Global Waiter Broadcast (`internal/common/eventlog/memory.go`):**
   - Once the 8,192-event ring fills, every `Append` calls `copy(m.ring, m.ring[1:])` under `m.mu.Lock()`.
   - A single global `m.notify` channel wakes every active `events.wait` listener across all jobs and devices on every event append.
7. **Unbounded Job RAM, JSON Cloning, Sync Script Runs & Audit `fsync` (`internal/primitives/kernel.go`, `internal/api/scripts.go`, `internal/common/audit/store.go`):**
   - `Kernel.loadJobs` loads every historical job JSON into `k.jobs` on startup and never evicts completed jobs.
   - `cloneJob` executes `json.Marshal` + `json.Unmarshal` while holding `k.mu.Lock()`.
   - `POST /v1/agent/scripts/{id}/run` executes synchronously, holding the HTTP request open for multi-hour wipe or bulk provisioning workflows.
   - `audit.SegmentedFileStore.Append` calls `activeFile.Sync()` under a global mutex on every mutating HTTP request (~50–150 ops/s on switch eMMC or spinning disks).
   - `sanitize.Store` and `attest.Store` also retain all historical certificates and receipts in RAM without pagination or eviction.

---

## 2. Target Scale Envelope (After Phases S1–S4)

| Dimension | Standard Server (8 vCPU, 16 GB RAM, 10 Gbps, NVMe) | ToR Switch (`SHOAL_STORAGE_PROFILE=switch`, 2 vCPU, 2 GB RAM, 1 Gbps mgmt) |
|---|---|---|
| **Managed inventory (polled & queryable)** | 2,000–10,000+ servers | 48–100+ servers (1–2 racks) |
| **Concurrent provisioning waves (VirtualISO)** | 60–150+ servers (NIC / BMC-network limited) | 10–25 servers (1 Gbps mgmt-port limited) |
| **Concurrent cleaning — in-band (`guest.sanitize`)** | 200–500+ servers (staggered boot waves) | 48–100 servers |
| **Concurrent cleaning — OOB (`redfish.sanitize`)** | 500+ servers | 48–100 servers |
| **Control-plane API RPS (with `shoal_ak_*` keys)** | 5,000+ req/s | 1,000+ req/s |
| **Historical jobs / receipts / audit records** | 100,000s–millions of rows (indexed on disk, constant RAM) | 10,000s of rows (bounded WAL on flash) |

> **Architectural note:** Active Shoal processes hold live physical state (open SOL sockets, VirtualISO range streams, `gsess_*` long-polls, local BMC VRF reachability). Horizontal scale beyond a single pod/rack remains failure-domain sharding (one `shoal serve` per rack/row/pod behind an external control plane consuming `/v1/*`, `/v1/events/since`, and `/mcp`).

---

## 3. Phase S1 — Runtime Hot-Path & Concurrency Fixes (Zero Added Dependencies)

**Status:** Implemented

Phase S1 unlocks an immediate ~10x–20x throughput improvement with zero new `go.mod` dependencies and no storage-format breaking changes.

### 3.1 Concurrent Poller (`internal/observe/poll/poller.go`, `internal/common/redfish/`)
- Fan out due targets in `pollAll()` across bounded worker goroutines gated by `p.sem` (`SHOAL_MAX_CONCURRENT_POLLS`).
- Track an `inFlight map[string]bool` set so slow or timed-out BMCs are never double-polled across ticks.
- Add per-device exponential backoff on consecutive failures (e.g., base `WatchInterval`, capped at 15–30 minutes, reset on success) so offline BMCs do not starve healthy workers.
- Reuse idle HTTP connections cleanly and bound `Redfish` client transport lifecycle to avoid leaking sockets across polls.
- Cap `seenSEL[deviceID]` with a bounded ring (e.g., 500 keys per device) and delete entries for removed devices inside `RemoveTarget`.

### 3.2 Zero-Lock, Zero-Reopen VirtualISO & Multi-Slot Pass-Through
- **Persistent backing file descriptors (`internal/common/seediso/iso9660.go`):** Open each unique backing file path once when composing a `VirtualISO` (or via a shared read-only handle table) and expose `Close()` invoked by `VirtualISORegistry.Unregister` instead of `os.OpenRoot` + `Open` + `Close` per 32 KB `Read()`.
- **Lock-free mount progress tracking (`internal/primitives/kernel.go`):** Remove `k.mu.Lock()` from `onMountBytesRead`. Keep `firstByteRead`, `bytesServed`, and `lastMilestonePct` purely in atomics on `mountTracker`, folding live values into `AgentJob` snapshots only during `GetJob`, `ListJobs`, or 25% milestone persistence.
- **Multi-slot block-cached `RangeReader` (`internal/common/blobstore/range_reader.go`):** Replace the single `r.mu` + single 4 MB `r.cache` slice with a fixed-size multi-slot block cache (e.g., 4–8 x 1 MB blocks bounded by `SHOAL_PASSTHROUGH_BUFFER_MB`) and per-block singleflight coalescing so staggered concurrent switch boots share hot blocks without serializing behind one mutex or thrashing each other.
- **Pass-through eviction (`internal/common/blobstore/store.go`):** Evict unpinned `passthroughRefs` during `ReleaseJob` so expired remote ISO handles do not leak across jobs.

### 3.3 API-Key Verification Cache (`internal/common/auth/store.go`)
- Add a bounded in-memory LRU cache keyed by `(keyID, HMAC-SHA256(secret))` with a process-local MAC key, storing a short TTL (e.g., 60 seconds) of verified API-key principals. Argon2id remains the password verifier; the MAC is only a cache lookup digest.
- Invalidate entries immediately on `UpdateKey`, `RevokeKey`, and `DeleteKey` (and keep negative lookups uncached or strictly rate-limited).
- Eliminates repeated 19 MiB Argon2id allocations on steady-state authenticated polling and MCP traffic.

### 3.4 O(1) Eventlog Ring & Scoped Waiters (`internal/common/eventlog/memory.go`)
- Replace `copy(m.ring, m.ring[1:])` with a fixed-capacity circular buffer indexed by `(head, count)`.
- Partition `Wait()` notification channels by `jobID`, `deviceID`, and global wildcard so `events.wait` on one job only wakes listeners interested in that scope.

### 3.5 Direct Struct Copy & Active-Lease Polling Seed (`internal/primitives/kernel.go`, `internal/cli/cli.go`)
- Replace `cloneJob`'s `json.Marshal` + `json.Unmarshal` round-trip with a deterministic Go struct deep-copy helper.
- Decouple `seedPollTargets` from scanning all historical jobs via `jobs.ListJobs("")`; inspect only active lease-holding jobs (and directory devices).

---

## 4. Phase S2 — Clean-Cutover Embedded SQLite Persistence (`modernc.org/sqlite`)

Phase S2 lands **before** pagination and hot/cold caching so we build SQL queries, indexes, and cursor pagination once directly on SQLite instead of twice.

> **Hard Clean-Cutover Rule (Pre-Release):** Shoal is not in the wild yet. Phase S2 performs a **strict clean cutover**: delete the 8 legacy JSON/JSONL file stores outright (`directory.FileStore`, direct `jobs/*.json` persistence, `eventlog.SegmentedFileStore`, `telemetry.FileStore`, `audit.SegmentedFileStore`, file-backed `auth.Store`, `attest.Store`, and `sanitize.Store`). Zero JSON/JSONL migration importers, zero dual-backend flags, and zero legacy file compatibility shims. Keep only in-memory stores where needed for fast unit tests (and `file::memory:?cache=shared` for `telemetry.db` under `SHOAL_STORAGE_PROFILE=switch`).

### 4.1 Storage Boundary: What Moves to SQLite vs. What Stays on Disk

| Category | Stores | Target Backing | Rationale |
|---|---|---|---|
| **Structured operational & queryable state** | `directory`, `jobs` (`JobStore` interface), `events`, `audit`, `telemetry`, `auth`, `attest`, `sanitize` | **SQLite (`modernc.org/sqlite`)** | Legacy JSON/JSONL stores deleted cleanly. Eliminates full-file rewrites, startup RAM scans, O(N) filtering, inode bloat, and manual JSONL rewrite pruning; delivers ACID multi-table writes, secondary indexes, cursor pagination, and single-file online backups. |
| **Human-editable / Git-friendly / immutable overlays** | `scripts/`, `knowledge/`, `vendors/`, `bundles/*.tar.gz`, `trust-bundles/*.tar.gz` | **Keep as files** | Low cardinality (tens of files), human-editable Layer 2 overrides, Git-manageable, and atomic 1-file `.tar.gz` rollback. |
| **Large binary blobs, raw console streams & secrets** | `blobs/sha256/*`, `oci-cache/*`, `jobs/*.sol.raw`, `secrets/` (`vault` / `exec` / `encrypted_file`) | **Keep as files / external** | `VirtualISO` relies on OS page cache and `io.ReaderAt` for multi-GiB ISOs; secrets stay pluggable and isolated from DB backups. |

### 4.2 Engine Selection & Dependency Trade-Off

Shoal's cross-platform `CGO_ENABLED=0` requirement across `linux/{amd64,arm64}`, `darwin/{amd64,arm64}`, and `windows/amd64` drives the engine evaluation:

| Store | `CGO_ENABLED=0` Single Binary / Switch Fit | Filtering, Indexes & Pagination | Operational Maintenance | Trade-Offs |
|---|---|---|---|---|
| **`modernc.org/sqlite`** *(Selected)* | Yes (all 5 targets) | Excellent (SQL, composite indexes, ACID tx) | Easiest (single file, `VACUUM INTO`, standard `sqlite3` CLI) | +~8–12 MB binary, ~8–10 pure-Go `modernc.org/*` transitive deps; single-node only. |
| **`bbolt` (BoltDB)** | Yes (all 5 targets, ~1 MB) | Poor (KV only; every secondary index hand-rolled) | Harder (manual index consistency + offline compaction) | Smaller `go.mod`, but shifts query/index engine maintenance onto Shoal. |
| **BadgerDB / Pebble** | Poor on switches | Poor (KV only) | Harder (LSM compaction amplifies switch eMMC wear, high RAM) | Overkill write throughput with worse embedded footprint. |
| **PostgreSQL (External)** | No (breaks switch/edge zero-infra UX) | Best (JSONB/GIN, multi-writer) | Hardest (HA cluster, TLS, creds, backups) | Only warranted as an optional future `SHOAL_DB_BACKEND=postgres` for stateless K8s failover. |
| **Sharded Flat Files** | Yes (0 new deps) | Weak (manual scans, cross-file atomicity gaps) | Harder past ~500–1,000 nodes (torn live backups, inode sprawl) | Acceptable only for strictly small single-pod deployments. |

**Deliberate Policy Adjustment:** Phase S2 relaxes the strict two-module `go.mod` limit (`golang.org/x/crypto` + `golang.org/x/sys`) documented in [storage-and-secrets.md](./storage-and-secrets.md) by explicitly allowlisting `modernc.org/sqlite` and its exact pure-Go transitive modules in `scripts/repoaudit/main.go`. Queries will use standard, portable `database/sql` SQL so an optional future `SHOAL_DB_BACKEND=postgres` remains a clean adapter addition rather than a rewrite.

### 4.3 Dual-DB WAL, `JobStore` Extraction & Split-Pool Architecture (`internal/common/sqlite/`)
- **Connection Pragmas:** `PRAGMA journal_mode=WAL`, `PRAGMA synchronous=NORMAL`, `PRAGMA foreign_keys=ON`, `PRAGMA busy_timeout=5000`, `PRAGMA auto_vacuum=INCREMENTAL`.
- **Split Read/Write Pools:**
  - 1 dedicated writer `*sql.DB` (`SetMaxOpenConns(1)`) eliminating `SQLITE_BUSY` write-lock contention.
  - 1 read-only reader pool (`?mode=ro`, `SetMaxOpenConns(max(4, runtime.NumCPU()))`) for concurrent reads.
- **`JobStore` Interface Extraction:** Extract a clean `JobStore` interface out of `primitives.Kernel` so job persistence is cleanly separated from direct `jobs/*.json` filesystem calls.
- **Two Separate Databases (Critical for `SHOAL_STORAGE_PROFILE=switch`):**
  - `$SHOAL_DATA_DIR/shoal.db` — durable low-write operational state (`devices`, `device_labels`, `jobs`, `events`, `audit_log`, `auth_*`, `attest_*`, `sanitization_certs`). WAL mode reduces switch flash write amplification compared to full `devices.json` rewrites and per-request audit `fsync()`.
  - `telemetry.db` — high-write disposable hardware telemetry (`telemetry_*`). Stored in `$SHOAL_DATA_DIR/telemetry.db` (or `SHOAL_EPHEMERAL_DIR`) on `standard` hosts, and `file::memory:?cache=shared` under `SHOAL_STORAGE_PROFILE=switch` (zero flash writes).
- **Schema Strategy — Hybrid "Indexed Columns + JSON Payload":**
  - Store queried, filtered, joined, and sorted fields in real indexed SQL columns; keep nested/evolving structs (`plan`, `mounts`, `assertions`, `receipt`, etc.) in `data_json` columns.
  - Track numbered schema migrations via `PRAGMA user_version` (pure Go, zero migration framework dependencies). Additive struct fields inside `data_json` require zero schema migrations.

| Table | Database | Key Indexed Columns | JSON Payload / Notes |
|---|---|---|---|
| `devices` | `shoal.db` | `id PK`, `serial UNIQUE`, `lifecycle_state`, `maintenance_mode`, `cleanup_pending`, `updated_at` | `data_json` for full `DeviceIdentity` metadata |
| `device_labels` | `shoal.db` | `(device_id, key, value)`, `(key, value)` | Fast `?label=k=v` and RBAC `device_selector` filtering |
| `jobs` | `shoal.db` | `id PK`, `(device_id, state)`, `(created_at DESC)`, `idempotency_key` | `data_json` for `PlanLedger`, mounts, assertions, receipts |
| `events` | `shoal.db` | `seq INTEGER PRIMARY KEY AUTOINCREMENT`, `(job_id, seq)`, `(device_id, seq)`, `ts` | Paired with Phase S1 RAM ring + scoped waiters for sub-ms `events.wait` |
| `audit_log` | `shoal.db` | `id PK`, `ts`, `(device_id, ts)`, `(principal_id, ts)`, `(action, ts)` | Append-only; webhook/syslog forwarders unchanged |
| `auth_keys` | `shoal.db` | `key_id PK`, `disabled`, `expires_at` | Salted Argon2id hash + roles/scopes JSON |
| `auth_roles` | `shoal.db` | `id PK` | Role permissions & selectors JSON |
| `auth_oidc_mappings` | `shoal.db` | `id PK`, `claim` | Claim match rules & role/scope bindings JSON |
| `attest_policies` | `shoal.db` | `id PK`, `updated_at` | `data_json` policy document |
| `attest_receipts` | `shoal.db` | `receipt_id PK`, `(device_id, issued_at DESC)`, `(job_id, issued_at DESC)` | `data_json` signed/unsigned receipt |
| `sanitization_certs` | `shoal.db` | `cert_id PK`, `(device_id, completed_at DESC)`, `(job_id, completed_at DESC)` | `data_json` NIST SP 800-88 Appendix G certificate |
| `telemetry_power` | `telemetry.db` | `device_id PK`, `ts` | Latest power state per device |
| `telemetry_sensors_latest` | `telemetry.db` | `(device_id, sensor) PK`, `ts` | Latest reading per device/sensor (no cross-device eviction) |
| `telemetry_sensors_history` | `telemetry.db` | `(device_id, ts DESC)`, `ts` | Short operational window; TTL pruned |
| `telemetry_firmware_latest` | `telemetry.db` | `(device_id, component_id) PK`, `ts` | Latest firmware inventory per device |
| `telemetry_sel` | `telemetry.db` | `(device_id, entry_key) UNIQUE`, `(device_id, ts DESC)` | Bounded SEL history + durable dedup |

### 4.4 Operational Hygiene & Cutover Strategy
- **Long-Term Telemetry:** Do not treat `telemetry.db` as a multi-year time-series warehouse; Prometheus (`/metrics`) and OTLP (`SHOAL_OTLP_ENDPOINT`) remain the long-term observability backends.
- **Online Backups:** Expose `shoal db backup` (using SQLite `VACUUM INTO`) for atomic single-file hot backups while `shoal serve` is running (compatible with Litestream/S3 replication if desired).
- **Retention & Compaction:** Replace manual JSONL file rewrites with indexed `DELETE FROM ... WHERE ts < ?` batches followed by `PRAGMA wal_checkpoint(TRUNCATE)` and `PRAGMA incremental_vacuum`.
- **Filesystem Rule:** Never store `shoal.db` or `telemetry.db` on NFS/SMB; require local NVMe/block volumes (or `tmpfs` / `:memory:` for switch telemetry).
- **Windows CI Hygiene:** Always close both reader and writer `*sql.DB` pools in LIFO `defer` before `t.TempDir()` cleanup so Windows releases `.db` / `.db-wal` / `.db-shm` file handles cleanly.
- **Cutover Strategy:** **Strict clean cutover** — delete the 8 legacy JSON/JSONL file stores directly with no importer, no dual-store flag, and no file-format fallback.

---

## 5. Phase S3 — Native SQL Cursor Pagination, Hot/Cold Job Cache & Async Execution

Built directly on top of Phase S2's SQLite schema with clean, uniform API contracts (breaking old flat 200-item unpaginated limits wherever clearer).

### 5.1 Native SQL Keyset Cursor Pagination (Full-Surface Parity)
- Implement uniform keyset cursor pagination (`?limit=<n>&cursor=<opaque>` returning `next_cursor`) directly in SQL across:
  - `GET /v1/devices`
  - `GET /v1/agent/jobs` and `GET /v1/devices/{id}/jobs`
  - `GET /v1/audit`
  - `GET /v1/attest/receipts`
  - `GET /v1/sanitization/certificates`
- Expose `-limit` / `-cursor` consistently in CLI commands, MCP tools/resources, `shoal guide`, `primitives.Catalog()`, and `docs/api.md`.

### 5.2 Hot/Cold Job Memory Partition (`internal/primitives/`)
- Keep only lease-holding (`active` / `awaiting_approval`) jobs plus a bounded LRU of recent terminal jobs (e.g., 500) hot in `Kernel.jobs`.
- Serve older completed jobs directly on demand from the SQLite `JobStore`.

### 5.3 Async Script Execution & Admission Controls
- Add optional `"async": true` on `POST /v1/agent/scripts/{id}/run`, returning `202 Accepted` with `job_id` and tracking background script goroutines inside graceful drain (`/readyz`, `/v1/admin/drain`).
- Add optional admission-control limits (`SHOAL_MAX_CONCURRENT_JOBS`, `SHOAL_MAX_CONCURRENT_BOOTS`) to protect BMC networks and ToR switch management uplinks from thundering-herd waves.

---

## 6. Phase S4 — Scale Benchmarks & CI/Lab Stress Verification

**Status:** Implemented

- **Go Benchmark & Stress Suite (`-bench`, `-race` safe):**
  - 2,000–5,000 registered devices with multi-label filtering and cursor pagination (`internal/common/directory/scale_s4_test.go`).
  - 100 concurrent `VirtualISO` readers streaming large images without per-chunk file reopens or `Kernel.mu` stalls (`internal/common/seediso/scale_s4_test.go`, `internal/api/scale_s4_test.go`).
  - 50 concurrent `shoal_ak_*` API-key clients verifying cache hit-rate and revocation latency (`internal/common/auth/scale_s4_test.go`, `internal/api/scale_s4_test.go`).
  - 10,000 historical jobs verifying constant hot-RAM usage and fast startup recovery (`internal/primitives/scale_s4_test.go`).
  - Multi-client concurrent switch pass-through Range reads verifying bounded RAM and block coalescing (`internal/common/blobstore/scale_s4_test.go`).
  - Backup path confinement, `0600` DB files, retention pruning, and secret isolation (`internal/common/sqlite/scale_s4_test.go`).
- **Local KVM Lab Stress Scenario (`lab/ansible/playbooks/scale-stress.yml`):**
  - Concurrent mock-BMC polling wave + staggered inspect/sanitize waves on dedicated `s4-stress-*` fixtures alongside live KVM nodes (`shoal-uefi-1` / `shoal-secboot-1`).
  - Live `shoal db backup` consistency check, retention pruning verification, and forced restart (`ReconcileOrphans`) recovery under load.
  - Laptop smoke fixtures stay name-only or uniquely serialed and never claim `shoal-uefi-1`.
