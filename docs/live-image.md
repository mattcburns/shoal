# Live Image & `shoal-agent` Guide

Shoal's live provisioning environment combines a reproducible dual-boot (UEFI + BIOS) Linux ISO with a static Go step runner (`cmd/shoal-agent`).

---

## 1. How `shoal-agent` Works

`cmd/shoal-agent` is a CGO-free Linux binary (`CGO_ENABLED=0 GOOS=linux GOARCH=amd64`, ~4.7 MB) baked into the live ISO. It acts as the **inner step runner** during a single boot, while `shoal` (`internal/deploy/job`) acts as the **outer orchestrator** across reboots and BMC lifecycle states.

### SOL Marker Protocol
`shoal-agent` emits strictly-sequenced `SHOAL|1|...` lines to stdout and `/dev/ttyS0` (or `-sol-out`):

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

## 2. Step Manifest (`plan.json`) & Per-Job Seed ISOs

You never need to rebuild `shoal-live-amd64.iso` to change steps. Pass a `plan.json` directly when starting a job:

- **CLI:** `shoal deploy run -plan ./plan.json ...` (with `SHOAL_ISO_DIR` and `SHOAL_ISO_BASE_URL` set)
- **HTTP API:** include `"agent_plan": { ... }` in `POST /v1/jobs`

Shoal automatically generates a tiny ISO9660 seed image in pure Go (`internal/common/seediso`, zero external tools) at `<SHOAL_ISO_DIR>/seeds/<job-id>-plan.iso` and attaches it as the second Virtual Media slot (`second_media`). At boot, `/init` mounts `/dev/sr0` (`/mnt/cdrom`) and `/dev/sr1` (`/mnt/seed`), detects `/mnt/seed/plan.json`, and runs `shoal-agent -plan /mnt/seed/plan.json`:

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

---

## 3. Kernel Command-Line Overrides

When running inside the live ISO, `shoal-agent` and `/sbin/shoal-live-init` support kernel cmdline flags:
- `shoal.plan=/path/to/plan.json`
- `shoal.mode=simulate|prep|write`
- `shoal.target=/dev/sda`
- `shoal.wipe_level=discard|zero`
- `shoal.net=dhcp` — brings up host NICs via DHCP in the `containers` flavor when pulling OCI images from a registry/Nexus instead of running fully air-gapped.

---

## 4. Building the Live ISO & Bootkit

All Linux packaging is isolated inside [`live-image/Dockerfile`](../live-image/Dockerfile) and [`live-image/build.sh`](../live-image/build.sh) — no privileged Docker mode or loop mounts are needed.

### Flavors (`SHOAL_LIVE_FLAVOR`)
- **`containers` (default):** Minimal Debian `glibc` squashfs rootfs (`live/filesystem.squashfs`) with `podman`, `crun`, `udev`, `nvme-cli`, `iproute2`, `ca-certificates`, and `shoal-agent`. Automatically runs `podman load` on any `*.tar` archives placed under `/mnt/seed/images/` or `/mnt/cdrom/images/` for air-gapped BMC-only container execution.
- **`slim`:** Fast-boot initramfs only (`busybox-static` + `shoal-agent` + storage modules) for built-in `simulate` / `wipe` / `image_write` steps without container overhead.

### Outputs
- **`shoal-live-amd64.iso`**: Dual-boot (UEFI El Torito `efiboot.img` + BIOS `isolinux`) live ISO with kernel, storage/CD/NVMe/RAID modules, and static `shoal-agent`.
- **`shoal-bootkit-amd64.tar.gz`**: Reusable tarball containing `vmlinuz`, `initrd.gz`, `efiboot.img`, `isolinux.bin`, `ldlinux.c32`, and `shoal-agent` for custom repackaging.
- **`SHA256SUMS`**: Checksums for both artifacts.

### Trigger via GitHub Actions
Run **[`.github/workflows/live-image.yml`](../.github/workflows/live-image.yml)**:
- Manually via **Actions → Live Image & Bootkit → Run workflow** (choose `simulate`, `prep`, or `write`).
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
