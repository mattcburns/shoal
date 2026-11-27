# Design: Unified Zero-Copy VirtualISO Provisioning (ESXi 8, ESX 9, Cloudbase Windows, Ubuntu 22.04+, Flatcar)

**Status:** Reviewed — Aligned with [lifecycle-workflows.md](./lifecycle-workflows.md)  
**Scope:** Establishing Shoal's clean, single-CD Redfish Virtual Media + Serial-over-LAN (SOL) provisioning engines (retiring legacy dual-CD `second_media` / `scripted_iso` and `install_strategy` enum with no backwards-compatibility baggage):
1. **Engine 1 (`iso_overlay`) — Zero-Copy ISO9660 + El Torito Overlay:** For installer-only OSes (**VMware ESXi 8 & ESX 9**, plus optional **Ubuntu 22.04+ Subiquity** / RHEL ISOs), overlaying per-host Kickstart/autoinstall configs onto unmodified official vendor ISOs in RAM.
2. **Engine 2 (`live_agent`) — Zero-Copy Live-Image Disk Streaming (`VirtualISO` + `shoal-agent`):** For disk-imageable OSes (**Cloudbase Windows Server**, **Ubuntu 22.04+ cloud images**, and **Flatcar Container Linux**), streaming compressed disk images (including >4 GiB via **ISO9660 Level 3 multi-extent** and `.gz`/`.bz2`/`.zst`) directly to local storage and writing per-host first-boot config (**Cloudbase-Init / cloud-init `config-2`** or **Flatcar `OEM/config.ign`**) with zero host network required.
3. **Option 3 (`static_iso`) — Static ISO Pass-Through (`iso_url`):** Direct unmodified ISO mounting for firmware bundles (HPE SPP, Dell SUU), rescue/diagnostics ISOs, or pre-baked custom ISOs, with `completion: "markers" | "timeout"`.

---

## 1. Target OS Support Matrix & Unified Architecture

| # | Target OS | Shoal Mode | Base Media on Disk | Per-Host Config Delivery (Zero Network) | Completion Signal |
|---|---|---|---|---|---|
| 1 | **VMware ESXi 8** | **Engine 1** (ISO9660 Overlay) | Official ESXi 8 ISO (unmodified) | `/efi/boot/boot.cfg` + `/boot.cfg` (`ks=cdrom:/KS.CFG`) + `/KS.CFG` in RAM | `%post` → `SHOAL\|1\|...\|DONE` on `uart0` |
| 2 | **VMware ESX 9** | **Engine 1** (ISO9660 Overlay) | Official ESX 9 ISO (unmodified) | `/efi/boot/boot.cfg` (BIOS optional) + uppercase `/KS.CFG` in RAM | `%post` → `SHOAL\|1\|...\|DONE` on `uart0` |
| 3 | **Windows Server (Cloudbase)** | **Engine 2** (Live-Image Stream) | Compressed Cloudbase raw image (`.raw.gz`/`.raw.zst`, >4 GiB via ISO9660 Level 3) | `config_drive` builtin → 32 MB FAT32 `config-2` partition at end of disk (Cloudbase-Init) | `shoal-agent` → `SHOAL\|1\|...\|DONE` on SOL |
| 4 | **Ubuntu 22.04+ (22.04 / 24.04)** | **Engine 2** *(recommended)* or **Engine 1** (Subiquity ISO) | Ubuntu Cloud Image (`.raw.gz`) *or* Official Live-Server ISO | `config-2` partition (`cloud-init`) *or* `/nocloud/{user-data,meta-data}` in RAM | `shoal-agent` `DONE` *or* Subiquity `late-commands` `DONE` |
| 5 | **Flatcar Container Linux** | **Engine 2** (Live-Image Stream) | Official `flatcar_production_image.bin.bz2` (unmodified) | `ignition` builtin → `/config.ign` on existing `PARTLABEL=OEM` partition + `flatcar/first_boot` | `shoal-agent` → `SHOAL\|1\|...\|DONE` on SOL |
| — | **Firmware / Rescue / Custom ISOs** | **Option 3** (Static Pass-Through) | Operator `iso_url` (HPE SPP, Dell SUU, etc.) | Self-contained | SOL markers or optional coarse timeout |

> **Legacy Cleanup (No Backwards Compatibility Required):** Dual-CD `second_media` seed delivery (`SeedDeliverySecondMedia`, ephemeral `seed-<id>.iso` files on disk) and `scripted_iso` are retired in favor of the three single-CD modes above.

### Why Both Engines Share One Core Primitive (`VirtualISO`)
Both engines run over Shoal's existing `VirtualISO` (`io.ReadSeeker` served by `shoal serve` at `/iso/jobs/<job-id>.iso` with `GET`/`HEAD`/`Range` `206` support):
- **Single-CD BMC universal:** Works identically on **HPE iLO 5/6**, **Supermicro X11–X13**, **Dell iDRAC**, **Lenovo XCC**, **OpenBMC**, and **`sushy-tools`**.
- **100% BMC-network-only (Virtual Media + SOL):** Zero PXE, zero TFTP, zero DHCP, zero provisioning VLAN, and zero guest HTTP callback required during install.
- **Zero duplicated disk storage:** 50 concurrent deploys share 1 read-only base ISO or disk image on disk via `File.ReadAt`, with only ~200 KB of per-job metadata/configs in RAM.
- **100% pure Go stdlib:** Zero external Go modules (`go.mod` unchanged), zero `xorriso`/`mkisofs`/`oscdimg` runtime dependencies, cross-platform on Windows, Linux, and macOS.
- **Memory-only per-host secrets:** `KS.CFG` and Cloudbase-Init `meta_data.json`/`user_data` never touch disk on the Shoal host unless explicitly dumped via opt-in `SHOAL_ISO_DEBUG_DIR` / `-debug-save-iso`.

