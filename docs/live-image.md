# Live Image, `shoal-guestd` & `shoal-agent` Guide

Shoal's bootable Linux live environment (`live-image/` + `cmd/shoal-agent`) is the **100% air-gapped in-band execution engine** for bare-metal operations over Redfish Virtual Media + Serial-over-LAN (`SOL`).

### Core Design Principles
1. **Real `glibc` Userspace (`debian:bookworm-slim` Squashfs):** Proprietary bare-metal vendor binaries (`perccli`, `storcli`, `ssacli`, `mstflint`/`mlxconfig`, Dell DUPs) dynamically link against `glibc` and expect standard `/dev` + `/run/udev` paths.
2. **100% Air-Gapped by Default (Virtual Media In, SOL Out):** Zero PXE, DHCP, DNS, or guest HTTP callbacks required. Everything (`shoal/guestd.json` or `plan.json`, OS disk images, OCI `.tar` containers, firmware payloads) mounts read-only at `/cdrom` (`/mnt/cdrom`) from a single zero-copy `VirtualISO`.
3. **Real-Hardware Boot Resilience Built In (`live-image/build.sh`):**
   - Bundles USB optical (`xhci_hcd`, `ehci_hcd`, `uhci_hcd`, `usb_storage`, `uas`, `sr_mod`, `isofs`), PCI/VirtIO (`virtio_pci`, `virtio_scsi`, `virtio_blk`), NVMe, SATA (`ahci`), and enterprise RAID (`megaraid_sas`, `mpt3sas`, HPE `smartpqi` & `hpsa`) kernel modules in `initrd.gz`.
   - Polls `/dev/sr0..sr3` for up to **30 seconds** so slow BMC emulated USB CD-ROMs and servers with an empty physical DVD drive at `/dev/sr0` (placing Virtual Media at `/dev/sr1`) always mount cleanly.
   - Configures Podman (`live-image/storage.conf`) with `driver = "vfs"` on `/run/containers/storage` (`tmpfs`), avoiding nested-`overlayfs` failures inside the live RAM-disk.
4. **Unprivileged, Loop-Free Builds:** Built via `docker buildx` (`grub-mkstandalone` + `mtools` + `mksquashfs` + `xorriso`) with zero `--privileged` containers, zero `sudo`, and zero `mount -o loop`.

---

## 1. How `shoal-agent` Works

`cmd/shoal-agent` is a CGO-free Linux binary (`CGO_ENABLED=0 GOOS=linux GOARCH=amd64`, ~4.7 MB) baked into the live ISO. It acts as the **inner step runner** during a single boot, while `shoal` (`internal/deploy/job`) acts as the **outer orchestrator** across reboots and BMC lifecycle states.

### SOL Marker Protocol
`shoal-agent` emits strictly-sequenced `SHOAL|1|...` lines to stdout and `/dev/ttyS0` (or `-sol-out`). See **[SOL Marker Protocol & Parser Specification](sol-protocol.md)** for full field validation rules, reserved phases, and OS installer snippets:

```text
SHOAL|1|<seq>|<iso8601_utc>|<phase>|<percent>|<state>|<detail>
```

- **Independent heartbeats:** While any step (including a silent vendor container) is running, `shoal-agent` emits `HEARTBEAT` markers on a timer (default `15s`) so Shoal's SOL stall watcher knows the host is alive.
- **Per-step timeouts:** Every step has an explicit timeout (default `15m`). If a vendor tool hangs on a wedged RAID controller, `shoal-agent` cancels it and emits an `ERROR` marker.
- **Terminal markers:**
  - `Kind: "install"` (default) → emits `DONE|100|OK`
  - `Kind: "prep"` → emits `PREP_DONE|100|OK` (signals `shoal` to power off or advance to the next stage)
  - Failure → emits `ERROR|-|ERROR|<reason>`

---

## 2. Step Manifest (`plan.json`) & Zero-Copy Single-ISO Boot

You never need to rebuild `shoal-live-amd64.iso` to change steps — and you don't need a dual-CD BMC either.

