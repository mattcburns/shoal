# Design: Embedded SQLite State Store & External-First Secrets Architecture

**Status:** Proposed  
**Related:** [primitives-foundation-and-playbooks.md](./primitives-foundation-and-playbooks.md), [resilience-and-failure-modes.md](./resilience-and-failure-modes.md), [firmware-and-config.md](./firmware-and-config.md)  
**Scope:** Replacing mutable flat-file state (`devices.json`, `jobs/*.json`, `events/*.jsonl`, `telemetry/*.jsonl`) with a single `CGO_ENABLED=0` embedded SQLite database (`modernc.org/sqlite`) while moving BMC credentials to an **external-first, zero-passwords-on-disk** `secrets.Backend` with an AES-256-GCM encrypted local fallback.

---

## 1. Storage Boundary: What Moves to SQLite vs. What Stays Files

Not everything belongs in a database. Large binary artifacts and human/Git-editable content stay on the filesystem; mutable operational state and time-series audit records move into a single WAL-mode SQLite file (`$SHOAL_DATA_DIR/shoal.db`).

| Data | Current Storage | Proposed Storage | Why |
|---|---|---|---|
| **Device directory** (`state`, `maintenance_mode`, `cleanup_pending`, `credential_ref`) | `devices/devices.json` | **`shoal.db` (`devices`)** | Atomic updates alongside jobs; fast state/maintenance filtering |
| **Agent jobs & leases** (`PlanLedger`, assertions, receipt, `flash_lock`) | `jobs/<id>.json` | **`shoal.db` (`agent_jobs`)** | ACID lease + device state transitions in one transaction |
| **Causal event stream** (`events/since`, `wait`, `history`) | `events/seg-*.jsonl` + RAM ring | **`shoal.db` (`events`) + RAM ring** | Indexed `(device_id, seq)`, `(job_id, seq)`, and TTL retention without scanning segments |
| **Hardware telemetry** (SEL, sensors, firmware) | `telemetry/*.jsonl` | **`shoal.db` (`telemetry_*`)** | Fast time-range queries & automatic pruning |
| **Local secrets fallback** *(only when no external secret manager is used)* | `secrets/<ref>.json` (plaintext `0600`) | **`shoal.db` (`secrets_local`, AES-256-GCM encrypted)** | Eliminates plaintext credential files on disk |
| **Unextracted bundles** (`*.tar.gz`) | `bundles/<id>@<ver>.tar.gz` | **Filesystem (unchanged)** | Immutable archives; atomic `rename` install & 1-file rollback |
| **Scripts & Guidance** (`scripts/`, `knowledge/`) | Plain JSON / Markdown files | **Filesystem (unchanged)** | Git-friendly, human-editable Layer 2 overrides |
| **CAS Blobs & Local ISOs** (`blobs/`, `SHOAL_ISO_DIR`) | Raw disk files | **Filesystem (unchanged)** | Multi-GiB `io.ReaderAt` zero-copy VirtualISO backing |

---

## 2. Pure-Go Embedded SQLite (`modernc.org/sqlite`)

### 2.1 Why `modernc.org/sqlite`
- **`CGO_ENABLED=0` cross-platform:** Single static binary for Linux, macOS, and Windows with no C toolchain or `libsqlite3` runtime dependency.
- **Zero external infrastructure:** Still one binary, one data directory, instant single-file backup (`VACUUM INTO`).
- **Interface-preserving:** Implements the existing Go interfaces (`directory.Store`, `eventlog.Store`, `telemetry.Store`, `secrets.Backend`, plus a thin job-persistence adapter in `primitives.Kernel`) — no API, CLI, or Kernel logic changes.

### 2.2 Runtime Configuration & Connection Discipline
- **Single-writer pool (`SetMaxOpenConns(1)` for writes or WAL + `busy_timeout=5000`):** Eliminates `SQLITE_BUSY` errors under concurrent API requests, `observe/poll`, and `eventlog` appends.
- **Pragmas on open:**
  ```sql
  PRAGMA journal_mode = WAL;
  PRAGMA synchronous = NORMAL;
  PRAGMA foreign_keys = ON;
  PRAGMA busy_timeout = 5000;
  ```
