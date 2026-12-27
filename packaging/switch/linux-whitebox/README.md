# Generic Open-Source Linux Whitebox Switch Deployment Guide

Deploys the single static `shoal` binary (`linux/amd64` or `linux/arm64`) on open-source Linux switches (Debian, ONL, DENT, FRR) using `systemd` with minimal ambient capabilities (`CAP_NET_RAW`, `CAP_NET_BIND_SERVICE`) for Linux VRF `SO_BINDTODEVICE` isolation and **pass-through-only** HTTP Range `VirtualISO` streaming.

## Automated Install

```bash
curl -fsSL https://raw.githubusercontent.com/mattcburns/shoal/main/scripts/install.sh | sudo sh -s -- --switch-profile
sudo $EDITOR /etc/shoal/shoal-switch.env
sudo systemctl enable --now shoal-switch
curl -fsS http://127.0.0.1:8088/readyz
```

`--switch-profile` intentionally skips downloading `shoal-live-image-<arch>.tar.gz` to local switch flash; configure `SHOAL_LIVE_IMAGE_DIR` to point at an upstream HTTP(S) Range-capable artifact server.

## Manual Install

```bash
sudo cp shoal-switch.service /etc/systemd/system/shoal-switch.service
sudo cp shoal-switch.env.example /etc/shoal/shoal-switch.env
sudo chmod 600 /etc/shoal/shoal-switch.env
sudo chown shoal:shoal /etc/shoal/shoal-switch.env
sudo systemctl daemon-reload
sudo systemctl enable --now shoal-switch
```

## Notes
- For strict VRF socket isolation on Linux, set `net.ipv4.tcp_l3mdev_accept=0` and `net.ipv4.udp_l3mdev_accept=0`.
- When running on ARM64 switches, point `SHOAL_LIVE_IMAGE_DIR` at the `shoal-live-arm64.iso` (or `amd64` if provisioning x86 servers from an ARM64 switch!).