### Zero-Copy Single-ISO Mode (Recommended — works on HPE iLO, Supermicro, Dell, OpenBMC, `sushy-tools`)
Extract `shoal-live-image-amd64.tar.gz` once into a folder and set `SHOAL_LIVE_IMAGE_DIR`:
```bash
export SHOAL_LIVE_IMAGE_DIR=~/.shoal/live-image
export SHOAL_ISO_BASE_URL=http://<shoal-host>:8088/iso
```
When a job starts with `-plan ./plan.json` (or `"agent_plan": { ... }` in `POST /v1/jobs`), Shoal builds a **zero-copy El Torito (UEFI + BIOS) `VirtualISO`** (`internal/common/seediso`) backed directly by the single shared live-image bundle and `~/.shoal/oci-cache/*.tar` on disk:
- **0 bytes of duplicated per-job ISO storage** — serves `GET`/`HEAD`/`Range` (`206 Partial Content`) straight from `/iso/jobs/<job-id>.iso` via `io.ReadSeeker`.
- **Works on any single-CD BMC** (no `second_media` slot needed).
- **Automatic cleanup:** Unregisters `/iso/jobs/<job-id>.iso` as soon as the job finishes and Virtual Media is ejected.

### Debugging Generated ISOs (Off by Default)
To inspect the exact bytes and El Torito sector map of a generated virtual ISO:
- **Globally:** set `SHOAL_ISO_DEBUG_DIR=./iso-debug`
- **Per deploy:** pass `-debug-save-iso` on `shoal deploy run` (or `"debug_save_iso": true` on `POST /v1/jobs`)

Shoal writes `<job-id>.iso` (bootable directly in QEMU/OVMF or inspectable with `xorriso -indev ... -report_el_torito plain`) and `<job-id>.layout.txt` (human-readable LBA/extent map).

### Fallback Dual-CD Seed Mode (when `SHOAL_LIVE_IMAGE_DIR` is unset)
If `SHOAL_LIVE_IMAGE_DIR` is unset and `SHOAL_ISO_DIR` is set, Shoal generates `<SHOAL_ISO_DIR>/seeds/<job-id>-plan.iso` and attaches it via `second_media` (and removes it automatically on terminal cleanup).

Example `plan.json`:

```json
{
  "job_id": "job-123",
  "kind": "install",
  "steps": [
    {
      "name": "detect-boot-disk",
      "phase": "DISK_PREP",
      "image": "nexus.local/shoal/hw-detect:1.0",
      "profile": "hardware",
      "timeout": "5m",
      "settle_after": true
    },
    {
      "name": "wipe-disk",
      "phase": "DISK_PREP",
      "builtin": "wipe",
      "target": "${TARGET_DISK}",
      "wipe_level": "discard",
      "timeout": "10m"
    },
    {
      "name": "write-os",
      "phase": "IMAGE_WRITE",
      "builtin": "image_write",
      "source": "/mnt/cdrom/ubuntu.raw.gz",
      "target": "${TARGET_DISK}",
      "timeout": "30m"
    }
  ]
}
```

### Built-in Steps (Pure Go, Zero Container Overhead)
- **`simulate`**: Emits `10% → 50% → 100%` markers for end-to-end BMC/SOL verification without touching disks.
- **`wipe`**: Wipes `target` using `wipe_level: "discard"` (Linux `BLKDISCARD` ioctl, falling back to zeroing partition metadata if unsupported) or `"zero"` (full zero-fill with progress markers).
- **`image_write`**: Streams a raw or `.gz` disk image from `source` to `target`, emitting progress markers and calling `fsync` before completing.

### Container Steps (`PodmanRunner`, On-the-Fly Bundling, & `hardware` Profile)
When `builtin` is empty, `shoal-agent` runs `image` via daemonless `podman`.

