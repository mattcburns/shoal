# Design: Switch-as-a-Service Deployment (SONiC & Open-Source Linux Whitebox)

**Status:** Implemented (Phase 6)  
**Related:** [inband-http-transport.md](./inband-http-transport.md), [resilience-and-failure-modes.md](./resilience-and-failure-modes.md), [storage-and-secrets.md](./storage-and-secrets.md), [testing-strategy-and-e2e.md](./testing-strategy-and-e2e.md)  
**Scope:** Deploying `shoal serve` directly on open-source Top-of-Rack (ToR) and OOB management switches (**SONiC** and **generic open-source Linux whitebox NOS** such as Debian/ONL/DENT/FRR, `linux/amd64` and `linux/arm64`) with Linux VRF isolation, flash-sparing storage, and **pass-through-only** HTTP Range `VirtualISO` streaming.

> **Hard Constraint — Pass-Through Only on Switches:** Top-of-Rack switches cannot store multi-GiB OS images or ISOs on local flash. Under `SHOAL_STORAGE_PROFILE=switch`, **HTTP Range pass-through streaming is the only artifact/ISO delivery mode**—multi-GiB OS images and ISOs are never stored or cached on switch flash.

---

## 1. Motivation

Running Shoal directly on an OOB management or ToR switch eliminates an extra control-plane server per rack, keeps BMC Redfish/IPMI/SOL/Virtual Media traffic strictly inside the rack's management VRF, and turns every switch into an autonomous single-rack bare-metal lifecycle kernel.

Switch hardware imposes three constraints that this design handles natively with zero new `go.mod` dependencies:
1. **Strict VRF / network-namespace isolation** between northbound control APIs (`/v1/*`, `/mcp`) and southbound BMC traffic (Redfish, IPMI, SOL, `/iso/*`).
2. **Low-endurance eMMC/SSD flash and constrained RAM (2–8 GiB)** where continuous telemetry writes or cached OS ISOs would exhaust disk or wear out flash.
3. **Mixed CPU architectures** (`linux/amd64` on x86 ToR switches and `linux/arm64` on ARM-based switches/DPUs).

---

## 2. Pass-Through-Only VirtualISO & Flash-Sparing Profile

### 2.1 Strict Pass-Through Streaming (`SHOAL_STORAGE_PROFILE=switch`)
When `SHOAL_STORAGE_PROFILE=switch`:
1. **Local OS/ISO disk caching is disabled:** `blobstore` refuses to persist large artifacts or downloaded OS ISOs to local flash. Only small metadata, in-RAM `-secret` blobs, and tiny seed configs (cloud-init, Kickstart, `guestd.json`) are accepted locally/in RAM.
2. **HTTP Range Pass-Through `io.ReaderAt` (`internal/common/seediso/` & `internal/common/blobstore/`):**
   - `VirtualISO` entries and `/iso/*` assets are backed directly by an upstream HTTP/HTTPS/S3 artifact server (e.g., Nexus, SeaweedFS, MinIO, central artifact mirror) via `Range: bytes=start-end` requests.
   - Each active stream uses a tiny bounded **in-RAM** multi-slot block cache (default `4 MiB`, configurable via `SHOAL_PASSTHROUGH_BUFFER_MB`) with per-block singleflight coalescing and validates `ETag` / `Content-Length` consistency so mid-stream upstream mutations fail loudly.
   - Result: A ToR switch with <1 GiB free flash mounts and streams a 6 GiB OS ISO or `shoal-live` squashfs directly into a BMC's Virtual Media with **0 bytes written to switch flash**.
   - Upstream auth and TLS reuse existing `SHOAL_ARTIFACT_USER`, `SHOAL_ARTIFACT_PASS`, `SHOAL_ARTIFACT_BEARER_TOKEN`, `SHOAL_ARTIFACT_CA_FILE`, and `SHOAL_ARTIFACT_ALLOWED_HOSTS` (SSRF guard).

