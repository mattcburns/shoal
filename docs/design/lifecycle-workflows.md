# Design: Lifecycle State Machine, Unified Workflows & Self-Describing Primitives

**Status:** Reviewed — Decisions Locked  
**Related:** [virtual-iso-overlay.md](./virtual-iso-overlay.md) (Provisioning Engines: Engine 1 Overlay, Engine 2 Live-Image Streaming, Option 3 Pass-Through)  
**Scope:** Defining Shoal's imperative bare-metal lifecycle state machine (OpenStack Ironic-inspired, kept intentionally simple), unified workflow model (built-in and customer-supplied workflows sharing the exact same schema and runner), self-describing primitives + OCI container actions (IPA/Tinkerbell-inspired without Python plugins or guest networks), multi-boot execution, and reliable SOL `DATA` framing.

---

## 1. Design Philosophy & Core Split

Shoal's core is deliberately split into **three clean layers**:

1. **The State Machine & Guardrails (Compiled into Shoal):**
   - Imperative transitions (`manage`, `inspect`, `clean`, `deploy`, `deprovision`, `maintain`, `rescue`, `unrescue`, `cancel`) with exclusive per-device locks, destructive/disruptive gates, orthogonal `maintenance_mode`, and mandatory `CleanupMediaAndBoot`.
2. **Self-Describing Core Primitives (Compiled into Shoal & `shoal-agent`):**
   - **4 Stage Engines:** `redfish`, `live_agent`, `iso_overlay`, `static_iso`
   - **7 `shoal-agent` Builtins:** `select_disk`, `wipe`, `image_write`, `config_drive`, `ignition`, `inspect`, `rescue` *(plus `simulate`)*
   - Every primitive registers a typed parameter schema discoverable via `GET /v1/primitives` and `shoal primitives list|describe`.
3. **Unified Workflows & OCI Container Actions (Data, Not Hardcoded Go):**
   - **Built-in workflows** (`inspect-redfish`, `inspect-deep`, `clean-default`, `deploy-esxi`, `deploy-esx`, `deploy-windows-cloudbase`, `deploy-ubuntu-cloud`, `deploy-flatcar`, `deprovision-default`, `rescue-default`) are **embedded JSON/YAML definitions (`//go:embed`)** inside the single static `shoal` binary.
   - **Customer workflows** live in `SHOAL_WORKFLOW_DIR` using the **exact same schema** — customers can inspect built-ins (`shoal workflow show deploy-esx`), override defaults by name, compose multi-stage/multi-boot workflows, or submit ad-hoc inline workflows.
   - **Dynamic hardware extensions** (RAID CLIs, NIC firmware, BIOS tools, burn-in) are **OCI container images** (any language/vendor binary), pulled on the Shoal host by `ocipull` and delivered offline inside the per-job `VirtualISO`.

### The BMC-Only Constraint
Unlike OpenStack Ironic IPA (HTTP polling on a provisioning VLAN) or Tinkerbell (`tink-worker` gRPC), **Shoal has zero guest data network during bare-metal operations**:
- **Downlink (Shoal → Host):** Single-CD Redfish Virtual Media (`VirtualISO` built zero-copy in RAM).
- **Uplink (Host → Shoal):** Serial-over-LAN (`SOL`) carrying structured `SHOAL|1|...` protocol frames (plus bidirectional `SHOAL_ACK`/`SHOAL_NACK` for reliable inspection data).

---

## 2. Device Lifecycle State Machine

### 2.1 States (5 Stable + 4 Transitional + 1 Failure State)

| Category | State | Meaning | Eligible for Deploy? |
|---|---|---|---|
| **Stable** | `enroll` | Device identity & BMC credentials exist; BMC/hardware not yet verified. | No |
| **Stable** | `manageable` | BMC verified; safe staging area for inspection, cleaning, maintenance, or post-failure recovery. | No |
| **Stable** | `available` | Wiped, verified, powered off (or idle), ready in the provisioning pool. | **Yes** |
| **Stable** | `active` | Running a provisioned workload OS (ESXi 8, ESX 9, Cloudbase Windows, Ubuntu 22.04+, Flatcar). | No |
| **Stable** | `rescue` | Booted into Shoal live image with interactive shell held open over SOL for debugging. | No |
| **Transitional** | `inspecting` | Gathering hardware inventory (fast OOB Redfish by default, or `deep: true` live image). | Locked (Job) |
| **Transitional** | `cleaning` | Running wipe / RAID reset / BIOS reset / deprovision workflow via live image. | Locked (Job) |
| **Transitional** | `deploying` | Running Engine 1, Engine 2, or Option 3 (optionally preceded by a `live_agent` prep stage). | Locked (Job) |
| **Transitional** | `maintaining` | Running an imperative maintenance workflow (containers and/or firmware ISO like SPP/SUU). | Locked (Job) |
| **Error** | `failed` | Last transitional job failed or was canceled. Records `failed_from_state` and `last_error`; requires explicit `manage` or `retry` before re-entering the pool. | No |

