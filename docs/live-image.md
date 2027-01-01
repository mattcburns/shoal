# Live Image & `shoal-guestd` Guide

Shoal's bootable Linux live environment (`live-image/` + `cmd/shoal-agent`) is the **100% air-gapped in-band execution engine** for bare-metal operations over Redfish Virtual Media + Serial-over-LAN (`SOL`).

### Core Design Principles
1. **Real `glibc` Userspace (`debian:bookworm-slim` Squashfs):** Proprietary bare-metal vendor binaries (`perccli`, `storcli`, `ssacli`, `mstflint`/`mlxconfig`, Dell DUPs) dynamically link against `glibc` and expect standard `/dev` + `/run/udev` paths.
2. **100% Air-Gapped by Default (Virtual Media In, SOL Out):** Zero PXE, DHCP, DNS, or guest HTTP callbacks required. Everything (`shoal/guestd.json`, OS disk images, OCI `.tar` containers, firmware payloads) mounts read-only at `/cdrom` (`/mnt/cdrom`) from a single zero-copy `VirtualISO`.
3. **Real-Hardware Boot Resilience Built In (`live-image/build.sh`):**
   - Bundles USB optical (`xhci_hcd`, `ehci_hcd`, `uhci_hcd`, `usb_storage`, `uas`, `sr_mod`, `isofs`), PCI/VirtIO (`virtio_pci`, `virtio_scsi`, `virtio_blk`), NVMe, SATA (`ahci`), and enterprise RAID (`megaraid_sas`, `mpt3sas`, HPE `smartpqi` & `hpsa`) kernel modules in `initrd.gz`.
   - Polls `/dev/sr0..sr3` for up to **30 seconds** so slow BMC emulated USB CD-ROMs and servers with an empty physical DVD drive at `/dev/sr0` (placing Virtual Media at `/dev/sr1`) always mount cleanly.
   - Configures Podman (`live-image/storage.conf`) with `driver = "vfs"` on `/run/containers/storage` (`tmpfs`), avoiding nested-`overlayfs` failures inside the live RAM-disk.
   - On amd64 UEFI, GRUB loads the kernel with `linuxefi`/`initrdefi` so the kernel EFI stub runs even when Secure Boot is off. That handoff is what publishes the firmware TPM event log to `/sys/kernel/security/tpm0/binary_bios_measurements`. The initramfs and live init copy that log by reading it, because securityfs reports a zero `stat` size.
4. **Unprivileged, Loop-Free Builds:** Built via `docker buildx` (`grub-mkstandalone` + `mtools` + `mksquashfs` + `xorriso`) with zero `--privileged` containers, zero `sudo`, and zero `mount -o loop`.

---

## 1. How `shoal-guestd` (`cmd/shoal-agent`) Works

`cmd/shoal-agent` is a CGO-free static Linux binary (`CGO_ENABLED=0 GOOS=linux GOARCH=amd64`) baked into the live ISO that runs the **interactive, zero-network SOL JSON-RPC responder (`shoal-guestd`)** used by `shoal guest {boot-live,exec,stream-image,put-file,get-file}` and `shoal verify inband`.

### Automatic Boot & Read-Only Safety Guard
- When `shoal guest boot-live` composes a `VirtualISO`, it overlays `/shoal/guestd.json` (`{"mode":"guestd","read_only_disks":false}` — or `true` when the job lease lacks `-allow-destructive`) alongside any requested OS images, OCI `.tar` archives, or firmware payloads.
- `/sbin/shoal-live-init` (or initramfs `/init` in `slim` flavor) mounts `/cdrom`, pre-loads any offline `.tar` container images into `podman`, configures the active serial UART (`stty 115200 -echo -icanon`), and launches `shoal-agent -mode guestd`.
- When `-ro-disks` (`"read_only_disks": true` or `shoal.ro=1` on `/proc/cmdline`) is active, `shoal-guestd` runs `blockdev --setro` on non-removable local disks and rejects `stream_image` calls at the daemon level.

