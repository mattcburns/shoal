# Design: Imperative Firmware Updates & Hardware/BMC Configuration

**Status:** Approved — Aligned with Architecture Suite  
**Related:** [lifecycle-workflows.md](./lifecycle-workflows.md), [virtual-iso-overlay.md](./virtual-iso-overlay.md), [artifact-delivery.md](./artifact-delivery.md), [resilience-and-failure-modes.md](./resilience-and-failure-modes.md)  
**Scope:** Defining Shoal's **imperative** out-of-band (Redfish) and in-band (containerized `live_agent` + `static_iso`) firmware update and hardware/BMC configuration primitives, plus the read-only Redfish inventory query surface for external monitoring and compliance systems.

---

## 1. Design Philosophy

- **Strictly Imperative (No Baseline/Compliance Engine Inside Shoal):** Shoal does **not** track desired firmware matrices, compliance drift, or hardware profiles. External systems (or operators) query Shoal's read-only inventory endpoints, decide what needs updating, and invoke an imperative `maintain` (or `deploy` prep) workflow.
- **Zero New Engines:** Everything runs on the exact same **4 stage engines** defined in [lifecycle-workflows.md](./lifecycle-workflows.md) (`redfish`, `live_agent`, `static_iso`) under the existing state machine (`maintaining`, `cleaning`, or `deploying` Stage-1 prep).
- **Out-of-Band First When Supported, In-Band When Needed:**
  - Use **OOB Redfish (`redfish` stage)** whenever the BMC supports it — faster, no Linux live boot, and **BMC-only firmware updates don't even reboot the host OS**.
  - Use **In-Band Containers (`live_agent` stage)** for everything Redfish can't touch (Mellanox/Intel NICs, NVMe drives, HBA/RAID vendor CLIs, unlicensed Supermicro BMCs, complex BIOS/PCIe tuning) — supporting **both** firmware baked into OCI images and **zero-copy `/cdrom/payloads/`** files mounted directly from `SHOAL_ISO_DIR`.
  - Use **Vendor Firmware ISOs (`static_iso` stage)** for all-in-one offline bundles like **HPE SPP** or **Dell SUU / PSBI**.

---

## 2. Read-Only Hardware & Firmware Query Surface (Observe)

Shoal already polls `UpdateService/FirmwareInventory` (`/v1/devices/{id}/firmware`) as part of Observe. We extend that same read-only Redfish query + local cache layer so external systems and monitoring can inspect live hardware state on demand (`POST /v1/devices/{id}/poll`) or via cached snapshots:

| Endpoint | Redfish Source | What It Returns |
|---|---|---|
| `GET /v1/devices/{id}/firmware` *(exists)* | `UpdateService/FirmwareInventory` | Component ID, name, version, updateable flag, release date |
| `GET /v1/devices/{id}/bios` *(new)* | `Systems/{id}/Bios` + `Bios/Settings` | Current BIOS attributes and pending (next-reboot) attributes |
| `GET /v1/devices/{id}/storage` *(new)* | `Systems/{id}/Storage` | Controllers, physical drives (model, serial, size, media type, health), RAID volumes |
| `GET /v1/devices/{id}/network` *(new)* | `Systems/{id}/NetworkInterfaces` + `EthernetInterfaces` | Ports, MACs, link status, firmware versions (when exposed by BMC) |
| `GET /v1/devices/{id}/bmc` *(new)* | `Managers/{id}` + `NetworkProtocol` | BMC vendor/model, firmware version, NTP/syslog/SSH/SOL status |

*(For deeper in-band hardware facts like NVMe smart health, exact PCIe IDs, or RAID controller internals not exposed via Redfish, callers use `POST /v1/devices/{id}/actions/inspect` with `"deep": true` from [lifecycle-workflows.md](./lifecycle-workflows.md).)*

---

## 3. Out-of-Band Primitives (`redfish` Stage)

All OOB operations run inside the `redfish` stage engine with **no Virtual Media boot** required.

### 3.1 `redfish_firmware_update` (OOB Firmware Flash)
Updates BMC, BIOS, or BMC-managed component firmware via Redfish `UpdateService`:
1. **Payload delivery (`file` accepts an `ArtifactRef` per [artifact-delivery.md](./artifact-delivery.md)):**
   - **Pull (`SimpleUpdate`):** Shoal resolves `file` from `SHOAL_ISO_DIR` (`/iso/firmware/<file>`) or `ArtifactCache` (`/iso/cache/<key>/<filename>`, served read-only by `internal/api/iso_server.go`) and POSTs `{"ImageURI": "http://<shoal>/iso/...", "TransferProtocol": "HTTP"}` to `UpdateService/Actions/UpdateService.SimpleUpdate`.
   - **Push (`HttpPushUri` / `MultipartHttpPushUri`):** Fallback when a BMC prefers HTTP upload over `SimpleUpdate` (streams directly from disk via `os.Open`, zero full-file RAM buffering).