> **Model Split (`DeviceState` vs. `JobState` in `internal/common/models`):**
> To avoid conflating device lifecycle with individual job outcomes, `DeviceIdentity.LifecycleState` uses the 10 `DeviceState` values above, while `Job.State` uses a dedicated `JobState` enum (`pending`, `running`, `succeeded`, `failed`, `canceled`).
>
> **Orthogonal `maintenance_mode` Flag (Borrowed from Ironic):**
> `maintenance_mode: bool` (with `maintenance_reason: string`) is independent of `DeviceState`:
> - Prevents automated `deploy` / `deprovision` while allowing `inspect`, `maintain`, and `rescue`.
> - Lets an `active` node be held for maintenance without erasing its `active` state.

### 2.2 State Transition Diagram

```mermaid
stateDiagram-v2
    [*] --> enroll : discover / add device

    enroll --> inspecting : inspect
    enroll --> manageable : manage (verify BMC)

    manageable --> inspecting : inspect
    inspecting --> manageable : DONE

    manageable --> cleaning : clean (prepare for pool)
    cleaning --> available : DONE (power off)

    available --> manageable : manage (pull from pool)
    available --> deploying : deploy
    deploying --> active : DONE (eject media + boot disk)

    active --> cleaning : deprovision (requires approve_destruct)

    manageable --> maintaining : maintain
    available --> maintaining : maintain
    active --> maintaining : maintain (requires maintenance_mode or allow_disruptive)
    maintaining --> manageable : DONE (from manageable)
    maintaining --> available : DONE (from available)
    maintaining --> active : DONE (from active)

    manageable --> rescue : rescue (RESCUE_READY)
    active --> rescue : rescue (requires maintenance_mode or allow_disruptive)
    rescue --> manageable : unrescue (from manageable)
    rescue --> active : unrescue (from active)

    inspecting --> failed : error / stall / cancel
    cleaning --> failed : error / stall / cancel
    deploying --> failed : error / stall / cancel
    maintaining --> failed : error / stall / cancel

    failed --> manageable : manage (acknowledge & recover)
    failed --> inspecting : retry (if failed_from=inspecting)
    failed --> cleaning : retry (if failed_from=cleaning)
    failed --> deploying : retry (if failed_from=deploying)
    failed --> maintaining : retry (if failed_from=maintaining)
```

### 2.3 Transition Rules & Safety Guarantees
1. **Single-writer + per-device lease:** Only `Orchestrator` mutates lifecycle state. Entering any transitional state acquires an exclusive in-process + durable job lock; concurrent verbs on the same device return `409 Conflict`.
2. **Mandatory BMC cleanup on every exit:** Every transitional state and `unrescue` runs `CleanupMediaAndBoot` (eject Redfish Virtual Media, clear one-time boot override, unregister `/iso/jobs/<id>.iso`) on both success and failure/cancel.
3. **Destructive & disruptive gates:**
   - `deprovision` (`active → cleaning → available`) requires `approve_destruct: true`.
   - `maintain` or `rescue` on an `active` host requires `device.maintenance_mode == true` or `allow_disruptive: true`.
4. **No silent auto-re-entry into `available`:** Failed `deploy`/`clean` always lands in `failed` — never back in `available` — until explicitly recovered via `manage` or `retry`.

---

## 3. Unified Workflow Model & Multi-Boot Execution

### 3.1 One Schema for Built-In & Customer Workflows
`Orchestrator` executes **one generic Workflow Runner**. Every workflow (whether embedded via `//go:embed` or loaded from `SHOAL_WORKFLOW_DIR`, with `SHOAL_WORKFLOW_DIR` overriding built-ins by name) declares:
- State-machine contract (`action`, `from_states`, `transitional_state`, `to_state`, `destructive`)
- Typed `inputs` (per-host values like `base_iso`, `kickstart`, `disk_image`, `config_drive`, `ignition`, or custom variables)
- Ordered `stages[]`, each targeting one of the 4 stage engine primitives (`redfish`, `live_agent`, `iso_overlay`, `static_iso`)

