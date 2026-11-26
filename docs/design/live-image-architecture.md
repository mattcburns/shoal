# Design: Shoal Live Image Architecture, Build Pipeline & Extension Model

**Status:** Approved — Aligned with Architecture Suite  
**Related:** [virtual-iso-overlay.md](./virtual-iso-overlay.md), [lifecycle-workflows.md](./lifecycle-workflows.md), [firmware-and-config.md](./firmware-and-config.md), [resilience-and-failure-modes.md](./resilience-and-failure-modes.md), [sol-protocol.md](../sol-protocol.md)  
**Scope:** Defining how Shoal's bootable Linux live environment (`live-image/` + `cmd/shoal-agent`) works at runtime on physical bare-metal servers, how it is built reproducibly without root or loop mounts, and the four-tier model for extending it without turning image maintenance into a bottleneck.

---

## 1. Purpose & Design Principles

Shoal's live image is the **in-band execution engine (`live_agent`)** for bare-metal operations that cannot happen out-of-band over Redfish:
- Streaming OS disk images (**Cloudbase Windows**, **Ubuntu 22.04+ cloud images**, **Flatcar**) + writing `config-2` / `OEM` Ignition partitions
- Running vendor hardware & firmware CLIs (`perccli`, `storcli`, `ssacli`, `mlxconfig`/`flint`, `nvme-cli`, Dell Linux DUPs)
- Deep hardware inspection (`inspect` with `deep: true`), disk wiping/cleaning (`clean` / `deprovision`), and interactive SOL troubleshooting (`rescue`)

### Four Non-Negotiable Principles
1. **Real `glibc` Userspace (Why Debian + Squashfs Instead of `u-root` or Alpine `musl`):** Proprietary vendor binaries (`perccli`, `ssacli`, `storcli`, `mstflint`, Dell DUPs) dynamically link against `glibc` and expect standard udev/sysfs paths. A minimal `debian:bookworm-slim` squashfs rootfs runs vendor tools unmodified, both inside OCI containers and directly in `rescue` shells.
2. **100% Air-Gapped by Default (Virtual Media In, SOL Out):** Never requires PXE, DHCP, DNS, or internet access on the bare-metal host. Everything needed for a job (`plan.json`, OCI container `.tar`s, disk images, firmware payloads, `config-2`/`ignition`) is mounted read-only on `/cdrom` via Shoal's zero-copy `VirtualISO`.
3. **Immutable Base Image, Per-Job Customization:** Operators almost **never** rebuild the live image. Per-job workflows, containers, payloads, and configs are overlaid dynamically at boot time via `seediso.BuildBootableVirtualISO`.
4. **Unprivileged, Reproducible Builds:** Building the live ISO and `SHOAL_LIVE_IMAGE_DIR` bundle requires **zero `--privileged` Docker flags, zero `sudo`, and zero `mount -o loop`** — running cleanly in standard GitHub Actions runners or any developer container engine.

---

## 2. Runtime Architecture & Boot Sequence

### 2.1 VirtualISO Filesystem Layout Seen by the Host
When `Orchestrator` assembles a per-job `live_agent` `VirtualISO` from `SHOAL_LIVE_IMAGE_DIR` + per-job extents:

```text
/mnt/cdrom  (symlinked at /cdrom)
├── boot/
│   ├── vmlinuz                      # Debian amd64 kernel (shared on disk)
│   ├── initrd.gz                    # BusyBox bootstrap initramfs (shared on disk)
│   ├── efiboot.img                  # FAT UEFI El Torito image with standalone GRUB (shared)
│   └── isolinux/                    # Legacy BIOS El Torito bootloader + patched Boot Info Table
├── live/
│   └── filesystem.squashfs          # Read-only Debian glibc + podman + shoal-agent rootfs (shared)
├── oci/
│   └── *.tar                        # Per-job OCI container archives from ~/.shoal/oci-cache/ (shared)
├── images/
│   └── <os-image>.raw.{gz,bz2,zst}  # Optional OS disk image (>4 GiB via ISO9660 Level 3, shared)
├── payloads/
│   └── <firmware-or-tool>           # Optional zero-copy firmware/tool payloads (shared)
└── shoal/
    ├── plan.json                    # Per-job step manifest (RAM-only)
    ├── vars.json                    # Optional initial / carried-over multi-boot variables (RAM-only)
    ├── config-drive/                # Optional Cloudbase-Init / cloud-init files (RAM-only)
    └── ignition/config.ign          # Optional Flatcar Ignition file (RAM-only)
```

### 2.2 End-to-End Boot & Execution Flow

