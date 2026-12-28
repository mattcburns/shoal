# Design: External-First Secrets Architecture & Local State Hygiene

**Status:** Implemented (`internal/common/secrets` `encrypted_file`/`vault`/`exec`/`cached` + `shoal secrets rekey`, `redfish.rotate-password`, and `eventlog`/`telemetry` retention pruning). Phase S2A SQLite core is implemented (`internal/common/sqlite`); S2B store adapters and JSON/JSONL deletion remain planned.  
**Related:** [primitives-foundation-and-playbooks.md](./primitives-foundation-and-playbooks.md), [resilience-and-failure-modes.md](./resilience-and-failure-modes.md), [firmware-and-config.md](./firmware-and-config.md), [scaling-and-sqlite-persistence.md](./scaling-and-sqlite-persistence.md)  
**Scope:** External-first, zero-passwords-on-disk `secrets.Backend` (`vault`, `exec`, or AES-256-GCM encrypted local store). Runtime operational state still uses the atomic JSON / segmented JSONL stores until S2B. Phase S2A allowlists pure-Go `modernc.org/sqlite` (`CGO_ENABLED=0`) and lands the dual-DB WAL engine, schema migrations, and cursor helpers.

---

## 1. Architectural Choice: Zero-Dependency Single-Site Engine

Shoal is designed as an **autonomous single-site capability kernel** (`shoal serve`). Any future multi-site federation or global fleet control plane sits externally as a consumer of Shoal's standard northbound contracts (`GET /v1/events/since?after_seq=...`, `/v1/*`, `/v1/agent/bundles*`, and `POST /mcp`).

> **Note (Scaling Roadmap):** The JSON/JSONL stores described below remain the live runtime backing for Phases 1–6 and S1. Phase S2A landed `internal/common/sqlite` (WAL pragmas, split writer/reader pools, `PRAGMA user_version` migrations, cursor helpers, and dual-DB layout: `$SHOAL_DATA_DIR/shoal.db` plus durable `telemetry.db` on `standard` or `file::memory:?cache=shared` on `SHOAL_STORAGE_PROFILE=switch`). [scaling-and-sqlite-persistence.md](./scaling-and-sqlite-persistence.md) Phase S2B performs the clean cutover that replaces the 8 operational state stores with those SQLite databases (`modernc.org/sqlite`, still `CGO_ENABLED=0`, no migration shims) while keeping the external-first `secrets.Backend` (`vault` / `exec` / `encrypted_file`) unchanged.

Until S2B, a single-site `shoal serve` instance still manages facility-scoped state with in-memory maps/rings backed by atomic `.tmp` + `fsync` + `os.Rename` files and segmented JSONL logs:
- **Phase S2 allowlists `modernc.org/sqlite`:** `scripts/repoaudit/main.go` permits `modernc.org/sqlite` and its exact pure-Go transitive modules (`modernc.org/libc`, `modernc.org/memory`, `modernc.org/mathutil`, `github.com/dustin/go-humanize`, `github.com/google/uuid`, `github.com/mattn/go-isatty`, `github.com/ncruces/go-strftime`, `github.com/remyoudompheng/bigfft`) alongside `golang.org/x/crypto` and `golang.org/x/sys`. Builds stay `CGO_ENABLED=0`.
- **Plaintext credential files on disk are eliminated:** The existing plaintext `secrets/<ref>.json` file store is replaced by external secret backends (`vault`, `exec`) and an AES-256-GCM encrypted local store using Go stdlib `crypto/aes` + `crypto/cipher`. Secrets stay outside `shoal.db` / `telemetry.db`.

| Data | Storage Location | Properties |
|---|---|---|
| **Device directory** (`state`, `maintenance_mode`, `cleanup_pending`, `credential_ref`) | `devices/devices.json` + in-RAM map | Atomic `.tmp` + `fsync` + `os.Rename` writes; sub-microsecond in-memory reads |
| **Agent jobs & leases** (`PlanLedger`, assertions, receipt, `flash_lock`) | `jobs/<id>.json` + in-RAM map | Atomic per-job snapshot writes; scanned on startup by `ReconcileOrphans` |
| **Causal event stream** (`events/since`, `wait`, `history`) | `events/seg-*.jsonl` + 8,192-event RAM ring | Monotonic `seq`, torn-tail recovery on startup, segment rotation + TTL retention pruning |
| **Hardware telemetry** (SEL, sensors, firmware) | `telemetry/*.jsonl` | Append-only per-device JSONL + background TTL retention pruning |
| **BMC credentials** (`secrets.Backend`) | External (`vault` / `exec`) or `secrets/secrets.enc` (AES-256-GCM) | **Zero plaintext passwords on disk** |
| **Unextracted bundles** (`*.tar.gz`) | `bundles/<id>@<ver>.tar.gz` | Immutable archives; atomic `rename` install & 1-file rollback |
| **Scripts & Guidance** (`scripts/`, `knowledge/`) | Plain JSON / Markdown files | Git-friendly, human-editable Layer 2 overrides |
| **CAS Blobs & Local ISOs** (`blobs/`, `SHOAL_ISO_DIR`) | Raw disk files | Multi-GiB `io.ReaderAt` zero-copy VirtualISO backing with LRU cache eviction |