#### Example: Multi-Stage ESX 9 Workflow (RAID Prep + Zero-Copy Overlay)
```json
{
  "name": "deploy-esx9-hpe-raid1",
  "description": "Configure RAID-1 boot mirror via ssacli, wipe, then install ESX 9 via zero-copy Kickstart overlay.",
  "action": "deploy",
  "from_states": ["available"],
  "transitional_state": "deploying",
  "to_state": "active",
  "inputs": [
    { "name": "base_iso", "type": "string", "required": true, "description": "ESX 9 ISO filename in SHOAL_ISO_DIR" },
    { "name": "kickstart", "type": "string", "required": true, "secret": true, "description": "Rendered KS.CFG content (RAM-only)" }
  ],
  "stages": [
    {
      "name": "raid-prep",
      "engine": "live_agent",
      "steps": [
        { "name": "raid1", "phase": "RAID_CONFIG", "image": "registry.local/shoal/ssacli:1.0", "args": ["--raid1-boot"], "settle_after": true },
        { "name": "pick-disk", "phase": "DISK_SELECT", "builtin": "select_disk", "selector": { "policy": "smallest", "model_glob": "*LOGICAL VOLUME*" } },
        { "name": "wipe", "phase": "DISK_PREP", "builtin": "wipe", "target": "${TARGET_DISK}", "wipe_level": "discard" }
      ]
    },
    {
      "name": "install-esx9",
      "engine": "iso_overlay",
      "base_iso": "{{.base_iso}}",
      "preset": "esx",
      "inject_sol_marker": true,
      "kickstart": "{{.kickstart}}"
    }
  ]
}
```

### 3.2 Multi-Boot Workflows & Unified Agent Markers
`shoal-agent` stays completely decoupled from workflow action names — it only emits three control phases inside the existing 7-field `SHOAL|1|<seq>|<ts>|<phase>|<pct>|<state>|<detail>` grammar (`internal/observe/sol/parse.go`):
- **`DONE`** (`SHOAL|1|<seq>|<ts>|DONE|100|OK|<detail>`): Current stage's `plan.json` succeeded. If `stageIdx < len(stages)-1`, `Orchestrator` advances to `stages[stageIdx+1]`; if final stage, `Orchestrator` transitions the device to `to_state`.
- **`REBOOT_REQUIRED`** (`SHOAL|1|<seq>|<ts>|REBOOT_REQUIRED|-|OK|<next_step_idx>|<reset_type>`): Intra-stage reboot requested by a step with `"reboot_after": true` (`reset_type`: `"ForceRestart"` default or `"PowerCycle"`). `Orchestrator` updates `plan.json` **in RAM** on `/iso/jobs/<id>.iso` with `"start_at": <next_step_idx>` (carrying forward `vars.json`), triggers the Redfish reset, and resumes at step `N+1` on the next boot.
- **`RESCUE_READY`** (`SHOAL|1|<seq>|<ts>|RESCUE_READY|100|OK|rescue shell ready`): Emitted by the `rescue` builtin; `/sbin/shoal-live-init` spawns an interactive shell on `/dev/ttyS0` instead of running `poweroff -f`.

---

## 4. Primitives, Parameter Discovery & OCI Container Actions

Instead of Ironic's Python `stevedore` plugins (which require Python venvs and don't fit a single static CGO-free Go binary), Shoal combines a **built-in schema registry** with **language-agnostic OCI container actions**.

### 4.1 Self-Describing Core Primitives
Every stage engine (`redfish`, `live_agent`, `iso_overlay`, `static_iso`) and `shoal-agent` builtin (`select_disk`, `wipe`, `image_write`, `config_drive`, `ignition`, `inspect`, `rescue`, `simulate`) registers a typed `PrimitiveSpec` (name, description, parameters with types/defaults/enums/required flags, and emitted `vars.json` outputs):
- **`GET /v1/primitives`** and **`GET /v1/primitives/{name}`**
- **`shoal primitives list`** and **`shoal primitives describe <name>`**
- Used for **pre-boot workflow validation** (rejecting bad parameters before touching the BMC), Web UI forms, and auto-generated reference docs.

### 4.2 Dynamic / Third-Party Extensions — OCI Container Actions
Anyone can write a custom step in **any language** (Go, Bash, Python, vendor CLI like `perccli`, `ssacli`, `storcli`, `mlxconfig`) and ship it as an OCI image:
- **Offline delivery:** `ocipull` caches the image under `~/.shoal/oci-cache/` on the Shoal server and attaches it zero-copy into the per-job `VirtualISO` at `/oci/<hash>.tar`.
- **Hardware contract (`profile: "hardware"`):** `--privileged --pid=host --net=host --ipc=host` with `/dev`, `/sys`, `/run/udev`, `/lib/modules:ro`, and `/shoal/work` mounted (`SHOAL_VAR_*` inputs + `/shoal/work/vars.json` outputs).
- **Parameter discovery (two complementary options):**
  1. **Self-describing OCI Labels:** Optional `Dockerfile` labels (`org.shoal.action.description`, `org.shoal.action.params` JSON schema, `org.shoal.action.outputs`) — `ocipull` already fetches the OCI image config JSON, so `shoal actions inspect <image>` and the UI discover inputs/outputs **without running the container**.
  2. **Action Wrappers (`SHOAL_WORKFLOW_DIR/actions/*.json`):** Optional thin JSON wrappers around off-the-shelf vendor images that map typed parameters (`raid_level`, `min_disks`) to container `env`/`args`.