```mermaid
flowchart TD
    FW["Host Firmware (UEFI or Legacy BIOS)<br/>Redfish Virtual Media CD"] --> BL["Bootloader<br/>UEFI: efiboot.img (GRUB) | BIOS: isolinux<br/>cmdline: console=tty0 console=ttyS0,115200n8 console=ttyS1,115200n8"]
    BL --> INITRD["Stage 1: initrd.gz (/init)<br/>1. Load USB/SATA/NVMe/RAID/isofs/squashfs/overlay/btrfs/ext4 modules<br/>2. Poll /dev/sr* (up to 30s) for ISO volume / filesystem.squashfs<br/>3. Mount squashfs (ro) + tmpfs upperdir -> overlayfs /newroot<br/>4. Move /mnt/cdrom + symlink /cdrom -> switch_root"]
    INITRD --> LIVEINIT["Stage 2: /sbin/shoal-live-init (Debian glibc rootfs)<br/>1. Mount /proc, /sys, /dev, /dev/pts, /dev/shm<br/>2. Start systemd-udevd + udevadm trigger & settle<br/>3. Detect active SOL port (/proc/cmdline console=ttyS0|ttyS1)<br/>4. podman load -i /cdrom/oci/*.tar (vfs on tmpfs)<br/>5. Run /usr/local/bin/shoal-agent -plan /cdrom/shoal/plan.json"]
    LIVEINIT --> AGENT["Stage 3: shoal-agent<br/>• Emits BOOT + 15s HEARTBEAT markers on SOL<br/>• Executes builtin & podman steps sequentially<br/>• Resolves & persists /shoal/work/vars.json"]
    AGENT --> EXIT{"Terminal / Control Phase"}
    EXIT -- "DONE" --> DONE["sync -> wait for Orchestrator reset/eject<br/>(fallback poweroff after safety timeout)"]
    EXIT -- "REBOOT_REQUIRED" --> REBOOT["sync -> wait for Orchestrator ForceRestart / PowerCycle"]
    EXIT -- "RESCUE_READY" --> RESCUE["Spawn interactive root shell on active SOL tty<br/>until Orchestrator unrescue"]
    EXIT -- "ERROR (non-zero)" --> HALT["Hold console open (no auto-poweroff) so KVM screenshot<br/>& SOL tail stay visible until Orchestrator cleanup"]
```

### 2.3 Critical Real-Hardware Details Built Into Boot
1. **BMC Virtual USB CD-ROM Enumeration (`usb_storage` + Retry Loop):**
   - Physical BMCs (HPE iLO, Dell iDRAC, Supermicro, Lenovo XCC) present Redfish Virtual Media to the host OS as an **emulated USB 2.0/3.0 optical drive**, which can take **3–15 seconds** over HTTP Virtual Media to enumerate — and may appear as `/dev/sr1` if a physical DVD drive occupies `/dev/sr0`.
   - `initrd.gz` **must** bundle USB host + storage modules (`xhci_hcd`, `xhci_pci`, `ehci_hcd`, `ehci_pci`, `uhci_hcd`, `usb_storage`, `uas`, `sr_mod`, `cdrom`, `isofs`) alongside SATA/NVMe/RAID modules, and poll all `/dev/sr*` block devices for up to **30 seconds** until `/mnt/cdrom/live/filesystem.squashfs` (or `shoal/plan.json` in `slim` flavor) is found.
2. **Serial Port Auto-Selection (`ttyS0` vs. `ttyS1`):**
   - HPE iLO (`vsp`) and KVM typically route SOL to `COM1` (`/dev/ttyS0`), whereas many **Dell PowerEdge / iDRAC** servers route SOL to `COM2` (`/dev/ttyS1`)!
   - `shoal-live-init` inspects `/proc/cmdline` / sysfs UART status (or tees `shoal-agent` output to both `/dev/ttyS0` and `/dev/ttyS1` when both exist) so `SHOAL|1|...` markers never go dark due to a `COM1`/`COM2` mismatch.
3. **Podman `vfs` Storage on `tmpfs` (`live-image/storage.conf`):**
   - Because `/` is already an `overlayfs` (`squashfs` lower + `tmpfs` upper), running `podman` with its default `overlay` driver causes nested-overlayfs mount failures on Linux.
   - [`live-image/storage.conf`](../../live-image/storage.conf) configures `driver = "vfs"` with `graphroot = "/run/containers/storage"` (`tmpfs`), guaranteeing 100% reliable rootless/privileged container execution in RAM.
   - **Host RAM sizing:** The `containers` flavor uses ~250 MB RAM at idle plus uncompressed container size in `/run/containers/storage` during execution (4 GiB+ host RAM recommended; bare-metal servers typically have 32 GiB–1 TiB+).

### 2.4 Flavors & Build Outputs