---

## 2. Secrets Architecture: External-First, Zero Passwords on Disk

BMC credentials are the only long-lived secrets Shoal handles (per-job OS install secrets already live strictly in RAM via `blob put -secret`). Keeping BMC credential resolution behind `secrets.Backend` preserves three critical invariants:
1. **AI agents and external callers never see plaintext BMC passwords** (they only pass `device_id`).
2. **Background `observe/poll`** continues polling SEL/sensors/firmware unattended.
3. **Crash recovery (`ReconcileOrphans`) & `cleanup_pending` sweeper** can eject zombie VirtualMedia after a daemon restart.

### 2.1 Supported `secrets.Backend` Modes (`SHOAL_SECRETS_BACKEND`)

| Mode | Configuration | Passwords on Shoal Disk? | Best For |
|---|---|---|---|
| **`vault`** *(External — Recommended for Prod)* | `SHOAL_VAULT_ADDR`, `SHOAL_VAULT_TOKEN` (or AppRole / K8s JWT), `SHOAL_VAULT_MOUNT` (default `secret`), `SHOAL_VAULT_PREFIX` (default `shoal/bmc`) | **None** | Production fleets using HashiCorp Vault / OpenBao (pure-Go stdlib HTTP client, zero Vault SDK deps) |
| **`exec`** *(External — Universal Plugin)* | `SHOAL_SECRETS_CMD="/usr/local/bin/get-bmc-cred"` | **None** | AWS Secrets Manager, CyberArk, 1Password CLI (`op`), GCP Secret Manager, KeePassXC, or internal CMDBs |
| **`encrypted_file`** *(Encrypted Local Default)* | `SHOAL_SECRETS_KEY` (32-byte hex/base64) or `SHOAL_SECRETS_KEY_FILE` | **AES-256-GCM encrypted in `$SHOAL_DATA_DIR/secrets/`** | Standalone, edge, or air-gapped deployments without an external secret manager |

#### `vault` Backend (`SHOAL_SECRETS_BACKEND=vault`)
- Pure-Go `net/http` client speaking Vault / OpenBao KV v2 (`GET/POST /v1/<mount>/data/<prefix>/<credential_ref>` and `DELETE /v1/<mount>/metadata/<prefix>/<credential_ref>`).
- Supports static token (`SHOAL_VAULT_TOKEN`), file-mounted token (`SHOAL_VAULT_TOKEN_FILE` for Vault Agent / Kubernetes projected tokens), or AppRole (`SHOAL_VAULT_ROLE_ID` + `SHOAL_VAULT_SECRET_ID`) with automatic lease renewal.
- Honors `SHOAL_VAULT_NAMESPACE` and custom CA bundle (`SHOAL_VAULT_CA_FILE`).

#### `exec` Helper Contract (`SHOAL_SECRETS_BACKEND=exec`)
- **Read (`Get`):** Shoal executes `$SHOAL_SECRETS_CMD get <credential_ref>` (with a 10s context timeout) and reads `{"username":"...","password":"..."}` from `stdout`.
- **Write (`Put`, optional — enables `PUT /v1/devices/{id}/credentials` & `redfish.rotate-password`):** Shoal executes `$SHOAL_SECRETS_CMD put <credential_ref>` passing the JSON credential on `stdin` (never on argv/env). If the helper exits `78` (`EX_CONFIG`) or is read-only, Shoal returns `501 Not Implemented` cleanly.
- **Delete (`Delete`, optional):** Executes `$SHOAL_SECRETS_CMD delete <credential_ref>`.

