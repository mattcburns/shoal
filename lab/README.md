# Lightweight KVM + `sushy-tools` Redfish Lab

Stand up a Redfish + Virtual Media + TCP SOL testbed on any dedicated Linux KVM server in ~2 minutes — no Ansible, no nested VM, no NetBox, and no Postgres.

## Prerequisites (on your dedicated Linux server)
- `qemu-kvm`, `libvirt-daemon-system`, `libvirt-clients` (`virsh`), `qemu-utils` (`qemu-img`)
- `docker` + `docker compose`
- `apache2-utils` (for `htpasswd`) or `python3` to generate `lab/auth.htpasswd`

## 1. Create `auth.htpasswd` and Start `sushy-tools`

```bash
cd lab
htpasswd -bc auth.htpasswd admin password
docker compose up -d
```

Verify Redfish is responding:
```bash
curl -u admin:password http://127.0.0.1:8001/redfish/v1/Systems
```

## 2. Create a Blank Test VM

```bash
sudo ./create-node.sh create shoal-node-1 4401 20G
```

This creates a KVM VM with:
- A 20 GB blank disk (`/var/lib/libvirt/images/shoal-node-1.qcow2`)
- An empty SATA CD tray (`sda`) for `sushy-tools` Virtual Media (`InsertMedia`)
- A raw TCP serial port on `0.0.0.0:4401` (for Shoal's pure-Go `tcp_sol` transport — works from Windows, macOS, or Linux with zero `virsh` dependency)

## 3. Run Shoal and Test Provisioning

Place `shoal-live-amd64.iso` (built by GitHub Actions or `live-image/Dockerfile`) in `./isos`, then run `shoal serve` on the Linux server (so `sushy-tools` can fetch the ISO over localhost/LAN):

```bash
export SHOAL_ISO_DIR=./isos
export SHOAL_ISO_BASE_URL=http://<server-ip>:8088/iso
go run ./cmd/shoal serve -addr :8088 -iso-dir ./isos
```

Open `http://<server-ip>:8088/ui/` from your laptop browser, or run a live deploy from your laptop or server:

```bash
go run ./cmd/shoal deploy run \
  -device-id shoal-node-1 \
  -system-id shoal-node-1 \
  -bmc-url http://<server-ip>:8001 \
  -bmc-user admin \
  -bmc-pass password \
  -serial-transport tcp_sol \
  -serial-target <server-ip>:4401 \
  -iso-url http://<server-ip>:8088/iso/shoal-live-amd64.iso
```

## Notes & Teardown
- **Single-CD `sushy-tools` + custom `plan.json`:** `sushy-tools`' libvirt driver only supports one CD slot (`Cd`). To run custom `plan.json` + container steps on `sushy-tools`, extract `shoal-live-image-amd64.tar.gz` into `./live-image`, set `SHOAL_LIVE_IMAGE_DIR=./live-image`, and start `shoal serve` — Shoal will serve a **zero-copy single bootable VirtualISO** at `/iso/jobs/<job-id>.iso` that mounts cleanly in `sushy-tools`' single CD tray!
- **Debugging:** Pass `-debug-save-iso` (or set `SHOAL_ISO_DEBUG_DIR=./iso-debug`) and `SHOAL_SOL_DEBUG_DIR=./sol-debug` to capture generated ISOs and raw console output.
- **Teardown:**
  ```bash
  sudo ./lab/create-node.sh destroy shoal-node-1
  (cd lab && docker compose down)
  ```
