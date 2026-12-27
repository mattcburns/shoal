# SONiC Deployment Guide

Runs `shoal serve` on **SONiC** (`linux/amd64` and `linux/arm64`) using the multi-arch GHCR container image, `/host/shoal` persistent low-churn storage (survives warm/fast reboots and SONiC image upgrades), `tmpfs` at `/run/shoal`, and **pass-through-only** HTTP Range `VirtualISO` streaming.

## Quick Setup

1. Ensure the `mgmt` VRF is enabled (see [config_db.feature.json](./config_db.feature.json)) and `net.ipv4.tcp_l3mdev_accept=0` if isolating listeners strictly by VRF.
2. Create persistent state directory and environment file:
   ```bash
   sudo mkdir -p /host/shoal
   sudo cp shoal-switch.env.example /host/shoal/shoal-switch.env
   sudo chmod 600 /host/shoal/shoal-switch.env
   # Edit SHOAL_ISO_BASE_URL, SHOAL_LIVE_IMAGE_DIR, SHOAL_API_TOKEN, and VRF names
   ```
3. Install and enable the `systemd` unit:
   ```bash
   sudo cp shoal.service /etc/systemd/system/shoal.service
   sudo systemctl daemon-reload
   sudo systemctl enable --now shoal
   ```
4. Verify health and switch profile status:
   ```bash
   curl -fsS http://127.0.0.1:8088/readyz
   curl -fsS 'http://127.0.0.1:8088/v1/guide?sections=runtime'
   ```

## Notes
- Large OS ISOs and `shoal-live-<arch>.iso` are **never** stored on switch flash; `SHOAL_STORAGE_PROFILE=switch` enforces HTTP Range pass-through streaming with bounded in-RAM buffers (`SHOAL_PASSTHROUGH_BUFFER_MB`).
- Alternatively, wrap `shoal serve` with `ip vrf exec mgmt` if running a single-VRF deployment without `SO_BINDTODEVICE`.
