# Design: Zero-Copy VirtualISO OS Provisioning Recipes (ESXi 8, ESX 9, Cloudbase Windows, Ubuntu 22.04+, Flatcar)

**Status:** Implemented (`seediso`, `blobstore`, `shoal-guestd`, and `Layer 0` Seed Scripts in `internal/primitives/script/seeds/`)  
**Related:** [../primitives-kernel.md](../primitives-kernel.md), [primitives-foundation-and-playbooks.md](./primitives-foundation-and-playbooks.md), [../live-image.md](../live-image.md), [../sol-protocol.md](../sol-protocol.md)  
**Scope:** Defining how all five primary bare-metal target OSes (**VMware ESXi 8**, **VMware ESX 9**, **Cloudbase Windows Server**, **Ubuntu 22.04+**, and **Flatcar Container Linux**) — plus pass-through firmware/diagnostic ISOs — provision over a **single Redfish Virtual Media CD + Serial-over-LAN (`SOL`)** using Shoal's `media.compose-iso` and `shoal-guestd` primitives, whether driven dynamically by an AI agent or deterministically via `Layer 0` seed scripts (`script.json` + `files/`).

---

## 1. Unified OS Support Matrix (One Kernel, Three Media Patterns)

Every OS pattern below runs on the exact same `Primitives Kernel` (`internal/primitives`) with **zero PXE/DHCP/TFTP**, **zero guest-to-Shoal HTTP callbacks**, and **zero duplicated ISO disk storage**:

| # | Target OS | Pattern on Primitives Kernel | Shared Base Artifact (`SHOAL_ISO_DIR` / `blob.fetch`) | Per-Host Config Delivery (RAM-Only Secrets Supported) | Verification (`verify.*`) |
|---|---|---|---|---|---|
| 1 | **VMware ESXi 8** | **Vendor ISO Overlay** (`media.compose-iso -base <iso_blob>`) | Official ESXi 8 ISO (unmodified) | Overlay `/efi/boot/boot.cfg` + `/boot.cfg` (`ks=cdrom:/KS.CFG`) + `/KS.CFG` (`{{secret:...}}`) | `%post` `DONE` on `uart0` + `oob.sol` / `oob.kvm` + `oob.bmc_hygiene` |
| 2 | **VMware ESX 9** | **Vendor ISO Overlay** (`media.compose-iso -base <iso_blob>`) | Official ESX 9 ISO (unmodified, UEFI-only) | Overlay `/efi/boot/boot.cfg` + uppercase `/KS.CFG` in RAM | `%post` `DONE` on `uart0` + `oob.sol` / `oob.kvm` + `oob.bmc_hygiene` |
| 3 | **Windows Server (Cloudbase)** | **Live-Image Stream** (`guest.boot-live` + `guest.stream-image`, `sol`/`dual`/`https`) | Cloudbase/OpenStack Windows image (`.raw`/`.gz`/`.bz2`/`.zst`/`.xz`/`.qcow2`/`.vhdx`/`.vhd`/`.vmdk`; >4 GiB via ISO9660 Level 3, converted via `qemu-img convert -O raw` when needed) | `files/seed-config2.sh` (GPT `sgdisk -e` or MBR `sfdisk` + 32 MiB FAT32 `config-2` partition at end of disk, `/openstack/latest/{meta_data.json,network_data.json,user_data}` with optional `public_keys`, custom `network_data_json`, and `#ps1_sysnative` `user_data_ps1`) | `oob.inband_guest` (`gpt_or_mbr`, `json_valid` on `meta_data.json` & `network_data.json`, `file_exists` on `user_data`) + `oob.bmc_hygiene` |
| 4 | **Ubuntu 22.04+ (22.04 / 24.04)** | **Live-Image Stream** *(recommended)* or **Vendor ISO Overlay** (Subiquity) | Ubuntu Cloud Image (`.raw.gz`) *or* Official Live-Server ISO | 32 MiB FAT32 `CIDATA` / `config-2` partition *or* `/nocloud/{user-data,meta-data}` ISO overlay | `oob.inband_guest` + `<hostname> login:` (`oob.sol`) + `oob.bmc_hygiene` |
| 5 | **Flatcar Container Linux** | **Live-Image Stream** (`guest.boot-live` + `guest.stream-image`) | Official `flatcar_production_image.bin.bz2` (unmodified) | Mount existing `PARTLABEL=OEM` → `guest.put-file` `/config.ign` + touch `flatcar/first_boot` on ESP | `oob.inband_guest` (`json_valid` on `config.ign`) + `oob.sol` + `oob.bmc_hygiene` |
| — | **Firmware / Rescue ISOs** | **Direct Capability Expose** (`blob.expose` + `media.insert`) | HPE SPP, Dell SUU, or custom diagnostic ISO | Self-contained | `console.expect` / `oob.bmc_hygiene` |