### Supported SOL RPC Methods
See **[SOL Marker Protocol & Parser Specification](sol-protocol.md)** for the `<80`-column CRC32/SHA-256 + `SHOAL_NACK` wire framing:
- **`ping`** — Returns `GuestHello` (`os`, `arch`, `hostname`, `cdrom_mount`, `cdrom_files`, `read_only_disks`).
- **`exec`** — Executes any binary in the live rootfs (`lsblk -J`, `sgdisk`, `mkfs.vfat`, `mkfs.ext4`, `mkfs.btrfs`, `efibootmgr`, `nvme`, `smartctl`, `ethtool`, `ipmitool`) **or** runs an air-gapped OCI `.tar` archive (`-container /cdrom/oci/tool.tar`) via `podman` with the full `hardware` mount profile.
- **`stream_image`** — Streams `.raw`, `.gz`, `.bz2`, or `.zst`/`.zstd` images directly from `/cdrom/...` to `/dev/...` (supporting >4 GiB ISO9660 Level 3 multi-extent files) using 1 MiB buffers, computing the uncompressed `sha256`, `fsync`ing the block device, and running `partprobe` + `udevadm settle`.
- **`put_file` / `get_file`** — Uploads or downloads small config/state files (e.g. `meta-data`, `user-data`, `network-config`, `/shoal/work/vars.json`) directly over SOL frames without rebuilding the ISO.
- **`inband_check`** — Evaluates deterministic pre-reboot assertions (`file_exists`, `file_sha256`, `file_contains`, `json_valid`, `gpt_or_mbr`, `partlabel_exists`, `cmd_zero`).

---

## 2. Zero-Copy Single-ISO `VirtualISO` Overlays

Extract `shoal-live-image-amd64.tar.gz` once into a folder and set `SHOAL_LIVE_IMAGE_DIR`:
```bash
export SHOAL_LIVE_IMAGE_DIR=~/.shoal/live-image
export SHOAL_ISO_BASE_URL=http://<shoal-host>:8088/iso
```

When `shoal guest boot-live` or `shoal media compose-iso` runs, Shoal (`internal/common/seediso.ComposeVirtualISO`) synthesizes a **zero-copy El Torito (UEFI + BIOS) `VirtualISO`** backed directly by the shared `SHOAL_LIVE_IMAGE_DIR`, `SHOAL_ISO_DIR`, and `blobs/`/`oci-cache/` files on disk:
- **0 bytes of duplicated per-job ISO storage** — serves `GET`/`HEAD`/`Range` (`206 Partial Content`) from `/iso/mounts/<mount-id>.iso` via `io.ReadSeeker`, emitting `media.first_byte_read` and `media.progress` events as the BMC streams sectors.
- **Works on every single-CD BMC** (HPE iLO, Supermicro, Dell iDRAC, Lenovo XCC, OpenBMC, `sushy-tools`).
- **ISO9660 filename note:** Standard ISO9660 identifiers normalize `-` to `_` (e.g. `-overlay oci/hw_tool.tar=<blob>` mounts at `/cdrom/oci/hw_tool.tar`, while extensions like `images/ubuntu.raw.gz` preserve `.raw.gz` cleanly).

---

## 3. Air-Gapped OCI Hardware Containers (`PodmanRunner`)

To package proprietary vendor CLI tools (`perccli`, `storcli`, `mlxup`, custom hardware probes) without baking them into the base live image:

1. Stage the vendor tool container tarball with `blob.fetch` or `blob.put` (`oras`/`skopeo` can pull the image externally):
   ```bash
   OCI_BLOB="$(shoal blob fetch -job "$JOB_ID" -source /path/to/perccli.tar | jq -r '.blob.blob_id')"
   ```
2. Overlay the cached `.tar` onto the `VirtualISO` and execute it over SOL:
   ```bash
   shoal guest boot-live -job "$JOB_ID" -overlay "oci/perccli.tar=${OCI_BLOB}"
   shoal guest exec -job "$JOB_ID" -container /cdrom/oci/perccli.tar -- /opt/MegaRAID/perccli/perccli64 /c0 show J
   ```

`PodmanRunner` automatically mounts the host paths bare-metal tools expect (`--privileged --pid=host --net=host --ipc=host`, `/dev`, `/sys`, `/run/udev`, `/lib/modules:ro`, and `/shoal/work` with `SHOAL_WORK_DIR=/shoal/work` + any keys from `/shoal/work/vars.json` injected as `SHOAL_VAR_<KEY>`).

