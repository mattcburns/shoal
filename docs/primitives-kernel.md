# Shoal Primitives Kernel, Agentic Hardware Onboarding & Guidance Store

**Status:** Implemented & Live-Validated  
**Packages:** `internal/primitives`, `internal/primitives/guidance`, `internal/primitives/script`, `internal/primitives/bundle`, `internal/common/eventlog`, `internal/common/blobstore`, `internal/common/seediso`, `internal/common/observability`, `internal/agent` (`guestd.go`)  
**Companion Design:** [docs/design/primitives-foundation-and-playbooks.md](./design/primitives-foundation-and-playbooks.md) *(Single-Foundation Consolidation, Script Store & Unextracted Bundle Overlay — Implemented)*  
**Related:** [api.md](./api.md), [live-image.md](./live-image.md), [sol-protocol.md](./sol-protocol.md), [design/os-provisioning-recipes.md](./design/os-provisioning-recipes.md)

---

## 1. Overview & Architectural Purpose

Rather than forcing every bare-metal server, vendor BMC quirk, and OS installer through a pre-compiled Go workflow DSL, Shoal provides a **Bare-Metal Capability Kernel (`internal/primitives.Kernel`)** exposed 1:1 over self-describing CLI subcommands (`shoal <group> <verb> -json`) and HTTP endpoints (`/v1/primitives*`, `/v1/events/*`, `/v1/agent/*`).

This architecture separates **deterministic safety & transport mechanics** (enforced in Go by `shoal serve`) from **hardware-adaptive orchestration**:

- **Safety & Lease Kernel (`shoal job`):** Exclusive per-device leases, zero-trust BMC credential brokering, RAM-only secret interpolation, destructive/disruptive capability gates, anti-bricking `flash_lock`, and mandatory Virtual Media teardown (`EnsureCleanExit`).
- **Orthogonal Bare-Metal Primitives (`redfish`, `blob`, `media`, `guest`, `console`):** Authenticated Redfish discovery & mutations, CAS/RAM blob storage + pure-Go OCI pulls, zero-copy El Torito `VirtualISO` synthesis (>4 GiB ISO9660 Level 3), and interactive Live Linux over full-duplex SOL (`shoal-guestd`).
- **Unified Causal Event Ledger (`shoal events`):** SQLite `events` in `~/.shoal/shoal.db` + hot RAM ring + `<1ms` pub/sub wakeup unifying lease transitions, Redfish tasks, VirtualISO HTTP byte reads (`media.first_byte_read`), SOL output, and guest RPCs under a single monotonic `seq`.
- **OOB Verification Receipts (`shoal verify`):** Cryptographic-grade machine proof (`oob.bmc_hygiene`, `oob.redfish`, `oob.inband_guest`, `oob.sol`, `oob.kvm`) required before `shoal job complete` succeeds — with pluggable `VerifierProvider` and `ControlTransport` seams reserved for future non-BMC transports.
- **Agentic Onboarding + Guidance Store (`shoal guidance`):** Enables CLI-capable AI agents (e.g. Gemini CLI) to onboard unfamiliar servers, BMCs, storage topologies, and OS installers dynamically, recording proven Markdown `quirks/` and `runbooks/` in `~/.shoal/knowledge/` for future runs.