### 2.2 Storage Split & Low-Footprint Defaults
| Data Class | Location Under `switch` Profile | Why |
|---|---|---|
| **Persistent low-churn state** (`devices`, `jobs`, `auth`, `secrets`, `audit`, `vendors`, `bundles`, `scripts`, `knowledge`) | Persistent flash (`$SHOAL_DATA_DIR`, e.g., `/host/shoal` or `/var/lib/shoal`) | Survives switch reload; tiny, infrequent writes |
| **Ephemeral scratch** | `tmpfs` (`SHOAL_EPHEMERAL_DIR=/run/shoal`) | Zero flash wear |
| **Hardware telemetry** (SEL, sensors, firmware) | **In-memory SQLite** (`telemetry.db` as `file::memory:?cache=shared`; optional `SHOAL_TELEMETRY_STORE=memory` RAM ring) | Eliminates continuous polling flash writes |
| **OS ISOs / large artifacts / `shoal-live` squashfs** | **Pass-through HTTP Range only** | 0 bytes stored on switch |

Recommended switch defaults automatically applied when `SHOAL_STORAGE_PROFILE=switch` (individually overridable):
- `SHOAL_TELEMETRY_STORE=sqlite` (in-memory SQLite under the switch profile)
- `SHOAL_MAX_CONCURRENT_POLLS=8`
- `SHOAL_TRACE_RING_SIZE=50`
- `SHOAL_PASSTHROUGH_BUFFER_MB=4`
- Recommended runtime env: `GOMEMLIMIT=448MiB` (within container `--memory 512m`)

---

## 3. Split Listeners & Linux VRF Binding (`internal/common/netvrf/`)

Uses Go stdlib `net.ListenConfig.Control` / `net.Dialer.Control` with `golang.org/x/sys/unix.SetsockoptString(fd, unix.SOL_SOCKET, unix.SO_BINDTODEVICE, vrfName)` behind `//go:build linux` (returning a clear unsupported-platform error if set on non-Linux hosts via `//go:build !linux`).

| Variable | Default | Purpose |
|---|---|---|
| `SHOAL_HTTP_VRF` | *(empty)* | Bind northbound API / MCP / metrics listener (`SHOAL_HTTP_ADDR`) to a specific VRF (e.g., `default` or control-plane VRF) |
| `SHOAL_ISO_HTTP_ADDR` | *(empty)* | Optional dedicated listen address for BMC-facing `/iso/*` traffic (e.g., `:8089`) |
| `SHOAL_ISO_HTTP_VRF` | *(empty)* | Bind dedicated `/iso/*` listener to the OOB management VRF (e.g., `mgmt` on SONiC / Linux whitebox) |
| `SHOAL_BMC_VRF` | *(empty)* | Bind outbound Redfish, IPMI, WebSocket SOL, and SSH SOL dialers to the OOB management VRF |
| `SHOAL_ARTIFACT_VRF` | *(empty)* | Optional VRF for outbound HTTP Range pass-through fetches to the central artifact server |

This keeps northbound API/MCP consumers isolated from the BMC management VRF—BMCs never route into the API VRF, and callers never need direct access to BMC subnets.

---

## 4. Multi-Arch Build Matrix

Extend `.github/workflows/` release and container workflows to produce both **`linux/amd64`** and **`linux/arm64`**:
- Static `CGO_ENABLED=0` `shoal` binaries (`shoal_linux_amd64`, `shoal_linux_arm64`).
- Static `shoal-agent` binaries (`linux/amd64`, `linux/arm64`).
- Multi-arch GHCR container manifest (`ghcr.io/mattcburns/shoal:latest`).
- `shoal-live` bundles for both `amd64` and `arm64`.

---

## 5. Platform Packaging (`packaging/switch/`)