```mermaid
flowchart TB
    subgraph Engine1["Engine 1: Installer-Only Overlay (ESXi 7/8, ESX 9, RHEL, Ubuntu)"]
        V_ISO["Unmodified Vendor ISO<br/>(one 600 MB file on disk)"] --> IDX["seediso.IndexISO<br/>(cached ISO9660 + El Torito tree)"]
        KS["Per-Job Kickstart / Overrides<br/>(boot.cfg + KS.CFG in RAM)"] --> OV["BuildOverlayVirtualISO<br/>(~200 KB RAM metadata)"]
        IDX --> OV
    end

    subgraph Engine2["Engine 2: Live-Image Disk Streaming (Cloudbase Windows & Linux)"]
        LIVEIMG["Shared Shoal Live Image<br/>(kernel + initramfs + rootfs)"] --> BISO["BuildBootableVirtualISO<br/>(ISO9660 Level 3 multi-extent)"]
        DISKIMG["Shared Compressed Disk Image<br/>(e.g. win2022-cloudbase.raw.zst, >4 GB)"] --> BISO
        CFG2["Per-Job Plan + ConfigDrive Files<br/>(meta_data.json + user_data in RAM)"] --> BISO
    end

    OV --> HTTP["shoal serve /iso/jobs/&lt;id&gt;.iso<br/>http.ServeContent (HEAD + Range 206)"]
    BISO --> HTTP
    HTTP -- "Redfish Virtual Media (1 CD slot)" --> BMC["BMC (iLO / iDRAC / Supermicro / sushy-tools)"]
    BMC -- "SOL (SHOAL|1|...|<phase>|<pct>|OK / DONE)" --> OBS["Shoal Observe + HandleTerminal<br/>(eject media + Unregister VirtualISO)"]
```

---

## 2. Goals & Non-Goals

### Goals
- **One unified single-CD Virtual Media + SOL workflow** across VMware ESXi 7/8, ESX 9.0, Cloudbase Windows Server, and Linux.
- **Zero disk duplication** for concurrent installs (both 600 MB ESXi ISOs and 5–8 GB Cloudbase Windows images).
- **UEFI Secure Boot compatible** for ESXi/ESX 9 (signed `mboot.efi` and `.v00` VIBs untouched).
- **>4 GiB file support** in `seediso` via ISO9660 Level 3 multi-extent so multi-gigabyte Windows images stream natively to Shoal's Linux live image.
- **Zero-network per-host Windows customization** via local `config-2` (OpenStack ConfigDrive) partition consumed by Cloudbase-Init on first boot.
- **Deterministic completion over SOL** for both engines (eliminating blind 60-minute `operator_iso` timeouts).