2. **Task & Reboot Handling:**
   - Polls the returned Redfish `Task` (`/redfish/v1/TaskService/Tasks/{id}`) until `Completed` / `Exception`.
   - **`apply_policy`:**
     - `"immediate"`: Applies now (e.g. BMC-only firmware update).
     - `"on_reset"`: Stages update and optionally triggers host `reset_type: "ForceRestart" | "PowerCycle"` to apply BIOS/controller firmware.
   - **BMC Self-Reset Tolerance (`bmc_reconnect_timeout`, default `10m`):** Flashing iLO / iDRAC / BMC firmware reboots the BMC itself for 2–5 minutes (returning connection refused / TLS reset / HTTP 502–503). Shoal treats transient BMC unreachability during a `bmc_reboot_expected: true` update as normal, polls `/redfish/v1/` until the BMC returns, and re-queries `FirmwareInventory` to confirm the update completed.
3. **Non-Disruptive Flag for `active` Hosts:**
   - A `redfish_firmware_update` targeting only the BMC (`disruptive: false`) can run on an `active` host **without** requiring `maintenance_mode` or rebooting the guest OS. Host-rebooting updates (BIOS, RAID, NIC) default to `disruptive: true`.

### 3.2 `redfish_bios_set` (OOB BIOS Attribute Patch)
Imperatively applies a key/value map of BIOS attributes:
```json
{
  "name": "configure-bios",
  "engine": "redfish",
  "action": "bios_set",
  "attributes": {
    "BootMode": "Uefi",
    "SriovGlobalEnable": "Enabled",
    "ProcVirtualization": "Enabled"
  },
  "reboot_to_apply": true,
  "reset_type": "ForceRestart"
}
```
- Sends `PATCH /Systems/{id}/Bios/Settings` with `{"Attributes": ...}`.
- Automatically handles vendor apply semantics (see §6: Dell iDRAC config job creation vs. HPE iLO next-boot apply).
- If `reboot_to_apply: true`, triggers the host reset and waits for `Bios/Settings` pending attributes to clear (or host POST completion).

### 3.3 `redfish_bmc_set` (OOB BMC Configuration)
Imperatively applies common BMC operational settings (non-disruptive, zero host reboot):
- **Network/Services:** NTP servers, syslog destination, SSH / SOL enablement (`Managers/{id}/NetworkProtocol`).
- **BMC User / Password Rotation:** Update BMC account password via `AccountService/Accounts/{id}` and atomically sync the new secret into Shoal's local `secrets.Backend` (never logged, never stored in `jobs.json`).
- **Power Cap (optional):** `Chassis/{id}/Power` limit setting when requested.

---

## 4. In-Band Primitives (`live_agent` Stage) & Zero-Copy Payloads

For hardware that Redfish cannot flash or configure (Mellanox/Broadcom/Intel NICs via `flint`/`mlxconfig`, NVMe drives via `nvme fw-download`, HBA/RAID CLIs `perccli`/`storcli`/`ssacli`, Dell Linux DUP `.BIN`, `fwupd`, or unlicensed Supermicro BMCs):

### 4.1 Two Ways to Supply Firmware Payloads (Both Supported)
1. **Baked inside the OCI container image:**
   - Example: `registry.local/shoal/mlx-fw:28.39.1002` containing both `flint`/`mlxconfig` and the `.bin` firmware image.
   - Best for small/medium, tightly-coupled tool + firmware releases. Pulled once by `ocipull` into `~/.shoal/oci-cache/` and mounted zero-copy in `VirtualISO`.
2. **Zero-copy `/cdrom/payloads/` files on `live_agent` stage:**
   - Attach read-only firmware files from `SHOAL_ISO_DIR` directly into the per-job `VirtualISO` at `/cdrom/payloads/<basename>` using the exact same `File.ReadAt` zero-copy extent mechanism as `disk_image` (supports >4 GiB via ISO9660 Level 3!).
   - Best when you want **one generic tool container** (e.g., `registry.local/shoal/dell-dup-runner:1.0`, `fwupd`, or `nvme-cli`) and pass different firmware `.BIN`/`.cab`/`.bin` files as workflow inputs without rebuilding a container image for every vendor firmware release.

### 4.2 Cold Power Cycle (`PowerCycle`) & Multi-Boot Resume
Many PCIe/NIC/CPLD/BIOS flashes do **not** activate on a warm `ForceRestart` — they require a full DC power cycle (`ForceOff` → 10s settle → `On`, or Redfish `PowerCycle`).
- `live_agent` steps already support `"reboot_after": true` (from [lifecycle-workflows.md](./lifecycle-workflows.md)).
- Extend `reboot_after` with `"reset_type": "ForceRestart" | "PowerCycle"` (default `"ForceRestart"`) so a single `maintain` workflow can:
  1. Boot 1: Flash NIC firmware (`flint` + `/cdrom/payloads/fw-ConnectX6.bin`) → `reboot_after: true, reset_type: "PowerCycle"`
  2. Boot 2: Resume at step 2 → apply `mlxconfig` SR-IOV settings → `reboot_after: true, reset_type: "PowerCycle"`
  3. Boot 3: Resume at step 3 → verify active firmware version & link mode → emit `DONE` → return host to prior state (`active` / `available` / `manageable`).

