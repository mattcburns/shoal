# SONiC Deployment Guide

Runs `shoal serve` on **SONiC** (`linux/amd64` and `linux/arm64`) using the multi-arch GHCR container image, `/host/shoal` persistent low-churn storage (survives warm/fast reboots and SONiC image upgrades), `tmpfs` at `/run/shoal`, and **pass-through-only** HTTP Range `VirtualISO` streaming.

## Quick Setup

1. Ensure the `mgmt` VRF is enabled (see [config_db.feature.json](./config_db.feature.json)) and `net.ipv4.tcp_l3mdev_accept=0` if isolating listeners strictly by VRF.
2. Create the persistent state directory (owned by container user `10001:10001`) and environment file (`0600`, kept outside the bind mount):
   ```bash
   sudo mkdir -p /host/shoal/data
   sudo chown 10001:10001 /host/shoal/data
   sudo chmod 0750 /host/shoal/data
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
- The GHCR container image runs completely unprivileged (`uid 10001`, `--cap-drop ALL`, `--security-opt no-new-privileges:true`). Linux 5.7+ (all supported SONiC 5.10/6.1+ kernels) permits `SO_BINDTODEVICE` on VRF devices without `CAP_NET_RAW`, and the default ports `:8088`/`:8089` are unprivileged. If running on a legacy `< 5.7` kernel or binding privileged ports (`< 1024`), override with `--user 0:0 --cap-drop ALL --cap-add NET_RAW --cap-add NET_BIND_SERVICE` (or use the native static binary alternative below).
- Large OS ISOs and `shoal-live-<arch>.iso` are **never** stored on switch flash; `SHOAL_STORAGE_PROFILE=switch` enforces HTTP Range pass-through streaming with bounded in-RAM buffers (`SHOAL_PASSTHROUGH_BUFFER_MB`).
- **Native-binary alternative:** if you prefer to avoid Docker or registry pulls, you can place the static `shoal` release binary at `/host/shoal/bin/shoal` and run it directly via `systemd` with `AmbientCapabilities=CAP_NET_RAW CAP_NET_BIND_SERVICE` (similar to [../linux-whitebox/shoal-switch.service](../linux-whitebox/shoal-switch.service)), or wrap it with `ip vrf exec mgmt` for single-VRF deployments without `SO_BINDTODEVICE`.