- **Forward-only schema migrations:** Tracked via `PRAGMA user_version` inside an embedded Go migration slice (`[]string`), applied transactionally at startup.

### 2.3 Core Schema Outline
```sql
CREATE TABLE devices (
    id                 TEXT PRIMARY KEY,
    name               TEXT NOT NULL DEFAULT '',
    serial             TEXT NOT NULL DEFAULT '',
    vendor             TEXT NOT NULL DEFAULT '',
    model              TEXT NOT NULL DEFAULT '',
    bmc_ip             TEXT NOT NULL DEFAULT '',
    credential_ref     TEXT NOT NULL DEFAULT '',
    lifecycle_state    TEXT NOT NULL DEFAULT 'enroll',
    maintenance_mode   INTEGER NOT NULL DEFAULT 0,
    maintenance_reason TEXT NOT NULL DEFAULT '',
    cleanup_pending    INTEGER NOT NULL DEFAULT 0,
    cleanup_reason     TEXT NOT NULL DEFAULT '',
    extra_json         TEXT NOT NULL DEFAULT '{}',
    updated_at         TEXT NOT NULL
);

CREATE TABLE agent_jobs (
    id              TEXT PRIMARY KEY,
    device_id       TEXT NOT NULL,
    state           TEXT NOT NULL,
    idempotency_key TEXT NOT NULL DEFAULT '',
    flash_lock      INTEGER NOT NULL DEFAULT 0,
    trace_id        TEXT NOT NULL DEFAULT '',
    payload_json    TEXT NOT NULL, -- full AgentJob snapshot
    created_at      TEXT NOT NULL,
    updated_at      TEXT NOT NULL
);
CREATE INDEX idx_agent_jobs_device_created ON agent_jobs(device_id, created_at DESC);
CREATE INDEX idx_agent_jobs_idem ON agent_jobs(device_id, idempotency_key) WHERE idempotency_key != '';

CREATE TABLE events (
    seq         INTEGER PRIMARY KEY AUTOINCREMENT,
    ts          TEXT NOT NULL,
    device_id   TEXT NOT NULL DEFAULT '',
    job_id      TEXT NOT NULL DEFAULT '',
    source      TEXT NOT NULL,
    type        TEXT NOT NULL,
    severity    TEXT NOT NULL DEFAULT 'info',
    summary     TEXT NOT NULL DEFAULT '',
    data_json   TEXT NOT NULL DEFAULT '{}'
);
CREATE INDEX idx_events_job_seq ON events(job_id, seq);
CREATE INDEX idx_events_device_ts ON events(device_id, ts DESC);

CREATE TABLE telemetry_events (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    device_id  TEXT NOT NULL,
    dedup_key  TEXT NOT NULL,
    ts         TEXT NOT NULL,
    payload    TEXT NOT NULL,
    UNIQUE(device_id, dedup_key)
);

CREATE TABLE telemetry_sensors (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    device_id  TEXT NOT NULL,
    ts         TEXT NOT NULL,
    payload    TEXT NOT NULL
);
CREATE INDEX idx_telem_sensors_dev_ts ON telemetry_sensors(device_id, ts DESC);

CREATE TABLE telemetry_firmware (
    device_id  TEXT PRIMARY KEY,
    ts         TEXT NOT NULL,
    payload    TEXT NOT NULL
);

CREATE TABLE secrets_local (
    ref        TEXT PRIMARY KEY,
    nonce      BLOB NOT NULL, -- 12-byte AES-256-GCM nonce
    ciphertext BLOB NOT NULL, -- encrypted JSON {"username":...,"password":...}
    updated_at TEXT NOT NULL
);
```

- **Hot path preserved:** `eventlog` keeps its in-RAM ring + broadcast waiter channels for sub-millisecond `events.wait` wakeups, persisting synchronously to the `events` table in WAL mode.
- **Retention:** Background daily prune removes `telemetry_sensors` and `events` older than configurable TTLs (e.g., `SHOAL_EVENT_RETENTION_DAYS=30`, `SHOAL_TELEMETRY_RETENTION_DAYS=14`) while never deleting events referenced by active jobs.

---

## 3. Secrets Architecture: External-First, Zero Passwords on Disk