### 4.3 Out-of-Band (Server-Side) Redfish
Out-of-band BMC control stays cleanly inside `internal/common/redfish/` using standard DMTF Redfish + small vendor adapters (`VendorDell`, `VendorHPE`, `VendorSupermicro`). The `redfish` stage primitive handles fast OOB `inspect` (default, zero reboot), power actions, and future OOB storage/BIOS helpers without server-side plugin fragility.

---

## 5. Honest Trade-Offs & Reliable SOL `DATA` Protocol

1. **Boot-Time Container Binding:** All container `.tar`s for a job must be declared when starting the workflow so `VirtualISO` includes them at boot time. For `rescue` mode, common diagnostic tools (`nvme-cli`, `smartctl`, `sgdisk`, `ethtool`, `ipmitool`) are baked into the base live-image rootfs.
2. **SOL Bandwidth & Reliability for Deep Inspection (`deep: true`):**
   - Serial-over-LAN at 115200 baud (~11 KB/s) can wrap lines at 80–120 columns, overflow small BMC UART FIFOs, or interleave kernel `printk` noise.
   - **Mitigation (Reliable SOL `DATA` Framing Protocol):**
     1. **Fast OOB Redfish by default:** Standard `inspect` uses HTTPS Redfish (zero reboot, zero SOL data transfer).
     2. **Compact gzipped JSON for `deep: true`:** `shoal-agent inspect` emits a concise JSON summary (block devices, WWNs, NIC MACs/PCI IDs, RAID volumes) compressed with `gzip` (~2–6 KB) and base64-encoded.
     3. **Quiet `printk` + short, paced, CRC-checked lines:** `shoal-agent` lowers `/proc/sys/kernel/printk` to `1` during transfer and sends **≤64-char base64 lines** paced at ~15 ms/line (~1.5s for 4 KB):
        ```text
        SHOAL|1|<seq>|<ts>|DATA|-|OK|<xfer_id>|<idx>/<total>|<crc32hex>|<base64-chunk>
        SHOAL|1|<seq>|<ts>|DATA_END|-|OK|<xfer_id>|<total>|<sha256hex>
        ```
     4. **Selective retransmit (`SHOAL_ACK` / `SHOAL_NACK`) over full-duplex SOL:** Promote `redfish.SOLStream` to `io.ReadWriteCloser` and expose an optional `Write([]byte) (int, error)` capability on `sol.Transport` (`RedfishTransport` & `TCPTransport`). Shoal verifies every chunk's CRC32 and the final reassembled SHA-256. Missing/corrupted chunks trigger `SHOAL_NACK|<xfer_id>|3,17\n` so `shoal-agent` resends *only* those chunks (up to 5 retries). On verified SHA-256 match, Shoal sends `SHOAL_ACK|<xfer_id>|OK\n`, and only then does `shoal-agent` emit `DONE` and exit `0` (preventing `shoal-live-init` from powering off mid-retransmit). *(If no ACK/NACK arrives within 5s on a one-way SOL stream, `shoal-agent` performs one paced full resend before emitting `DONE`.)*
3. **Two-Stage Reboots for Engine 1 + Hardware Prep:** Engine 2 (Windows/Ubuntu/Flatcar) runs RAID + wipe + OS install in one boot; Engine 1 (ESXi 8 / ESX 9) uses a 2-stage workflow (`live_agent` prep → `iso_overlay`) automatically handled inside one `deploying` job.

---

## 6. Proposed API Surface

