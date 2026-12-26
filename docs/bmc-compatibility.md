# BMC Compatibility, Networking & Troubleshooting

Shoal talks to bare-metal BMCs using a hand-written, stdlib-based Redfish client (`internal/common/redfish`) driven by declarative `vendor_profile.v1.json` profiles (`Layer 2 local $SHOAL_VENDORS_DIR > Layer 1 .tar.gz bundles > Layer 0 embedded builtins`) with built-in WebSocket SOL, SSH SOL (`golang.org/x/crypto/ssh`), and stdlib IPMI 2.0 RMCP+ SOL. Operators and agents can override or add vendor quirks live via `shoal vendor put` or bundle import with zero Go edits or rebuilds.

---

## Vendor Support Matrix

| Vendor / BMC (`profile id`) | Redfish Discovery, Poll, Power, Virtual Media | One-Time CD Boot | SOL (`redfish_sol` attach order) | Console Screenshot (`observe screenshot`) | Single-CD Compatibility |
|---|---|---|---|---|---|
| **Dell iDRAC 9+** (`dell-idrac`) | Native Redfish | Dell OEM `ServerBoot.1.FirstBootDevice=VCD-DVD` + `BootOnce` (avoids slow LC BIOS jobs), fallback to standard PATCH | WS SOL → SSH (`console com2` / `connect`) → IPMI 2.0 SOL | Dell OEM `ExportServerScreenShot` | Dual-CD supported; zero-copy single-ISO also works |
| **HPE iLO 5 / 6** (`hpe-ilo`) | Native Redfish *(requires iLO Advanced license for Virtual Media & VSP)* | Standard Redfish `BootSourceOverrideTarget=Cd, Once` | SSH (`vsp` / `start /system1/oemhp_vsp1`, clean `ESC (` detach) → IPMI 2.0 SOL | Use `-file` | Single CD slot — use **Zero-Copy Single-ISO** (`SHOAL_LIVE_IMAGE_DIR`) |
| **Supermicro (X11/X12/X13)** (`supermicro`) | Native Redfish | Standard Redfish `BootSourceOverrideTarget=Cd, Once` | WS SOL → SSH (if `ConsoleEntryCommand` advertised) → IPMI 2.0 SOL | Supermicro OEM 2-step capture/download | Single CD slot — use **Zero-Copy Single-ISO** (`SHOAL_LIVE_IMAGE_DIR`) |
| **OpenBMC** (`openbmc`) | Native Redfish | Standard Redfish `BootSourceOverrideTarget=Cd, Once` | SSH (if `ConsoleEntryCommand` advertised) → IPMI 2.0 SOL | Use `-file` | Single CD slot — use **Zero-Copy Single-ISO** (`SHOAL_LIVE_IMAGE_DIR`) |
| **Generic Redfish / Custom** (`generic-redfish` / Layer 2 override) | Native Redfish | Standard Redfish `BootSourceOverrideTarget=Cd, Once` | SSH (if `ConsoleEntryCommand` advertised) → IPMI 2.0 SOL | Use `-file` or custom profile | Single CD slot — use **Zero-Copy Single-ISO** (`SHOAL_LIVE_IMAGE_DIR`) |
| **KVM + `sushy-tools` Lab** | Native Redfish (`lab/`) | Standard Redfish | Use `-serial-transport tcp_sol -serial-target <host>:4401` | — | Single CD slot — use **Zero-Copy Single-ISO** (`SHOAL_LIVE_IMAGE_DIR`) |

---

## Network & Firewall Requirements

### 1. Discovery, Monitoring, Power & OCR (One-Way: Shoal → BMC)
- **TCP `443`** — Redfish HTTPS (set `SHOAL_REDFISH_TLS_MODE=insecure` for self-signed lab certs, or `custom_ca` with `SHOAL_REDFISH_CA_FILE`).

### 2. Provisioning & Deprovisioning (Two-Way: Shoal ↔ BMC)
- **Shoal → BMC:**
  - **TCP `443`** — Redfish Virtual Media (`InsertMedia`/`EjectMedia`), boot override, power cycle.
  - **TCP `22`** — SSH SOL (Dell iDRAC `console com2`, HPE iLO `vsp`).
  - **UDP `623`** — IPMI 2.0 RMCP+ SOL fallback (cipher suites 3 & 17).
- **BMC → Shoal (HTTP Virtual Media streaming):**
  - **TCP `8088`** (or whatever port `shoal serve` listens on) must be reachable **from the BMC**, because Redfish Virtual Media is pull-based (the BMC streams the ISO over HTTP `HEAD` + `Range` `206`).
  - Set `SHOAL_ISO_BASE_URL` to your Shoal host's **BMC-reachable IP** (never `127.0.0.1` unless `sushy-tools` runs on the same machine), and allow inbound TCP `8088` in Windows Defender Firewall / `ufw` / `firewalld`.

### Workaround If Your Laptop Is Behind NAT
If your laptop can reach the BMC over VPN/jumpbox, but the BMC cannot reach your laptop directly:
- **SSH reverse tunnel** through any host on the BMC network:
  ```bash
  ssh -R 0.0.0.0:8088:127.0.0.1:8088 user@jumpbox
  ```
  Then set `SHOAL_ISO_BASE_URL=http://<jumpbox-ip>:8088/iso`.
- Or run `shoal serve` directly on a small Linux host on the BMC network and target it from your laptop via `SHOAL_API_URL` (or an SSH `-L 8088:127.0.0.1:8088` tunnel).

---

## Hardware BIOS / BMC Checklist
- **Admin BMC account** with Redfish, Virtual Media, Power, and Serial Console permissions.
- **BIOS Serial Console Redirection** enabled at `115200 8N1` (COM1/COM2 depending on platform; `shoal-live-amd64.iso` mirrors kernel & `shoal-agent` output to `tty0`, `ttyS0`, and `ttyS1`).
- **UEFI or Legacy BIOS:** Both are supported simultaneously via El Torito dual-boot in `shoal-live-amd64.iso` and zero-copy `VirtualISO`.

---

## Built-in Troubleshooting & Debug Flags (Off by Default)

- **Raw SOL Byte Capture (`SHOAL_SOL_DEBUG_DIR`):**
  Set `SHOAL_SOL_DEBUG_DIR=./sol-debug` to tee every raw byte from active SOL sessions (`redfish_sol` or `tcp_sol`) into per-session files — invaluable for diagnosing BIOS POST hangs, unexpected boot fall-through, or silent consoles.
- **Generated VirtualISO Dump (`SHOAL_ISO_DEBUG_DIR`):**
  Set `SHOAL_ISO_DEBUG_DIR=./iso-debug` to materialize composed `<id>.iso` images and `.layout.txt` El Torito + LBA sector maps so you can inspect them with `xorriso -indev <id>.iso -report_el_torito plain` or boot them directly in QEMU/OVMF.
- **Stall Timeout Tuning (`-stall-timeout`):**
  Shoal's SOL stall watcher resets on **any raw SOL byte activity** (not just `SHOAL|` markers), so active BIOS POST / memory training screens won't falsely stall. For cold boots on large physical servers (e.g. Dell R750 / HPE DL380), pass `-stall-timeout 15m` or `30m`.