### 5.1 SONiC (`packaging/switch/sonic/`)
- Multi-arch container image + SONiC `systemd` unit (`shoal.service`) using `ip vrf exec mgmt` (or `--network host` with `SHOAL_BMC_VRF=mgmt` + `SHOAL_ISO_HTTP_VRF=mgmt`).
- Persistent volume at `/host/shoal/data` (owned by container user `10001:10001`, survives SONiC warm/fast reboot & image upgrades), env file at `/host/shoal/shoal-switch.env` (`0600`, outside the bind mount), `tmpfs` at `/run/shoal` (`uid=10001,gid=10001,mode=0750`), `--cap-drop ALL --security-opt no-new-privileges:true` (unprivileged `uid 10001`, VRF `SO_BINDTODEVICE` on Linux 5.7+), and `SHOAL_STORAGE_PROFILE=switch`.
- Ships example `config_db.json` feature table snippet.

### 5.2 Generic Open-Source Linux Whitebox NOS (`packaging/switch/linux-whitebox/`)
- Targets Debian, ONL (Open Network Linux), DENT, and FRR-based open Linux switches.
- `systemd` unit (`shoal-switch.service`) supporting either `ip vrf exec mgmt` or native `SO_BINDTODEVICE` via minimal ambient capabilities (`AmbientCapabilities=CAP_NET_RAW CAP_NET_BIND_SERVICE`).
- Ships `shoal-switch.env.example` preconfigured for `SHOAL_STORAGE_PROFILE=switch` with `/var/lib/shoal` persistent state and `tmpfs` at `/run/shoal`.
- Adds `--switch-profile` flag to `scripts/install.sh` to install `shoal-switch.service` and configure `/var/lib/shoal` + `/run/shoal`.

---

## 6. Switch Test Lab (Local & CI)

Before enabling Shoal's Phase 6 switch features, a reproducible Switch Test Lab validates Linux VRF isolation, flash-size constraints, `tmpfs` scratch, and HTTP Range `VirtualISO` pass-through streaming both locally and in CI:

1. **Deterministic Linux VRF Switch Sandbox (`scripts/e2e-switch-setup.sh`):**
   - Creates isolated network namespace `shoal-switch` with `tcp_l3mdev_accept=0`, `udp_l3mdev_accept=0`, and `raw_l3mdev_accept=0`.
   - Defines three Linux VRFs with `unreachable default` routes: `vrf-ctrl` (table `101`, `10.60.1.0/24`), `mgmt` (table `102`, `10.60.2.0/24`), and `vrf-art` (table `103`, `10.60.3.0/24`).
   - Mounts a `64 MiB` loopback `ext4` filesystem simulating constrained switch flash (`$BASE_DIR/flash`) and a `128 MiB` `tmpfs` scratch mount (`$BASE_DIR/run`).
   - Runs a host-side RFC 9110 HTTP Range + strong `ETag` artifact server serving deterministic fixtures including `oversize-flash-80m.raw` (strictly larger than the `64 MiB` flash mount), plus per-VRF probe endpoints and optional TCP forwarders.
   - Uses `curl --interface <vrf>` and `SO_BINDTODEVICE` (no `ip vrf exec` cgroup v2 eBPF dependency).

2. **Local KVM Lab Integration (`lab/ansible/roles/switch_lab/`, `lab/ansible/playbooks/switch-lab.yml`):**
   - Manages the VRF sandbox via `shoal-switch-lab-net.service` (`Type=oneshot`) and `shoal-switch-lab-proxy.service` (`Type=simple`).
   - Wires `mgmt` (`10.60.2.1`) to live `sushy-tools` Redfish (`:8001`) and `shoal-sol-mux` TCP SOL ports (`4401–4405`), and exposes `shoal-sushy-tools` → `shoal-switch` `/iso/*` traffic via `192.168.124.1:{8089,18089}` forwarders.
   - Wires `vrf-art` (`10.60.3.1`) to `/srv/shoal-lab/isos` (`:9080`) and SeaweedFS S3 (`:9000`).
   - Supports an opt-in real **SONiC `sonic-vs`** KVM VM (`-e lab_enable_sonic_vs=true`) alongside the deterministic VRF whitebox sandbox.

