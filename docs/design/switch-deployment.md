# Design: Switch-as-a-Service Deployment (Arista EOS, SONiC & Whitebox Linux)

**Status:** Planned (Phase 6 — After Phase 5)  
**Related:** [inband-http-transport.md](./inband-http-transport.md), [resilience-and-failure-modes.md](./resilience-and-failure-modes.md), [storage-and-secrets.md](./storage-and-secrets.md)  
**Scope:** Deploying `shoal serve` directly on Top-of-Rack (ToR) and OOB management switches (Arista EOS, SONiC, Cumulus/generic Debian whitebox, `linux/amd64` and `linux/arm64`) with Linux VRF isolation, flash-sparing storage, and **pass-through-only** HTTP Range `VirtualISO` streaming.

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
   - Each active stream uses a tiny bounded **in-RAM** sliding read-ahead buffer (default `4 MiB`, configurable via `SHOAL_PASSTHROUGH_BUFFER_MB`) and validates `ETag` / `Content-Length` consistency so mid-stream upstream mutations fail loudly.
   - Result: A ToR switch with <1 GiB free flash mounts and streams a 6 GiB OS ISO or `shoal-live` squashfs directly into a BMC's Virtual Media with **0 bytes written to switch flash**.
   - Upstream auth and TLS reuse existing `SHOAL_ARTIFACT_USER`, `SHOAL_ARTIFACT_PASS`, `SHOAL_ARTIFACT_BEARER_TOKEN`, `SHOAL_ARTIFACT_CA_FILE`, and `SHOAL_ARTIFACT_ALLOWED_HOSTS` (SSRF guard).

### 2.2 Storage Split & Low-Footprint Defaults
| Data Class | Location Under `switch` Profile | Why |
|---|---|---|
| **Persistent low-churn state** (`devices`, `jobs`, `auth`, `secrets`, `audit`, `vendors`, `bundles`, `scripts`, `knowledge`) | Persistent flash (`$SHOAL_DATA_DIR`, e.g., `/mnt/flash/shoal` or `/host/shoal`) | Survives switch reload; tiny, infrequent writes |
| **Ephemeral scratch** | `tmpfs` (`SHOAL_EPHEMERAL_DIR=/run/shoal`) | Zero flash wear |
| **Hardware telemetry** (SEL, sensors, firmware) | **RAM ring only** (`SHOAL_TELEMETRY_STORE=memory`) | Eliminates continuous polling flash writes |
| **OS ISOs / large artifacts / `shoal-live` squashfs** | **Pass-through HTTP Range only** | 0 bytes stored on switch |

Recommended switch defaults automatically applied when `SHOAL_STORAGE_PROFILE=switch` (individually overridable):
- `SHOAL_TELEMETRY_STORE=memory`
- `SHOAL_MAX_CONCURRENT_POLLS=8`
- `SHOAL_TRACE_RING_SIZE=50`
- `SHOAL_PASSTHROUGH_BUFFER_MB=4`
- Recommended runtime env: `GOMEMLIMIT=512MiB`

---

## 3. Split Listeners & Linux VRF Binding (`internal/common/netvrf/`)

Uses Go stdlib `net.ListenConfig.Control` / `net.Dialer.Control` with `golang.org/x/sys/unix.SetsockoptString(fd, unix.SOL_SOCKET, unix.SO_BINDTODEVICE, vrfName)` behind `//go:build linux` (returning a clear unsupported-platform error if set on non-Linux hosts via `//go:build !linux`).

| Variable | Default | Purpose |
|---|---|---|
| `SHOAL_HTTP_VRF` | *(empty)* | Bind northbound API / MCP / metrics listener (`SHOAL_HTTP_ADDR`) to a specific VRF (e.g., `default` or control-plane VRF) |
| `SHOAL_ISO_HTTP_ADDR` | *(empty)* | Optional dedicated listen address for BMC-facing `/iso/*` traffic (e.g., `:8089`) |
| `SHOAL_ISO_HTTP_VRF` | *(empty)* | Bind dedicated `/iso/*` listener to the OOB management VRF (e.g., `mgmt` on SONiC/Cumulus) |
| `SHOAL_BMC_VRF` | *(empty)* | Bind outbound Redfish, IPMI, WebSocket SOL, and SSH SOL dialers to the OOB management VRF |
| `SHOAL_ARTIFACT_VRF` | *(empty)* | Optional VRF for outbound HTTP Range pass-through fetches to the central artifact server |

This keeps northbound API/MCP consumers isolated from the BMC management VRF—BMCs never route into the API VRF, and callers never need direct access to BMC subnets.

---

## 4. Multi-Arch Build Matrix

Extend `.github/workflows/` release and container workflows to produce both **`linux/amd64`** and **`linux/arm64`**:
- Static `CGO_ENABLED=0` `shoal` binaries (`shoal_linux_amd64`, `shoal_linux_arm64`).
- Static `shoal-agent` binaries (`linux/amd64`, `linux/arm64`).
- Multi-arch GHCR container manifest (`ghcr.io/mattcburns/shoal:latest`).
- Switch packages (`shoal-<ver>-eos.<arch>.swix` for Arista EOS).
- `shoal-live` bundles for both `amd64` and `arm64`.

---