### Non-Goals
- Writing a full UDF 1.02 filesystem compiler from scratch (Cloudbase disk imaging avoids Windows Setup ISOs entirely; see §4.4 for optional fallback strategies if an unmodified Windows Setup ISO is ever needed).
- Bypassing or re-signing UEFI Secure Boot binaries.
- Hosting ESXi VIB slipstreaming (custom vendor VIBs should be baked into the base ESXi/ESX ISO once using Broadcom's Image Builder, then used as the read-only base ISO here).

---

## 3. Engine 1: Zero-Copy ISO9660 + El Torito Overlay (VMware ESXi 7/8, ESX 9, Linux)

### 3.1 How It Works
An official 600 MB VMware ESXi/ESX ISO is **99.99% static** (signed `.v00` VIB modules, `s.v00`, `tools.t00`, `BOOTX64.EFI`, `isolinux.bin`). Only **~10 KB** changes per host:
- `/efi/boot/boot.cfg` (and `/boot.cfg` if present): adding `ks=cdrom:/KS.CFG`
- `/KS.CFG`: per-host Kickstart

1. **Parse base ISO once (cached by `(path, mtime, size)`):**
   - Read PVD (sector 16), El Torito Boot Record (sector 17), Boot Catalog (UEFI entry + optional Legacy BIOS entry), and walk the ISO9660 directory tree recursively to collect `(path, fileOffset, size)`.
2. **Synthesize per-job `VirtualISO` in memory:**
   - Replace matching file paths with in-memory override bytes and append any new files (e.g., `/KS.CFG`).
   - Rebuild only the ~200 KB ISO9660 directory tree + El Torito Boot Catalog (updating the UEFI `efiboot.img` RBA and, when present, the BIOS `isolinux.bin` Boot Info Table) while backing every unchanged file with `(baseISOPath, origOffset, origSize)` via `isoExtent.fileOffset`.

```text
[Sectors 0..N]       Rebuilt ISO9660 + El Torito metadata   (RAM, ~200 KB)
[Sectors N..M]       All unchanged ESXi/ESX files (*.v00,   (Disk: base ISO via
                     efiboot.img, isolinux.bin, etc.)        File.ReadAt + fileOffset)
[Sectors M..M+1]     Patched /efi/boot/boot.cfg             (RAM, ~2 KB)
[Sectors M+1..M+2]   Patched /boot.cfg (if present)         (RAM, ~2 KB)
[Sectors M+2..M+6]   Per-host /KS.CFG                       (RAM, ~8 KB)
```

### 3.2 VMware ESXi 7.x / 8.x & ESX 9.0 (VCF 9) Specifics
- **Files patched/added:**
  - `/efi/boot/boot.cfg` (UEFI — required) and `/boot.cfg` (Legacy BIOS — patched if present): append `ks=cdrom:/KS.CFG` to `kernelopt=`.
  - `/KS.CFG`: per-host Kickstart in the ISO9660 root.
- **ESX 9.0 UEFI-First & Auto Deploy Deprecation:**
  - Broadcom deprecated **vSphere Auto Deploy** in vSphere/VCF 9.0 and phased out Legacy BIOS on modern servers (where legacy boots can fail with `Error 10: Out of resources`).
  - `IndexISO` and `BuildOverlayVirtualISO` treat the El Torito BIOS entry and root `/boot.cfg` as **optional** so UEFI-only ESX 9.0 ISOs (having only `efiboot.img` + `/efi/boot/boot.cfg`) overlay cleanly without failing.
- **UEFI Secure Boot:**
  - ESXi/ESX `BOOTX64.EFI` (`mboot.efi`) verifies cryptographic signatures on the `.v00` VIB modules and kernel, **not** on `boot.cfg` or `KS.CFG`. Modifying `boot.cfg` and injecting `KS.CFG` works with **UEFI Secure Boot enabled**.
- **`efiboot.img` internal `boot.cfg` check:**
  - On standard ESXi 7/8 and ESX 9 builds, `BOOTX64.EFI` / `isobounce` inside `efiboot.img` reads `/efi/boot/boot.cfg` from the ISO9660 root. If a vendor-customized ISO (e.g. HPE/Dell Custom ISO) embeds a copy inside the FAT `efiboot.img` (~4 MB), `IndexISO` detects it during base-ISO inspection and warns (or patches the 4 MB FAT image in memory).
- **Filename casing:**
  - ESX 9's `weasel` installer can be case-sensitive on `ks=cdrom:/KS.CFG`; writing uppercase `KS.CFG;1` in the ISO9660 root directory ensures reliable matching across ESXi 7/8 and ESX 9.
- **Nested / Lab CD-ROM controller (ESX 9):**
  - ESX 9 removed legacy IDE CD-ROM drivers in several deployment paths, causing *"cannot find kickstart file on cd-rom"* on IDE virtual drives. Shoal's `lab/ansible/roles/libvirt_infra/templates/vm-node.xml.j2` uses a **SATA** virtual CD-ROM (`bus='sata'`), which works cleanly with ESX 9.
- **SOL completion markers (eliminating the 60-minute blind timeout):**
  - Append a `%post --interpreter=busybox` (or `%firstboot`) hook to `KS.CFG`:
    ```sh
    %post --interpreter=busybox
    echo "SHOAL|1|1|$(date -u +%Y-%m-%dT%H:%M:%SZ)|DONE|100|OK|esxi kickstart complete" > /dev/char/serial/uart0
    ```
  - Optionally add `gdbPort=none logPort=com1 tty2Port=com1` to `kernelopt=` so ESXi/ESX installer progress produces live SOL byte activity (keeping Shoal's activity-based stall watcher healthy throughout the ~10-minute install).

### 3.3 Linux Installer Presets (RHEL / Rocky / Alma / Ubuntu Subiquity)
Engine 1 handles installer-only Linux ISOs with the exact same overlay engine:
- **RHEL / Rocky / AlmaLinux (`preset: "rhel"`):** Patch `/EFI/BOOT/grub.cfg` (and `/isolinux/isolinux.cfg` if present) to append `inst.ks=cdrom:/KS.CFG console=ttyS0,115200n8`; inject `/KS.CFG` with `%post` emitting `SHOAL|1|...|DONE` to `/dev/ttyS0`.
- **Ubuntu Server Subiquity (`preset: "ubuntu"`):** Patch `/boot/grub/grub.cfg` to append `autoinstall ds=nocloud;s=/cdrom/nocloud/ console=ttyS0,115200n8`; inject `/nocloud/user-data` and `/nocloud/meta-data` with `late-commands` emitting `SHOAL|1|...|DONE` to `/dev/ttyS0`.

---

## 4. Engine 2: Zero-Copy Live-Image Streaming for Cloudbase Windows (and Linux) Disk Images

### 4.1 Why Cloudbase Images Fit Shoal Natively
Organizations already deploying Windows on bare metal with **Cloudbase-supplied Sysprep'd images** (generalized with hardware/storage/NIC drivers and **Cloudbase-Init** pre-installed) do **not** need Windows Setup ISOs, WinPE, or UDF 1.02 at all. Instead, Windows deploys through Shoal's existing live-image (`shoal-agent`) pipeline — the same deterministic, hardware-configurable pipeline used for Linux disk imaging (including optional pre-imaging RAID/BIOS/firmware container steps!).

### 4.2 End-to-End Flow
```text
1. Shoal builds per-job VirtualISO (zero-copy, 1 CD slot):
   ├── /boot/... + /live/filesystem.squashfs     (Disk: shared SHOAL_LIVE_IMAGE_DIR)
   ├── /oci/*.tar                                (Disk: optional shared oci-cache, e.g. perccli/storcli)
   ├── /images/os.raw.gz  (or .raw.zst)          (Disk: shared Cloudbase Windows image, >4 GB via ISO9660 Level 3)
   ├── /shoal/plan.json                          (RAM: wipe -> [optional hardware steps] -> image_write -> config_drive)
   └── /shoal/config-drive/                      (RAM: per-host meta_data.json, user_data, network_data.json)

2. BMC boots Shoal Live Image from /iso/jobs/<id>.iso (/mnt/cdrom symlinked at /cdrom).
3. shoal-agent runs plan steps while streaming SOL markers (SHOAL|1|<seq>|<ts>|<phase>|<pct>|OK|<detail>):
   a. [Optional] Hardware setup container steps (RAID config, NIC firmware, BIOS checks)
   b. wipe: clean target disk signatures / discard blocks
   c. image_write: stream-decompress /cdrom/images/os.raw.gz -> /dev/nvme0n1 (zero tmpfs staging)
   d. config_drive: repair GPT backup header for full disk size, create a small (~32 MB) FAT32
      partition labeled "config-2" at the end of the disk, and copy /cdrom/shoal/config-drive/*
      into /openstack/latest/{meta_data.json,user_data,network_data.json}
   e. Emit SHOAL|1|...|DONE|100|OK|provisioning complete over SOL.

4. Shoal HandleTerminal ejects Virtual Media, unregisters /iso/jobs/<id>.iso, and reboots to local disk.
5. Windows boots -> Sysprep Specialize -> Cloudbase-Init discovers the local "config-2" partition
   -> sets hostname, static IP/VLAN, admin password, SSH keys, and runs first-boot PowerShell user_data
   -> (optional) expands C:\ partition to fill remaining space (Cloudbase-Init ExtendVolumesPlugin).
```

### 4.3 Technical Requirements for Engine 2

#### A. ISO9660 Level 3 Multi-Extent Support (>4 GiB Files)
Standard ISO9660 Level 1/2 stores a file's byte length in a single `uint32` (max **4 GiB - 1**, ~4.29 GB). A compressed Cloudbase Windows Server image is typically **4–8 GB**.
- **Solution:** Extend `internal/common/seediso` (`bootiso.go`) to emit **ISO9660 Level 3 multi-extent** directory entries whenever a file exceeds `0xFFFFF800` bytes (4 GiB - 2048 bytes, sector-aligned):
  - Emit consecutive directory records with the exact same filename (`OS.RAW.GZ;1`).
  - Set file flags bit 7 (`0x80`, "Multi-Extent / not final extent") on every directory record except the last.
  - Keep the file's payload contiguous on the virtual disc (single `isoExtent` in `VirtualISO` backed by `File.ReadAt`!).
- **Implementation size:** ~25–35 lines of pure stdlib Go. Linux's `isofs` kernel driver (used inside Shoal's live image) has natively supported ISO9660 Level 3 multi-extent for over 15 years.

#### B. Image Format & Streaming Decompression
- **Recommended on-disk format:** Raw disk image compressed with **`gzip` (`.raw.gz`)** or **`zstd` (`.raw.zst`)**.
  - If Cloudbase delivers `.qcow2` or `.vhdx`, convert it **once** when importing the image onto the Shoal server:
    ```bash
    qemu-img convert -f qcow2 -O raw windows-2022-cloudbase.qcow2 - | gzip -1 > windows-2022-cloudbase.raw.gz
    # (or zstd -T0 -3 for smaller files and faster decompression)
    ```
  - Why raw-compressed instead of `.qcow2`/`.vhdx` at runtime? `shoal-agent` streams compressed raw directly from `/cdrom/images/...` through a decompressor into `/dev/nvme0n1` with **constant ~16 MB RAM usage** and zero tmpfs staging.
- **`shoal-agent` `image_write` support:**
  - Already supports raw and `gzip` streaming (`compress/gzip` in Go stdlib) with periodic `SHOAL|1|...|PROGRESS` SOL markers.
  - Add **`bzip2`** streaming via Go stdlib `compress/bzip2` (~5 LOC) so unmodified official **Flatcar** `flatcar_production_image.bin.bz2` images stream natively without conversion.
  - Optionally support `zstd` (via `zstdcat` in the Debian live-image rootfs, keeping `go.mod` dependency-free).

#### C. Local `config-2` (Cloudbase-Init / Ubuntu `cloud-init` ConfigDrive) Step in `shoal-agent`
Both **Cloudbase-Init (Windows)** and **`cloud-init` (Ubuntu 22.04+)** natively support OpenStack's **ConfigDrive (`config-2`)** metadata service (`ConfigDriveService` / `DataSourceConfigDrive`), scanning local disks for a VFAT partition labeled `config-2` containing:
```text
/openstack/latest/meta_data.json     # hostname, uuid, admin_pass, public_keys, meta
/openstack/latest/network_data.json  # optional static IP, gateway, DNS, VLAN/bonding
/openstack/latest/user_data          # optional #ps1_sysnative (Windows) or #cloud-config (Ubuntu)
```
How `shoal-agent`'s new `config_drive` step writes it right after `image_write`:
1. **Fix backup GPT header:** Because the target physical disk (e.g., 480 GB NVMe) is larger than the raw image (e.g., 30 GB), relocate the GPT backup header to the end of the physical disk (`sgdisk -e /dev/nvme0n1`).
2. **Create a 32 MB partition at the end of the disk** (`sgdisk -n 0:-32M:0 -t 0:0700 -c 0:config-2 /dev/nvme0n1` + `partprobe` / settle) so it never blocks Windows (`ExtendVolumesPlugin`) or Ubuntu (`growpart`) from expanding the root partition into the contiguous free space!
3. **Format as FAT32 labeled `config-2`** (`mkfs.vfat -F 32 -n config-2 <part>`), mount it, copy `/cdrom/shoal/config-drive/*` into `/openstack/latest/`, `sync`, and unmount.
   - *(Note: `gdisk`/`sgdisk` and `dosfstools`/`mkfs.vfat` are tiny standard Debian packages added to `live-image/Dockerfile` — zero Go dependencies added.)*
4. **Optional first-boot cleanup:** First-boot `user_data` can optionally delete or offline the `config-2` partition after applying config so no metadata remains on disk.

#### D. Flatcar Container Linux + Ignition (`ignition` Builtin in `shoal-agent`)
Flatcar's official bare-metal image (`flatcar_production_image.bin.bz2`, ~500 MB) deploys cleanly via Engine 2 with zero image conversion:
1. `image_write` stream-decompresses `/cdrom/images/flatcar_production_image.bin.bz2` directly onto `${TARGET_DISK}` via stdlib `compress/bzip2` (~20–30 seconds over BMC Virtual Media).
2. The `ignition` builtin:
   - Repairs the backup GPT header (`sgdisk -e ${TARGET_DISK}`) + `partprobe`.
   - Mounts Flatcar's **existing `OEM` partition** (`PARTLABEL=OEM`, partition 6 — already formatted in the official Flatcar image).
   - Copies `/cdrom/shoal/ignition/config.ign` → `<oem>/config.ign` and ensures `flatcar/first_boot` exists on the EFI System Partition (`PARTLABEL=EFI-SYSTEM`).
   - Unmounts, `sync`s, and emits `SHOAL|1|...|DONE` over SOL.
3. On reboot, GRUB detects `flatcar/first_boot`, launches **Ignition** in initramfs, reads `/config.ign` from the local `OEM` partition (zero network/DHCP/PXE required), applies static `systemd-networkd` units, users, SSH keys, and systemd units, and disables itself on subsequent boots.

#### E. BMC Virtual Media Throughput & Stall-Watcher Math
- Modern BMCs (HPE iLO 5/6, Dell iDRAC9, Supermicro X12+) stream HTTP Redfish Virtual Media at **~10–30 MB/s**.
- A **5 GB** compressed Cloudbase Windows image streams and writes in **~3–8 minutes** — typically faster than booting a Windows Setup ISO + WinPE (15–25 minutes).
- Because `shoal-agent` emits `SHOAL|1|<seq>|<ts>|IMAGE_WRITE|<pct>|OK|...` (plus 15s `HEARTBEAT`s) over SOL during `image_write`, Shoal's activity-based stall watcher sees continuous progress and never triggers false timeouts even on slower (5 MB/s) BMCs.
- **Completion semantics:** Unlike ESXi (where completion happens at the end of the installer's `%post`), with Engine 2 `shoal-agent` emits `SHOAL|1|...|DONE` immediately upon verified disk write + `config-2` creation. Shoal ejects Virtual Media and reboots the host straight into Windows Sysprep/Cloudbase-Init. *(Optional future enhancement: a `wait_firstboot_sol` mode where PowerShell `user_data` writes a second-stage `SHOAL|1|...|DONE` to `\\.\COM1`.)*

### 4.4 Fallback Note: Official Microsoft Windows Setup ISOs (UDF 1.02)
If a future environment must deploy from an unmodified Microsoft Windows Server Setup ISO instead of a Cloudbase image, two lightweight options remain available without a full UDF writer:
1. **Surgical UDF 1.02 Root-Append (~530 LOC pure Go):** Leave 99.99% of the Windows UDF ISO untouched, append `/autounattend.xml` + its File Entry + an updated Root Directory FID stream at the end of the UDF partition, update Partition/LVID/AVDP tags, and patch the 4-byte El Torito UEFI `LoadRBA` to Microsoft's built-in `/efi/microsoft/boot/efisys_noprompt.bin` (eliminating *"Press any key to boot from CD..."*).
2. **Pre-Padded Placeholder Interception (~60 LOC pure Go):** One-time `oscdimg`/`xorriso` prep swapping in `efisys_noprompt.bin` + a 64 KB placeholder `/autounattend.xml`, then intercepting reads to that 64 KB range in `VirtualISO`.

Neither is needed when using Cloudbase images, so both are explicitly deferred out of v1.

---

## 5. API Payloads (Unified Workflow Model), RAID Configuration & Disk Selection

Per [lifecycle-workflows.md](./lifecycle-workflows.md), all deployments are invoked via `POST /v1/devices/{id}/actions/deploy` (`available` → `deploying` → `active`) using either a **named workflow + `inputs`** (embedded built-in or customer workflow in `SHOAL_WORKFLOW_DIR`) or **inline `stages[]`** targeting the 4 stage engines (`redfish`, `live_agent`, `iso_overlay`, `static_iso`).

### 5.1 Engine 2 (`live_agent`): Cloudbase Windows (RAID + Disk Select + Stream + `config-2`)
Everything runs inside **one single-CD boot** of Shoal's live image (`shoal-agent`):
```json
POST /v1/devices/PROLIANT-01/actions/deploy
{
  "stages": [
    {
      "name": "deploy-windows",
      "engine": "live_agent",
      "disk_image": "windows-2022-cloudbase.raw.gz",
      "config_drive": {
        "meta_data": "{\"uuid\":\"...\",\"hostname\":\"win-prod-01\",\"admin_pass\":\"...\"}",
        "network_data": "{\"links\":[...],\"networks\":[...]}",
        "user_data": "#ps1_sysnative\nWrite-Host 'First boot setup'"
      },
      "steps": [
        { "name": "configure-raid", "phase": "RAID_CONFIG", "image": "registry.local/shoal/ssacli:1.0", "args": ["--raid1-boot"], "settle_after": true },
        { "name": "pick-boot-disk", "phase": "DISK_SELECT", "builtin": "select_disk", "selector": { "policy": "smallest", "transport": "any", "model_glob": "*LOGICAL VOLUME*", "min_size_gb": 100 } },
        { "name": "wipe-disk", "phase": "DISK_PREP", "builtin": "wipe", "target": "${TARGET_DISK}", "wipe_level": "discard" },
        { "name": "write-windows", "phase": "IMAGE_WRITE", "builtin": "image_write", "source": "/cdrom/images/windows-2022-cloudbase.raw.gz", "target": "${TARGET_DISK}" },
        { "name": "write-config-2", "phase": "CONFIG_DRIVE", "builtin": "config_drive", "target": "${TARGET_DISK}", "source": "/cdrom/shoal/config-drive", "label": "config-2", "size_mb": 32 }
      ]
    }
  ]
}
```
*(Or using the built-in workflow: `{"workflow": "deploy-windows-cloudbase", "inputs": {"disk_image": "...", "config_drive": {...}}}`.)*

### 5.2 Engine 1 (`iso_overlay`): VMware ESXi 8 & ESX 9.0
**Single-stage** (RAID already configured, or NVMe / Dell BOSS / HPE NS204i boot disk):
```json
POST /v1/devices/PROLIANT-02/actions/deploy
{
  "workflow": "deploy-esx",
  "inputs": {
    "base_iso": "VMware-VMvisor-Installer-9.0.0.iso",
    "kickstart": "vmaccepteula\nrootpw --iscrypted $6$...\ninstall --firstdisk=local --overwritevmfs\nnetwork --bootproto=static --ip=10.0.10.21 --netmask=255.255.255.0 --gateway=10.0.10.1 --hostname=esx-01.lab\nreboot\n"
  }
}
```
**Two-stage (RAID / wipe prep before ESXi/ESX 9):** Expressed cleanly as a two-stage workflow (`stages: [{ engine: "live_agent", ... }, { engine: "iso_overlay", ... }]`):
1. **Stage 1 (`live_agent`):** Boots Shoal's live image → runs RAID container (`perccli` / `storcli` / `ssacli`) + optional `wipe` → emits `DONE` (`Orchestrator` sees `stage 0 < len(stages)-1` and advances to Stage 2).
2. **Stage 2 (`iso_overlay`):** Shoal swaps the single CD slot to `/iso/jobs/<id>.iso` (the zero-copy ESXi/ESX 9 overlay) → reboots → ESXi installs to the newly created RAID volume → `%post` emits `DONE` → Shoal ejects Virtual Media and transitions to `active`.

### 5.3 Engine 2 (`live_agent`): Flatcar Container Linux + Ignition
```json
POST /v1/devices/NODE-03/actions/deploy
{
  "workflow": "deploy-flatcar",
  "inputs": {
    "disk_image": "flatcar_production_image.bin.bz2",
    "ignition": "{\"ignition\":{\"version\":\"3.4.0\"},\"passwd\":{\"users\":[{\"name\":\"core\",\"sshAuthorizedKeys\":[\"ssh-ed25519 ...\"]}]} }"
  }
}
```

### 5.4 Ubuntu 22.04+ (Engine 2 Cloud Image or Engine 1 Subiquity ISO)
- **Engine 2 (`live_agent`, recommended):** `{"workflow": "deploy-ubuntu-cloud", "inputs": {"disk_image": "ubuntu-24.04-server-cloudimg-amd64.raw.gz", "config_drive": {"user_data": "#cloud-config\n..."}}}` (consumed by `cloud-init`'s `DataSourceConfigDrive`).
- **Engine 1 (`iso_overlay`, Subiquity Live-Server ISO):**
  ```json
  POST /v1/devices/NODE-04/actions/deploy
  {
    "stages": [
      {
        "name": "install-ubuntu",
        "engine": "iso_overlay",
        "base_iso": "ubuntu-24.04.2-live-server-amd64.iso",
        "preset": "ubuntu",
        "extra_files": {
          "nocloud/meta-data": "instance-id: node-04\nlocal-hostname: node-04\n",
          "nocloud/user-data": "#cloud-config\nautoinstall:\n  version: 1\n  ...\n"
        }
      }
    ]
  }
  ```

### 5.5 Option 3 (`static_iso`): Pass-Through ISO
```json
POST /v1/devices/NODE-05/actions/deploy
{
  "stages": [
    {
      "name": "custom-iso",
      "engine": "static_iso",
      "iso": "http://192.168.10.5:8088/iso/custom-image.iso",
      "completion": "timeout",
      "timeout": "45m"
    }
  ]
}
```

### 5.6 Disk Selection Strategy (No Hardcoded `/dev/sda`)
1. **Container-to-step handoff via `/shoal/work/vars.json` *(already built into `shoal-agent`)*:**
   - Any RAID or hardware container step writes `{"TARGET_DISK": "/dev/disk/by-id/..."}` to `/shoal/work/vars.json`.
   - All downstream builtin steps (`wipe`, `image_write`, `config_drive`, `ignition`) resolve `"${TARGET_DISK}"` automatically.
2. **Declarative `select_disk` builtin *(added to `shoal-agent`)*:**
   - Pure Go inspecting `/sys/block` (automatically skipping `loop`, `ram`, `sr`/CD-ROM, and removable devices).
   - Filters by `policy` (`smallest` | `largest` | `first`), `transport` (`nvme` | `sata` | `sas` | `any`), `min_size_gb` / `max_size_gb`, and `model_glob` (e.g., `"DELLBOSS*"` on Dell BOSS cards or `"*NS204i*"` on HPE NS204i boot controllers).
   - Writes the matched block device path into `/shoal/work/vars.json` as `TARGET_DISK`.
3. **ESXi / ESX 9 `KS.CFG`:**
   - Uses ESXi's native `install --firstdisk=local --overwritevmfs` (or `--firstdisk=nvme,local`, `--firstdisk=dellboss`, or explicit NAA/device selectors).

### 5.7 RAID Configuration Strategy
1. **In-band container step (primary, works across all controllers):**
   - Runs vendor CLI containers (`perccli`, `storcli`, `ssacli`) under `shoal-agent`'s `hardware` mount profile (`--privileged`, `/dev`, `/sys`, `/run/udev`) with `settle_after: true` (`udevadm settle`), then hands off the new volume via `vars.json` or `select_disk`.
   - Works identically in Engine 2 (single boot) and Engine 1 (Stage-1 `prep` boot).
2. **Out-of-band Redfish Storage API *(optional future optimization)*:**
   - Modern iDRAC9/10, HPE iLO 5/6, and Supermicro X12+ can create/delete RAID volumes via `/redfish/v1/Systems/{id}/Storage/{ctrl}/Volumes` before booting any ISO, eliminating the Stage-1 Linux prep boot for ESXi/ESX 9 when only a RAID-1 boot volume is needed. Deferred until after v1 due to vendor firmware quirks.

---

## 6. Proposed Go Interfaces & Integration

### 6.1 `internal/common/seediso`
1. **Extend `isoExtent` & `virtualISOReader` in `bootiso.go`:**
   ```go
   type isoExtent struct {
       start      int64
       end        int64
       data       []byte
       path       string
       fileOffset int64 // byte offset within path (default 0; enables zero-copy slices of a base ISO)
       label      string
   }
   ```
   - Cache open `*os.File` handles lazily inside `virtualISOReader` (closed in `virtualISOReader.Close()`) instead of opening/closing `ext.path` on every `Read()` call so 5–8 GB image streams avoid ~200k open/close syscalls.
   - Change `sectorsFor` to accept `int64` (avoiding 32-bit `int` overflow) and support arbitrary slash-separated subdirectories (`/shoal/*`, `/images/*`, `/oci/*`, `/payloads/*`) and multi-sector directories in `BuildBootableVirtualISO`.
2. **Add ISO9660 Level 3 multi-extent directory encoding in `bootiso.go`:**
   - When `file.Size > maxSingleExtentSize` (`0xFFFFF800`), emit `ceil(size / maxSingleExtentSize)` consecutive directory records with `flags = 0x80` on all non-final extents and `0x00` on the final extent.
   - Update `VirtualISO` PVD volume space size and extent builder to handle >4 GiB files seamlessly.
3. **Add `internal/common/seediso/overlay.go` (Engine 1):**
   ```go
   type BaseISOIndex struct {
       Path             string
       VolumeID         string
       Files            []IndexedFile // path, offset, size
       BIOSBoot         *BootEntry    // optional El Torito BIOS entry (nil on UEFI-only ESX 9 ISOs)
       UEFIBoot         *BootEntry    // optional El Torito UEFI entry
       EmbeddedEFICfg   bool          // true if efiboot.img contains an internal boot.cfg
   }

   // IndexISO parses an existing ISO9660 + El Torito image without reading file payloads.
   func IndexISO(isoPath string) (*BaseISOIndex, error)

   // BuildOverlayVirtualISO creates a zero-copy VirtualISO from base with the given
   // file overrides/additions (paths like "KS.CFG" or "efi/boot/boot.cfg").
   func BuildOverlayVirtualISO(base *BaseISOIndex, overrides []FileSource) (*VirtualISO, error)
   ```

### 6.2 `internal/agent` & `live-image/` (Engine 2 Builtins & Packaging)
Extend `Step` in `internal/agent/plan.go` (matching existing `builtin` / `target` / `source` conventions):
- **`image_write` (.bz2 / .zst addition):** Add stdlib `compress/bzip2` alongside `compress/gzip` so official Flatcar `.bin.bz2` images stream natively (plus optional `.zst` via `zstdcat` in the `containers` rootfs).
- **`select_disk`:** Inspects `/sys/block` using `Selector` (`policy`, `transport`, `model_glob`, `min_size_gb`, `max_size_gb`) and writes `{"TARGET_DISK": "<path>"}` into `/shoal/work/vars.json`.
- **`config_drive`:** Runs `sgdisk -e <target>`, creates a `size_mb` (default 32 MB) FAT32 partition labeled `label` (default `"config-2"`) at the end of `<target>`, copies `<source>/*` into `/openstack/latest/`, and syncs. Works identically for **Cloudbase-Init (Windows)** and **`cloud-init` (Ubuntu 22.04+)**.
- **`ignition`:** Runs `sgdisk -e <target>`, mounts Flatcar's existing `PARTLABEL=OEM` partition, copies `<source>` to `<oem>/config.ign`, ensures `flatcar/first_boot` on `PARTLABEL=EFI-SYSTEM`, and syncs.
- **`live-image/` updates required (`containers` flavor):**
  - `live-image/Dockerfile` (`rootfs-build`): add `gdisk` (`sgdisk`), `dosfstools` (`mkfs.vfat`), `btrfs-progs`, `e2fsprogs`, `zstd`, `smartmontools`, `ethtool`, `ipmitool`. *(Note: the initramfs-only `slim` flavor remains limited to `simulate`/`wipe`/`image_write`.)*
  - `live-image/build.sh`: include `btrfs` and `ext4` kernel modules in `MODULES` (required to mount Flatcar's `PARTLABEL=OEM`), symlink `/cdrom -> /mnt/cdrom` so `/cdrom/...` paths work identically to `/mnt/cdrom/...`, and check `/cdrom/shoal/plan.json` + `/cdrom/oci/*.tar`.

### 6.3 Workflow Stage Structs & `Orchestrator`
Stage engine payloads live directly on `WorkflowStage`, using `ArtifactRef` from [artifact-delivery.md](./artifact-delivery.md) (accepting a shorthand filename/URL string or `{url, file, sha256, filename}`):
1. **`iso_overlay` stage (Engine 1):**
   ```go
   type ISOOverlayStage struct {
       BaseISO         ArtifactRef       `json:"base_iso"`
       Preset          string            `json:"preset,omitempty"`            // "esxi" | "esx" | "ubuntu" | "rhel" | ""
       InjectSOLMarker bool              `json:"inject_sol_marker,omitempty"`
       Kickstart       string            `json:"kickstart,omitempty"`         // RAM-only secret
       ExtraFiles      map[string]string `json:"extra_files,omitempty"`
   }
   ```
2. **`live_agent` stage (Engine 2):**
   ```go
   type LiveAgentStage struct {
       DiskImage   *ArtifactRef      `json:"disk_image,omitempty"`   // zero-copy /images/<filename> (supports >4 GiB)
       Payloads    []ArtifactRef     `json:"payloads,omitempty"`     // zero-copy /payloads/<filename> (firmware/tools)
       ConfigDrive *ConfigDriveFiles `json:"config_drive,omitempty"` // RAM-only /shoal/config-drive/*
       Ignition    string            `json:"ignition,omitempty"`     // RAM-only /shoal/ignition/config.ign
       Steps       []agent.Step      `json:"steps"`
   }
   ```
3. **`static_iso` stage (Option 3):**
   ```go
   type StaticISOStage struct {
       ISO        ArtifactRef `json:"iso"`                  // local SHOAL_ISO_DIR file or remote URL
       Completion string      `json:"completion,omitempty"` // "markers" (default) | "timeout"
       Timeout    string      `json:"timeout,omitempty"`    // Go duration when completion == "timeout"
   }
   ```
   - `Orchestrator` executes `stages[0..N]` in order, registers per-stage zero-copy `VirtualISO`s on `/iso/jobs/<jobID>.iso`, honors `SHOAL_ISO_DEBUG_DIR` / `debug_save_iso` (off by default), and runs mandatory `CleanupMediaAndBoot` + `Unregister` in `HandleTerminal`.

---

## 7. Security & Secrets Considerations

- **No plaintext ESXi passwords:** Kickstart templates should use `rootpw --iscrypted <sha512-hash>` (Shoal can warn if `rootpw` without `--iscrypted` is detected).
- **Never persisted to disk by default:** `ISOOverlay.Kickstart`, `ConfigDriveFiles` (`meta_data.json`, `user_data`), and `Ignition` are all scrubbed from durable `models.Job` storage (`jobs.json`) and logs, and held only in the ephemeral `VirtualISO` in RAM until `HandleTerminal` unregisters it.
- **Debug dump warning:** When `-debug-save-iso` or `SHOAL_ISO_DEBUG_DIR` is enabled on a job containing `KS.CFG`, `ConfigDriveFiles`, or `Ignition`, log a clear `WARN` that the dumped debug ISO contains rendered host credentials/configs.
- **Unguessable ephemeral URLs:** `/iso/jobs/<128-bit-random-id>.iso` is unguessable during its ~5–15 minute lifetime and immediately returns `404` once the job finishes or is canceled.

---

## 8. Verification Plan

1. **Unit tests (`internal/common/seediso/` & `internal/agent/`):**
   - **Engine 1 (`overlay_test.go`):** Index both dual-boot (BIOS+UEFI) and UEFI-only (ESX 9 style) synthetic ISOs, override `/efi/boot/boot.cfg` + add `/KS.CFG`, verify El Torito catalog, `fileOffset` reads, and HTTP `Range` (`206`) across extent boundaries.
   - **Engine 2 (`bootiso_test.go`):** Test ISO9660 Level 3 multi-extent directory record generation and byte-offset reading for a simulated >4 GiB extent (using sparse/mock size metadata so unit tests run in milliseconds without allocating 5 GB on disk).
   - **Agent (`plan_test.go`):** Test `select_disk` filtering/policy selection (against mock sysfs trees) and `config_drive` step validation and file layout generation.
2. **Local QEMU + OVMF (UEFI) validation:**
   - **ESXi 8 / ESX 9:** Run `xorriso -indev <debug.iso> -report_el_torito plain` on a debug-dumped overlay of a real ESXi/ESX ISO; boot in QEMU/OVMF with SATA CD-ROM and verify automatic `ks=cdrom:/KS.CFG` pickup with zero keypresses.
   - **Cloudbase Windows:** Boot Shoal's live image `VirtualISO` carrying a >4 GiB `.raw.gz` image + `config-2` files in QEMU/OVMF, verify `isofs` reads the full multi-extent file without truncation, `select_disk` + `image_write` + `config_drive` complete with SOL `DONE`, and Windows first boot applies `meta_data.json`/`user_data` from the `config-2` partition.
3. **Real Hardware Validation:**
   - Test single-CD boot + SSH `vsp` SOL on **HPE iLO 5/6** (and Dell iDRAC9) for both an ESXi/ESX 9 overlay deploy and a Cloudbase Windows streaming deploy.

---

## 9. Locked Design Decisions

1. **Unified single-CD engines:** Engine 1 (`iso_overlay`), Engine 2 (`live_agent`), and Option 3 (`static_iso`) replace legacy dual-CD `second_media` / `scripted_iso` and the `install_strategy` enum with no backwards-compatibility baggage.
2. **ESXi/ESX SOL marker injection:** Supported via `inject_sol_marker: true` (enabled in built-in `deploy-esxi` / `deploy-esx` workflows, optional for custom workflows).
3. **Workflow input templating:** Workflows render declared `inputs` (`{{.base_iso}}`, `{{.kickstart}}`, etc.) via Go `text/template` at job start while scrubbing `"secret": true` inputs from durable storage.
4. **Compression formats:** Support raw, `.gz` (`compress/gzip`), and `.bz2` (`compress/bzip2`) in pure Go inside `shoal-agent`, plus `.zst` via `zstdcat` in the `containers` live-image rootfs.