3. **GitHub Actions CI Switch Lab (`.github/workflows/switch-e2e.yml` + `test/e2e/switch_lab_test.go`):**
   - Runs `scripts/e2e-switch-setup.sh setup` / `verify` on `ubuntu-24.04` runners, executes the Go `e2e_switch` suite inside `shoal-switch` (verifying VRF dial isolation, split-listener `SO_BINDTODEVICE` isolation, and zero-byte flash writes while Range-reading an 80 MiB upstream file), uploads logs, and tears down cleanly.

---

## 7. Configuration Summary (`SHOAL_*`)

| Variable | Default | Description |
|---|---|---|
| `SHOAL_STORAGE_PROFILE` | `standard` | `standard` (server/VM) or `switch` (flash-sparing, in-memory SQLite telemetry, pass-through-only ISOs) |
| `SHOAL_EPHEMERAL_DIR` | *(empty)* | Optional `tmpfs` directory (e.g., `/run/shoal`) for ephemeral scratch files |
| `SHOAL_TELEMETRY_STORE` | `sqlite` | `sqlite` (`telemetry.db` on `standard`, in-memory SQLite under `switch`) or `memory` (bounded RAM ring) |
| `SHOAL_PASSTHROUGH_BUFFER_MB` | `4` | Per-stream bounded RAM multi-slot block cache for HTTP Range pass-through `VirtualISO` |
| `SHOAL_MAX_CONCURRENT_POLLS` | `32` (`8` in `switch`) | Max simultaneous background BMC polls |
| `SHOAL_HTTP_VRF` | *(empty)* | Linux VRF interface binding for `/v1/*` and `/mcp` listener |
| `SHOAL_ISO_HTTP_ADDR` | *(empty)* | Dedicated listen address for BMC-facing `/iso/*` listener |
| `SHOAL_ISO_HTTP_VRF` | *(empty)* | Linux VRF interface binding for dedicated `/iso/*` listener |
| `SHOAL_BMC_VRF` | *(empty)* | Linux VRF interface binding for outbound Redfish/IPMI/SOL dialers |
| `SHOAL_ARTIFACT_VRF` | *(empty)* | Linux VRF interface binding for outbound HTTP Range pass-through artifact requests |

---

## 8. Implementation Milestones & Verification

1. Stand up and verify the **Switch Test Lab** (local Ansible `switch_lab` role + `switch-lab.yml`, opt-in `sonic-vs` VM, standalone `scripts/e2e-switch-setup.sh`, `test/e2e/switch_lab_test.go`, and CI `.github/workflows/switch-e2e.yml`).
2. Add `internal/common/netvrf/` (`//go:build linux` `SO_BINDTODEVICE` + `!linux` stub) and split listener support in `cmd/shoal` / `internal/api`.
3. Add HTTP Range pass-through `io.ReaderAt` backing in `internal/common/seediso/` and `internal/common/blobstore/` with `ETag` / `Content-Length` drift detection and bounded RAM read-ahead.
4. Implement `SHOAL_STORAGE_PROFILE=switch` (rejecting local OS/ISO disk storage, keeping telemetry in in-memory SQLite, applying conservative defaults).
5. Add `packaging/switch/{sonic,linux-whitebox}/`, `scripts/install.sh --switch-profile`, and `amd64`/`arm64` CI build matrix.
6. Update `shoal guide`, `primitives.Catalog()`, `README.md`, `docs/api.md`, and verify with unit tests (pass-through range serving, ETag mismatch rejection, switch-mode local cache refusal, zero-byte flash write check), live `switch-lab.yml` KVM pass-through boot, `go run ./scripts/repoaudit`, and `CGO_ENABLED=0` builds for `linux/amd64`, `linux/arm64`, and `windows/amd64`.