| Flavor (`SHOAL_LIVE_FLAVOR`) | Footprint | What's Included | Supported Builtins / Features |
|---|---|---|---|
| **`containers` (Default)** | ~200 MB | `vmlinuz` + `initrd.gz` + Debian `glibc` `filesystem.squashfs` (`podman`, `udev`, `sgdisk`, `mkfs.vfat`, `btrfs`/`ext4`, `nvme-cli`, `zstd`, `smartctl`, `ethtool`, `ipmitool`, `shoal-agent`) | **All features:** OCI container actions, `select_disk`, `wipe`, `image_write` (raw/`.gz`/`.bz2`/`.zst`), `config_drive`, `ignition`, `inspect` (`deep`), `rescue` |
| **`slim` (Optional)** | ~35 MB | `vmlinuz` + BusyBox `initrd.gz` + static `shoal-agent` only (no squashfs, no `podman`) | Lightweight `simulate`, `wipe`, and raw/`.gz`/`.bz2` `image_write` on memory-constrained VMs/labs |

Every build produces **two synchronized artifacts** (+ `SHA256SUMS`):
1. **`shoal-live-image-amd64.tar.gz`** → Extracted into `SHOAL_LIVE_IMAGE_DIR` on the `shoal` server for zero-copy per-job `VirtualISO` synthesis (`Engine 2`).
2. **`shoal-live-amd64.iso`** → Standalone bootable dual-BIOS/UEFI ISO for manual boot testing or `static_iso` rescue.

---

## 3. Reproducible Build Pipeline (`live-image/`)

Defined in [`live-image/Dockerfile`](../../live-image/Dockerfile), [`live-image/build.sh`](../../live-image/build.sh), and [`.github/workflows/live-image.yml`](../../.github/workflows/live-image.yml):

```text
Stage 1: agent-build (golang:1.24-bookworm)
  └── CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build ./cmd/shoal-agent

Stage 2: rootfs-build (debian:bookworm-slim)
  ├── apt-get install: podman, crun, conmon, udev, kmod, util-linux, gdisk (sgdisk),
  │   dosfstools (mkfs.vfat), btrfs-progs, e2fsprogs, zstd, nvme-cli, pciutils,
  │   smartmontools, ethtool, ipmitool, iproute2, isc-dhcp-client, ca-certificates, busybox-static
  ├── Copy /usr/local/bin/shoal-agent + /etc/containers/storage.conf (vfs on /run/containers)
  └── Strip /var/lib/apt, docs, and manpages to keep squashfs compact

Stage 3: iso-build (debian:bookworm-slim)
  ├── Copy Debian kernel (/boot/vmlinuz-*) + recursively resolve kernel .ko dependencies via modinfo:
  │   • USB Virtual Media: xhci_hcd, xhci_pci, ehci_hcd, ehci_pci, uhci_hcd, usb_storage, uas, usbhid
  │   • Optical & FS:      sr_mod, cdrom, isofs, nls_utf8, nls_iso8859-1, loop, squashfs, overlay, vfat, fat, btrfs, ext4
  │   • Storage & RAID:    ahci, libahci, sd_mod, nvme, virtio_blk, virtio_scsi, megaraid_sas, mpt3sas, smartpqi, hpsa
  │   • Network (rescue):  e1000e, igb, ixgbe, i40e, ice, tg3, bnxt_en, mlx5_core, virtio_net
  ├── Pack initrd.gz (cpio -H newc | gzip -9) and live/filesystem.squashfs (mksquashfs -comp gzip)
  ├── Build UEFI efiboot.img WITHOUT loop mounts (grub-mkstandalone + dd + mkfs.vfat + mtools mcopy)
  ├── Stamp shoal-live-amd64.iso via xorriso (BIOS isolinux + UEFI efiboot.img El Torito)
  └── Pack shoal-live-image-amd64.tar.gz + SHA256SUMS

Stage 4: artifacts (FROM scratch)
  └── Exports only shoal-live-amd64.iso, shoal-live-image-amd64.tar.gz, and SHA256SUMS
```

*(Note the addition of **`smartpqi` and `hpsa`** in the Storage & RAID module list above — those are the Linux kernel drivers for **HPE Smart Array / MR Gen10/Gen11** controllers, essential alongside `megaraid_sas` and `mpt3sas`!)*

### Building Locally or in CI
```bash
# Local build (Windows, macOS, or Linux with Docker Buildx — no root/privileged mode):
docker buildx build \
  --file live-image/Dockerfile \
  --target artifacts \
  --output type=local,dest=./dist \
  .
```
In CI (`.github/workflows/live-image.yml`), every build automatically verifies the El Torito BIOS + UEFI boot catalog via `xorriso -indev dist/shoal-live-amd64.iso -report_el_torito plain` before publishing artifacts.

