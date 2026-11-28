# Design (Experiment): Agent-Composable Bare-Metal Primitives, Event Stream, Plan Ledger & Guidance Store

**Status:** Implemented & Live-Validated on `exp/agentic-primitives` (Milestones 1–3 + Multi-Node KVM E2E Complete)  
**Related:** [lifecycle-workflows.md](./lifecycle-workflows.md) *(Prescriptive Workflow Baseline)*, [virtual-iso-overlay.md](./virtual-iso-overlay.md), [live-image-architecture.md](./live-image-architecture.md), [resilience-and-failure-modes.md](./resilience-and-failure-modes.md), [sol-protocol.md](../sol-protocol.md)  
**Scope:** Exploring an alternative architecture where Shoal replaces prescriptive workflows, rigid stage engines, and hardcoded vendor adapters with **composable CLI/HTTP primitives**, a **Safety & Lease Kernel**, a **Unified Causal Event Stream (`events.*`)**, a **Job & Dynamic Plan Ledger (`plan.*`)**, **OOB Verification Primitives (`verify.*` with an explicit future non-BMC seam)**, and an **In-Context Guidance Store (`guidance.*`)** — enabling an AI agent (starting immediately with Gemini CLI driving `shoal` subcommands!) to dynamically compose, observe, verify, and document bare-metal operations.

---

## 1. Motivation: Prescriptive Workflows vs. Composable Primitives

In the baseline architecture ([lifecycle-workflows.md](./lifecycle-workflows.md)), Shoal models bare-metal operations as a fixed 10-state Ironic-style state machine (`enroll → manageable → available → active`) executing static multi-stage JSON workflows across 4 pre-baked stage engines (`redfish`, `live_agent`, `iso_overlay`, `static_iso`).

That prescriptive model hits real friction in heterogeneous bare-metal environments:

1. **BMC & Vendor Quirk Explosion in Go Code:** Real hardware constantly violates generic Redfish assumptions — Dell iDRAC9 ignores standard `BootSourceOverrideTarget=UsbCd` and needs OEM `ServerBoot.1.FirstBootDevice=VCD-DVD`; Supermicro X12 returns `403` on OOB BIOS/firmware updates without an `SFT-OOB-LIC` license; HPE iLO vs. Lenovo XCC attach `VirtualMedia` under different collection trees; Dell routes SOL to `COM2` (`ttyS1`) while HPE uses `COM1` (`ttyS0`). Encoding every quirk in Go requires a code change and binary release per discovery.
2. **Brittle Pre-Boot Compilation:** Static workflows require declaring every disk selector, RAID flag, Kickstart line, and container step *before* booting the machine. If a server boots into Live Linux and reveals foreign RAID metadata, an unexpected NVMe namespace layout, or BIOS `BootMode=Bios` when the image expects UEFI, the static workflow aborts to `failed` and waits for human intervention.
3. **Combinatorial Workflow Sprawl:** Supporting `(M Server Models × N Storage/NIC Layouts × K Target OSes)` forces operators to author and maintain dozens of near-duplicate workflow templates.

### The Core Hypothesis of This Experiment
What if Shoal **stops prescribing sequences** (`deploy-esx9-hpe-raid1`, `SetBootOverrideOnceCD`, static `plan.json`) and instead acts as a **Bare-Metal Capability Kernel**?

- **CLI-First Agent Ergonomics (`shoal <primitive> --json` → `shoal serve`):** Any CLI-capable AI agent (such as **Gemini CLI** running in a terminal) can immediately orchestrate bare metal by invoking self-describing `shoal` CLI commands with `--json` output, backed by a local `shoal serve` daemon that holds long-lived RAM `VirtualISO`s, continuous SOL streams, device leases, and the event log between CLI calls.
- **Sharp, Orthogonal Primitives:** Full authenticated Redfish access, addressable blob storage, zero-copy ISO inspection & overlay synthesis, interactive Live Linux over SOL (`shoal-guestd`), and console/KVM I/O.
- **Unified Event Stream & History (`events.*`):** A monotonic, cursor-based event ledger (`since`, `wait`, `history`) unifying Redfish mutations, VirtualISO HTTP byte reads, BMC power/SEL changes, SOL transitions, and guest RPC events into one causal timeline.
- **Job & Dynamic Plan Ledger (`plan.*`):** Keeps dynamic agent execution inspectable in `/ui/`, budget-bounded, and checkpointed.
- **OOB Verification Gate (`verify.*`) + Future Transport Seam:** Requires machine-verifiable out-of-band proof (`bmc_hygiene`, Redfish state assertions, pre-reboot in-band disk/EFI checks over SOL, and post-reboot SOL/KVM OCR boot evidence) before completing a job — with a clean architectural seam reserved for future L3 network probes and non-BMC provisioning transports.
- **In-Context Guidance Store (`guidance.*`):** Agents stay in the driver's seat on future runs rather than dropping into rigid hardcoded scripts, writing and retrieving structured Markdown/tagged guidance notes (hardware quirks, proven recipes, gotchas) stored under `~/.shoal/knowledge/`.

