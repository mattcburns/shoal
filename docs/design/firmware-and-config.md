# Design: Imperative Firmware Updates, BIOS/RAID Configuration & BMC Hygiene

**Status:** Implemented (`redfish.*` including `redfish.rotate-password` and `redfish.push-firmware`, cached `/v1/devices/{id}/{firmware,bios,storage,network,bmc}`, `blob.expose`, `blob.pull-oci` `org.shoal.action.*` labels, `guest.exec -firmware-flash`, `flash_lock`)  
**Related:** [../primitives-kernel.md](../primitives-kernel.md), [primitives-foundation-and-playbooks.md](./primitives-foundation-and-playbooks.md), [resilience-and-failure-modes.md](./resilience-and-failure-modes.md)  
**Scope:** Defining how out-of-band (Redfish) and in-band (`shoal-guestd` + air-gapped OCI containers + zero-copy `/cdrom/payloads/*`) firmware updates, BIOS tuning, RAID configuration, and BMC credential/service hygiene work cleanly on top of the **Primitives Kernel**, **Guidance Store (`quirks/`)**, and **Script Store (`scripts/`)**.

---

## 1. Design Philosophy

1. **Strictly Imperative (No Desired-State Drift Engine Inside Shoal):** External CMDBs, operators, or AI agents inspect live hardware inventory via `shoal redfish map` / `request` (or `observe`), decide what to change, and execute an imperative leased job or Script.
2. **Zero Special-Case Stage Engines:** Firmware, BIOS, RAID, and BMC operations compose the exact same primitives used for OS provisioning (`redfish.*`, `blob.*`, `media.*`, `guest.*`, `verify.*`).
3. **Vendor Quirks Belong in `knowledge/quirks/` & Scripts, Not Hardcoded Go Branches:**
   - Dell iDRAC requiring a follow-up `POST /Managers/iDRAC.Embedded.1/Jobs` after `PATCH .../Bios/Settings`, HPE iLO applying `Bios/Settings` automatically on next reset, or Supermicro returning `403` without an `SFT-OOB-LIC` license and falling back to an in-band container (`sum`/`fwupd`) are captured cleanly as tagged **Guidance Quirks** and vendor **Scripts** — updatable via `shoal bundle sync` without recompiling `shoal`.
4. **Out-of-Band First When Supported, In-Band When Needed:**
   - **OOB Redfish (`redfish.*` + `blob.expose`):** Fastest path; BMC-only firmware updates and NTP/syslog/account updates require **zero host OS reboot**.
   - **In-Band `shoal-guestd` (`guest.boot-live` + Podman `-container` + `/cdrom/payloads/*`):** Handles Mellanox/Intel/Broadcom NICs (`flint`, `mlxconfig`), NVMe drives (`nvme fw-download`), HBA/RAID controllers (`perccli`, `storcli`, `ssacli`), Dell Linux DUPs, and unlicensed Supermicro BMCs.
   - **Static Vendor Bundle ISOs (`blob.expose` + `media.insert`):** Boots all-in-one offline bundles like **HPE SPP** or **Dell SUU / PSBI** on the single Virtual Media CD slot.

---

## 2. Out-of-Band Firmware, BIOS & BMC Operations (`redfish.*`)