---

## 4. How to Extend the Live Image (4-Tier Decision Ladder)

Always prefer the **lowest tier** that solves the problem — 95% of hardware customization belongs in **Tier 1** with **zero changes to `live-image/`**:

| Tier | When to Use It | Requires Rebuilding `live-image/`? | How It Works |
|---|---|---|---|
| **Tier 1: OCI Container Action + `/cdrom/payloads/`** *(Default)* | Vendor RAID/NIC/BIOS/firmware CLIs (`perccli`, `ssacli`, `storcli`, `mlxconfig`, `flint`, Dell DUPs, burn-in scripts, custom disk/inspection logic) | **No** | Build a standard `linux/amd64` container image (with optional `org.shoal.action.*` OCI labels), push to your registry, and reference it in a workflow step. `ocipull` caches it on the Shoal server and `VirtualISO` delivers it offline at `/cdrom/oci/*.tar`. Large firmware binaries attach separately via `payloads: [...]` at `/cdrom/payloads/*`. |
| **Tier 2: Pre-Baked Offline Containers** | Air-gapped sites that want heavy baseline containers permanently baked into the base ISO instead of attached per job | Yes (config-only, no code change) | Place `docker save` / `podman save` `.tar` archives into `live-image/images/*.tar` before running `docker buildx build`, and set `"preloaded": true` on those workflow steps. |
| **Tier 3: New `shoal-agent` Go Builtin** | Core, cross-vendor primitives needing zero container overhead, tight SOL framing, and native `GET /v1/primitives` schema discovery (e.g. `select_disk`, `config_drive`, `ignition`) | Yes | Implement the step in `internal/agent/`, register its `PrimitiveSpec`, add unit tests (`go test ./internal/agent/...`), and rebuild `live-image/`. |
| **Tier 4: Base Rootfs Packages or Kernel Modules** | Adding a missing in-tree/out-of-tree Linux kernel `.ko` driver (e.g. a new storage HBA or NIC driver) or a baseline `rescue` CLI tool | Yes | Add Debian packages in `live-image/Dockerfile` (`rootfs-build` or `iso-build` DKMS/driver stage) and add module names to `MODULES` in `live-image/build.sh` (`modinfo` auto-copies all `.ko` dependencies into `initrd.gz`, and full `/lib/modules/<kver>` is copied into `filesystem.squashfs`). |

### Contract Between Tier 1 Containers and `shoal-agent`
Every Tier 1 container run under `profile: "hardware"` (default) gets:
- **Privileges & namespaces:** `--privileged --pid=host --net=host --ipc=host`
- **Host mounts:** `/dev`, `/sys`, `/run/udev`, `/lib/modules:ro`, `/cdrom:ro`, and `/shoal/work` (`SHOAL_WORK_DIR=/shoal/work`)
- **Inputs:** Workflow/step `env` + prior step variables injected as `SHOAL_VAR_<KEY>`
- **Outputs:** Write JSON key/values to `/shoal/work/vars.json` (merged and passed to all subsequent steps, including across `reboot_after: true` reboots!)
- **Liveness:** While the container runs, `shoal-agent` automatically emits 15s `HEARTBEAT` markers on SOL and enforces the step's `timeout` (default `15m`).

---

## 5. Implementation Checklist Captured by This Design

Comparing this spec against the current [`live-image/`](../../live-image/) files highlights five concrete upgrades to include during implementation:
1. **Add USB Virtual Media & HPE RAID kernel modules** in `live-image/build.sh`: `xhci_hcd`, `xhci_pci`, `ehci_hcd`, `ehci_pci`, `uhci_hcd`, `usb_storage`, `uas`, `usbhid`, `smartpqi`, `hpsa`, `i40e`, `ice`, `btrfs`, `ext4`.
2. **Poll `/dev/sr*` for up to 30s** in `initrd` `/init` instead of checking only `/dev/sr0` after a fixed `sleep 2` (handles slow BMC USB CD-ROM enumeration and servers with physical `/dev/sr0` optical drives).
3. **Symlink `/cdrom -> /mnt/cdrom`** and load `/cdrom/shoal/plan.json` + `/cdrom/oci/*.tar`.
4. **Install missing `rootfs-build` packages** in `live-image/Dockerfile`: `gdisk`, `dosfstools`, `btrfs-progs`, `e2fsprogs`, `zstd`, `smartmontools`, `ethtool`, `ipmitool`.
5. **Handle active SOL UARTs (`ttyS0` + `ttyS1`) and exit modes** (`RESCUE_READY` interactive shell, `REBOOT_REQUIRED` wait, and hold-on-error instead of immediate `poweroff -f`).