#### Encrypted Local Store (`SHOAL_SECRETS_BACKEND=encrypted_file`)
- Encrypts each `{"username":..., "password":...}` payload with **AES-256-GCM** (stdlib `crypto/aes` + `crypto/cipher`) using a fresh 12-byte `crypto/rand` nonce per write and `credential_ref` as Additional Authenticated Data (`AAD`) so ciphertexts cannot be swapped across devices.
- Key loading priority:
  1. `SHOAL_SECRETS_KEY` (64 hex chars or base64-encoded 32-byte key).
  2. `SHOAL_SECRETS_KEY_FILE` (path to a `0400`/`0600` key file, e.g. `/etc/shoal/secrets.key` or systemd `LoadCredential=`).
  3. Auto-generated `$SHOAL_DATA_DIR/secrets/master.key` (`0600`) when running in local/dev default mode (logging a startup notice recommending `SHOAL_SECRETS_KEY_FILE` or `vault`/`exec` for production; setting `SHOAL_SECRETS_REQUIRE_EXTERNAL_KEY=true` refuses auto-generation).
- **Short-TTL RAM Cache:** External backends (`vault`, `exec`) wrap an optional in-RAM cache (default `60s` TTL, configurable via `SHOAL_SECRETS_CACHE_TTL`) so `observe/poll` and multi-step jobs don't call Vault/exec on every Redfish request, invalidated immediately on `401` auth failure or `Put`/`Delete`.

---

## 3. Automated Event & Telemetry Retention Pruning

To ensure long-running standalone `shoal serve` instances never grow `$SHOAL_DATA_DIR/events/` or `$SHOAL_DATA_DIR/telemetry/` without bound:

1. **Event Segment Retention (`SHOAL_EVENT_RETENTION_DAYS`, default `30`):**
   - `eventlog.FileStore` rotates segment files (`seg-000001.jsonl`, `seg-000002.jsonl`, ...) at a bounded size (e.g. 10 MB).
   - A background daily pruner removes closed segments whose last event timestamp is older than `SHOAL_EVENT_RETENTION_DAYS` **and** which are not referenced by any active job's `StartSeq`.
2. **Telemetry JSONL Retention (`SHOAL_TELEMETRY_RETENTION_DAYS`, default `14`):**
   - Compacts per-device `sensors.jsonl` and `events.jsonl` files in the background once per day (atomic `.tmp` rewrite), dropping samples older than `SHOAL_TELEMETRY_RETENTION_DAYS`.

---

## 4. Implementation Summary (Completed)

Phase S2A added the SQLite engine without switching live stores. S2B will delete the JSON/JSONL operational stores.

1. **Zero-Dep `secrets.Backend` Upgrade (`internal/common/secrets`):**
   - Replaced plaintext `secrets.File` with `secrets.NewEncryptedFile` (AES-256-GCM with `AAD = ref` and `os.OpenRoot`, plus `EncryptedFile.Rekey` and `shoal secrets rekey`), `secrets.NewVault` (stdlib HTTP KV v2 client with token/`token_file`/AppRole), `secrets.NewExec` (`os/exec` stdin/stdout JSON contract with exit `78` → `ErrReadOnly`), and `secrets.NewCached` (TTL RAM cache wrapper).
   - Wired `SHOAL_SECRETS_BACKEND` (`encrypted_file` | `vault` | `exec`) and `SHOAL_SECRETS_*` / `SHOAL_VAULT_*` configuration into `internal/common/config` and `internal/cli`.
2. **Atomic `redfish.rotate-password` Primitive (`internal/primitives`):**
   - Implemented `Kernel.RedfishRotatePassword` (`POST /v1/agent/jobs/{id}/redfish/rotate-password` and `shoal redfish rotate-password -job $JOB [-generate | -from-secret <blob>]`, gated by `-allow-credential-mutation`) updating the BMC account password via Redfish `AccountService` and persisting the new credential to `secrets.Backend` with redacted events.
3. **Event & Telemetry Retention Pruning (`internal/common/eventlog`, `internal/common/telemetry`):**
   - Implemented `PruneOlderThan` on `eventlog.SegmentedFileStore` (respecting active-job `StartSeq`) and `telemetry.FileStore` (atomic `os.OpenRoot` JSONL rewrites), invoked daily from `shoal serve` via `runRetentionPruner`.
4. **Phase S2A SQLite Core (`internal/common/sqlite`):**
   - Allowlisted `modernc.org/sqlite` v1.64.0 and its exact transitive modules. Open applies `journal_mode=WAL`, `synchronous=NORMAL`, `foreign_keys=ON`, `busy_timeout=5000`, and `auto_vacuum=INCREMENTAL`; writers use `MaxOpenConns(1)` and readers use `mode=ro`. Schema v1 creates the S2 hybrid tables. Dual-DB layout resolves `$SHOAL_DATA_DIR/shoal.db` and `telemetry.db` (`file::memory:?cache=shared` under `SHOAL_STORAGE_PROFILE=switch`). Live `shoal serve` stores remain JSON/JSONL until S2B.
