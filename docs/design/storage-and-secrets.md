# Design: bbolt State Store & External-First Secrets Architecture

**Status:** Implemented. Operational state is `go.etcd.io/bbolt` at `$SHOAL_DATA_DIR/state.db`. BMC credentials use `secrets.Backend`: `vault`, `exec`, or AES-256-GCM `local` (default) in the `secrets_local` bucket. Plaintext `secrets.File` is gone. There is no importer.
**Related:** [primitives-foundation-and-playbooks.md](./primitives-foundation-and-playbooks.md), [resilience-and-failure-modes.md](./resilience-and-failure-modes.md), [firmware-and-config.md](./firmware-and-config.md), [federation-and-multitenancy.md](./federation-and-multitenancy.md)
**Scope:** Mutable operational state (devices, jobs, causal events, telemetry, export cursors) lives in one `CGO_ENABLED=0` bbolt file. BMC credentials move to an **external-first, zero-passwords-on-disk** `secrets.Backend`, with an AES-256-GCM local fallback in the same file. There is no importer from the old JSON/JSONL files.

---

## 1. Storage Boundary: What Is in `state.db` vs. What Stays Files

Large binary artifacts and human-editable content stay on the filesystem. Mutable operational records are JSON values in one bbolt database (`$SHOAL_DATA_DIR/state.db`, override `SHOAL_STATE_PATH`).

| Data | Previous storage | Storage | Why |
|---|---|---|---|
| **Device directory** (`lifecycle_state`, `maintenance_mode`, `cleanup_pending`, `credential_ref`, `site_id`, `tenant_id`) | `devices/devices.json` | **`state.db` buckets `devices`, `devices_by_serial`, `devices_by_name`** | One writer, atomic upsert, serial and name lookup |
| **Agent jobs & leases** | `jobs/<id>.json` | **`state.db` bucket `jobs`** (full `AgentJob` JSON) | Restart reloads leases without a second file format. `jobs/` remains only for SOL raw logs |
| **Causal event stream** | `events/seg-*.jsonl` + RAM ring | **`state.db` buckets `events`, `events_by_job`, `events_by_device` + RAM ring** | Keys are 8-byte big-endian `seq`. `Wait` stays in memory |
| **Hardware telemetry** (SEL, sensors, power, firmware) | `telemetry/*.jsonl` | **`state.db` buckets `telemetry_events`, `telemetry_sensors`, `telemetry_power`, `telemetry_firmware`** | Time-ordered keys and retention |
| **Export cursors** | none | **`state.db` bucket `export_cursors`** | Retention must not delete events a future relay has not acked |
| **Local secrets fallback** | `secrets/<ref>.json` (plaintext `0600`, removed) | **`state.db` bucket `secrets_local`, AES-256-GCM** | Ciphertext only. The key is not in the file |
| **Unextracted bundles** | `bundles/<id>@<ver>.tar.gz` | **Filesystem** | Immutable archives |
| **Scripts & guidance** | JSON / Markdown | **Filesystem** | Git-friendly Layer 2 overrides |
| **CAS blobs & local ISOs** | Raw files | **Filesystem** | Multi-GiB `io.ReaderAt` VirtualISO backing |

`shoal serve` opens `state.db` once. A second process cannot take the lock (1s timeout). One-shot `discover` and `observe` commands open the file only when serve is stopped. While serve is running they return a lock error and the live read path is HTTP (`GET /v1/devices/{id}/status`). They do not fall back to JSON files.

JSON/JSONL store types remain in the tree for unit tests (torn-tail event segments, kernel `JobsDir` fixtures when `JobStore` is nil). Serve does not call them. There is no file-to-database importer. An existing `~/.shoal/` of devices, jobs, events, and telemetry is not loaded.

New device ids (when the caller does not supply one) and new job ids are UUIDv7. Existing string ids, including test fixtures such as `agjob_…`, are stored as given. The same serial still resolves to the same device id.

---

## 2. `go.etcd.io/bbolt`