```mermaid
flowchart TB
    subgraph PatternA["Pattern A: Vendor Installer Overlay (`media.compose-iso -base <blob_id>`)"]
        V_ISO["Unmodified Vendor ISO<br/>(ESXi 8, ESX 9, RHEL, Ubuntu Subiquity)"] --> IDX["seediso.IndexISO<br/>(cached ISO9660 + El Torito tree)"]
        KS["RAM Overlays (`KS.CFG`, `boot.cfg`, `nocloud/*`)<br/>with server-side `{{secret:...}}` interpolation"] --> COMP_A["ComposeVirtualISO<br/>(~200 KB RAM metadata, 0 disk copy)"]
        IDX --> COMP_A
    end

    subgraph PatternB["Pattern B: Interactive Live-Image Streaming (`guest.boot-live` + `shoal-guestd`)"]
        LIVEIMG["Shared `SHOAL_LIVE_IMAGE_DIR`<br/>(kernel + initrd + Debian squashfs)"] --> COMP_B["ComposeVirtualISO (`base=shoal-live`)<br/>(ISO9660 Level 3 multi-extent >4 GiB)"]
        DISKIMG["Shared OS Image (`.raw.gz`, `.bin.bz2`, `.raw.zst`)<br/>+ Optional OCI Hardware Containers (`.tar`)"] --> COMP_B
    end

    COMP_A --> MOUNT["/iso/mounts/&lt;mount_id&gt;.iso<br/>Observed HTTP Range Server (`media.first_byte_read`)"]
    COMP_B --> MOUNT
    MOUNT -- "Single Redfish Virtual Media CD" --> BMC["BMC (iLO / iDRAC / Supermicro / Lenovo / sushy)"]
    BMC <-->|"Full-Duplex SOL (`shoal-guestd` RPC + Markers)"| KERNEL["Shoal Primitives Kernel<br/>(`verify.*` -> `EnsureCleanExit` -> `VerificationReceipt`)"]
```

---

## 2. Pattern A: Zero-Copy Vendor ISO Overlay (VMware ESXi 8, ESX 9, RHEL, Subiquity)

### 2.1 How `seediso.ComposeVirtualISO` Implements It (`internal/common/seediso/overlay.go`)
An official 600 MB ESXi/ESX or 3 GB Linux installer ISO is **99.99% static**; only ~10 KB of boot arguments and unattended answer files change per server:

1. **Inspect & index base ISO without copying payloads (`shoal blob inspect-iso` / `seediso.IndexISO`):**
   - Reads the Primary Volume Descriptor (sector 16), El Torito Boot Record (sector 17), Boot Catalog (UEFI entry + optional BIOS entry), and directory tree to record `(path, fileOffset, size)` for every file.
   - `shoal blob inspect-iso -blob <id> -read-path efi/boot/boot.cfg` lets an agent read the vendor ISO's exact original `boot.cfg` or `grub.cfg` in milliseconds so it preserves vendor `kernelopt=` flags instead of guessing!
2. **Synthesize per-job `VirtualISO` in memory (`shoal media compose-iso -base <blob_id>`):**
   - Replaces matching paths (`/efi/boot/boot.cfg`, `/boot/grub/grub.cfg`) with patched in-RAM bytes and injects new files (`/KS.CFG`, `/nocloud/user-data`), interpolating any `{{secret:...}}` tokens strictly inside `shoal serve` RAM.
   - Rebuilds only the ~200 KB ISO9660 directory records + El Torito catalog while backing every unchanged `.v00`/squashfs/RPM extent directly from the shared base ISO file via `io.ReaderAt` + `fileOffset`.

### 2.2 VMware ESXi 8 & ESX 9.0 (VCF 9) Specifics & Quirks
- **UEFI-Only ESX 9 Compatibility:** Broadcom deprecated vSphere Auto Deploy in VCF/ESX 9.0 and dropped Legacy BIOS boot on modern platforms. `IndexISO` and `ComposeVirtualISO` treat the El Torito BIOS entry and root `/boot.cfg` as **optional**, overlaying UEFI-only ESX 9 ISOs (`/efi/boot/boot.cfg` + `efiboot.img`) cleanly.
- **UEFI Secure Boot Preserved:** `mboot.efi` (`BOOTX64.EFI`) verifies signatures on `.v00` VIB modules and the kernel — **not** on `boot.cfg` or `KS.CFG`. Overlaying `boot.cfg` (`ks=cdrom:/KS.CFG`) and `/KS.CFG` works with **UEFI Secure Boot enabled**.
- **Uppercase `/KS.CFG` & SATA Virtual CD:** ESX 9's `weasel` installer can be case-sensitive on `ks=cdrom:/KS.CFG` and lacks legacy IDE CD drivers; `ComposeVirtualISO` emits uppercase ISO9660 `KS.CFG;1`, and `lab/` uses SATA/SCSI optical drives.
- **Vendor-Customized ESXi `efiboot.img` Check:** Standard Broadcom ISOs read `/efi/boot/boot.cfg` from the ISO9660 root, whereas occasional OEM-customized ISOs embed an internal `boot.cfg` inside the 4 MB FAT `efiboot.img` (`BaseISOIndex.EmbeddedEFICfg` surfaces this during `blob.inspect-iso`).
- **Two-Boot RAID Prep + ESXi Install:** When hardware RAID must be configured before ESXi installs, an agent (or `deploy-esx` script) simply runs:
  1. `shoal guest boot-live -overlay oci/perccli.tar=<blob>` → `shoal guest exec -container /cdrom/oci/perccli.tar -- ...` → `shoal media eject`
  2. `shoal media compose-iso -base <esx_iso> -overlay ...` → `shoal media insert` → `ForceRestart` → `shoal console expect`!
- **SOL Completion & Progress Activity:** Append `gdbPort=none logPort=com1` to `kernelopt=` in `boot.cfg` and emit a terminal marker in `%post`:
  ```sh
  %post --interpreter=busybox
  echo "SHOAL|1|1|$(date -u +%Y-%m-%dT%H:%M:%SZ)|DONE|100|OK|esx kickstart complete" > /dev/char/serial/uart0
  ```

### 2.3 Linux Installer ISO Overlays (RHEL / Rocky / Alma & Ubuntu Subiquity)
- **RHEL / Rocky / AlmaLinux:** Read `/EFI/BOOT/grub.cfg` via `blob.inspect-iso`, append `inst.ks=cdrom:/KS.CFG console=ttyS0,115200n8`, and overlay `/KS.CFG` with `%post` writing `DONE` to `/dev/ttyS0`.
- **Ubuntu Live-Server (Subiquity):** Read `/boot/grub/grub.cfg`, append `autoinstall ds=nocloud;s=/cdrom/nocloud/ console=ttyS0,115200n8`, and overlay `/nocloud/meta-data` + `/nocloud/user-data`.

---

## 3. Pattern B: Zero-Copy Live-Image Streaming (`shoal-guestd`)

For disk-imageable OSes (**Cloudbase Windows Server**, **Ubuntu 22.04+ Cloud Images**, and **Flatcar Container Linux**), streaming a compressed raw image through `shoal-guestd` is faster (~12s in KVM lab; ~3–8m for 5 GiB over physical iLO/iDRAC HTTP Virtual Media), hardware-inspectable (`lsblk -J` before touching any disk!), and avoids installer UIs completely.

### 3.1 Built-In `seediso` & `shoal-guestd` Capabilities Already Implemented
1. **ISO9660 Level 3 Multi-Extent (>4 GiB Files in `internal/common/seediso`):**
   - Whenever an overlaid OS image (e.g. a 5–8 GiB Cloudbase Windows `.raw.gz`/`.raw.zst`) exceeds `0xFFFFF800` bytes (~4 GiB), `ComposeVirtualISO` emits consecutive `0x80` multi-extent ISO9660 directory records backed by a single contiguous `io.ReaderAt` file slice. Linux's `isofs` mounts and streams the full >4 GiB file transparently with constant ~1 MiB RAM usage.
2. **Multi-Format Decompression, Virtual Disk Conversion & Checksummed Disk Write (`guest.stream-image`):**
   - `shoal-guestd` natively decompresses `.raw`, `.gz` (`compress/gzip`), `.bz2` (`compress/bzip2`), `.zst`/`.zstd` (`zstdcat`), and `.xz` (`xzcat`), and automatically detects Cloudbase/OpenStack virtual disk containers (`.qcow2`, `.vhdx`, `.vhd`, `.vmdk`, raw or compressed, by magic bytes or suffix) to convert them directly to target block devices via `qemu-img convert -O raw`. Raw/decompressed streams write in 1 MiB chunks, computing uncompressed `sha256`, calling `fsync()`, and running `partprobe` + `udevadm settle`.
3. **Live Partitioning & First-Boot Seeding Without Rebuilding `live-image/`:**
   - Because `live-image` includes `sgdisk`, `parted`, `mkfs.vfat`, `mkfs.ext4`, `mkfs.btrfs`, and `efibootmgr` — and `shoal-guestd` exposes `guest.exec` + `guest.put-file` + `verify.inband` — per-OS seed logic lives cleanly in **Agent Guidance & `Layer 0` Scripts (`script.json` + `files/`)** rather than hardcoded Go builtins:

| Target OS | Post-`stream-image` Seeding Steps (Executed via `guest.exec` + `guest.put-file`) | Pre-Reboot `verify.inband` Checks |
|---|---|---|
| **Cloudbase Windows Server** | `sgdisk -e <disk>` → `sgdisk -n 0:-32M:0 -t 0:0700 -c 0:config-2 <disk>` → `mkfs.vfat -F 32 -n config-2 <part>` → mount & `put-file` `/openstack/latest/{meta_data.json,network_data.json,user_data}` (`#ps1_sysnative`). Placing `config-2` at `-32M:0` (end of disk) leaves contiguous space for Cloudbase-Init's `ExtendVolumesPlugin` to grow `C:\`! | `gpt_or_mbr:<disk>`, `partlabel_exists:config-2`, `json_valid` on `meta_data.json` |
| **Ubuntu 22.04 / 24.04 Cloud Image** | `sgdisk -e <disk>` → create 32 MiB FAT32 partition at `-32M:0` labeled `CIDATA` (`cidata` partlabel) → mount & `put-file` `meta-data`, `user-data` (`#cloud-config`), and `network-config` *(include `optional: true` on air-gapped links so `systemd-networkd-wait-online` never stalls first boot!)*. | `gpt_or_mbr:<disk>`, `partlabel_exists:cidata`, `file_exists` on `user-data` |
| **Flatcar Container Linux (`.bin.bz2`)** | Stream unmodified `flatcar_production_image.bin.bz2` → `sgdisk -e <disk>` → mount existing `PARTLABEL=OEM` (`ext4`/`btrfs` modules included) → `put-file` `/config.ign` + ensure `flatcar/first_boot` on `PARTLABEL=EFI-SYSTEM`. | `gpt_or_mbr:<disk>`, `partlabel_exists:OEM`, `json_valid` on `config.ign` |

### 3.2 Unmodified Microsoft Windows Setup ISOs (UDF 1.02 — Implemented)
Cloudbase Sysprep'd `.raw`/`.qcow2`/`.vhdx`/`.vhd` images avoid Windows Setup ISOs and WinPE entirely. For environments that boot unmodified Microsoft Windows Setup UDF 1.02 ISOs directly, `internal/common/seediso/udf.go` provides pure-Go zero-copy ECMA-167 / UDF 1.02 indexing and root-append overlay (`autounattend.xml` + nested overlays + automatic El Torito `LoadRBA` patching to `/efi/microsoft/boot/efisys_noprompt.bin`, overrideable via `PreserveBootPrompt`), transparently exposed behind `blob.inspect-iso` (`is_udf`, `no_prompt_boot_path`) and `media.compose-iso`.

---

## 4. Security & Ephemeral Secret Hygiene

- **Zero Secrets Written to Disk:** Kickstart root hashes (`rootpw --iscrypted`), Windows `admin_pass`, SSH keys, and Ignition tokens are stored via `shoal blob put -secret` (held strictly in `shoal serve` RAM) and injected via `{{secret:<name>}}` when serving `/iso/mounts/<mount_id>.iso` or executing `guest.put-file`.
- **Debug ISO Dump Warning:** Whenever `SHOAL_ISO_DEBUG_DIR` is enabled on a job that interpolates `{{secret:...}}` overlays, `shoal serve` logs a structured `WARN` noting that the debug dump contains rendered per-host credentials.
- **Immediate Teardown on Lease Exit:** Completing or canceling the job unregisters `/iso/mounts/<mount_id>.iso` (`404` immediately) and purges the job's RAM secret map.