### 2.1 OOB Firmware Flash (`SimpleUpdate` & `MultipartHttpPushUri`)
1. **Pull Mode (`SimpleUpdate` — Implemented Today):**
   - `shoal blob fetch -job $JOB -source <firmware_file_or_url>` → `shoal blob expose -job $JOB -blob $BLOB -name fw.fwpkg` returns an unguessable HTTP `Range`-capable URL (`/iso/blobs/<token>/fw.fwpkg`).
   - `shoal redfish request -job $JOB -method POST -path /redfish/v1/UpdateService/Actions/UpdateService.SimpleUpdate -body '{"ImageURI":"..."}'` triggers the flash (automatically engaging the Kernel's **`flash_lock`**!).
   - `shoal redfish wait-task -job $JOB -task-uri <task> [-bmc-reboot-expected] -timeout 15m` polls the Redfish `Task` (or Dell `JID_*` job) to completion, tolerating 2–5 minute BMC self-reboots when flashing iLO/iDRAC firmware.
2. **Push Mode (`HttpPushUri` / `MultipartHttpPushUri` — Implemented: `redfish.push-firmware`):**
   - For BMCs where `SimpleUpdate` HTTP pull is disabled or unsupported, `shoal redfish push-firmware -job $JOB -blob $BLOB [-target ...] [-apply-time ...] [-raw]` streams the cached blob directly from `shoal serve` disk/RAM (constant ~1 MiB RAM via `io.Pipe` + `multipart.Writer`) to the BMC's `MultipartHttpPushUri` / `HttpPushUri`, engages `flash_lock`, persists `FlashTaskURI`, and returns the resulting `Task` URI.
3. **Non-Disruptive BMC-Only Updates on `active` Hosts:**
   - BMC-only updates (`Managers/*` / BMC firmware with immediate apply) do **not** reboot the host OS and only require `-allow-disruptive` when host reset/BIOS apply is needed.

### 2.2 OOB BIOS Configuration & Verification
1. Inspect current & allowable values via `shoal redfish request -job $JOB GET /redfish/v1/Systems/$SYS/Bios`.
2. Patch pending settings (`PATCH .../Bios/Settings` — `RawClient` automatically handles `ETag` `If-Match` headers!).
3. Apply per vendor quirk (e.g. `POST /Managers/iDRAC.Embedded.1/Jobs` on Dell iDRAC9/10, or direct host `ForceRestart` on HPE iLO 5/6).
4. Verify live post-POST state with `shoal verify redfish -job $JOB -path /redfish/v1/Systems/$SYS/Bios -expect Attributes.SriovGlobalEnable=Enabled`.

### 2.3 Brokered BMC Configuration & Zero-Trust Password Rotation
- **NTP / Syslog / SSH / SOL Enablement:** `PATCH /redfish/v1/Managers/$MGR/NetworkProtocol` via `shoal redfish request`.
- **Atomic BMC Account Password Rotation (Implemented: `redfish.rotate-password`):**
  - Because agents and scripts **never** see plaintext BMC passwords (`secrets.Backend` zero-trust rule), rotating a BMC password requires `-allow-credential-mutation` and runs through a dedicated brokered Kernel call (`shoal redfish rotate-password -job $JOB [-generate | -from-secret <blob>]`) that updates `AccountService/Accounts/{id}` on the BMC **and** atomically persists the new credential into `secrets.Backend` so `shoal serve` never loses access.

### 2.4 Cached Read-Only Redfish Inventory (`/v1/devices/{id}/*` — Implemented)
Alongside live `shoal redfish request` queries during a job, `observe/poll` caches read-only snapshots (`/v1/devices/{id}/{firmware,bios,storage,network,bmc}` in `telemetry_inventory_latest` and exposed via `shoal device <firmware|bios|storage|network|bmc>` + MCP resource `shoal://devices/{id}/inventory/{kind}`) so external dashboards, agents, and CLI callers can browse fleet inventory without opening a device lease.

---

## 3. In-Band Firmware, RAID & NIC Operations (`shoal-guestd`)

### 3.1 Two Zero-Copy Ways to Deliver Tools & Payloads
1. **OCI Hardware Action Containers (`shoal blob pull-oci` + `-overlay oci/tool.tar=<blob>`):**
   - Pulls vendor tool containers (`perccli`, `storcli`, `ssacli`, `mft-tools`/`flint`/`mlxconfig`, `fwupd`) via pure-Go `ocipull` (surfacing `org.shoal.action.{description,params,outputs}` image labels) and runs them air-gapped via `shoal guest exec -container /cdrom/oci/tool.tar -- ...` under Podman's privileged `hardware` profile (`/dev`, `/sys`, `/run/udev`, `/lib/modules:ro`, `/shoal/work`).
2. **Decoupled Zero-Copy Firmware Blobs (`-overlay payloads/fw.bin=<blob>`):**
   - Mounts arbitrary `.BIN`/`.bin`/`.cab`/`.fwpkg` files (including >4 GiB bundles via ISO9660 Level 3) directly at `/cdrom/payloads/*` so a single generic tool container (`mft-tools` or `nvme-cli`) can flash any firmware release without rebuilding the container image.

### 3.2 Anti-Bricking `flash_lock` & Cold `PowerCycle` Multi-Boot Flows
- **In-Band `flash_lock`:** Running `shoal guest exec -job $JOB -firmware-flash -- ...` engages `job.FlashLock = true` in `Kernel` for the duration of the command, blocking `ForceOff`, `ForceRestart`, and `PowerCycle` (even if the job is canceled or times out!).
- **Cold DC `PowerCycle` & Multi-Boot Verification:** Many NIC/CPLD/FPGA updates only activate after a full DC power cycle (`PowerCycle`), not a warm `ForceRestart`:
  - In an agent session or `script.json`, multi-boot maintenance is a straightforward sequence:
    1. `guest.boot-live` (with `oci/mft.tar` + `payloads/connectx6.bin`) → `guest.exec -firmware-flash` (`flint ... burn`) → `media.eject`
    2. Cold `PowerCycle` *(with automatic Kernel fallback: if a BMC rejects `ResetType: "PowerCycle"`, execute `ForceOff` → poll `PowerState == "Off"` → 10s capacitor drain → `On`)*
    3. `guest.boot-live` → `guest.exec` (`flint ... query`) or `verify.redfish` → `verify.bmc-hygiene` → `job.complete`.

---

## 4. Reference Vendor Quirks (Seeded in `knowledge/quirks/`)

| Vendor | Scenario | Quirk & Proven Primitive Sequence |
|---|---|---|
| **Dell iDRAC 9/10** | Applying `Bios/Settings` | `PATCH /redfish/v1/Systems/System.Embedded.1/Bios/Settings` stages pending values only; follow with `POST /redfish/v1/Managers/iDRAC.Embedded.1/Jobs` (`{"TargetSettingsURI":"/redfish/v1/Systems/System.Embedded.1/Bios/Settings"}`), `ForceRestart`, and `redfish.wait-task`. |
| **HPE iLO 5/6** | Applying `Bios/Settings` & `.fwpkg` | `PATCH /redfish/v1/Systems/1/Bios/Settings` applies automatically on next host reset with no separate `Jobs` POST; iLO firmware `SimpleUpdate` resets iLO (`-bmc-reboot-expected`) while System ROM `.fwpkg` stages until host reset. |
| **Supermicro X11–X13** | OOB BIOS / Firmware `403` License Gate | Without `SFT-OOB-LIC` / `SFT-DCMS-SINGLE`, OOB `Bios/Settings` and `SimpleUpdate` return HTTP `400`/`403`/`501`. Fall back immediately to `guest.boot-live` with an in-band `sum` / `fwupd` container + `/cdrom/payloads/*`. |