### 4.3 Example Workflow: Mixed OOB + In-Band Maintenance
```json
{
  "name": "maintain-hpe-bios-and-nic",
  "description": "Flash iLO & BIOS out-of-band, then flash Mellanox NIC in-band with cold power cycle.",
  "action": "maintain",
  "from_states": ["manageable", "available", "active"],
  "transitional_state": "maintaining",
  "to_state": "_previous",
  "inputs": [
    { "name": "ilo_fwpkg", "type": "string", "required": true },
    { "name": "nic_fw_bin", "type": "string", "required": true }
  ],
  "stages": [
    {
      "name": "flash-ilo-oob",
      "engine": "redfish",
      "action": "firmware_update",
      "file": "{{.ilo_fwpkg}}",
      "apply_policy": "immediate",
      "bmc_reboot_expected": true,
      "disruptive": false
    },
    {
      "name": "flash-nic-inband",
      "engine": "live_agent",
      "payloads": ["{{.nic_fw_bin}}"],
      "steps": [
        {
          "name": "flash-mlx",
          "phase": "NIC_FLASH",
          "image": "registry.local/shoal/mft-tools:4.28",
          "args": ["flint", "-d", "/dev/mst/mt4123_pciconf0", "-i", "/cdrom/payloads/{{.nic_fw_bin}}", "burn"],
          "reboot_after": true,
          "reset_type": "PowerCycle"
        },
        {
          "name": "verify-mlx",
          "phase": "NIC_VERIFY",
          "image": "registry.local/shoal/mft-tools:4.28",
          "args": ["flint", "-d", "/dev/mst/mt4123_pciconf0", "query"]
        }
      ]
    }
  ]
}
```

---

## 5. Vendor Firmware Bundle ISOs (`static_iso` Stage)

When an operator wants to run an all-in-one vendor offline update ISO (**HPE SPP** or **Dell SUU / PSBI**):
- Invoke a `maintain` workflow with a `static_iso` stage (`iso` `ArtifactRef`, `completion: "timeout"`, `timeout: "45m"` — or `"markers"` if wrapped with custom SOL notification).
- Shoal mounts the ISO on the single CD slot, boots it, cleans up Virtual Media on completion, and returns the host to its prior state.

---

## 6. Vendor-Specific Quirks to Handle Cleanly

| Vendor | OOB Firmware (`UpdateService`) | OOB BIOS (`Bios/Settings`) | Key Gotcha |
|---|---|---|---|
| **Dell iDRAC 9/10** | `SimpleUpdate` accepts Dell `.exe` DUPs over HTTP (`ImageURI`); returns `Task` / `JID_*` job. | `PATCH /Systems/System.Embedded.1/Bios/Settings` **requires** a follow-up `POST /Managers/iDRAC.Embedded.1/Jobs` (`TargetSettingsURI`) + host reboot to apply. | iDRAC firmware update resets iDRAC (~2–4 min) without rebooting host OS. |
| **HPE iLO 5/6** | `SimpleUpdate` (HTTP `ImageURI`) or `HttpPushUri` accepts `.fwpkg` / `.bin`. | `PATCH /Systems/1/Bios/Settings` applies automatically on next host reset (no separate job POST required). | iLO firmware update resets iLO (~2–3 min) without rebooting host OS; System ROM/Smart Array `.fwpkg` stages until host reset. |
| **Supermicro X11–X13** | `SimpleUpdate` / `HttpPushUri` varies by generation. | `PATCH /Systems/1/Bios/Settings` + host reset. | **License gate:** Many Supermicro BMCs require an `SFT-OOB-LIC` / `SFT-DCMS-SINGLE` license for OOB BIOS & BMC firmware updates — Shoal should detect HTTP `400`/`403`/`501` license errors clearly and recommend falling back to an in-band `live_agent` container (`sum` / `fwupd`). |

---

## 7. Security & Documentation Notes

- **Secret scrubbing:** `redfish_bmc_set` credential rotations never log or persist plaintext passwords in `jobs.json`; updated BMC passwords are written straight to `secrets.Backend`.
- **Payload path safety:** `SHOAL_ISO_DIR` firmware/payload filenames are validated with `filepath.Clean` + root-containment checks (no `../` traversal).
- **Implementation documentation:** Consistent with [lifecycle-workflows.md](./lifecycle-workflows.md) §8, implementation will include full `docs/firmware-and-config.md` + `GET /v1/primitives` schemas with copy-pasteable examples for OOB Redfish (`SimpleUpdate`, `bios_set`, `bmc_set`), in-band container + `/cdrom/payloads/` workflows, and `static_iso` (HPE SPP / Dell SUU).