**How container images reach an air-gapped bare-metal host (Virtual Media only):**
1. **On-the-fly per-job bundling (default):** When you reference any registry image in `plan.json` (e.g. `"image": "nexus.local/shoal/perccli:1.2"`), the `shoal` server pulls the `linux/amd64` manifest & layers in pure Go (`internal/common/ocipull` — zero Docker/Podman needed on Windows/Linux), caches the docker-archive `.tar` under `~/.shoal/oci-cache/` (`SHOAL_OCI_CACHE_DIR`), and streams `plan.json` + only that job's `.tar` images into `<SHOAL_ISO_DIR>/seeds/<job-id>-plan.iso`. At boot, `/sbin/shoal-live-init` runs `podman load -i /mnt/seed/*.tar` completely offline.
2. **Pre-baked in the base live ISO (optional):** For common tools you want permanently inside `shoal-live-amd64.iso`, place their `.tar` exports in `live-image/images/` before building the ISO, and set `"preloaded": true` on those steps in `plan.json` so `shoal` skips pulling/bundling them per job.
3. **Private registries / Nexus auth:** Configure `SHOAL_OCI_USERNAME`, `SHOAL_OCI_PASSWORD`, and optionally `SHOAL_OCI_INSECURE=true` (for self-signed lab registries) on `shoal`.

With `"profile": "hardware"` (the default), `shoal-agent` automatically wires the host mounts and namespaces that bare-metal vendor tools (`perccli`, `storcli`, `mlxconfig`, `mstflint`, `efibootmgr`, `nvme-cli`, `dmidecode`) expect:
- Flags: `--privileged --pid=host --net=host --ipc=host`
- Bind mounts (when present on host):
  - `/dev:/dev`
  - `/sys:/sys`
  - `/run/udev:/run/udev`
  - `/lib/modules:/lib/modules:ro`
  - `<workDir>:/shoal/work` (with `SHOAL_WORK_DIR=/shoal/work`)

### Passing State Between Steps (`vars.json`)
Any step can write key/value pairs to `/shoal/work/vars.json` (e.g. `{"TARGET_DISK": "/dev/sda"}`). Before each subsequent step, `shoal-agent`:
1. Injects each key as `SHOAL_VAR_<KEY>=<VALUE>` into container steps.
2. Expands `${KEY}` placeholders in built-in `target` and `source` fields.

Set `"settle_after": true` on storage/RAID configuration steps to run a best-effort `udevadm settle` before the next step starts.

### Authoring a Custom Container Step
Build a normal `glibc`-based container image and push it to your registry/Nexus:

```dockerfile
FROM debian:bookworm-slim
RUN apt-get update && apt-get install -y --no-install-recommends nvme-cli jq \
    && rm -rf /var/lib/apt/lists/*
COPY detect-disk.sh /usr/local/bin/detect-disk.sh
RUN chmod +x /usr/local/bin/detect-disk.sh
ENTRYPOINT ["/usr/local/bin/detect-disk.sh"]
```

Inside `detect-disk.sh`, write any discovered variables for downstream steps to `$SHOAL_WORK_DIR/vars.json`:
```bash
#!/usr/bin/env bash
set -euo pipefail
echo '{"TARGET_DISK":"/dev/sda"}' > "${SHOAL_WORK_DIR}/vars.json"
```

Then reference `"image": "nexus.local/shoal/detect-disk:1.0"` in `plan.json` — Shoal pulls it automatically via `ocipull`, caches it locally, and bundles it into the job's zero-copy `VirtualISO`.

---

## 3. Interactive `shoal-guestd` Mode (`-mode guestd` over SOL)

In addition to one-shot `plan.json` execution, `cmd/shoal-agent` includes an **interactive, zero-network SOL JSON-RPC responder (`-mode guestd`)** used by `shoal guest boot-live`, `shoal guest exec`, `shoal guest stream-image`, `shoal guest put-file`, `shoal guest get-file`, and `shoal verify inband`.

### How `guestd` Starts Automatically
- When `shoal guest boot-live` composes a `VirtualISO`, it overlays `/shoal/guestd.json` (`{"mode":"guestd","read_only_disks":false}` — or `true` when the job lease lacks `-allow-destructive`).
- `/sbin/shoal-live-init` (or initramfs `/init` in `slim` flavor) polls `/dev/sr0..sr3` up to 30s (handling servers with an empty physical DVD at `/dev/sr0` and Virtual Media at `/dev/sr1`), symlinks `/cdrom -> /mnt/cdrom`, configures the active serial UART (`stty 115200 -echo -icanon`), and launches `shoal-agent -mode guestd`.
- When `-ro-disks` is set, `shoal-guestd` runs `blockdev --setro` on non-removable local disks and rejects `stream_image` calls at the daemon level.