### Non-Negotiable Shoal Invariants Preserved
- **Single CGO-free Go binary (`cmd/shoal`)** with minimal dependencies (`golang.org/x/crypto` + `golang.org/x/sys` only).
- **100% BMC Management Network for v1 (Virtual Media + SOL):** Zero PXE, zero TFTP, zero DHCP, and zero guest-to-Shoal network callback required today *(with explicit seams reserved for future non-BMC transports)*.
- **Zero-copy `VirtualISO` synthesis in RAM** (`internal/common/seediso`).
- **Zero external databases required:** All state (`jobs`, `events`, `blobs`, `knowledge`, `telemetry`, `secrets`) lives in crash-safe local stores under `~/.shoal/`.

---

## 2. CLI-First Architecture: Daemon State + Stateless Agent CLI Calls

Why split between a background `shoal serve` process and stateless `shoal <noun> <verb> --json` CLI invocations?
- A zero-copy `VirtualISO` must stay mounted in RAM serving HTTP `Range` (`206`) requests to a BMC for 5–20 minutes, and Serial-over-LAN (`SOL`) must continuously buffer console bytes and detect markers *between* agent turns.
- Meanwhile, **Gemini CLI** (or any shell-capable agent) excels at running discrete CLI commands, inspecting `--help` schemas, reading structured JSON stdout, and chaining decisions.

