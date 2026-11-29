# Design: Unifying on the Primitives Kernel, New-Hardware Agentic Onboarding & Distributed Script Store

**Status:** Proposed Next Phase (Building on [primitives-kernel.md](../primitives-kernel.md))  
**Related:** [../primitives-kernel.md](../primitives-kernel.md), [os-provisioning-recipes.md](./os-provisioning-recipes.md), [firmware-and-config.md](./firmware-and-config.md), [resilience-and-failure-modes.md](./resilience-and-failure-modes.md), [app-observability.md](./app-observability.md)  
**Scope:** Consolidating Shoal onto a single execution foundation (`internal/primitives.Kernel`), positioning **Agentic Mode + Guidance Store** as the primary workflow for onboarding unfamiliar hardware/BMCs/OSes, and introducing a **Portable Script / Playbook Store (`scripts.*` + Bundle Sync)** so proven agent runs can graduate into zero-LLM deterministic automation and sync across `shoal serve` instances without rebuilding the Go binary.

---

## 1. Executive Summary: Two Execution Modes, One Kernel

Live KVM bare-metal validation ([primitives-kernel.md](../primitives-kernel.md#9-live-bare-metal-kvm-lab-validation-results)) proved two complementary truths:

1. **Composable primitives + an AI agent shine on the "0 → 1" problem:** When facing a brand-new server model, unfamiliar BMC firmware, heterogeneous disk/RAID layouts (`DELLBOSS` vs. `LOGICAL VOLUME` vs. `NVMe` vs. `VirtIO`), or new OS installers, inspecting live hardware in `7ms` over SOL (`shoal guest exec -- lsblk -J`) and iterating in RAM beats pre-boot Go workflow DSLs every time.
2. **Deterministic replay shines on the "1 → 1,000" problem:** Once a sequence is proven and verified on a hardware/OS combination, re-running LLM reasoning across 200 identical nodes wastes tokens, adds turn latency, and introduces unnecessary variance — yet encoding that sequence in Go would defeat the agility we just gained.

The natural architecture is **not** two competing engines (`internal/deploy/job` vs. `internal/primitives`), but **one Primitives Kernel** with a clean graduation lifecycle:

```mermaid
flowchart LR
    NEW["1. New Hardware / BMC / OS<br/>(0 → 1 Discovery)"] --> AGENT["Agentic Mode (`shoal` CLI / AI)<br/>Explores via primitives, adapts live,<br/>passes OOB VerificationReceipt"]
    AGENT -->|"shoal guidance save"| GUIDE["Guidance Store (`~/.shoal/knowledge/`)<br/>Markdown quirks & runbooks<br/>for adaptive AI runs"]
    GUIDE -->|"shoal script save<br/>(verified_count >= N)"| SCRIPT["Script Store (`~/.shoal/scripts/`)<br/>Parameterized primitive playbooks<br/>(data, zero Go rebuild)"]
    SCRIPT -->|"shoal script run<br/>(1 → 1,000 Fleet Scale)"| KERNEL["Primitives Kernel (`shoal serve`)<br/>Zero-LLM deterministic execution<br/>+ full safety/event/verify gates"]
    KERNEL -.->|"On unexpected hardware/error:<br/>pause or hand off live job_id"| AGENT
    GUIDE <-->|"Bundle .tar.gz / Peer HTTP / Git"| PEERS["Other `shoal serve` Instances"]
    SCRIPT <-->|"Bundle .tar.gz / Peer HTTP / Git"| PEERS
```

---

## 2. Pillar 1: Make the Primitives Kernel the Single Foundation

Today, `shoal serve` runs two provisioning paths side-by-side:
- **Legacy Prescriptive Engine (`internal/deploy/job` + `/v1/jobs` + `shoal deploy`):** Fixed stage orchestrator (`simulate`, `wipe`, `image_write`, `scripted_iso`, `operator_iso`) backed by `internal/deploy/jobstore` and `internal/common/telemetry`.
- **Primitives Capability Kernel (`internal/primitives` + `/v1/agent/*` + `/v1/events/*`):** Lease/safety kernel, segmented `eventlog`, CAS/RAM `blobstore`, zero-copy `ComposeVirtualISO` overlays, full-duplex `shoal-guestd` SOL RPC, and `VerificationReceipt` verifiers.

### Consolidation Plan
Everything in the legacy engine is strictly a subset of a 5–8 call primitive sequence. Retiring the parallel orchestrator simplifies the codebase and gives every job identical safety, observability, and UI visibility:

1. **Unify Job, Event & Fleet Pool State on `Kernel`:**
   - Promote `AgentJob` (with `PlanLedger`, `StartSeq`/`LatestSeq`, and `VerificationReceipt`) to the single canonical job model in `shoal serve`.
   - Maintain **Fleet Resting States** on `DeviceIdentity` (`enroll` → `manageable` → `available` → `active`, plus `rescue` and `failed`) alongside an orthogonal **`maintenance_mode: bool`** (`maintenance_reason: string`) flag:
     - While an active job holds the Kernel lease (`deviceLeases`), the job owns transitional progress via `PlanLedger` (no rigid stage-engine enum needed).
     - If `device.state == "active"` and `maintenance_mode == false`, `Kernel.StartJob` automatically blocks `-allow-destructive` / `-allow-disruptive` unless an explicit deprovision/maintenance override is passed — preventing an AI agent or script from accidentally wiping a live production workload.
     - Failed jobs transition the device to `failed` (never silently back into `available`) until acknowledged.
   - Route background `observe/poll` edge transitions (`bmc.power_changed`, new `bmc.sel_entry`, critical thermal/PSU crossings) directly into `internal/common/eventlog` (keeping high-frequency numeric sensor time-series in `sensors.jsonl`).
2. **Startup Orphan Reconciliation, `cleanup_pending` & Graceful Drain on `Kernel`:**
   - Extend `shoal serve` startup reconciliation ([resilience-and-failure-modes.md](./resilience-and-failure-modes.md)) to scan active `AgentJob` leases interrupted by an unclean crash: re-attach persisted `redfish_task_uri` for in-flight OOB flashes; hold power untouched if `flash_lock == true`; otherwise run `CleanupMediaAndBoot`, append `lease.orphan_recovered` + `job.failed`, and release the lease.
   - Persist `cleanup_pending: true` + background retry sweeper if a BMC is temporarily unreachable at job exit, and integrate `VirtualISO` HTTP `Range` stream refcounts with `/readyz` graceful `SIGTERM` drain.
3. **Web UI (`/ui/*`) & Pure-Go OTLP Tracing Powered by `PlanLedger` + `eventlog`:**
   - Update `/ui/` Device & Job views to render fleet resting states, the live `PlanLedger` checklist, real-time `eventlog` timeline (`media.first_byte_read`, `media.progress`, `guest.rpc_completed`, `verify.assertion_recorded`), live sanitized SOL console tail, and final `VerificationReceipt` badge — regardless of whether the job is driven by Gemini CLI, a human operator, or a deterministic Script.
   - Emit pure-Go W3C OTLP/HTTP spans + local 200-trace ring buffer (`GET /v1/agent/jobs/{id}/trace`) per `Kernel` primitive call and `shoal-guestd` RPC ([app-observability.md](./app-observability.md)).
4. **Re-express `shoal deploy` / `deprovision` as Built-in `Layer 0` Scripts:**
   - Keep ergonomic top-level shortcuts (`shoal deploy`, `shoal deprovision`) as thin aliases invoking standard `Layer 0` entries in the Script Store ([os-provisioning-recipes.md](./os-provisioning-recipes.md)), deleting ~2,000 lines of duplicate stage/media/SOL orchestration in `internal/deploy/job`.

---

## 3. Pillar 2: Focus Agentic Mode + Guidance Store on New Hardware Onboarding

Agentic mode does not need to compete with static automation on homogeneous bulk imaging; its superpower is **onboarding unknown hardware, diagnosing vendor BMC quirks, and adapting to site-specific topologies without writing Go code**.

### Target Workflows for Agentic Mode
1. **First-of-Kind Rack / Server Bring-Up ("Day-0 Hardware Onboarding"):**
   - Point an agent (`gemini`, Claude Code, or built-in AI loop) at a newly racked server's BMC IP:
     - Crawl `/redfish/v1/` (`shoal redfish map`) to identify OEM extensions (`Oem.Dell`, `Oem.Hpe`, `Oem.Supermicro`, `Oem.Lenovo`), `BootSourceOverrideTarget@Redfish.AllowableValues`, and `VirtualMedia` attachment points.
     - Test one-time Virtual Media boot (`shoal guest boot-live`) and verify `media.first_byte_read` within 60s; if the standard `Cd` override is ignored (e.g. Dell iDRAC9), discover and validate the OEM attribute workaround (`ServerBoot.1.FirstBootDevice=VCD-DVD`) live.
     - Inspect real PCIe, storage, RAID, and NIC topology inside Linux (`lsblk -J`, `nvme list -o json`, `lspci -nn`, `ethtool`, `ipmitool`) over SOL.
     - Record every discovered hardware/BMC nuance as an atomic **Quirk** (`shoal guidance save -kind quirk`) tagged with `vendor:...`, `model:...`, `bmc_fw:...`.
2. **New Target OS / Installer Bring-Up:**
   - Inspect an unfamiliar vendor ISO (`shoal blob inspect-iso -blob <id> -read-path efi/boot/boot.cfg`), craft Kickstart / Autoinstall / Ignition / Cloudbase-Init overlays in RAM, test first-boot serial/KVM banners, verify `oob.bmc_hygiene` + `oob.sol`/`oob.kvm`, and save a verified **Runbook** (`shoal guidance save -kind runbook`).
3. **Exception & Rescue Escalation:**
   - When a deterministic script fails mid-flight (e.g. foreign RAID metadata, degraded NVMe namespace, BIOS `BootMode` mismatch), the agent attaches to the **already-open `job_id`** (`shoal events since`, `shoal console read`, `shoal guest exec`), diagnoses the root cause without losing RAM state, either resolves it with operator approval (`shoal plan pause`) or updates the Guidance Store so the fleet learns permanently.

### Guidance Store Refinements for Hardware Onboarding
- **Richer Auto-Fingerprinting:** When `guest.ready` or `lsblk`/`lspci` runs, optionally enrich `job.fingerprint_tags` with storage controller & NIC PCI vendor/model tags (e.g. `storage:dellboss`, `raid:perc-h755`, `nic:mlx5`) so quirks match storage/NIC peripherals as well as chassis `Manufacturer`/`Model`.
- **Confidence & Staleness Lifecycle:** Track `verified_count`, `helped_count`, `outdated_count`, and `bmc_fw` version ranges so `shoal guidance match` ranks battle-tested notes first and flags guidance when a BMC firmware upgrade changes Redfish behavior.

---

## 4. Pillar 3: Portable Script Store & Cross-Instance Distribution (Zero Go Rebuild)

### 4.1 Design Question: Should We Build a Script Store, and In What Format?

**Yes — with one critical architectural choice:**  
Scripts should **not** be host-side `bash` or `python` files. If scripts were raw host shell scripts:
1. They would break Shoal's cross-platform guarantee (**Windows PowerShell, macOS, and Linux**).
2. Distributing executable host scripts across `shoal serve` instances would create a remote-code-execution (RCE) surface on the control plane.
3. Host-side scripts running outside `shoal serve` cannot survive client disconnects, render structured step progress in `/ui/`, or hand off cleanly to an agent mid-run.

Instead, a **Shoal Script** uses a **directory-per-script `script.json` + `files/` layout (`~/.shoal/scripts/<id>/`)** whose steps invoke the exact `Primitives Kernel` operations already compiled into `shoal serve`:

```text
~/.shoal/scripts/ubuntu-2404-virtualmedia-sol/
├── script.json                  # Strict stdlib JSON orchestration (validated against script.v1.json)
└── files/                       # Unescaped companion templates/scripts (packed 1:1 into bundles)
    ├── seed-cidata.sh
    ├── meta-data.tmpl
    ├── user-data.yaml.tmpl
    └── network-config.yaml
```

- **Zero external `go.mod` dependencies:** `encoding/json` + `archive/tar` in Go stdlib.
- **Zero multi-line JSON string escaping:** Multi-line `cloud-config`, Kickstart (`KS.CFG`), `unattend.xml`, Ignition, and guest `.sh` scripts live as clean companion files under `files/` (preventing LLM string-escaping hallucinations while keeping `script.json` compact and deterministic).

> [!IMPORTANT]
> **Host vs. Ephemeral Guest Shell Boundary:**  
> On the **Shoal control plane**, scripts only invoke typed Kernel primitives (`redfish.request`, `blob.fetch`, `media.compose-iso`, `guest.boot-live`, `guest.exec`, `guest.stream-image`, `guest.put-file`, `console.expect`, `verify.*`) — 100% OS-neutral pure Go, zero host shell execution.  
> Inside **`guest.exec`**, full Linux `sh`, `sgdisk`, `mkfs.*`, and air-gapped `podman` containers *are* available because `guest.exec` runs inside the target server's ephemeral `shoal-live` Linux RAM-disk over SOL!

### 4.2 Formal JSON Schema (`prompts/schemas/script.v1.json`) & Two-Layer Validation

Because **AI agents** are the primary authors of `script.json`, defining an explicit, versioned **JSON Schema (`prompts/schemas/script.v1.json`, Draft 2020-12)** — matching Shoal's existing embedded schema pattern in [`prompts/embed.go`](../../prompts/embed.go) — pays off in two distinct ways:

1. **Layer 1 — Embedded JSON Schema (`shoal script schema` / `GET /v1/agent/scripts/schema`):**
   - Agents (e.g. Gemini CLI) fetch the exact Draft 2020-12 schema in one command before generating a script, and built-in LLM calls (`Ollama` `format` / OpenAI & Gemini `response_format: json_schema`) can use **grammar-constrained decoding** so the model literally cannot emit invalid JSON keys, wrong field types, or invented primitive names.
   - Carries `"schema_version": 1` so future schema evolutions remain cleanly backwards-checkable across `shoal bundle` peers.
2. **Layer 2 — Pure-Go Semantic Validator (`shoal script validate`, enforced on `save` & `bundle import`):**
   - Requires **zero** third-party Go JSON-schema libraries (`json.Decoder.DisallowUnknownFields()` + typed Go validation) and enforces cross-step bare-metal invariants that static JSON Schema alone cannot express:
     - **Primitive & input type check:** Every `step.primitive` exists in `primitives.Catalog()` and supplies required fields.
     - **DAG / variable resolution check:** Every `{{param.X}}` is declared in `params`, and every `{{var.Y}}` is produced by a *prior* step's `register` map (catching typos and forward references before a server ever reboots).
     - **Companion `files/` integrity & traversal guard:** Every `"file": "files/..."` resolves strictly inside `<script_dir>/files/` (rejecting `..` or absolute paths) and records its SHA-256 in `files_sha256`.
     - **Capability & hygiene consistency:** Any script invoking destructive primitives (`guest.stream-image`, storage volume deletes) must declare `"allow_destructive": true` up front, must end with `oob.bmc_hygiene` verification, and must pass `internal/common/redact` secret scanning (allowing `{{secret.*}}` placeholders while rejecting raw passwords/tokens).

Example `script.json`:

```json
{
  "$schema": "shoal://schemas/script.v1.json",
  "schema_version": 1,
  "id": "ubuntu-2404-virtualmedia-sol",
  "version": "1.0.0",
  "title": "Provision Ubuntu 24.04 Cloud Image via VirtualISO + SOL",
  "derived_from_guidance": "ubuntu-2404-virtualmedia-sol",
  "verified_jobs": ["agjob_3226ea4d1c1c3764", "agjob_efcf66c1bb35b95e"],
  "tags": ["os:ubuntu-24.04", "transport:oob_bmc"],
  "capabilities": {
    "allow_disruptive": true,
    "allow_destructive": true
  },
  "params": {
    "hostname":   { "type": "string", "required": true, "pattern": "^[a-z0-9-]+$" },
    "image_src":  { "type": "string", "default": "ubuntu-24.04-cloudimg-amd64.raw.gz" },
    "disk_match": { "type": "string", "default": "smallest", "description": "smallest | largest | /dev/disk-path | model substring" }
  },
  "steps": [
    {
      "id": "fetch-os",
      "title": "Resolve OS image artifact",
      "primitive": "blob.fetch",
      "with": { "source": "{{param.image_src}}" },
      "register": { "os_blob": "$.blob.blob_id" }
    },
    {
      "id": "boot-live",
      "title": "Boot target into shoal-guestd with zero-copy OS overlay",
      "primitive": "guest.boot-live",
      "with": {
        "overlays": [
          { "iso_path": "images/os.raw.gz", "blob_id": "{{var.os_blob}}" },
          { "iso_path": "shoal/seed-cidata.sh", "file": "files/seed-cidata.sh" }
        ],
        "timeout": "3m"
      }
    },
    {
      "id": "select-disk",
      "title": "Select target boot disk inside live Linux",
      "primitive": "guest.exec",
      "with": {
        "command": "sh",
        "args": ["-ceu", "lsblk -dnbo PATH,SIZE,TYPE,MODEL | awk '$3==\"disk\"{print $1}' | head -n1"]
      },
      "register": { "target_disk": "$.response.stdout_trimmed" }
    },
    {
      "id": "stream-os",
      "title": "Stream Ubuntu 24.04 image to target disk",
      "primitive": "guest.stream-image",
      "with": { "source": "/cdrom/images/os.raw.gz", "target": "{{var.target_disk}}" }
    },
    {
      "id": "seed-cidata",
      "title": "Create 32 MiB CIDATA NoCloud partition and mount",
      "primitive": "guest.exec",
      "with": {
        "command": "sh",
        "args": ["/cdrom/shoal/seed-cidata.sh", "{{var.target_disk}}"]
      }
    },
    {
      "id": "write-metadata",
      "title": "Write NoCloud meta-data from companion template",
      "primitive": "guest.put-file",
      "with": { "path": "/mnt/cidata/meta-data", "file": "files/meta-data.tmpl" }
    },
    {
      "id": "write-userdata",
      "title": "Write cloud-config user-data from companion template",
      "primitive": "guest.put-file",
      "with": { "path": "/mnt/cidata/user-data", "file": "files/user-data.yaml.tmpl" }
    },
    {
      "id": "write-netcfg",
      "title": "Write optional:true network-config for fast airgap boot",
      "primitive": "guest.put-file",
      "with": { "path": "/mnt/cidata/network-config", "file": "files/network-config.yaml" }
    },
    {
      "id": "verify-disk",
      "title": "Verify GPT and CIDATA seed before reboot",
      "primitive": "verify.inband",
      "with": {
        "checks": [
          { "kind": "gpt_or_mbr", "path": "{{var.target_disk}}" },
          { "kind": "partlabel_exists", "path": "cidata" },
          { "kind": "file_exists", "path": "/mnt/cidata/user-data" }
        ]
      }
    },
    {
      "id": "unmount-sync",
      "title": "Sync and unmount CIDATA",
      "primitive": "guest.exec",
      "with": { "command": "sh", "args": ["-ceu", "sync && umount /mnt/cidata && sync"] }
    },
    {
      "id": "eject-and-reboot",
      "title": "Eject Virtual Media and clear boot override",
      "primitive": "media.eject",
      "with": {}
    },
    {
      "id": "host-restart",
      "title": "Reset host to boot local OS",
      "primitive": "redfish.power",
      "with": { "reset_type": "ForceRestart" }
    },
    {
      "id": "wait-login",
      "title": "Wait for OS login prompt on SOL",
      "primitive": "console.expect",
      "with": { "patterns": ["{{param.hostname}} login:"], "error_patterns": ["Kernel panic"], "timeout": "3m" }
    },
    {
      "id": "verify-final",
      "title": "Record OOB boot evidence and BMC hygiene receipt",
      "primitive": "verify.all-oob",
      "with": { "sol_pattern": "{{param.hostname}} login:" }
    }
  ],
  "on_error": "cleanup_and_fail"
}
```

### 4.3 Why This Runner Stays Tiny (~400 LOC Pure Go)
- **Zero Turing-complete DSL bloat:** No loops or nested conditionals in the JSON schema — parameters (`{{param.*}}`), secret references (`{{secret.*}}` resolved strictly inside daemon RAM), and step output captures (`{{var.*}}` via simple dot-path extraction) cover 99% of orchestration, while any complex storage filtering happens inside standard Linux `guest.exec` commands or OCI containers.
- **Automatic `PlanLedger` & `eventlog` integration:** When `shoal script run` starts, the Kernel initializes `job.Plan.Tasks` 1:1 from `script.steps[]` and checkpoints each step automatically as it runs.
- **Agent Escalation (`-on-error pause`):** Running `shoal script run ... -on-error pause` parks the job in `awaiting_approval` on any step failure *without* tearing down `shoal-guestd` or Virtual Media — so an operator or AI agent can inspect `shoal events since -job <id>`, fix the surprise hardware condition interactively, update the script/guidance, and finish the job!
- **Built-in Seed Scripts (`//go:embed`) + Hot Reload on Disk:** Core default scripts (`deprovision-wipe`, `inspect-hardware`, `ubuntu-cloud-stream`, `esxi-kickstart-overlay`) can ship embedded in `shoal` while any file written via `shoal script save` to `$SHOAL_DATA_DIR/scripts/` overrides or extends them immediately with **zero Go compilation**.

### 4.4 Easy Distribution Across `shoal serve` Instances (`shoal bundle`)

In real deployments, a team discovers a quirk and authors a verified script in a **staging lab** (`lab/`) or **Site A**, and wants **Site B / Production `shoal serve` instances** (including air-gapped sites) to get both the **Guidance (`quirks/` + `runbooks/`)** and **Scripts (`scripts/<id>/`)** immediately without rebuilding binaries.

#### Chosen Strategy: Canonical `.tar.gz` Bundle + Peer HTTP & Git First, Defer OCI Push/Pull

While wrapping bundles as OCI Registry Artifacts (`helm push`-style) is possible using [`internal/common/ocipull`](../../internal/common/ocipull/ocipull.go), requiring an OCI registry just to move 10–50 KB of JSON + Markdown adds heavy infrastructure overhead where no registry exists, and OCI *push* carries significant cross-vendor friction (ECR/Harbor repository pre-creation APIs, S3 presigned `PUT` redirect header stripping, and OCI 1.0 vs. 1.1 `mediaType` rejections on older Nexus/`registry:2` servers).

Instead, **one canonical `.tar.gz` bundle format** (`manifest.json` + `scripts/<id>/{script.json,files/*}` + `knowledge/{quirks,runbooks}/*.md`) gives zero-infrastructure distribution today while keeping OCI trivial to layer on later if needed:

| Priority | Channel | CLI / API Surface | Extra Infra | Why & When to Use |
|---|---|---|---|---|
| **1. Primary (Build Now)** | **Peer HTTP Sync, File & URL Import/Export** | `shoal bundle export [-tags ...] -out pack.tar.gz`<br>`shoal bundle import [-file pack.tar.gz \| -url https://...]`<br>`shoal bundle sync -from https://lab-shoal:8088 [-tags ...]`<br>`shoal bundle list \| remove <bundle_id>` | **None** (`shoal serve` *is* already an HTTP server with `SHOAL_API_TOKEN` auth) | Covers laptop ↔ lab ↔ prod directly over HTTP (`/v1/agent/bundles*`), static hosting on S3 presigned URLs / GitHub Releases, and offline air-gap transfer via `scp`/USB (~120 LOC stdlib `archive/tar` + `gzip` + `net/http`). |
| **2. Primary (Free by Layout)** | **Git-Native Local Layer** | `git pull` / PR workflow on `$SHOAL_DATA_DIR/{knowledge,scripts}` | Optional Git repo | Zero code cost: local writable `knowledge/*.md` and `scripts/<id>/{script.json,files/*}` stay deterministic plain-text files on disk for teams using GitOps. |
| **3. Deferred / Optional** | **OCI Registry Push / Pull** | `shoal bundle push <registry>/<repo>:<tag>`<br>`shoal bundle pull <registry>/<repo>:<tag>` | Existing Harbor / Nexus / Artifactory / GHCR | **Defer until needed:** Only warranted for enterprises that mandate Nexus/Harbor as the sole artifact promotion gate into air-gapped prod. Because an OCI artifact simply wraps the exact same `.tar.gz` in a ~15-line manifest, deferring it costs zero rework later. |

#### Unextracted Storage & 3-Layer In-Memory Overlay (`$SHOAL_DATA_DIR/bundles/`)

Imported bundles are **never extracted onto the host filesystem**. Because bundles contain only small text entries (`script.json`, `files/*` templates, and `.md` guidance — typically 10–100 KB total) and `VirtualISO` / `guest.put-file` already consume rendered `[]byte` payloads from RAM, `shoal serve` stores imported archives **unextracted and immutable** under `$SHOAL_DATA_DIR/bundles/` and indexes them into memory behind a 3-layer overlay:

```text
$SHOAL_DATA_DIR/
├── bundles/                                # Layer 1 (Read-Only): Unextracted *.tar.gz archives (indexed in RAM)
│   └── dell-gen16-pack@1.2.0.tar.gz        #   Byte-for-byte immutable; atomic rename() install & 1-file rm rollback
├── scripts/                                # Layer 2 (Writable Top Layer): Local `shoal script save`
└── knowledge/                              # Layer 2 (Writable Top Layer): Local `shoal guidance save`
    └── .feedback.json                      #   Local feedback sidecar (verified_count / outdated) over Layer 0 & 1
```
*(With `Layer 0` being `//go:embed` built-in seed scripts inside the `shoal` binary.)*

#### Bundle Manifest Schema (`prompts/schemas/bundle_manifest.v1.json`) & Versioning

Every `.tar.gz` bundle carries a root `manifest.json` tracking **three distinct version fields** (bundle SemVer, wire/binary compatibility, and per-entry SemVer):

```json
{
  "$schema": "shoal://schemas/bundle_manifest.v1.json",
  "schema_version": 1,
  "id": "dell-gen16-pack",
  "version": "1.2.0",
  "shoal_min_version": "0.8.0",
  "exported_at": "2026-11-28T23:30:00Z",
  "description": "Dell 16G iDRAC9 quirks and Ubuntu 24.04 / ESX 9 scripts",
  "entries": [
    {
      "kind": "script",
      "id": "ubuntu-2404-virtualmedia-sol",
      "version": "1.1.0",
      "path": "scripts/ubuntu-2404-virtualmedia-sol/script.json",
      "sha256": "8f24717bd906474ad4ceb15596d1acb860d3ad6602fc1569bcdcc891a0dcb6dd"
    },
    {
      "kind": "quirk",
      "id": "dell-r750-vcd-boot",
      "version": "1.0.0",
      "path": "knowledge/quirks/dell-r750-vcd-boot.md",
      "sha256": "2da411f2ae98c309b7062ef90ac525d946e01e41c7cd92c8afb5cfefe82351b3"
    }
  ]
}
```

- **Bundle SemVer (`id` + `version`, e.g. `dell-gen16-pack@1.2.0`):** Stored as `bundles/<id>@<version>.tar.gz`. Importing a newer version of the same bundle `id` automatically supersedes prior versions of that `id` in the RAM index (while optionally retaining `1.1.0` on disk for instant `shoal bundle remove dell-gen16-pack@1.2.0` rollback). Ad-hoc `shoal bundle export` / `sync` defaults to `local-sync@0.1.0+<YYYYMMDDHHMMSS>` when `-id` / `-version` are omitted.
- **Compatibility Gate (`schema_version` + `shoal_min_version`):** Verified upfront during `import` / `sync` so an older `shoal serve` rejects incompatible schemas or newer primitives cleanly before installing.
- **Deterministic Lookup & Cross-Bundle Precedence:**
  1. **Layer 2 (local writable)** overrides Layer 1 and Layer 0 for unpinned lookups.
  2. **Within Layer 1 (`bundles/*.tar.gz`):** If two *different* bundles define the same script/quirk `id`, highest `entries[].version` SemVer wins (breaking ties by `exported_at`, then lexical `bundle.id`); callers can also pin an exact version (`shoal script run -script ubuntu-2404-virtualmedia-sol@1.0.0`).
  3. **Layer 0 (`//go:embed` built-ins)** acts as fallback when neither Layer 2 nor Layer 1 defines the entry.
- **Atomic Install, Provenance & Immutability:** `shoal bundle import` / `sync` validates the entire `.tar.gz` in memory (`bundle_manifest.v1.json` + `script.v1.json` + semantic validator + `internal/common/redact` secret scan + per-entry `sha256`) and commits via a single atomic `os.Rename` into `bundles/`. `shoal bundle list` (`GET /v1/agent/bundles`) reports `(id, version, archive_sha256, entry_count)` across instances, while local `guidance save` / `script save` (Layer 2) and `knowledge/.feedback.json` never mutate imported `.tar.gz` files.

---

## 5. Proposed Implementation Milestones

### Milestone A — Kernel Consolidation, Resilience & Observability (Single Foundation)
1. Add `DeviceIdentity` fleet resting states (`enroll`, `manageable`, `available`, `active`, `rescue`, `failed`) + `maintenance_mode` safety gate in `Kernel.StartJob`, wire `observe/poll` edge events into `eventlog`, and add `blobstore` LRU/free-space/SSRF guards + `org.shoal.action.*` OCI label surfacing on `blob.pull-oci`.
2. Add startup orphan `AgentJob` lease recovery (`redfish_task_uri` re-attach + `flash_lock` guard), `cleanup_pending` background sweeper, `Idempotency-Key`, and graceful `SIGTERM` HTTP `Range` stream drain.
3. Point `/ui/*` Web UI and pure-Go OTLP/HTTP tracing + local trace ring (`GET /v1/agent/jobs/{id}/trace`) at `Kernel`, and retire `internal/deploy/job`'s duplicate stage runner.

### Milestone B — Portable Script Store (`shoal script`) & Target-OS Seed Packs
1. Add embedded `prompts/schemas/script.v1.json` + `internal/primitives/script` (`script.json` + `files/` loader, two-layer schema + semantic DAG/capability validator, `{{param.*}}` / `{{var.*}}` / `{{secret.*}}` interpolation, pure-Go step runner on `Kernel`, and `-on-error pause` agent handoff).
2. Expose `shoal script {schema,list,show,validate,save,run,delete}` and `/v1/agent/scripts*`.
3. Ship `Layer 0` (`//go:embed`) baseline scripts ([os-provisioning-recipes.md](./os-provisioning-recipes.md): `inspect-hardware`, `deprovision-wipe`, `deploy-ubuntu-cloud`, `deploy-esx`, `deploy-windows-cloudbase`, `deploy-flatcar`) overridden cleanly by local `Layer 2` (`$SHOAL_DATA_DIR/scripts/`).

### Milestone C — Unextracted Bundle Overlay (`shoal bundle`) + Enriched Onboarding *(OCI Deferred)*
1. Add embedded `prompts/schemas/bundle_manifest.v1.json`, canonical `.tar.gz` bundle packager, SemVer-ordered in-memory `Layer 1` (`$SHOAL_DATA_DIR/bundles/<id>@<version>.tar.gz`) overlay index, `.feedback.json` sidecar, and `shoal bundle {list,export,import,sync,remove}` (`GET/POST/DELETE /v1/agent/bundles*`, plus `-file` and `-url` HTTP/S3 presigned URL support) with mandatory secret-scrubbing verification *(leaving OCI `push`/`pull` deferred as a future optional transport over the same `.tar.gz`)*.
2. Enrich `guest.ready` / hardware discovery fingerprinting with storage & NIC PCI tags so `shoal guidance match` and `shoal script list -match-job <id>` auto-recommend both guidance and scripts for newly discovered hardware.