### Supported SOL RPC Methods
- **`ping`** — Returns `GuestHello` (`os`, `arch`, `hostname`, `cdrom_mount`, `cdrom_files`, `read_only_disks`).
- **`exec`** — Executes any binary in the live rootfs (`lsblk -J`, `sgdisk`, `mkfs.vfat`, `mkfs.ext4`, `mkfs.btrfs`, `efibootmgr`, `nvme`, `smartctl`, `ethtool`, `ipmitool`) **or** loads and runs an air-gapped OCI `.tar` archive (`-container /cdrom/oci/tool.tar`) via `podman` with the full `hardware` mount profile.
- **`stream_image`** — Streams `.raw`, `.gz`, `.bz2`, or `.zst`/`.zstd` images directly from `/cdrom/...` to `/dev/...` using 1 MiB buffers, computing the uncompressed `sha256`, `fsync`ing the block device, and running `partprobe` + `udevadm settle`.
- **`put_file` / `get_file`** — Uploads or downloads small config/state files (e.g. `meta-data`, `user-data`, `network-config`, `/shoal/work/vars.json`) directly over CRC32/SHA-256 verified SOL frames without rebuilding the ISO.
- **`inband_check`** — Evaluates deterministic pre-reboot assertions (`file_exists`, `file_sha256`, `file_contains`, `json_valid`, `gpt_or_mbr`, `partlabel_exists`, `cmd_zero`).

---

## 4. Kernel Command-Line Overrides

When running inside the live ISO, `shoal-agent` and `/sbin/shoal-live-init` support kernel cmdline flags:
- `shoal.plan=/path/to/plan.json`
- `shoal.mode=simulate|prep|write|guestd`
- `shoal.target=/dev/sda`
- `shoal.wipe_level=discard|zero`
- `shoal.net=dhcp` — brings up host NICs via DHCP in the `containers` flavor when pulling OCI images from a registry/Nexus instead of running fully air-gapped.

---

## 5. Building the Live ISO & Live-Image Bundle

All Linux packaging is isolated inside [`live-image/Dockerfile`](../live-image/Dockerfile) and [`live-image/build.sh`](../live-image/build.sh) — no privileged Docker mode or loop mounts are needed.

### Flavors (`SHOAL_LIVE_FLAVOR`)
- **`containers` (default):** Minimal Debian `glibc` squashfs rootfs (`live/filesystem.squashfs`) with `podman`, `crun`, `udev`, `gdisk` (`sgdisk`), `parted`, `dosfstools`, `e2fsprogs`, `btrfs-progs`, `zstd`, `efibootmgr`, `nvme-cli`, `smartmontools`, `pciutils`, `ethtool`, `ipmitool`, `iproute2`, `ca-certificates`, and `shoal-agent`. Automatically runs `podman load` on any `*.tar` archives placed under `/mnt/seed/images/`, `/mnt/cdrom/images/`, or `/mnt/cdrom/oci/` for air-gapped BMC-only container execution.
- **`slim`:** Fast-boot initramfs only (`busybox-static` + `shoal-agent` + storage modules) for built-in `simulate` / `wipe` / `image_write` steps without container overhead.

### Outputs
- **`shoal-live-amd64.iso`**: Dual-boot (UEFI El Torito `efiboot.img` + BIOS `isolinux`) live ISO with kernel, storage/CD/NVMe/RAID modules, and static `shoal-agent`.
- **`shoal-live-image-amd64.tar.gz`**: Reusable tarball containing `vmlinuz`, `initrd.gz`, `efiboot.img`, `isolinux.bin`, `ldlinux.c32`, `filesystem.squashfs`, and `shoal-agent` for zero-copy `VirtualISO` assembly.
- **`SHA256SUMS`**: Checksums for both artifacts.

### Trigger via GitHub Actions
Run **[`.github/workflows/live-image.yml`](../.github/workflows/live-image.yml)**:
- Manually via **Actions → Live Image → Run workflow** (choose `simulate`, `prep`, or `write`).
- Automatically on any `v*` git tag push (also attaches all artifacts to the GitHub Release).

### Build Locally with Docker
```bash
docker buildx build \
  --file live-image/Dockerfile \
  --target artifacts \
  --build-arg SHOAL_INSTALL_MODE=simulate \
  --output type=local,dest=./isos \
  .
```