### 2.1 Why bbolt
- **`CGO_ENABLED=0`:** One static binary on Linux, macOS, and Windows. No C toolchain.
- **One file, one writer, concurrent readers in that process:** Matches `shoal serve`. No WAL sidecar to forget during a copy.
- **Hot backup is a read-only transaction:** `Tx.WriteTo` copies a consistent snapshot. `Tx.Size()` is the byte length.
- **The Kernel does not import bbolt.** `directory.Store`, `eventlog.Store`, `telemetry.Store`, and `primitives.JobStore` sit on the one `*state.DB`.

### 2.2 Open and schema
`state.Open` uses `bbolt.Options{Timeout: 1s}`. The `meta` bucket holds `schema_version` (forward-only), `next_event_seq`, `site_id`, and `tenant_id`. Missing site and tenant keys are filled from `SHOAL_SITE_ID` (default `local`) and `SHOAL_TENANT_ID` (default `default`). A later open does not overwrite those keys, so an offline backup open cannot reset them. New device and event records still stamp the process's configured site and tenant when their own fields are empty.

Buckets created at version 1: `meta`, `devices`, `devices_by_serial`, `devices_by_name`, `jobs`, `events`, `events_by_job`, `events_by_device`, `telemetry_events`, `telemetry_sensors`, `telemetry_power`, `telemetry_firmware`, `secrets_local`, `export_cursors`.

Writes are short `DB.Update` calls around the record itself. Redfish and SOL I/O stay outside the transaction. bbolt `Update` is not reentrant.

### 2.3 Backup and restore
A full site copy is three pieces. The database is only operational state.

1. **`state.db` snapshot** from `shoal admin backup -out <path>` or `GET /v1/admin/backup` (bearer token when `SHOAL_API_TOKEN` is set). The handler writes the snapshot to a temp file inside the read transaction, then streams the file. The transaction is not held across the client. Copying the live file with the shell is not a backup: the exclusive lock and in-flight page writes make that copy unsafe.
2. **File trees** next to it: blobs, bundles, scripts, knowledge, fewshot, and ISOs. For a quiet pair, `POST /v1/admin/drain`, wait until active jobs are zero, take the snapshot, then copy the trees. Extra blobs are harmless. A job that points at a blob missing from the tree fails that read and does not corrupt the store.
3. **The secrets key, stored somewhere else** (`SHOAL_SECRETS_KEY` or `SHOAL_SECRETS_KEY_FILE`). A snapshot without the key restores inventory and history and cannot decrypt BMC passwords. Vault and exec mode have no local key.

`shoal admin backup -db <path> -out <path>` opens the file directly. Serve must be stopped. While serve is running, omit `-db` and the command GETs `/v1/admin/backup`.

**Restore:** stop `shoal serve`, replace `state.db` with the snapshot, start again with the same secrets key that encrypted the snapshot.

### 2.4 Retention and the export cursor
A goroutine prunes once at startup and then hourly.

- `SHOAL_EVENT_RETENTION_DAYS` default 30. `0` disables the prune.
- `SHOAL_TELEMETRY_RETENTION_DAYS` default 14. `0` disables the prune.
- An event is removed only when it is older than the TTL, its job is not lease-holding, and either no export cursor is registered or its seq is at or below every registered cursor. A cursor at 0 blocks event deletion. Cursors never move backward.
- Sensor rows and normalized telemetry events older than the cutoff are removed. The latest firmware snapshot and the power row stay.

`GET /v1/internal/events/tail?after_seq=` reads `eventlog.Since`. `POST /v1/internal/events/ack` with `{"name":"hub","acked_seq":N}` writes `export_cursors`. Both sit under `/v1/` and use the same bearer auth. No relay process exists yet.

### 2.5 Identifiers
`state.NewUUIDv7` uses `crypto/rand` and the RFC 9562 layout. Federation can later project these ids without a rewrite.

---

## 3. Secrets Architecture: External-First, Zero Passwords on Disk

**Implemented.** `secrets.Open` selects the backend. `local` is the default and refuses to start without a key unless `SHOAL_SECRETS_ALLOW_DEV_KEY=true`. A missing key does not fall back to memory or to the lab key. `SHOAL_SECRETS_DIR` is ignored.

BMC credentials are the only long-lived secrets Shoal handles (per-job OS install secrets already live strictly in RAM via `blob put -secret`). Keeping BMC credential resolution behind `secrets.Backend` preserves three invariants:

1. **AI agents never see plaintext BMC passwords** (they only pass `device_id`).
2. **Background `observe/poll`** continues polling SEL/sensors/firmware unattended.
3. **Crash recovery (`ReconcileOrphans`) and the `cleanup_pending` sweeper** can eject zombie Virtual Media after a daemon restart.

### 3.1 Supported `secrets.Backend` modes (`SHOAL_SECRETS_BACKEND`)

| Mode | Configuration | Passwords on Shoal disk? | Best for |
|---|---|---|---|
| **`vault`** *(external, recommended for production)* | `SHOAL_VAULT_ADDR`, `SHOAL_VAULT_TOKEN` (or AppRole), `SHOAL_VAULT_MOUNT` | **None** | HashiCorp Vault / OpenBao through a stdlib HTTP client |
| **`exec`** *(external plugin)* | `SHOAL_SECRETS_CMD` | **None** | AWS Secrets Manager, CyberArk, 1Password CLI, GCP Secret Manager, or an internal CMDB |
| **`local`** *(encrypted fallback)* | `SHOAL_SECRETS_KEY` (32-byte hex or base64) or `SHOAL_SECRETS_KEY_FILE` | **AES-256-GCM ciphertext in `secrets_local`** | Standalone or air-gapped labs. The config name is `local`. The key is not stored in `state.db` |

#### `exec` helper contract
- **Read (`Get`):** `$SHOAL_SECRETS_CMD get <credential_ref>` with a 10s timeout. Stdout is `{"username":"...","password":"..."}`. Exit `2` is not found.
- **Write (`Put`):** `$SHOAL_SECRETS_CMD put <credential_ref>` with the JSON credential on stdin, never on argv or in the environment. Exit `78` is `secrets.ErrNotImplemented` (HTTP 501).
- **Delete:** `$SHOAL_SECRETS_CMD delete <credential_ref>`. Exit `2` is success. Exit `78` is `secrets.ErrNotImplemented`.
- Stdout and stderr are not attached to errors.

#### Encrypted local fallback (`SHOAL_SECRETS_BACKEND=local`)
- AES-256-GCM (`crypto/aes`, `crypto/cipher`), a fresh 12-byte nonce per write, and `ref` as additional authenticated data. The stored value is nonce plus ciphertext.
- `SHOAL_SECRETS_KEY` wins over `SHOAL_SECRETS_KEY_FILE`. The value is 32 bytes of hex or standard/raw base64. A short passphrase is rejected and is not used as a key.
- Refuse to start in `local` mode without a key unless `SHOAL_SECRETS_ALLOW_DEV_KEY=true`. The lab key is `sha256("shoal-dev-key-not-for-production")`. Serve logs one warning when that key is in use and never logs the key.
- External backends (`vault`, `exec`) cache plaintext in RAM for 60s. The cache drops the entry at the start of `Put` / `Delete` and when `Get` returns `secrets.ErrUnauthorized`. `local` is not cached.
- Vault uses `net/http` (no SDK). KV v2 is the default (`SHOAL_VAULT_KV_VERSION=1` selects v1). A static token wins over AppRole. A `401` with AppRole configured logs in once and retries. Redirects are not followed. `404` is `ErrNotFound`. Response bodies are not included in errors.

`PUT /v1/devices/{id}/credentials` calls `Backend.Put`. A read-only `exec` helper (exit 78) returns HTTP 501. The response does not include the password.

---

## 4. Implementation Plan (Clean Cutover — No Legacy File Import)

1. **State file — done.** `internal/common/state`, bolt drivers for directory, eventlog, telemetry, and jobs, backup command, retention, and export cursor routes. JSON/JSONL types remain for tests. No importer.
2. **Secrets backends — done.** `secrets.NewVault`, `secrets.NewExec`, and AES-256-GCM in `secrets_local`. Plaintext `secrets.File` is deleted. `openSecrets` fails closed. The systemd example documents a production key. The lab env sets `SHOAL_SECRETS_ALLOW_DEV_KEY=true`.
3. **`redfish.rotate-password` — done.** Update `AccountService` and `secrets.Backend` so a crash cannot leave Shoal holding only the old password while the BMC has the new one. Order: write the new secret under a pending ref, PATCH the BMC, commit the ref on the device and the live job, delete the old secret. On BMC failure, delete the pending secret and keep the old ref.