### Core Shoal Invariants Preserved
- **Single CGO-free Go binary (`cmd/shoal`)** for Windows, Linux, and macOS (`golang.org/x/crypto`, `golang.org/x/sys`, and Phase S2's pure-Go `modernc.org/sqlite` plus its exact transitive modules).
- **100% BMC Management Network (Virtual Media + SOL):** Zero PXE, zero TFTP, zero DHCP, and zero guest-to-Shoal HTTP callbacks required.
- **Zero-copy `VirtualISO` synthesis in RAM** (`internal/common/seediso` — 0 bytes of duplicated ISO disk storage).
- **Zero external databases required:** Crash-safe local stores under `$SHOAL_DATA_DIR` (`~/.shoal/`).

---

## 2. How the Primitives Kernel Works Internally

### 2.1 Daemon State + Stateless CLI Architecture
Long-lived physical I/O handles live inside `shoal serve`, while an AI agent or operator drives discrete stateless CLI commands (`shoal <group> <verb> -json`):
- **Why a daemon is required:** A zero-copy `VirtualISO` must remain registered in RAM serving HTTP `206 Partial Content` `Range` reads to the BMC across minutes of UEFI/OS boot, and Serial-over-LAN (`SOL`) must continuously buffer UART output, answer `SHOAL_NACK` retransmits, and detect markers *between* CLI invocations.
- **Self-Discovery:** Any agent can bootstrap full context in one command or inspect individual primitives offline or online with zero pre-loaded documentation:
  - `shoal guide [-format markdown|json] [-json] [-offline|-online] [-sections <csv>] [-group <group>] [-device <id>] [-job <id>] [-include-body]` → Single-command AI agent context loader combining overview, workflow, safety invariants, exit codes, key `SHOAL_*` config, primitives, operator scripts, guidance memory, devices, active job summary, and runtime status (auto-falls back to embedded offline mode when `shoal serve` is unreachable unless `-online`, `-device`, or `-job` is passed).
  - `shoal primitives list [-group <group>]` → Full machine-readable catalog.
  - `shoal primitives describe <name>` → Exact flags, input/output schemas, capability requirements, and examples.
  - Phase 5 security primitives: `shoal security signing-key`, `shoal redfish secure-boot`, `shoal attest tpm|policy|receipt`, `shoal sanitize run|redfish|cert`, `shoal trust-bundle schema|list|get|import|put|export|verify|delete`, `shoal cc configure|probe|attest`, and `shoal verify confidential-compute`. Jobs also support `-allow-sanitize` and `-require-attestation` (gates secret `blob.put` and `guest.stream-image`).
- **Deterministic CLI Exit Codes:**
  - `0` = Success
  - `2` = Validation / Usage / Not Found (`400` / `404`)
  - `3` = Policy / Capability Gate Blocked (`401` / `403`, e.g. missing `-allow-destructive` or active `flash_lock`)
  - `4` = Device Lease Conflict (`409` — another active job holds the device)
  - `5` = Timeout / Serial Stall (`408` / `504` — inspect `shoal events since` and `shoal console read`)
  - `6` = BMC / Hardware Transport Unreachable (`502` / `503` or daemon unreachable)

```mermaid
flowchart TB
    AGENT["AI Agent (e.g. Gemini CLI) or Operator<br/>Discrete `shoal <group> <verb> -json` calls"]

    subgraph CLI["Stateless CLI Client (`internal/cli/primitives_cmd.go`)"]
        CMD["guide · mcp · primitives · job · plan · events · redfish · blob · media · guest · console · verify · guidance · script · bundle · device · secrets"]
    end

    AGENT <-->|"JSON stdout + exit codes 0..6"| CMD
    CMD <-->|"HTTP /v1/* JSON"| KERNEL

    subgraph Daemon["`shoal serve` Capability Kernel (`internal/primitives`)"]
        KERNEL["Kernel (`kernel.go`)<br/>• Per-device lease map + PlanLedger<br/>• Credential broker + RAM secret interpolator<br/>• Capability gates (`allow_disruptive`, `allow_destructive`, `flash_lock`)<br/>• `EnsureCleanExit` VirtualMedia/SOL finalizer"]
        EVLOG["Causal Event Store (`internal/common/eventlog`)<br/>• `seg-XXXXXX.jsonl` + crash-tail truncation recovery<br/>• 8,192-event hot ring + active-job pin + <1ms pub/sub"]
        BLOBS["Blob Store (`internal/common/blobstore`)<br/>• SHA-256 CAS + zero-copy `SHOAL_ISO_DIR` refs<br/>• Pure-Go OCI cache + ephemeral RAM `-secret` map"]
        RUNTIME["In-RAM Runtime Handles<br/>• Observed `VirtualISO` mounts (`/iso/mounts/*.iso`)<br/>• Persistent `jobSOLSession` (`console_guest.go`)<br/>• Pluggable `VerifierProvider` registry (`oob.*`)"]
        GUIDE["Guidance Store (`internal/primitives/guidance`)<br/>• Markdown + frontmatter (`knowledge/quirks` & `runbooks`)"]
        KERNEL --> EVLOG
        KERNEL --> BLOBS
        KERNEL --> RUNTIME
        KERNEL --> GUIDE
    end

    RUNTIME <-->|"Redfish HTTPS + HTTP Range VirtualISO + Full-Duplex SOL"| BMC["Target BMC & Host (`shoal-guestd`)"]
```

### 2.2 The Five Safety & Lease Invariants (`internal/primitives/kernel.go`)
1. **Exclusive Device Lease (`StartJob` → `CompleteJob` / `CancelJob`):**
   - `Kernel.deviceLeases` enforces at most one `active` or `awaiting_approval` job per `device_id` (`409 Conflict` / exit `4` otherwise).
   - `StartJob` automatically resolves `-system-id` against either Redfish `ComputerSystem.Id` or `ComputerSystem.Name`, probes hardware fingerprint tags (`vendor:*`, `manufacturer:*`, `model:*`, `bmc_fw:*`), pins the job in `eventlog`, and returns Turn-0 `matched_guidance`.
   - Terminal transitions (`CompleteJob`, `CancelJob`) always invoke `teardownJobEphemeral` (closing SOL sessions, unregistering `/iso/mounts/*`, purging RAM `-secret` blobs) and clean up BMC Virtual Media / Boot Override unless `-hold-rescue` or `flash_lock` is active.
2. **Zero-Trust Credential Brokering & Secret Interpolation:**
   - BMC usernames/passwords live in `secrets.Backend` (never returned by `/v1/*` or logged; scrubbed by `internal/common/redact`).
   - Ephemeral customer secrets (`shoal blob put -secret -name root_pw ...`) live **strictly in daemon RAM** (`blobstore` `ramSecrets`), never touch disk, and can be interpolated server-side into Kickstart/cloud-init overlays via `{{secret:root_pw}}` without entering LLM context.
3. **Target Pinning (Zero SSRF):**
   - `shoal redfish request -job <id> ...` accepts only paths rooted at `/redfish/` and routes strictly to the leased job's registered BMC endpoint.
4. **Capability Gates (`allow_disruptive`, `allow_destructive`, `allow_credential_mutation`):**
   - Without `-allow-disruptive`: Kernel blocks `POST`/`PATCH`/`DELETE` mutations to `Reset`, `Boot`, `Bios`, `Storage`, and `VirtualMedia`, plus `guest.boot-live` — while allowing 100% of `GET` inspection.
   - Without `-allow-destructive`: Kernel blocks storage volume deletes, blocks destructive `PlanTask`s, sets `"read_only_disks": true` in `/shoal/guestd.json` (causing `shoal-guestd` to run `blockdev --setro` on local disks and reject `stream_image`), and blocks raw write tools (`dd`, `wipefs`, `sgdisk`, `mkfs.*`, `parted`, `blkdiscard`) in `guest.exec`.
   - Without `-allow-credential-mutation`: Kernel blocks mutations under `/redfish/v1/AccountService/**`.
5. **Hardware Anti-Bricking `flash_lock`:**
   - Engaged automatically during `UpdateService` firmware pushes or `shoal guest exec -firmware-flash`. While `flash_lock` is true, the Kernel **blocks** `ForceOff`, `ForceRestart`, `PowerCycle`, and `GracefulShutdown` (even on `job cancel`) so a server is never power-cycled mid-SPI flash.

### 2.3 Observed Zero-Copy `VirtualISO` & `media.first_byte_read` (`internal/api/iso_server.go`)
- `ComposeVirtualISO` (`internal/common/seediso/overlay.go`) synthesizes bootable UEFI+BIOS El Torito ISOs in milliseconds from three possible bases:
  1. `shoal-live` — Shared `SHOAL_LIVE_IMAGE_DIR` kernel + initramfs + squashfs + caller overlays (OS images, OCI `.tar` containers, scripts, `/shoal/guestd.json`).
  2. `<blob_id>` — Zero-copy overlay on top of an unmodified vendor ISO (ESXi 8 / ESX 9, Ubuntu Subiquity, RHEL), replacing or adding files like `/KS.CFG` and `/efi/boot/boot.cfg` in RAM while reading 99.9% of sectors directly from the shared base ISO via `io.ReaderAt`.
  3. `empty` — Pure data/config ISO9660 volume.
- Every mounted `/iso/mounts/<mount_id>.iso` is wrapped in an `observedReadSeeker`:
  - The exact millisecond the target server's BMC/UEFI reads its first sector over HTTP `Range`, `shoal serve` appends **`media.first_byte_read`** to `eventlog` — giving immediate ground-truth confirmation that Virtual Media + Boot Override worked long before OS serial output appears.
  - Subsequent reads emit throttled **`media.progress`** milestones at `25%`, `50%`, `75%`, and `100%` (zero per-chunk event spam).
  - Backing file descriptors stay open for the mount lifetime and close on `Unregister`; per-chunk mount byte counters are lock-free and fold into job snapshots on read.

### 2.4 SQLite Operational Stores (`internal/common/sqlite`, `internal/common/eventlog`)
```text
$SHOAL_DATA_DIR/
├── shoal.db                      # devices, jobs, events, audit, auth, attest, sanitization
├── telemetry.db                  # SEL, sensors, power, firmware (in-memory SQLite on switch)
├── jobs/
│   └── <job_id>.sol.raw          # Unfiltered raw SOL stream capture
├── blobs/                        # SHA-256 content-addressed artifact/stdout/screenshot store
└── knowledge/
    ├── quirks/*.md               # Hardware/BMC/OS gotchas with YAML-style frontmatter
    └── runbooks/*.md             # Proven end-to-end recipes gated on verification assertions
```
- **Crash-Safe Monotonic `seq`:** SQLite `events.seq` is `INTEGER PRIMARY KEY AUTOINCREMENT`; startup reloads the latest sequence from `shoal.db`.
- **Zero-Disk Hot Path:** An 8,192-event in-RAM circular ring buffer plus active-job event pinning serves `shoal events since` and `shoal events wait` strictly from memory, waking blocked `wait` callers in `<1ms` via job-, device-, and globally scoped channel broadcast.
- **Online backup:** `shoal db backup -out <dir>` (`POST /v1/admin/db/backup`, MCP `db_backup`) runs SQLite `VACUUM INTO` while `shoal serve` is running. `<dir>` must resolve inside `SHOAL_BACKUP_DIR` (default `$SHOAL_DATA_DIR/backups`). Secrets stay in `secrets/` and are not copied into the database files.
- **SQL cursor pagination:** `GET /v1/devices`, `/v1/agent/jobs`, `/v1/devices/{id}/jobs`, `/v1/audit`, `/v1/attest/receipts`, and `/v1/sanitization/certificates` accept `?limit=&cursor=` and return `next_cursor`. CLI `-limit`/`-cursor` flags and MCP `job_list` / `device_list` / `audit_query` use the same contract.
- **Hot/cold jobs:** `Kernel.jobs` keeps lease-holding jobs plus `SHOAL_HOT_JOB_CACHE` recent terminal jobs. Older completed jobs load on demand from SQLite `JobStore`.
- **Async scripts:** `POST /v1/agent/scripts/{id}/run` with `"async": true` returns `202 Accepted` and `job_id`. Background script goroutines count toward `/readyz` drain. Optional `SHOAL_MAX_CONCURRENT_JOBS` and `SHOAL_MAX_CONCURRENT_BOOTS` reject excess waves with HTTP `429`.

### 2.5 Full-Duplex `shoal-guestd` Over SOL (`internal/agent/guestd.go`)
- Runs completely air-gapped over `/dev/ttyS0` / `/dev/ttyS1` (`tcp_sol`, BMC SSH SOL, or Redfish WebSocket SOL).
- Every downlink (`SHOAL_RPC_PART|1|...`) and uplink (`SHOAL|1|...|DATA|...`) frame uses `MaxGuestChunkBase64Len = 36` (**≤76 columns total**) so `80x24` BMC SSH PTYs never wrap lines, with per-chunk IEEE `CRC32`, end-to-end `gzip` + `SHA-256` (`RPC_DONE`), and selective missing-chunk retransmission (`SHOAL_NACK` / `RPC_NACK`).
- `jobSOLSession` (`internal/primitives/console_guest.go`) demultiplexes RPC frames from human console text on the same UART, stripping ANSI TUI redraws for `shoal console read` while teeing 100% of raw bytes to `<job_id>.sol.raw`.

---

## 3. Agentic Mode + Guidance Store: Onboarding New Hardware & OSes

While deterministic scripts excel at imaging 200 identical servers (see [primitives-foundation-and-playbooks.md](./design/primitives-foundation-and-playbooks.md)), **Agentic Mode + Guidance Store is purpose-built for onboarding unfamiliar hardware, diagnosing vendor BMC quirks, and bringing up new OS layouts with zero Go code changes**.

### 3.1 The Day-0 Hardware Onboarding Loop

```mermaid
sequenceDiagram
    participant Agent as AI Agent (`shoal` CLI)
    participant Kernel as `shoal serve` Kernel
    participant BMC as New Server BMC + Host
    participant Store as `~/.shoal/knowledge/`

    Agent->>Kernel: shoal job start -device new-srv-01 -allow-disruptive -allow-destructive
    Kernel->>BMC: Probe /redfish/v1/ fingerprint (Vendor, Model, BMC FW)
    Kernel->>Store: Match existing quirks/runbooks by fingerprint + intent
    Kernel-->>Agent: job_id + fingerprint_tags + Turn-0 matched_guidance[]

    Agent->>Kernel: shoal redfish map -job $JOB
    Kernel-->>Agent: Systems, Managers, VirtualMedia URIs, AllowableValues, OEM trees

    Agent->>Kernel: shoal guest boot-live -job $JOB -overlay images/os.raw.gz=$BLOB
    Note over Kernel,BMC: VirtualISO mounted -> media.first_byte_read -> GUEST_READY (~18s)
    Kernel-->>Agent: GuestHello (arch, /cdrom files, ro_disks=false)

    Agent->>Kernel: shoal guest exec -job $JOB -- lsblk -J -b -o NAME,SIZE,TYPE,MODEL,TRAN
    Kernel-->>Agent: Real Linux block/NVMe/RAID topology (7ms over SOL)

    Note over Agent,BMC: Stream image / run vendor OCI tool / write cloud-init or Kickstart<br/>Iterate live in RAM if any check fails — zero reboot penalty!

    Agent->>Kernel: shoal verify inband -> media eject -> reboot -> console expect
    Agent->>Kernel: shoal verify boot-evidence + shoal verify bmc-hygiene
    Agent->>Store: shoal guidance save (-kind quirk & -kind runbook)
    Agent->>Kernel: shoal job complete -job $JOB (VerificationReceipt issued)
```

### 3.2 What Belongs in `quirks/` vs. `runbooks/`

| Kind | Path | When an Agent Writes It | Example |
|---|---|---|---|
| **`quirk`** | `$SHOAL_DATA_DIR/knowledge/quirks/<id>.md` | Whenever a specific BMC, server model, RAID controller, NIC, or OS image violates standard assumptions and requires a non-obvious workaround. | • `dell-r750-vcd-boot`: Dell iDRAC9 ignores standard `UsbCd` override; `PATCH` OEM `ServerBoot.1.FirstBootDevice=VCD-DVD`.<br>• `sushy-uefi-nocloud-airgap`: Air-gapped Ubuntu 24.04 Cloud Image stalls 2m on `systemd-networkd-wait-online` unless `CIDATA` includes `network-config` with `optional: true`. |
| **`runbook`** | `$SHOAL_DATA_DIR/knowledge/runbooks/<id>.md` | After completing a verified end-to-end provisioning or maintenance flow (`verify.*` gate enforced by Kernel so unverified hallucinations cannot be saved as runbooks!). | • `ubuntu-2404-virtualmedia-sol`: Step-by-step recipe teaching future runs to inspect `lsblk -J` dynamically (never hardcoding `/dev/sda` vs `/dev/vda`), stream `.raw.gz`, append `CIDATA`, and verify SOL login + BMC hygiene. |

### 3.3 Why In-Context Guidance Generalizes Across Heterogeneous Racks
Because guidance entries are concise Markdown notes injected at `shoal job start` (`matched_guidance`) rather than brittle hardcoded device paths:
- When Run #2 targets a server with **VirtIO `/dev/vda`** (where partition 12 is `/dev/vda12`) or **NVMe `/dev/nvme0n1`** (`/dev/nvme0n1p12`) instead of Run #1's **SCSI `DELLBOSS VD` `/dev/sda`** (`/dev/sda12`), the agent follows the runbook's structure while adapting device names, partition suffixes, and customer hostnames on the fly.
- After each run, `shoal guidance feedback -id <slug> -job <id> -outcome helped|outdated` increments `verified_count` (boosting future match ranking) or flags stale notes after a BMC firmware update.
- Every saved file passes through `internal/common/redact` so passwords, Bearer tokens, and secrets can never be persisted into `~/.shoal/knowledge/`.

---

## 4. Complete Primitive Reference

Every command supports `-api <url>` (defaults to `SHOAL_API_URL` or `SHOAL_HTTP_ADDR`), `-token <bearer>`, and `-json` (default `true`).

### 4.1 `primitives` — Self-Discovery
| CLI Command | HTTP Endpoint | Summary |
|---|---|---|
| `shoal primitives list [-group <g>]` | `GET /v1/primitives` | List all primitives (or filter by `job`, `events`, `plan`, `redfish`, `blob`, `media`, `console`, `guest`, `verify`, `guidance`). |
| `shoal primitives describe <name>` | `GET /v1/primitives/{name}` | Return full flag specs, capability gates, and copy-paste CLI examples. |

### 4.2 `job` & `plan` — Safety Lease & Dynamic Plan Ledger
| CLI Command | HTTP Endpoint | Summary |
|---|---|---|
| `shoal job start -device <id> -intent <text> [-bmc-url ...] [-system-id ...] [-serial-target ...] [-allow-disruptive] [-allow-destructive] [-allow-credential-mutation]` | `POST /v1/agent/jobs` | Acquire exclusive device lease, resolve Redfish System ID/Name, fingerprint hardware, and return `matched_guidance` and `matched_vendor_profile`. |
| `shoal job status -job <id>` / `shoal job list [-device <id>]` | `GET /v1/agent/jobs[/{id}]` | Inspect job state, `PlanLedger`, `verifications`, `receipt`, and `latest_seq`. |
| `shoal job complete -job <id> [-summary "..."] [-hold-rescue]` | `POST /v1/agent/jobs/{id}/complete` | Verify passing `oob.bmc_hygiene`, issue `VerificationReceipt`, clean up ephemeral mounts/SOL, and release lease. |
| `shoal job cancel -job <id> [-reason "..."]` | `POST /v1/agent/jobs/{id}/cancel` | Abort job, run `flash_lock`-safe BMC media/boot cleanup, and release lease. |
| `shoal plan set -job <id> -tasks-json '[...]' -rationale "..."` | `PUT /v1/agent/jobs/{id}/plan` | Set initial plan or log a structured replan revision. |
| `shoal plan checkpoint -job <id> -task <tid> -status <st> -evidence "..."` | `POST /v1/agent/jobs/{id}/plan/checkpoint` | Record `pending \| in_progress \| done \| failed \| skipped` + observation evidence. |
| `shoal plan pause -job <id> -prompt "..." [-detected-state "..."]` | `POST /v1/agent/jobs/{id}/plan/pause` | Transition job to `awaiting_approval` when unexpected disk/hardware state needs human sign-off. |

### 4.3 `events` — Unified Causal Event Stream
| CLI Command | HTTP Endpoint | Summary |
|---|---|---|
| `shoal events since [-job <id>] [-device <id>] [-after-seq <N>] [-types <csv>]` | `GET /v1/events/since` | Non-blocking catch-up from RAM hot ring / active-job pin. |
| `shoal events wait [-job <id>] [-after-seq <N>] -until <csv> [-timeout 2m]` | `GET /v1/events/wait` | Block until any matching event arrives (`media.first_byte_read`, `guest.ready`, `sol.stalled`, etc.). Waiters are scoped by job and device. |
| `shoal events history -device <id> [-since 24h] [-types <csv>]` | `GET /v1/events/history` | Query cross-job historical events from SQLite `events` in `shoal.db`. |

### 4.4 `redfish` — Brokered Authenticated Redfish Access
| CLI Command | HTTP Endpoint | Summary |
|---|---|---|
| `shoal redfish map -job <id>` | `GET /v1/agent/jobs/{id}/redfish/map` | Discover vendor hint, `Systems`, `Managers`, `Chassis`, `UpdateService`, `VirtualMedia`, and `AllowableValues`. |
| `shoal redfish request -job <id> -method <M> -path /redfish/v1/... [-body '{...}']` | `POST /v1/agent/jobs/{id}/redfish/request` | Brokered Redfish call with auto `If-Match` `ETag` retry, secret scrubbing, and capability/flash-lock checks. |
| `shoal redfish wait-task -job <id> -task-uri <uri> [-bmc-reboot-expected] [-timeout 10m]` | `POST /v1/agent/jobs/{id}/redfish/wait-task` | Poll Redfish `Task` to completion, tolerating BMC self-resets when requested. |

### 4.5 `blob` & `media` — Artifact Store, OCI Puller & Zero-Copy `VirtualISO`
| CLI Command | HTTP Endpoint | Summary |
|---|---|---|
| `shoal blob put -job <id> -name <f> [-data "..." \| -file <p> \| -stdin] [-secret]` | `POST /v1/agent/blobs/put` | Store config/script in SHA-256 CAS or RAM-only secret map (`-secret`). |
| `shoal blob fetch [-job <id>] -source <iso_dir_file_or_url> [-sha256 <hex>] [-passthrough]` | `POST /v1/agent/blobs/fetch` | Zero-copy reference a `SHOAL_ISO_DIR` file, singleflight-download an HTTP(S) artifact, or register an HTTP Range pass-through reader (required under `SHOAL_STORAGE_PROFILE=switch`). |
| `shoal blob pull-oci [-job <id>] -image <ref>` | `POST /v1/agent/blobs/pull-oci` | Pull `linux/amd64` OCI container into pure-Go cache as a mountable `.tar` blob. |
| `shoal blob inspect-iso -blob <id> [-read-path <iso_path>]` | `GET /v1/agent/blobs/{id}/inspect-iso` | Inspect ISO9660 + El Torito boot catalog/tree and optionally read a text config (e.g. `efi/boot/boot.cfg`). |
| `shoal blob expose -job <id> -blob <id> [-name <f>]` | `POST /v1/agent/blobs/expose` | Serve blob at capability URL `/iso/blobs/<token>/<name>` with HTTP `Range` support. |
| `shoal media compose-iso -job <id> -base <shoal-live\|empty\|blob_id> [-overlay <path>=<blob_id\|@text>...]` | `POST /v1/agent/jobs/{id}/media/compose-iso` | Synthesize zero-copy UEFI+BIOS `VirtualISO` (supporting `{{secret:...}}` interpolation and >4 GiB files) at `/iso/mounts/<id>.iso`. |
| `shoal media insert -job <id> -url <iso_url> [-boot-once=true]` / `shoal media eject -job <id>` | `POST /v1/agent/jobs/{id}/media/{insert,eject}` | Attach Virtual Media + set one-time CD boot override, or eject all media + clear boot override. |

### 4.6 `guest` & `console` — Interactive Live Linux & Serial/KVM I/O
| CLI Command | HTTP Endpoint | Summary |
|---|---|---|
| `shoal guest boot-live -job <id> [-base <shoal-live\|blob_id>] [-transport sol\|dual\|https] [-boot-delivery virtual-media\|ipxe] [-net-mode dhcp\|static] [-net-iface <if>] [-net-addr <cidr>] [-net-gw <ip>] [-net-vlan <id>] [-overlay <path>=<val>...] [-timeout 5m]` | `POST /v1/agent/jobs/{id}/guest/boot-live` | Boot `shoal-live` (or a pass-through/local base ISO blob) via Virtual Media or BYO-iPXE with `sol` (primary default), `dual` (SOL + HTTPS side-channel with automatic fallback), or `https` transport and wait for `shoal-guestd` readiness. |
| `shoal guest exec -job <id> [-container /cdrom/oci/tool.tar] [-env K=V...] [-firmware-flash] -- <cmd...>` | `POST /v1/agent/jobs/{id}/guest/rpc` | Execute Linux command or air-gapped Podman hardware container inside `shoal-guestd` over SOL or HTTPS. |
| `shoal guest stream-image -job <id> -src /cdrom/...\|blob:<id> -dst /dev/...` | `POST /v1/agent/jobs/{id}/guest/rpc` | Stream `.raw` / `.gz` / `.bz2` / `.zst` image from `/cdrom/...` or `blob:<id>` (over HTTPS) directly to target disk with 1 MiB buffers, `sha256`, `fsync`, `partprobe`, and `udevadm settle`. |
| `shoal guest put-file -job <id> -path <dst> [-data "..." \| -file <p> \| -stdin] [-mode 0644]` | `POST /v1/agent/jobs/{id}/guest/rpc` | Push config file directly into live guest over CRC32/SHA-256 verified SOL frames. |
| `shoal guest get-file -job <id> -path <src> [-max-bytes 131072]` | `POST /v1/agent/jobs/{id}/guest/rpc` | Read file from live guest over SOL (`content_base64` + `sha256`). |
| `shoal console read -job <id> [-since-offset <B>] [-tail <N>]` | `GET /v1/agent/jobs/{id}/console/read` | Read ANSI-sanitized SOL output (`next_offset` cursor for incremental polling). |
| `shoal console expect -job <id> -pattern <re>... [-error-pattern <re>...] [-stall-timeout 2m] [-timeout 5m]` | `POST /v1/agent/jobs/{id}/console/expect` | Block until regex matches live SOL output or error/stall triggers. |
| `shoal console send -job <id> [-text "..." \| -key ENTER\|ESC\|F1..F12\|CTRL_C...]` | `POST /v1/agent/jobs/{id}/console/send` | Send raw text or VT100/ANSI key sequences over full-duplex SOL. |
| `shoal console screenshot -job <id> [-kind current\|last_crash] [-inline] [-out <path>]` | `POST /v1/agent/jobs/{id}/console/screenshot` | Capture BMC KVM/POST frame into `blobstore` with optional inline base64 or file output for agent vision inspection. |

### 4.7 `verify` & `guidance` — OOB Verification Receipts & Knowledge Store
| CLI Command | HTTP Endpoint | Summary |
|---|---|---|
| `shoal verify bmc-hygiene -job <id>` | `POST /v1/agent/jobs/{id}/verify/bmc-hygiene` | **Required before `job complete`:** Assert `VirtualMedia` ejected, `BootSourceOverride` cleared, and 0 critical SEL alerts (`oob.bmc_hygiene`). |
| `shoal verify redfish -job <id> -path <uri> -expect <dot.path=val>...` | `POST /v1/agent/jobs/{id}/verify/redfish` | Assert live Redfish JSON fields (`oob.redfish`). |
| `shoal verify inband -job <id> -check <kind:path[:expect]>...` | `POST /v1/agent/jobs/{id}/verify/inband` | Pre-reboot guest checks (`oob.inband_guest`): `gpt_or_mbr`, `partlabel_exists`, `file_exists`, `file_sha256`, `file_contains`, `json_valid`, `cmd_zero`. |
| `shoal verify boot-evidence -job <id> [-sol-pattern <re>]` | `POST /v1/agent/jobs/{id}/verify/boot-evidence` | Assert installed OS booted via SOL pattern (`oob.sol`). |
| `shoal guidance match -job <id>` / `shoal guidance search [-query "..."] [-tags ...]` / `shoal guidance get -id <id>` | `GET /v1/agent/jobs/{id}/guidance`<br>`GET /v1/agent/guidance[/{id}]` | Match or search Markdown quirks & runbooks in `$SHOAL_DATA_DIR/knowledge/`. |
| `shoal guidance save -job <id> -kind <quirk\|runbook> -id <slug> [-title "..."] -tags <csv> [-body "..." \| -file <p> \| -stdin]` | `POST /v1/agent/guidance` | Save secret-redacted quirk or verification-gated runbook. |
| `shoal guidance feedback -id <id> [-job <id>] -outcome <helped\|outdated> [-note "..."]` | `POST /v1/agent/guidance/{id}/feedback` | Increment `verified_count` (`helped`) or mark guidance `outdated`. |

### 4.8 `vendor` — Declarative Vendor Behavior Profiles (`vendor_profile.v1.json`)
| CLI Command | HTTP Endpoint | Summary |
|---|---|---|
| `shoal vendor schema [-json]` | `GET /v1/agent/vendors/schema` | Return embedded `vendor_profile.v1.json` Draft 2020-12 JSON Schema. |
| `shoal vendor list [-layer 0\|1\|2\|builtin\|bundle\|local] [-json]` | `GET /v1/agent/vendors` | List effective vendor profiles across Layers 0 (builtin), 1 (bundle), and 2 (local `$SHOAL_VENDORS_DIR`). |
| `shoal vendor get <id> [-json]` | `GET /v1/agent/vendors/{id}` | Retrieve effective vendor profile JSON and layer metadata. |
| `shoal vendor put -file <path> [-id <id>] [-json]` | `POST /v1/agent/vendors`<br>`PUT /v1/agent/vendors/{id}` | Create or replace a Layer 2 local vendor profile override with zero Go rebuild. |
| `shoal vendor delete <id> [-json]` | `DELETE /v1/agent/vendors/{id}` | Remove a Layer 2 override (falls back to Layer 1/0 if present). |
| `shoal vendor validate -file <path> [-local] [-json]` | `POST /v1/agent/vendors/validate` | Strictly validate a vendor profile document (RE2 regex, path templates, hex detach bytes). |
| `shoal vendor match -manufacturer <m> [-model <mdl>] [-manager <mgr>...] [-oem <key>...] [-json]` | `POST /v1/agent/vendors/match` | Run deterministic vendor profile matching and inspect ranked candidates. |

### 4.9 `auth` & `audit` — Scoped RBAC, OIDC & Security Audit Log
| CLI Command | HTTP Endpoint | Summary |
|---|---|---|
| `shoal auth whoami [-json]` | `GET /v1/auth/whoami` | Inspect active authenticated principal, roles, scopes, and capability ceilings. |
| `shoal auth key list \| get <id> \| create \| update <id> \| revoke <id> \| delete <id>` | `/v1/auth/keys*` | Manage salted Argon2id scoped API keys (`-roles`, `-selector k=v`, `-max-caps`, `-expires`). Verified secrets are cached briefly and invalidated on update, revoke, or delete. |
| `shoal auth role list \| get <id> \| put -file <p> \| delete <id>` | `/v1/auth/roles*` | Inspect built-in roles and CRUD custom RBAC roles. |
| `shoal auth oidc-mapping list \| get <id> \| put -file <p> \| delete <id>` | `/v1/auth/oidc-mappings*` | Manage OIDC claim-to-role/scope mappings for pure-Go JWT verification. |
| `shoal audit query [-principal] [-device] [-job] [-action] [-decision] [-since] [-until] [-limit] [-cursor]` | `GET /v1/audit` | Query the dedicated append-only security audit log in `shoal.db` with keyset cursor pagination. |
| `shoal db backup -out <dir> [-json]` | `POST /v1/admin/db/backup` | Online `VACUUM INTO` backup of `shoal.db` and durable `telemetry.db`. `<dir>` must resolve inside `SHOAL_BACKUP_DIR`. |

> [!NOTE]
> **Extension Seam for Future Non-BMC Transports & Network Verifiers**  
> `Kernel.RegisterVerifier(VerifierProvider)` and `StartJobInput.Transport` cleanly separate verification schemes (`oob.*` active today; `net.tcp_probe`, `net.https_health`, `net.ssh_banner` reserved) and control transports (`oob_bmc` active today; `pxe_netboot`, `direct_ssh` reserved) so future non-BMC environments plug into the identical `AgentJob`, `eventlog`, `PlanLedger`, `Guidance`, and `VerificationReceipt` contracts.

---

## 5. Live Bare-Metal KVM Lab Validation Results

Validated end-to-end against real UEFI KVM bare-metal nodes managed by `sushy-tools` Redfish + `shoal-sol-mux` (`tcp_sol`) on an isolated air-gapped bridge (`virbr-shoal0`, zero DHCP/PXE/guest HTTP callbacks):

| Run | Node & Hardware Topology | Highlights | End-to-End Duration |
|---|---|---|---|
| **Run #1 (Cold Hardware Onboarding)** | `shoal-hw-1`: OVMF UEFI, `32G DELLBOSS VD` (`/dev/sda`), `120G HPE LOGICAL VOLUME` (`/dev/sdb`), `200G` PCIe NVMe (`/dev/nvme0n1`), SCSI Virtual Media CD | Booted zero-copy `VirtualISO` (Ubuntu 24.04 `.raw.gz` + OCI hardware container) into `shoal-guestd` in **18.1s**; executed `lsblk -J` (`7ms`) and air-gapped Podman container (`744ms`) over SOL; streamed **3.75 GiB** image to `/dev/sda` in **12.6s**; appended `CIDATA` NoCloud partition; rebooted to `hw-node-01 login:` on `ttyS0` (**37s**); passed `oob.sol`, `oob.redfish`, and `oob.bmc_hygiene`; saved `ubuntu-2404-virtualmedia-sol` runbook + `sushy-uefi-nocloud-airgap` quirk. | **2m 33s** |
| **Run #2 (Guided Adaptive Run)** | `shoal-uefi-2`: OVMF UEFI, `40G` VirtIO disk (`/dev/vda`), SATA Virtual Media CD | `shoal job start` surfaced both saved guidance entries at **Turn 0**; dynamically adapted via `lsblk` from `/dev/sda` to `/dev/vda` (`/dev/vda12`) and hostname `uefi-node-02`; passed **5/5** `oob.inband_guest` checks + `oob.sol` (`uefi-node-02 login:`) + `oob.bmc_hygiene`; recorded `guidance feedback -outcome helped` (`verified_count: 2`). | **1m 16s** |