---

## 4. Kernel Command-Line Overrides & Dual/HTTPS Guest Transport

- `shoal.ro=1` (or `shoal.ro=true`) — forces `shoal-guestd` read-only disk protection regardless of `guestd.json`.
- `shoal.net=dhcp` — brings up host NICs via DHCP in the `containers` flavor when networked servicing is explicitly desired.
- `guestd.json` (`-config` auto-discovered at `/mnt/cdrom/shoal/guestd.json`) — supports optional `"transport": "sol|dual|https"`, `"api_url"`, single-use `"bootstrap_token"` (`gtok_...`), pinned `"ca_sha256"`, and `"network"` (`dhcp` or `static` + optional 802.1Q `vlan`). **SOL remains the primary default**; `dual` runs HTTPS alongside SOL with automatic fallback on disconnect.
- BYO-iPXE boot (`shoal.url`, `shoal.token`, optional `shoal.ca_sha256`, `shoal.transport`) — when `squashfs` is absent and `shoal.url=` is set on `/proc/cmdline`, initramfs `/init` launches `shoal-agent` directly so `vmlinuz` + `initrd.gz` boot cleanly without a Virtual Media CD-ROM.

---

## 5. Building the Live ISO & Live-Image Bundle

All Linux packaging is isolated inside [`live-image/Dockerfile`](../live-image/Dockerfile) and [`live-image/build.sh`](../live-image/build.sh):

### Flavors (`SHOAL_LIVE_FLAVOR`)
- **`containers` (default):** Minimal Debian `glibc` squashfs rootfs (`live/filesystem.squashfs` + `dm-verity` Merkle tree `live/filesystem.squashfs.verity`) with `podman`, `crun`, `udev`, `gdisk` (`sgdisk`), `dosfstools`, `e2fsprogs`, `btrfs-progs`, `zstd`, `efibootmgr`, `nvme-cli`, `smartmontools`, `pciutils`, `ethtool`, `ipmitool`, `iproute2`, `cryptsetup-bin` (`veritysetup`), `hdparm`, `sg3-utils`, `mokutil`, `sbsigntool`, `ca-certificates`, and `shoal-agent`. Includes TPM 2.0 (`tpm_tis`, `tpm_crb`), `dm_verity`, and CC (`ccp`, `sev-guest`, `tdx-guest`) kernel modules.
- **Secure Boot UEFI chain:** Uses Debian's Microsoft-signed `shimx64.efi.signed` + `mmx64.efi` + `grubx64.efi.signed` (or optional customer-PK signing via `SHOAL_LIVE_SIGN_KEY` + `SHOAL_LIVE_SIGN_CERT`). Initramfs `/init` opens `filesystem.squashfs` through `dm-verity` using the embedded root hash and records verification state in `/etc/shoal-verity.status`.
- **`slim`:** Fast-boot initramfs only (`busybox-static` + `shoal-agent` + storage modules) for lightweight inspection and image streaming without container runtime overhead.

### Outputs
- **`shoal-live-amd64.iso`**: Standalone dual-boot (UEFI El Torito `efiboot.img` + BIOS `isolinux`) live ISO.
- **`shoal-live-image-amd64.tar.gz`**: Extracted component bundle (`vmlinuz`, `initrd.gz`, `efiboot.img`, `isolinux.bin`, `ldlinux.c32`, `filesystem.squashfs`, `shoal-agent`) backing `SHOAL_LIVE_IMAGE_DIR`.
- **`SHA256SUMS`**: SHA-256 digests for both artifacts.

### Build Locally or via GitHub Actions
- **GitHub Actions:** Run **[`.github/workflows/live-image.yml`](../.github/workflows/live-image.yml)** via **Actions → Live Image → Run workflow** (or push a `v*` git tag).
- **Local Docker Buildx:**
  ```bash
  docker buildx build \
    --file live-image/Dockerfile \
    --target artifacts \
    --build-arg SHOAL_LIVE_FLAVOR=containers \
    --output type=local,dest=./dist \
    .
  ```