## 5. Platform Packaging (`packaging/switch/`)

### 5.1 Arista EOS (`packaging/switch/arista-eos/`)
Two first-class deployment modes:
1. **EOS `container-manager` (OCI Container):**
   - Multi-arch Alpine image with documented EOS `container-manager` CLI configuration.
   - Mounts `/mnt/flash/shoal` (persistent low-churn state) and `tmpfs` at `/run/shoal`.
   - Binds management VRF (`ns-mgmt` / `SHOAL_BMC_VRF`), sets `SHOAL_STORAGE_PROFILE=switch` and `GOMEMLIMIT=512MiB`.
2. **Native EOS SWIX Extension (`shoal-<ver>-eos.<arch>.swix`):**
   - Build script packaging the static `shoal` binary, `/etc/shoal/shoal.env`, and an EOS wrapper script (`shoal-eos-daemon`) into an RPM + `manifest.txt` zipped as a `.swix` archive.
   - Includes documented EOS `daemon shoal` config snippet (`exec /usr/bin/shoal-eos-daemon`, `option vrf mgmt`, clean `ip netns exec ns-mgmt` / dual-netns helper, and graceful `SIGTERM` drain on switch reload).

### 5.2 SONiC Whitebox (`packaging/switch/sonic/`)
- Multi-arch Docker image + SONiC `systemd` unit (`shoal.service`) using `ip vrf exec mgmt` (or `--network host` with `SHOAL_BMC_VRF=mgmt` + `SHOAL_ISO_HTTP_VRF=mgmt`).
- Persistent volume at `/host/shoal` (survives SONiC warm/fast reboot & image upgrades), `tmpfs` at `/run/shoal`, `SHOAL_STORAGE_PROFILE=switch`.
- Ships example `config_db.json` feature table snippet.

### 5.3 Cumulus Linux / Generic Debian Whitebox (`packaging/switch/cumulus-debian/`)
- `systemd` unit (`shoal-switch.service`) supporting either `vrf-exec mgmt` or native `SO_BINDTODEVICE` via minimal ambient capabilities (`AmbientCapabilities=CAP_NET_RAW CAP_NET_BIND_SERVICE`).
- Ships `shoal-switch.env.example` preconfigured for `SHOAL_STORAGE_PROFILE=switch`.
- Adds `--switch-profile` flag to `scripts/install.sh` to install `shoal-switch.service` and configure `/var/lib/shoal` + `/run/shoal`.

---

## 6. Configuration Summary (`SHOAL_*`)

| Variable | Default | Description |
|---|---|---|
| `SHOAL_STORAGE_PROFILE` | `standard` | `standard` (server/VM) or `switch` (flash-sparing, RAM telemetry, pass-through-only ISOs) |
| `SHOAL_EPHEMERAL_DIR` | *(empty)* | Optional `tmpfs` directory (e.g., `/run/shoal`) for ephemeral scratch files |
| `SHOAL_TELEMETRY_STORE` | `file` | `file` (JSONL) or `memory` (in-RAM ring only; default under `switch` profile) |
| `SHOAL_PASSTHROUGH_BUFFER_MB` | `4` | Per-stream bounded RAM read-ahead buffer for HTTP Range pass-through `VirtualISO` |
| `SHOAL_MAX_CONCURRENT_POLLS` | `32` (`8` in `switch`) | Max simultaneous background BMC polls |
| `SHOAL_HTTP_VRF` | *(empty)* | Linux VRF interface binding for `/v1/*` and `/mcp` listener |
| `SHOAL_ISO_HTTP_ADDR` | *(empty)* | Dedicated listen address for BMC-facing `/iso/*` listener |
| `SHOAL_ISO_HTTP_VRF` | *(empty)* | Linux VRF interface binding for dedicated `/iso/*` listener |
| `SHOAL_BMC_VRF` | *(empty)* | Linux VRF interface binding for outbound Redfish/IPMI/SOL dialers |
| `SHOAL_ARTIFACT_VRF` | *(empty)* | Linux VRF interface binding for outbound HTTP Range pass-through artifact requests |

---

## 7. Implementation Milestones & Verification

1. Add `internal/common/netvrf/` (`//go:build linux` `SO_BINDTODEVICE` + `!linux` stub) and split listener support in `cmd/shoal` / `internal/api`.
2. Add HTTP Range pass-through `io.ReaderAt` backing in `internal/common/seediso/` and `internal/common/blobstore/` with `ETag` / `Content-Length` drift detection and bounded RAM read-ahead.
3. Implement `SHOAL_STORAGE_PROFILE=switch` (rejecting local OS/ISO disk storage, enabling `SHOAL_TELEMETRY_STORE=memory`, applying conservative defaults).
4. Add `packaging/switch/{arista-eos,sonic,cumulus-debian}/`, SWIX builder script, `scripts/install.sh --switch-profile`, and `amd64`/`arm64` CI build matrix.
5. Update `shoal guide`, `primitives.Catalog()`, `README.md`, `docs/api.md`, and verify with unit tests (pass-through range serving, ETag mismatch rejection, switch-mode local cache refusal, zero-byte flash write check), `go run ./scripts/repoaudit`, and `CGO_ENABLED=0` builds for `linux/amd64`, `linux/arm64`, and `windows/amd64`.