| Endpoint | Purpose |
|---|---|
| `GET /v1/primitives` / `GET /v1/primitives/{name}` | Discover built-in stage engines and `shoal-agent` builtins + typed parameter schemas |
| `GET /v1/workflows` / `GET /v1/workflows/{name}` | List & inspect embedded built-in + `SHOAL_WORKFLOW_DIR` customer workflows |
| `POST /v1/devices/{id}/actions/manage` | `enroll`/`available`/`failed` → `manageable` (verify BMC / pull from pool / ack failure) |
| `POST /v1/devices/{id}/actions/inspect` | `enroll`/`manageable` → `inspecting` → `manageable` (OOB Redfish default, or `deep: true`) |
| `POST /v1/devices/{id}/actions/clean` | `manageable` → `cleaning` → `available` (default or custom clean workflow) |
| `POST /v1/devices/{id}/actions/deploy` | `available` → `deploying` → `active` (named workflow + `inputs`, or inline stages) |
| `POST /v1/devices/{id}/actions/deprovision` | `active` → `cleaning` → `available` (`approve_destruct: true`, power off) |
| `POST /v1/devices/{id}/actions/maintain` | `manageable`/`available`/`active` → `maintaining` → *prior* (requires `maintenance_mode` or `allow_disruptive` when `active`) |
| `POST /v1/devices/{id}/actions/rescue` | `manageable`/`active` → `rescue` (boot live image and hold interactive SOL shell) |
| `POST /v1/devices/{id}/actions/unrescue` | `rescue` → *prior* (eject media and restore prior state) |
| `PUT /v1/devices/{id}/maintenance` | Set/clear orthogonal `maintenance_mode: true/false` + `maintenance_reason` |
| `POST /v1/jobs/{id}/cancel` | Abort active job and run mandatory BMC cleanup (`→ failed`) |

---

## 7. Locked Design Decisions

1. **State naming:** Ironic-style resting states (`enroll` → `manageable` → `available` → `active`, plus `rescue` and `failed`) with orthogonal `maintenance_mode` flag.
2. **`inspect` default:** Fast out-of-band Redfish-only by default (zero reboot); `"deep": true` opts into booting Shoal's live image.
3. **`rescue` mode:** Included in v1 (`rescue` / `unrescue` holding interactive SOL shell on Shoal's live image).
4. **Unified workflows (replaces legacy `ProvisioningProfile`):** Built-in workflows (`//go:embed`) and customer workflows (`SHOAL_WORKFLOW_DIR`, override-by-name) share the exact same schema and `Orchestrator` runner. Legacy `/v1/profiles` / `SHOAL_PROFILE_DIR` deploy wiring is retired (AI profile generation can instead output draft `Workflow` JSON when revisited).
5. **Primitives & dynamic actions:** Self-describing core primitives (`GET /v1/primitives`) + OCI container actions (self-describing via OCI labels or `actions/*.json` wrappers) instead of Python plugins.
6. **Multi-boot support:** Both multi-stage (different media) and intra-stage `reboot_after: true` (`REBOOT_REQUIRED` → in-RAM `plan.json` `start_at` resume).
7. **Deep inspect SOL uplink:** Chunked gzip+base64 `SHOAL|1|...|DATA` frames with `printk` quieting, ≤64-char paced lines, per-chunk CRC32, whole-payload SHA-256, and bidirectional `SHOAL_ACK` / `SHOAL_NACK` selective retransmit (with 1× unidirectional fallback resend).

---

## 8. Implementation Documentation Requirement

When implementing this design, **comprehensive operator & developer documentation is a required deliverable** (not an afterthought), including:
- **Primitives Reference (`docs/primitives.md`):** Complete reference for all 4 stage engines and all `shoal-agent` builtins, with every parameter's type, default, behavior, and copy-pasteable JSON examples.
- **Workflows Guide (`docs/workflows.md`):** Full walkthrough of the state machine, overriding built-in workflows in `SHOAL_WORKFLOW_DIR`, writing custom multi-stage and `reboot_after` multi-boot workflows, and end-to-end runnable examples for all 5 target OSes (**ESXi 8**, **ESX 9**, **Cloudbase Windows**, **Ubuntu 22.04+**, **Flatcar**) plus `inspect`, `clean`, `maintain`, `rescue`, and `deprovision`.
- **Authoring OCI Container Actions (`docs/custom-actions.md`):** Step-by-step guide with example `Dockerfile`s (e.g. `perccli`/`ssacli`/`mlxconfig`), `org.shoal.action.*` OCI labels, `actions/*.json` wrappers, and `/shoal/work/vars.json` handoff examples.
- **SOL Protocol Specification (`docs/sol-protocol.md`):** Canonical wire syntax and parser validation rules for `SHOAL|1|...` markers, `DATA`/`REBOOT_REQUIRED`/`RESCUE_READY` frames, `SHOAL_ACK`/`SHOAL_NACK`, and OS installer snippets.
- **Updated API & CLI Reference (`docs/api.md`):** Full request/response examples for `/v1/primitives`, `/v1/workflows`, and `/v1/devices/{id}/actions/*`.