BMC credentials are the only long-lived secrets Shoal handles (per-job OS install secrets already live strictly in RAM via `blob put -secret`). Keeping BMC credential resolution behind `secrets.Backend` preserves three critical invariants:
1. **AI agents never see plaintext BMC passwords** (they only pass `device_id`).
2. **Background `observe/poll`** continues polling SEL/sensors/firmware unattended.
3. **Crash recovery (`ReconcileOrphans`) & `cleanup_pending` sweeper** can eject zombie VirtualMedia after a daemon restart.

### 3.1 Supported `secrets.Backend` Modes (`SHOAL_SECRETS_BACKEND`)

| Mode | Configuration | Passwords on Shoal Disk? | Best For |
|---|---|---|---|
| **`vault`** *(External — Recommended for Prod)* | `SHOAL_VAULT_ADDR`, `SHOAL_VAULT_TOKEN` (or AppRole/K8s JWT), `SHOAL_VAULT_MOUNT` | **None** | Production fleets using HashiCorp Vault / OpenBao (pure-Go stdlib HTTP client, zero Vault SDK deps) |
| **`exec`** *(External — Universal Plugin)* | `SHOAL_SECRETS_CMD="/usr/local/bin/get-bmc-cred"` | **None** | AWS Secrets Manager, CyberArk, 1Password CLI (`op`), GCP Secret Manager, KeePassXC, or internal CMDBs |
| **`sqlite`** *(Encrypted Local Fallback)* | `SHOAL_SECRETS_KEY` (32-byte hex/base64) or `SHOAL_SECRETS_KEY_FILE` | **AES-256-GCM encrypted in `secrets_local`** | Standalone, edge, or air-gapped labs without an external secret manager |

#### `exec` Helper Contract (`SHOAL_SECRETS_BACKEND=exec`)
- **Read (`Get`):** Shoal executes `$SHOAL_SECRETS_CMD get <credential_ref>` (with a 10s timeout) and reads `{"username":"...","password":"..."}` from `stdout`.
- **Write (`Put`, optional — enables `PUT /v1/devices/{id}/credentials` & `redfish.rotate-password`):** Shoal executes `$SHOAL_SECRETS_CMD put <credential_ref>` passing the JSON credential on `stdin` (never on argv/env). If the helper exits `78` (`EX_CONFIG`) or is read-only, Shoal returns `501 Not Implemented` cleanly.

#### Encrypted Local Fallback (`SHOAL_SECRETS_BACKEND=sqlite`)
- Encrypts `{"username":..., "password":...}` with **AES-256-GCM** (stdlib `crypto/aes` + `crypto/cipher`) using a fresh 12-byte `crypto/rand` nonce per write and `ref` as Additional Authenticated Data (`AAD`) so ciphertexts cannot be swapped across devices.
- Refuses to start in `sqlite` secret mode without `SHOAL_SECRETS_KEY` / `SHOAL_SECRETS_KEY_FILE` unless `SHOAL_SECRETS_ALLOW_DEV_KEY=true` (explicit lab opt-in).
- **Short-TTL RAM Cache:** External backends (`vault`, `exec`) wrap an optional in-RAM cache (default `60s` TTL) so `observe/poll` and multi-step jobs don't hammer Vault on every Redfish call, invalidated immediately on `401` auth failure or `Put`/`Delete`.

---

## 4. Implementation Plan (Clean Cutover — No Legacy File Import)

Start clean on `shoal.db` with no flat-file migration code:

1. **Phase 1 — `internal/common/sqlite` + `secrets` backends:**
   - Add `modernc.org/sqlite` to `go.mod`, implement `sqlite.Open(path)` + forward-only schema creation.
   - Implement `secrets.NewVault`, `secrets.NewExec`, and `secrets.NewSQLiteEncrypted` behind `secrets.Backend`, and remove the plaintext `secrets.File` backend.
2. **Phase 2 — Replace Flat-File State Stores:**
   - Swap `directory`, `eventlog`, `telemetry`, and `AgentJob` persistence onto `shoal.db` and remove the old JSON/JSONL file store implementations.
3. **Phase 3 — Atomic `redfish.rotate-password`:**
   - Layer `redfish.rotate-password` on top of `secrets.Backend` so rotating a BMC password updates Redfish `AccountService` and the configured secret backend (`vault` / `exec` / encrypted `sqlite`) atomically.