```mermaid
flowchart TB
    GEMINI["Gemini CLI (or Built-in AI / MCP Client)<br/>Runs discrete `shoal <primitive> ... --json` commands"]

    subgraph CLI["Thin Self-Describing CLI Surface (`cmd/shoal`)"]
        CMD["shoal primitives | job | plan | events | redfish | blob | media | guest | console | verify | guidance"]
    end

    GEMINI <-->|"stdout JSON + exit codes"| CMD
    CMD <-->|"Local HTTP /v1/* JSON API"| KERNEL

    subgraph Daemon["`shoal serve` Background Kernel (Long-Lived State)"]
        KERNEL["Safety & Lease Kernel<br/>• Credential brokering (secrets never leave daemon)<br/>• Device lease lock + allow_destructive + flash_lock<br/>• Mandatory VirtualMedia cleanup on lease release"]
        EVBUS["Unified Event Bus & Ring/JSONL Ledger (`events.jsonl`)<br/>Monotonic seq cursor + reactive long-poll `/v1/events/wait`"]
        STORE["Local Stores (~/.shoal/)<br/>jobs/ · events/ · blobs/ · knowledge/ · secrets/"]
        RUNTIME["Live Runtime Handles (In-RAM)<br/>• Mounted VirtualISOs (`/iso/mounts/*.iso`)<br/>• Persistent SOL Streams & `shoal-guestd` Mux<br/>• Background Redfish Task & SEL Watchers"]
        KERNEL --> EVBUS
        KERNEL --> STORE
        KERNEL --> RUNTIME
    end

    RUNTIME <-->|"Redfish HTTPS + Virtual Media HTTP Range + SOL"| BMC["Target Server BMC & Host"]
```

### Self-Discovery Built Into the CLI
Gemini CLI doesn't even need external docs loaded upfront to learn the toolset:
- `shoal primitives list --json` → Lists all primitive groups, CLI syntax, and capability requirements.
- `shoal primitives describe media.compose-iso --json` → Emits exact flags, input/output JSON schemas, error codes, and copy-paste CLI examples.
- Consistent **Agent Exit Codes** across all subcommands: `0` = OK, `2` = Validation/Usage Error, `3` = Policy/Safety Gate Blocked, `4` = Lease Conflict (`409`), `5` = Timeout/Stall (check `events`), `6` = Hardware/BMC Transport Error.

---

## 3. The Safety & Lease Kernel

Giving an AI agent raw Redfish and live-shell primitives without deterministic guardrails risks bricked motherboards (power-cycling mid-BIOS flash), leaked BMC credentials, zombie Virtual Media mounts, or accidental wipes on active production hosts.

Instead of a rigid 10-state workflow state machine, `shoal serve` enforces **five deterministic invariants** around every primitive call:

1. **Exclusive Device Lease (`shoal job start` / `lease.*`):**
   - Every mutating primitive requires `--job <job_id>` holding an exclusive lease on `device_id`. Concurrent jobs against the same server fail immediately with exit code `4` (`409 Conflict`).
   - Completing, canceling, or expiring a lease **always** runs `EnsureCleanExit` (eject Virtual Media, clear boot override, unregister `/iso/mounts/*`, close SOL sessions) unless `hold_state: "rescue"` or `flash_lock: true` is active.
2. **Zero-Trust Credential Brokering:**
   - Gemini / the agent **never** sees BMC usernames, passwords, `X-Auth-Token` headers, or secret customer inputs (root password hashes, SSH keys).
   - `shoal redfish request` injects credentials from `secrets.Backend` inside `shoal serve` and scrubs sensitive keys from responses/logs (`internal/common/redact`). Secret blobs (`--secret`) live strictly in `shoal serve` RAM and can interpolate `{{secret:esx_root_hash}}` server-side without entering agent context.
3. **Target Pinning (Zero SSRF / Cross-Server Mistakes):**
   - `shoal redfish request --job <id> PATCH /redfish/v1/Systems/1 ...` never accepts a raw IP/hostname — `shoal serve` routes strictly to the leased device's registered endpoint.
4. **Destructive & Disruptive Capability Gates:**
   - Set when opening the job lease (`--allow-disruptive`, `--allow-destructive`, `--allow-credential-mutation`):
     - Without `--allow-disruptive`: Kernel blocks `ComputerSystem.Reset`, `Boot` overrides, `Storage` mutations, and `Bios/Settings` patches, while allowing 100% of `GET` inspection calls.
     - Without `--allow-destructive`: Kernel blocks `Storage` volume deletion and instructs `shoal-guestd` to enforce read-only mode on local disks (`blockdev --setro`).
     - Without `--allow-credential-mutation`: Kernel blocks mutations under `/redfish/v1/AccountService/**`.
5. **Hardware Anti-Bricking `flash_lock`:**
   - Whenever `UpdateService.SimpleUpdate` / `MultipartHttpPushUri` starts or `shoal guest exec --firmware-flash` runs, the kernel engages `flash_lock`.
   - While `flash_lock` is active, the kernel **rejects** `ForceOff`, `ForceRestart`, and `PowerCycle` (even on job cancel or timeout!) until the flash task reaches a terminal state.

---

## 4. Unified Event Mechanism & Device History (`events.*`)

When an agent drives bare metal across discrete CLI calls, **asynchronous physical things happen between commands**: a server resets, UEFI fetches sectors from the VirtualISO, SOL drops and reconnects, a Redfish BIOS config job ticks from `10%` to `100%`, or a drive logs a hardware fault in the BMC SEL.

Without a unified event mechanism, the agent has to blindly poll multiple endpoints and guess causal ordering. Instead, `shoal serve` maintains an **Append-Only Causal Event Ledger (`~/.shoal/events/`)** with monotonic sequence numbers (`seq`).

### 4.1 High-Signal Event Taxonomy
Every subsystem publishes structured events tagged with `(seq, ts, device_id, job_id?, source, type, severity, summary, data)`:

| Source | Key Event Types | Why It's Gold for an Agent |
|---|---|---|
| `lease` | `lease.acquired`, `lease.released`, `lease.flash_lock_changed`, `lease.cleanup_completed` | Confirms safety envelope state & post-job hygiene. |
| `redfish` | `redfish.mutated`, `redfish.task_updated`, `redfish.task_completed`, `bmc.power_changed`, `bmc.unreachable`, `bmc.recovered`, `bmc.sel_entry` | Surfaces background Redfish `Task` completions, iLO/iDRAC self-reboots, and new hardware SEL warnings without polling loops. |
| `media` | `media.composed`, `media.inserted`, **`media.first_byte_read`**, `media.progress` *(milestone throttled: 1%, 25%, 50%, 100%)*, `media.read_error`, `media.ejected` | **`media.first_byte_read` is an instant ground-truth signal:** the exact millisecond UEFI/BIOS reads sector 16/17 of `/iso/mounts/<id>.iso`, the agent knows the boot override worked — long before Linux even prints to SOL! Conversely, 0 bytes read after 90s proves the host missed the Virtual CD. |
| `console` | `sol.connected`, `sol.disconnected`, `sol.reconnected`, `sol.marker`, `sol.pattern_matched`, `sol.stalled`, `kvm.screenshot_captured` | Tracks serial drop/reopen across reboots, `SHOAL\|1\|...` markers, and stall timeouts in exact timestamp order relative to `media.*` and `redfish.*`. |
| `guest` | `guest.ready`, `guest.rpc_started`, `guest.rpc_completed`, `guest.stream_progress` | Confirms Live Linux `shoal-guestd` is up and tracks long in-band image writes or container runs. |
| `plan` / `verify` | `plan.revised`, `plan.task_updated`, `verify.assertion_recorded`, `job.completed`, `job.failed` | Full audit trail of agent reasoning checkpoints and verification proofs. |

### 4.2 Three Ways Agents Consume Events (`shoal events`)
1. **Incremental Catch-Up (`shoal events since --job <id> --after-seq <N> --json`):**
   - Returns every event `(N..latest]` in exact causal order plus `next_seq`. Every mutating CLI command also returns `latest_seq` in its JSON response envelope so the agent always has a bookmark!
2. **Reactive Blocking Wait (`shoal events wait --job <id> --after-seq <N> --until <types|expr> --timeout 5m --json`):**
   - Parks inside Go and returns **immediately** when any matching event arrives (e.g. `--until guest.ready,media.first_byte_read,sol.stalled,bmc.sel_entry:critical`) along with all intermediate events `(N..M]`. Zero busy-polling, zero wasted tokens!
3. **Cross-Job Device & Fleet History (`shoal events history --device <id> [--since 7d] [--types ...] --json`):**
   - Lets an agent starting a brand-new job inspect **what happened on this physical machine previously** (*"Yesterday job_71a failed on this host with `bmc.sel_entry`: PSU2 fault and `sol.stalled` during POST; let me check chassis health before starting"*).

### 4.3 Storage Architecture (`internal/common/eventlog`)
Unlike `internal/common/telemetry/file.go` (which opens/closes a single flat `events.jsonl` per write and loads 100% of history into RAM on boot), `eventlog` uses a **three-layer, zero-dependency pure Go store** behind an `eventlog.Store` interface (`MemoryStore` for tests, `SegmentedFileStore` by default, swappable for SQLite/Postgres later):

```text
~/.shoal/
├── events/
│   ├── seg-000001.jsonl          # Sealed read-only segment (~16 MB max; tracks min/max seq & ts)
│   └── seg-000002.jsonl          # Active open append handle
├── jobs/<job_id>/
│   ├── job.json                  # Atomic job + plan ledger snapshot (records start_seq & latest_seq)
│   └── sol.raw                   # Raw unfiltered SOL byte stream (referenced by byte offset)
└── blobs/                        # CAS for screenshots, large command stdout/stderr, configs
```

1. **On Disk — Segmented Append-Only JSONL:**
   - **Single Monotonic `seq` (`uint64`):** Assigned under the writer mutex (`1, 2, 3, ...`) so one cursor type works uniformly across `--job`, `--device`, and global queries.
   - **Crash-Safe Startup Without Separate Counter Drift:** On `shoal serve` startup, `SegmentedFileStore` scans the tail of the latest `seg-*.jsonl` to recover `nextSeq = last.Seq + 1`, truncating back to the last valid `\n` if a `SIGKILL` or power cut left a half-written final line.
   - **Open Handle, Rotation & Retention:** Keeps the active segment `*os.File` open (buffered write + flush, with `fsync` on critical job/lease transitions). Rotates to `seg-(N+1).jsonl` at `16 MB` and ages out old sealed segments via `os.Remove` (e.g. `30d` or max total MB) with zero full-file rewrites while staying `jq`/`grep`-friendly.
2. **In Memory — Hot Ring Buffer + Active-Job Pin + Pub/Sub Broadcaster:**
   - Retains a bounded **ring buffer** (~8,192 recent events ≈ ~3 MB RAM) plus **pinned event slices** for currently running jobs (unpinned on lease release).
   - Serves `shoal events since` and `shoal events wait` **100% from RAM** with zero disk reads, waking blocked `wait` subscribers in **<1 ms** via an in-process broadcast channel whenever `Append()` commits.
   - Cold historical queries (`shoal events history --since 14d`) check the ring buffer first and only scan sealed `seg-*.jsonl` files whose `[min_ts, max_ts]` window overlaps the request.
3. **Payload & Signal Discipline (Compact Envelopes, Edges Only):**
   - **≤2 KB JSON Envelope, Heavy Data by Pointer:** Small previews (<512 B) sit inline; larger `guest.exec` outputs and KVM screenshots land in `blobs/` (`stdout_blob_id: "sha256:..."`), and raw serial noise lands in `jobs/<id>/sol.raw` (`{sol_offset, sol_bytes}`).
   - **State Transitions Only (No Poll Spam):** Routine 5-minute numeric samples (`Fan 1 = 6200 RPM`) stay in `telemetry/sensors.jsonl`. Background pollers and media streams only emit to `eventlog` on **edges and throttled milestones** (`bmc.power_changed`, *new* `bmc.sel_entry`, sensor critical threshold crossings, and `media.first_byte_read` → `25%`/`50%`/`75%`/`100%`).

---

## 5. The Primitive Catalog

Every primitive maps 1:1 between CLI (`shoal <group> <verb> ... --json`) and HTTP (`/v1/...`).

### 5.1 `redfish.*` — Full Authenticated Redfish Access
| CLI / Primitive | Behavior |
|---|---|
| `shoal redfish map --job <id>` | Fast cached crawl (~300 ms) of `/redfish/v1/` returning vendor hint, `Systems`, `Managers`, `Chassis`, `UpdateService`, `TaskService`, `VirtualMedia` slots, `Bios` URI, `Storage` controllers, `@Redfish.AllowableValues`, and OEM subtrees (`Oem.Dell`, `Oem.Hpe`, `Oem.Supermicro`). |
| `shoal redfish request --job <id> <METHOD> <PATH> [--body JSON]` | Authenticated `GET`/`POST`/`PATCH`/`DELETE` against the leased BMC. Auto-handles session tokens, `If-Match` `ETag` lookup on `PATCH`, secret redaction, and kernel policy checks (`allow_disruptive`, `flash_lock`). |
| `shoal redfish wait-task --job <id> <TASK_URI> [--bmc-reboot-expected]` | Blocks in Go polling a Redfish `Task` (or Dell `JID_*` job) to completion, tolerating BMC self-reboots and emitting `redfish.task_updated` / `redfish.task_completed` events. |

### 5.2 `blob.*` — Addressable Blob Store, Pull Cache & ISO Inspector
| CLI / Primitive | Behavior |
|---|---|
| `shoal blob put --job <id> --name <file> [--stdin \| --file <p>] [--secret]` | Stores agent-created configs/scripts (`KS.CFG`, `user-data`, `meta_data.json`, `config.ign`, helper scripts) in CAS (`~/.shoal/blobs/`) or ephemeral daemon RAM (`--secret`). Supports server-side `{{secret:<key>}}` substitution. |
| `shoal blob fetch --job <id> <URL_OR_LOCAL_ISO> [--sha256 <hex>]` | Resolves local `SHOAL_ISO_DIR` files or downloads external HTTP/presigned URLs with singleflight deduplication, SHA-256 verification, and job-lease cache pinning. |
| `shoal blob pull-oci --job <id> <IMAGE_REF>` | Uses pure-Go `ocipull` to fetch a hardware tool container (`perccli`, `ssacli`, `mft-tools`) into `~/.shoal/oci-cache/` and return a mountable `.tar` `blob_id` + OCI labels. |
| `shoal blob inspect-iso <BLOB_ID>` | Runs `seediso.IndexISO` to list the ISO's El Torito BIOS/UEFI boot entries and directory tree (`/efi/boot/boot.cfg`, `/boot/grub/grub.cfg`) + `read-iso-file` to read text configs (≤256 KB) directly from the base ISO without mounting it. |
| `shoal blob expose --job <id> <BLOB_ID> --name <file>` | Serves the blob on Shoal's HTTP `Range` (`206`) server at `/iso/blobs/<token>/<file>` (e.g. for Redfish `SimpleUpdate` `ImageURI` or direct unmodified ISO boot). |

### 5.3 `media.*` — Composable Zero-Copy Boot & Data Images
| CLI / Primitive | Behavior |
|---|---|
| `shoal media compose-iso --job <id> --base <shoal-live\|empty\|BLOB_ID> [--overlay <iso_path>=<BLOB_ID\|@text>...]` | Synthesizes a zero-copy UEFI+BIOS El Torito `VirtualISO` in milliseconds (supporting >4 GiB files via ISO9660 Level 3 multi-extent) and registers `/iso/mounts/<mount_id>.iso` on `shoal serve`. Works equally for overlaying `/KS.CFG` + `/efi/boot/boot.cfg` onto an ESXi ISO **or** attaching OS images, OCI `.tar`s, and firmware blobs onto `shoal-live`. |
| `shoal media insert --job <id> <URL>` / `shoal media eject --job <id>` | Convenience helpers wrapping Virtual Media slot discovery + eject-before-insert (though the agent can also drive `VirtualMedia` directly via `shoal redfish request` for vendor-specific slots). |

### 5.4 `guest.*` — Interactive Live Linux Environment Over SOL (`shoal-guestd`)
Instead of `shoal-agent` only running a static pre-boot `plan.json` and powering off, booting `--base shoal-live` launches **`shoal-guestd`** — a zero-network JSON-RPC responder multiplexed over `/dev/ttyS0` + `/dev/ttyS1`:

| CLI / Primitive | Behavior |
|---|---|
| `shoal guest boot-live --job <id> [--overlay ...]` | Composes a `shoal-live` `VirtualISO` with any requested overlays, attaches media, triggers reboot, and waits for `guest.ready` over SOL (returning kernel, arch, RAM, and mounted `/cdrom` contents). |
| `shoal guest exec --job <id> [--container <tar>] -- <cmd...>` | Runs any Linux command or privileged hardware OCI container inside the booted Live Image (`lsblk -J`, `nvme list -o json`, `lspci -nn`, `sgdisk`, `wipefs`, `perccli`, `efibootmgr`, `chroot`), returning CRC32/SHA-256 verified `exit_code`, `stdout`, and `stderr`. |
| `shoal guest stream-image --job <id> --src /cdrom/... --dst /dev/...` | Native Go streaming engine inside `shoal-guestd`: streams raw / `.gz` / `.bz2` / `.zst` directly to a block device with 1 MB buffers, `fsync`, `partprobe`, `udevadm settle`, and `guest.stream_progress` events. |
| `shoal guest put-file` / `get-file` | Pushes or pulls small files (≤64 KB compressed, e.g. `config.ign`, `netplan`, `meta_data.json`, `vars.json`) directly over framed SOL `DATA` chunks **while Live Linux is already running** — zero ISO rebuild or reboot needed to iterate on configs! |

### 5.5 `console.*` — Serial & KVM Sensory/Motor Primitives
| CLI / Primitive | Behavior |
|---|---|
| `shoal console read --job <id> [--since-offset <B>] [--tail 100]` | Reads buffered SOL console output with ANSI cursor-redraw sanitization so UEFI/installer TUI screens stay clean and compact in LLM context. |
| `shoal console expect --job <id> --pattern <regex> [--error-pattern <regex>] [--timeout 15m]` | Blocks until a regex matches on live SOL (e.g. `FIRSTBOOT_OK`, `login:`) or an error/stall occurs. |
| `shoal console send --job <id> [--text "..." \| --key F11]` | Sends keystrokes/commands over full-duplex SOL. |
| `shoal console screenshot --job <id> [--ocr]` | Captures a BMC virtual KVM frame (and optional vision OCR summary) when graphical UEFI dialogs or OS installers don't write to serial. |

### 5.6 `plan.*` — Job Tracking & Dynamic Plan Ledger
Maintains a live, structured task checklist on the Job (`GET /v1/jobs/{id}` & Web UI `/ui/`) so humans and resumed agent sessions always see what the agent is doing and why:
- `shoal plan set --job <id> --tasks-json <...> --rationale "..."` — Sets initial plan or logs a structured `replan` revision when hardware state requires changing tack.
- `shoal plan checkpoint --job <id> --task <t_id> --status <in_progress|done|failed|skipped> --evidence "..."` — Updates task progress and emits `plan.task_updated` events + OTLP spans.
- `shoal plan pause-for-approval --job <id> --prompt "..."` — Safely parks the job if unexpected existing data or hardware state requires human sign-off.

### 5.7 `verify.*` — OOB Correctness Verification (+ Explicit Future Extension Seam)
An agent cannot mark a job complete with free-text claims; `shoal job complete` checks that a structured **`VerificationReceipt`** of recorded assertions has passed.

#### Phase 1 Scope: Strictly Out-of-Band (BMC + SOL + Pre-Reboot In-Band)
| CLI / Primitive | What It Proves (100% BMC/SOL Network Only) |
|---|---|
| `shoal verify bmc-hygiene -job <id>` | **Mandatory before `job complete`:** Live Redfish check proving (1) all `VirtualMedia` slots have `Inserted == false`, (2) `BootSourceOverrideEnabled` is cleared, and (3) no new `Critical` hardware SEL faults occurred during the job. |
| `shoal verify redfish -job <id> -path <PATH> -expect <dot.path=val>...` | Asserts live Redfish JSON predicates (e.g. `-expect PowerState=On`, `-expect Attributes.SriovGlobalEnable=Enabled`, `-expect SecureBootCurrentBoot=Enabled`). |
| `shoal verify inband -job <id> -check <kind:path[:expect]>...` | Executed via `shoal-guestd` *before* leaving Live Linux: supports `gpt_or_mbr:<disk>`, `partlabel_exists:<label>`, `file_exists:<path>` (>0 B), `file_sha256:<path>:<hex>`, `file_contains:<path>:<regex>`, `json_valid:<path>`, and `cmd_zero:<cmd args...>`. |
| `shoal verify boot-evidence -job <id> [-sol-pattern <re>] [-kvm-ocr <re>]` | Proves the installed target OS actually booted from local disk after media ejection via SOL console output (`FIRSTBOOT_OK` marker or `<hostname> login:` banner) and/or BMC KVM screenshot OCR (`oob.kvm`). |

> [!NOTE]
> **Architectural Seam: Future Non-BMC Transports & Workload-Network Verification**  
> All verification checks implement a pluggable `VerifierProvider` interface (`scheme: "oob.redfish" | "oob.sol" | "oob.kvm" | "oob.inband_guest"`), and device targets separate `ControlTransports[]` from `DeviceIdentity`.
> - **Implemented in this experiment:** Only `oob.*` providers over the BMC transport.
> - **Reserved extension seam (not built now):** Future `net.tcp_probe`, `net.https_health`, `net.ssh_banner` verifiers for workload-VLAN reachability, as well as non-BMC provisioning transports (`pxe_netboot`, `ipxe_http`, `direct_ssh_agent` for cloud/BMC-less edge nodes) can plug into the exact same `Job`, `Event`, `Plan`, `Guidance`, and `VerificationReceipt` contracts without redesigning the core.

---

## 6. In-Context Guidance Store (`guidance.*`)

Rather than compiling past runs into rigid Go-executed workflows (which breaks as soon as the next server has slightly different drives or parameters), **the AI agent stays in the driver's seat** and curates a persistent **Guidance Store** under `~/.shoal/knowledge/`:

```text
~/.shoal/knowledge/
├── quirks/                      # Atomic hardware/BMC/OS gotchas & workarounds
│   ├── dell-idrac9-vcd-boot.md
│   └── supermicro-x12-oob-lic.md
└── runbooks/                    # Proven end-to-end recipes written by agents for future runs
    ├── dell-r750-perc-ubuntu24.md
    └── hpe-gen11-esx9-raid1.md
```

### Format: Agent- & Human-Readable Markdown with Structured Frontmatter
Each guidance entry is a plain Markdown file with YAML/JSON frontmatter (searchable by hardware fingerprint tags, OS family, and keywords, and git-versionable by operators!):

```markdown
---
id: dell-r750-vcd-boot
kind: quirk
tags: [vendor:dell, bmc:idrac9, model:PowerEdge R750, topic:virtual-media]
verified_count: 4
last_verified_job: job_01jdp8x9
updated_at: 2026-11-27T23:35:00Z
---
# Dell PowerEdge R750 (iDRAC 9): One-Time Virtual CD Boot

## Symptom
`PATCH /redfish/v1/Systems/System.Embedded.1` with `BootSourceOverrideTarget: "UsbCd"` or `"Cd"` either fails AllowableValues or triggers a slow `BIOS.Setup` Lifecycle Controller job while still falling through PXE first.

## Proven Sequence
Use Dell OEM Manager Attributes instead (applies instantly on `ForceRestart` with no LC job, confirmed via `media.first_byte_read` within 35s):
```bash
shoal redfish request --job $JOB PATCH \
  /redfish/v1/Managers/iDRAC.Embedded.1/Oem/Dell/DellAttributes/iDRAC.Embedded.1 \
  --body '{"Attributes":{"ServerBoot.1.BootOnce":"Enabled","ServerBoot.1.FirstBootDevice":"VCD-DVD"}}'
```
```

### Guidance Primitives (`shoal guidance`)
| CLI / Primitive | Behavior |
|---|---|
| `shoal guidance match --job <id>` | Auto-queries `~/.shoal/knowledge/` using the leased server's Redfish fingerprint (`Manufacturer`, `Model`, `BMC Firmware`, `Storage/NIC` models) + job intent, returning relevant quirks and runbooks for immediate **in-context guidance** at Turn 0! |
| `shoal guidance search <query> [--tags ...]` | Full-text + tag search across all stored quirks and runbooks (usable mid-job if an unexpected error code appears). |
| `shoal guidance save --job <id> --kind <quirk\|runbook> --id <slug> --tags ... --stdin` | Writes or updates a guidance entry after passing secret/PII redaction checks (`internal/common/redact` strips passwords, tokens, and host-specific secrets). Runbooks require a job with recorded `verify.*` assertions so failed hallucinations aren't saved as "proven" recipes. |
| `shoal guidance feedback <id> --job <id> --outcome <helped\|outdated> [--note "..."]` | Updates `verified_count` / `last_verified_job` or flags outdated guidance when new BMC firmware changes behavior. |

---

## 7. Quick Walkthrough: Gemini CLI Driving a Provisioning Experiment

Because everything is exposed via `shoal` CLI subcommands + `shoal serve`, you can test the entire loop interactively from a terminal with Gemini CLI right away:

```bash
# Terminal 1: Start Shoal capability daemon against the KVM lab (or a real BMC)
shoal serve -addr :8088 -iso-dir ./isos

# Terminal 2: Ask Gemini CLI to fulfill an open-ended provisioning request using `shoal`
gemini -p "Using the 'shoal' CLI (--json), inspect device 'shoal-node-1', check any saved guidance,
plan and provision Ubuntu 24.04 cloud image onto its smallest disk with hostname 'exp-node-01',
verify OOB BMC hygiene and clean console boot, and save a runbook in shoal guidance for next time."
```

Behind the scenes, Gemini CLI runs:
1. `shoal primitives list -json` & `shoal events history -device shoal-hw-1 -limit 20 -json` (checks recent device history).
2. `shoal job start -device shoal-hw-1 -bmc-url http://127.0.0.1:8001 -system-id shoal-hw-1 -serial-target 127.0.0.1:4404 -intent "Ubuntu 24.04 on BOSS boot disk" -allow-disruptive -allow-destructive -json` → resolves `shoal-hw-1` to its Redfish System UUID, acquires the lease, and returns Turn-0 `matched_guidance`.
3. `shoal redfish map -job $JOB -json` → inspects hardware, then `shoal plan set -job $JOB -tasks-json '[...]' -rationale "..."` to publish its plan.
4. `shoal blob fetch -job $JOB -source ubuntu-24.04-cloudimg-amd64.raw.gz -json` & `shoal guest boot-live -job $JOB -overlay images/ubuntu.raw.gz=$BLOB -json`.
   - *(Internally or explicitly via `shoal events since -job $JOB`, the agent observes `media.first_byte_read`, `media.progress` 25%→100%, and `guest.ready` in ~18s!)*
5. `shoal guest exec -job $JOB -- lsblk -J -b -o NAME,SIZE,TYPE,MODEL,TRAN` → discovers `/dev/sda` (`DELLBOSS VD`, 32 GiB), `/dev/sdb` (`LOGICAL VOLUME`, 120 GiB), and `/dev/nvme0n1` (200 GiB) dynamically.
6. `shoal guest stream-image -job $JOB -src /cdrom/images/ubuntu.raw.gz -dst /dev/sda` + `sgdisk -e /dev/sda` + `mkfs.vfat -F 32 -n CIDATA` + `shoal guest put-file` to write `meta-data`, `user-data` (`hostname: exp-node-01`), and `network-config` (`optional: true` for air-gapped fast boot).
7. `shoal verify inband -job $JOB -check gpt_or_mbr:/dev/sda -check partlabel_exists:cidata -check file_exists:/mnt/cidata/user-data` → `shoal media eject -job $JOB` → `shoal redfish request -job $JOB -method POST -path /redfish/v1/Systems/$SYS_ID/Actions/ComputerSystem.Reset -body '{"ResetType":"ForceRestart"}'`.
8. `shoal console expect -job $JOB -pattern "exp-node-01 login:" -timeout 2m` → `shoal verify boot-evidence -job $JOB -sol-pattern "exp-node-01"` & `shoal verify bmc-hygiene -job $JOB`.
9. `shoal guidance save -job $JOB -kind runbook -id ubuntu-2404-virtualmedia-sol ...` & `shoal job complete -job $JOB -summary "Provisioned exp-node-01"`.

---

## 8. Incremental Experiment Roadmap (Completed on `exp/agentic-primitives`)

1. **Milestone 1 (Complete) — Event Bus, Lease Kernel & CLI Primitives for OOB + ISO Synthesis:**
   - Segmented append-only `eventlog` (`seg-*.jsonl`, crash-tail recovery, `<1ms` reactive `Wait`) + `/v1/events/{since,wait,history}` + `media.first_byte_read` / `media.progress` hooks on `/iso/mounts/*`.
   - Safety & Lease Kernel + `shoal redfish {map,request,wait-task}`, `shoal blob {list,put,fetch,pull-oci,inspect-iso,expose}`, `shoal media {compose-iso,insert,eject}`, `shoal plan {set,checkpoint,pause}`, and `shoal guidance {match,search,get,save,feedback}`.
2. **Milestone 2 (Complete) — Interactive `shoal-guestd` Over SOL (`guest.*` & `console.*`):**
   - Full-duplex `Write([]byte)` across `redfish_sol` (SSH, WebSocket) & `tcp_sol`, `<80`-col `SHOAL_RPC_PART` / `DATA` / `RPC_DONE` / `SHOAL_NACK` framing in `cmd/shoal-agent -mode guestd`, and `shoal guest {boot-live,exec,stream-image,put-file,get-file}` + `shoal console {read,expect,send,screenshot}`.
3. **Milestone 3 (Complete) — `verify.*` OOB Receipt Gate, Live-Image Packaging & Multi-Node KVM Validation:**
   - Updated `live-image/` (`gdisk`, `dosfstools`, `e2fsprogs`, `btrfs-progs`, `zstd`, `efibootmgr`, `smartmontools`, `ethtool`, `ipmitool`, `virtio_pci` + `/dev/sr*` polling + automatic `shoal-guestd` launch), implemented `verify {bmc-hygiene,redfish,inband,boot-evidence}` with `VerifierProvider` (`oob.*` active; `net.*` and non-BMC `ControlTransport` seams reserved), and validated end-to-end on the live KVM + `sushy-tools` fleet.

---

## 9. Live Bare-Metal KVM Lab Validation Results

Validated end-to-end against real UEFI KVM virtual servers managed by `sushy-tools` Redfish + `shoal-sol-mux` (`tcp_sol`) on an isolated air-gapped bridge (`virbr-shoal0`, zero DHCP/PXE/guest HTTP callbacks):

| Run | Node & Hardware Topology | Highlights | End-to-End Duration |
|---|---|---|---|
| **Run #1 (Cold Discovery)** | `shoal-hw-1`: OVMF UEFI, `32G DELLBOSS VD` (`/dev/sda`), `120G HPE LOGICAL VOLUME` (`/dev/sdb`), `200G` PCIe NVMe (`/dev/nvme0n1`), SCSI Virtual Media CD | Booted zero-copy `VirtualISO` (Ubuntu 24.04 `.raw.gz` + OCI hardware container) into `shoal-guestd` in **18.1s**; executed `lsblk -J` (`7ms`) and air-gapped Podman container (`744ms`) over SOL; streamed **3.75 GiB** image to `/dev/sda` in **12.6s**; appended `CIDATA` NoCloud partition; rebooted to `hw-node-01 login:` on `ttyS0` (**37s**); passed `oob.sol`, `oob.redfish`, and `oob.bmc_hygiene`; saved `ubuntu-2404-virtualmedia-sol` runbook + `sushy-uefi-nocloud-airgap` quirk. | **2m 33s** |
| **Run #2 (Guided Replay)** | `shoal-uefi-2`: OVMF UEFI, `40G` VirtIO disk (`/dev/vda`), SATA Virtual Media CD | `shoal job start` surfaced both saved guidance entries at **Turn 0**; dynamically adapted via `lsblk` from `/dev/sda` to `/dev/vda` (`/dev/vda12`) and hostname `uefi-node-02`; passed **5/5** `oob.inband_guest` checks + `oob.sol` (`uefi-node-02 login:`) + `oob.bmc_hygiene`; recorded `guidance feedback -outcome helped` (`verified_count: 2`). | **1m 16s** |
