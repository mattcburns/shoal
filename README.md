# Shoal

Shoal is a cross-platform, Go-native, BMC-centric bare-metal lifecycle tool covering **discovery**, **monitoring (observe)**, **provisioning (deploy)**, **AI-assisted reconciliation / OCR / profile generation**, and an **in-guest step runner (`shoal-agent`)**.

It compiles as a single CGO-free binary for **Windows, Linux, and macOS** with a strictly minimal dependency footprint (`golang.org/x/crypto` + `golang.org/x/sys` only; everything else is Go standard library) and zero external infrastructure required (no Postgres, NetBox, nginx, Docker, or Linux host tools required to develop or run).

### Documentation Index
- **[Quickstart Guide](docs/quickstart.md)** — Windows (PowerShell) & Linux/macOS (bash) hands-on walkthrough
- **[Live Image, `shoal-agent` & Zero-Copy VirtualISO](docs/live-image.md)** — `plan.json` steps, on-the-fly OCI container bundling, zero-copy single-ISO boot, and debug dumps
- **[SOL Marker Protocol & Parser Spec](docs/sol-protocol.md)** — exact `SHOAL|1|...` wire grammar, field validation rules, control phases, and OS installer snippets
- **[HTTP API & Web UI Reference](docs/api.md)** — `/v1/*` JSON endpoints, `/ui/*` Web UI, and `/iso/*` Range server
- **[BMC Compatibility & Networking](docs/bmc-compatibility.md)** — Dell iDRAC, HPE iLO (`vsp`), Supermicro, firewall/NAT tips, and debug flags
- **[Ansible KVM + `sushy-tools` Lab](lab/README.md)** — Reproducible Ubuntu 24.04 KVM bare-metal testbed (UEFI/Secure Boot VMs, Redfish Virtual Media, `tcp_sol`, local OCI registry, MinIO, and OTel/Grafana)
- **[Primitives Kernel, Agentic Onboarding & Guidance Store](docs/primitives-kernel.md)** — Implemented capability kernel (`job`, `events`, `plan`, `redfish`, `blob`, `media`, `guest`, `console`, `verify`, `guidance`) for CLI-driven AI hardware onboarding and OOB verification
- **[Architecture & Design Docs](docs/design/)** — [Single-Foundation Consolidation & Script Store](docs/design/primitives-foundation-and-playbooks.md), [OS Provisioning Recipes](docs/design/os-provisioning-recipes.md), [Firmware & BMC Config](docs/design/firmware-and-config.md), [Resilience & Cache Hygiene](docs/design/resilience-and-failure-modes.md), and [Service Self-Observability](docs/design/app-observability.md)

---

## Architecture

Shoal stays **100% Virtual Media + Serial-over-LAN (SOL)** over the BMC management network — no PXE, no TFTP, no provisioning VLAN, and no guest-to-Shoal HTTP callback.

```text
┌──────────────────────────────────────────────────────────────────────────┐
│  cmd/shoal  (Windows / Linux / macOS — single CGO-free binary)           │
│                                                                          │
│  CLI (`shoal ...`)   HTTP API (`/v1/*`)   Web UI (`/ui/*`)   ISO (`/iso/`)│
│                                                                          │
│  ┌──────────────┐   ┌──────────────────┐   ┌──────────────────────────┐  │
│  │   Discover   │   │     Observe      │   │          Deploy          │  │
│  │ probe/ingest │   │ SEL/sensors/fw   │   │ Virtual Media + SOL      │  │
│  │ hybrid AI    │   │ SOL watch + OCR  │   │ Zero-copy VirtualISO     │  │
│  └──────┬───────┘   └────────┬─────────┘   └────────────┬─────────────┘  │
│         │                    │                          │                │
│         └────────────────────┴──────────┬───────────────┘                │
│                                         ▼                                │
│  Local File Stores (~/.shoal/)   Hand-written Redfish / WS / SSH / IPMI  │
│  devices · jobs · telemetry      Pure-Go OCI v2 puller (`ocipull`)       │
│  secrets · profiles · fewshot    Core AI (Ollama / OpenAI-compatible)    │
└─────────────────────────────────────────┬────────────────────────────────┘
                                          │ Redfish Virtual Media + SOL
                                          ▼
┌──────────────────────────────────────────────────────────────────────────┐
│  Bare-Metal Host (booting single El Torito UEFI+BIOS VirtualISO)         │
│                                                                          │
│  cmd/shoal-agent (static Linux Go binary)                                │
│  • Built-in steps: simulate, wipe (BLKDISCARD/zero), image_write (.gz)   │
│  • Offline OCI container steps (`podman` hardware mount profile)         │
│  • Emits SHOAL|1|... progress + heartbeat markers over Serial-over-LAN   │
└──────────────────────────────────────────────────────────────────────────┘
```

### Key Design Choices
- **Minimal dependencies**: Only `golang.org/x/crypto` (for SSH SOL) and `golang.org/x/sys` (transitive + Linux `BLKDISCARD` ioctl). Redfish, WebSocket SOL, IPMI 2.0 RMCP+ SOL, `tcp_sol`, OCI Registry v2 puller, El Torito `VirtualISO` (`io.ReadSeeker`), console screenshot capture, Ollama/OpenAI HTTP clients, JSON/JSONL persistence, HTTP API, ISO file server, and Web UI are all pure Go stdlib.
- **Zero-copy single-ISO provisioning**: With `SHOAL_LIVE_IMAGE_DIR` configured, Shoal combines one shared live-image bundle + `plan.json` + cached OCI `.tar` container images into a single bootable UEFI+BIOS `VirtualISO` served at `/iso/jobs/<job-id>.iso` — **0 bytes of duplicated disk storage** and works on every single-CD BMC (HPE iLO, Supermicro, Dell iDRAC, OpenBMC, `sushy-tools`).
- **Zero external services required**: Durable local file stores (atomic JSON + append-only JSONL) default to `~/.shoal/` (or `SHOAL_DATA_DIR`), including all telemetry (`events.jsonl`, `sensors.jsonl`, `firmware.jsonl`, `job_logs.jsonl`, `power.json`) and AI few-shot learning (`fewshot/`).

---

## Core Capabilities

| Domain | CLI / Surface | What It Does |
|---|---|---|
| **Discover** | `shoal discover probe \| ingest \| confirm`<br>`POST /v1/discover/ingest`, `/confirm` | Live Redfish BMC probing, deterministic Redfish JSON & CSV ingestion, optional AI fallback & photo vision ingest, local JSONL few-shot learning loop. |
| **Observe** | `shoal observe status \| poll \| ocr \| power`<br>`GET /v1/devices/{id}/status\|events\|sensors\|firmware`<br>`POST /v1/devices/{id}/poll\|power` | Background & on-demand Redfish polling (SEL, sensors, firmware, power), native `redfish_sol` (WS → Dell/HPE SSH → IPMI 2.0) + `tcp_sol` (QEMU/KVM lab), byte-level SOL stall detection, host power control, Redfish screenshot capture + vision OCR. |
| **Deploy** | `shoal deploy run \| status \| cancel \| deprovision`<br>`POST /v1/jobs`, `GET /v1/jobs/{id}[/log]`, `POST /v1/jobs/{id}/cancel` | Multi-stage provisioning & deprovision disk wipe over Redfish Virtual Media + SOL, zero-copy El Torito `VirtualISO` + pure-Go OCI container bundling, Dell OEM `VCD-DVD` boot override, mandatory cleanup finalizers, orphan reconciliation. |
| **Agentic Primitives** | `shoal primitives \| job \| plan \| events \| redfish \| blob \| media \| guest \| console \| verify \| guidance`<br>`/v1/primitives*`, `/v1/events/*`, `/v1/agent/*` | Self-describing CLI & HTTP capability kernel: leased Redfish `map`/`request`/`wait-task`, CAS + RAM `--secret` blobs, zero-copy `VirtualISO` overlays (`media.first_byte_read` hooks), interactive `shoal-guestd` SOL JSON-RPC (`exec`, `stream-image`, `put-file`, `get-file`), OOB verification receipts (`bmc-hygiene`, `redfish`, `inband`, `boot-evidence`), segmented causal event log, and Markdown `~/.shoal/knowledge/` guidance store. |
| **Profiles & AI** | `shoal profile generate \| save \| show \| list \| approve`<br>`GET /v1/profiles` | AI-assisted provisioning profile generation with human approval gates for destructive steps; works with local Ollama or OpenAI-compatible cloud endpoints. |
| **Web UI & ISO Server** | `shoal serve -addr :8088 -iso-dir ./isos`<br>`/ui/*`, `/iso/*` | Built-in server-rendered Web UI and BMC-compatible HTTP ISO / VirtualISO server (`GET`/`HEAD`/`Range` `206`). |
| **In-Guest Agent** | `cmd/shoal-agent` + `live-image/` | Static Linux Go step runner executing built-in disk/image steps and air-gapped `podman` hardware containers while streaming `SHOAL\|1\|...` markers over SOL. |

---

## Quick Start

```bash
# 1. Run tests
go test ./...

# 2. Start Shoal (API + Web UI at http://localhost:8088/ui/ + ISO server at /iso/)
go run ./cmd/shoal serve -addr :8088 -iso-dir ./isos

# 3. Test the in-guest agent locally (no VM or BMC needed)
go run ./cmd/shoal-agent -mode simulate -sol-out -
```

See **[docs/quickstart.md](docs/quickstart.md)** for the full Windows & Linux walkthrough.

---

## Configuration (`SHOAL_*`)

All settings are optional; by default Shoal stores state under `~/.shoal/`.

| Variable | Default | Description |
|---|---|---|
| `SHOAL_DATA_DIR` | `~/.shoal` | Root directory for `devices`, `jobs`, `telemetry`, `secrets`, `profiles`, `fewshot`, and `oci-cache`. Individual `SHOAL_*_DIR` vars override it. |
| `SHOAL_HTTP_ADDR` | `:8088` | HTTP listen address for `shoal serve`. |
| `SHOAL_API_URL` | *(derived from `SHOAL_HTTP_ADDR`)* | Base URL targeted by stateless `shoal` CLI primitive commands (`job`, `events`, `redfish`, `guest`, etc.). |
| `SHOAL_API_TOKEN` | *(empty)* | Optional Bearer token protecting `/v1/*` and login password for `/ui/*`. Does **not** gate `/iso/`. |
| `SHOAL_ISO_DIR` | *(empty)* | Local directory served at `/iso/` by `shoal serve` (also `-iso-dir`). |
| `SHOAL_LIVE_IMAGE_DIR` | *(empty)* | Extracted `shoal-live-image-amd64.tar.gz` directory. Enables **zero-copy single-ISO VirtualISOs** (`/iso/jobs/<id>.iso`) for every single-CD BMC with 0 duplicated disk storage. |
| `SHOAL_ISO_BASE_URL` | *(empty)* | Public BMC-reachable HTTP prefix for Virtual Media (e.g. `http://192.168.1.10:8088/iso`). |
| `SHOAL_ISO_DEBUG_DIR` | *(empty)* | Opt-in global debug directory (off by default). Writes generated per-job `.iso` and `.layout.txt` sector map to disk for inspection. Also triggerable per job via `-debug-save-iso` / `debug_save_iso: true`. |
| `SHOAL_OCI_CACHE_DIR` | `~/.shoal/oci-cache` | Local cache for pure-Go pulled OCI container `.tar` archives bundled into per-job ISOs. |
| `SHOAL_OCI_USERNAME` / `SHOAL_OCI_PASSWORD` | *(empty)* | Optional registry credentials (Basic or Bearer token exchange) for private Nexus / OCI registries. |
| `SHOAL_OCI_INSECURE` | `false` | Allow insecure TLS / self-signed certificates for lab OCI registries. |
| `SHOAL_SERIAL_TRANSPORT` | `redfish_sol` | Default SOL transport: `redfish_sol` (real BMCs) or `tcp_sol` (KVM/QEMU lab). |
| `SHOAL_SOL_DEBUG_DIR` | *(empty)* | Opt-in directory to tee raw per-session SOL console bytes for debugging (off by default). |
| `SHOAL_REDFISH_AUTH_MODE` | `basic` | `basic` or `session`. |
| `SHOAL_REDFISH_TLS_MODE` | `off` | `off`, `insecure`, or `custom_ca` (requires `SHOAL_REDFISH_CA_FILE`). |
| `SHOAL_REDFISH_CA_FILE` | *(empty)* | PEM CA bundle when `SHOAL_REDFISH_TLS_MODE=custom_ca`. |
| `SHOAL_BMC_USERNAME` / `SHOAL_BMC_PASSWORD` | *(empty)* | Optional default BMC credentials when not stored per-device. |
| `SHOAL_POLL_IDLE_INTERVAL` | `5m` | Background SEL/sensor/firmware/power poll interval. |
| `SHOAL_POLL_WATCH_INTERVAL` | `30s` | Elevated poll interval while a SOL watch is active. |
| `SHOAL_RECONCILE_FAIL_ORPHANS` | `true` | Fail and clean up orphan `PROVISIONING` jobs on server startup. |
| `SHOAL_LOG_LEVEL` | `info` | `debug`, `info`, `warn`, or `error`. |
| `SHOAL_AI_PROVIDER` | *(empty)* | Optional: `ollama` or `cloud` (OpenAI-compatible). |
| `SHOAL_AI_MODEL` / `SHOAL_AI_VISION_MODEL` | *(empty)* | Text and optional vision model names. |
| `SHOAL_OLLAMA_URL` | *(empty)* | Ollama base URL (e.g. `http://localhost:11434`). |
| `SHOAL_CLOUD_AI_BASE_URL` / `SHOAL_CLOUD_AI_API_KEY` | *(empty)* | OpenAI-compatible endpoint URL and API key. |

---

## Cross-Platform & Offline Builds

```bash
# Control plane (shoal)
CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -o shoal.exe ./cmd/shoal
CGO_ENABLED=0 GOOS=linux   GOARCH=amd64 go build -o shoal ./cmd/shoal
CGO_ENABLED=0 GOOS=darwin  GOARCH=arm64 go build -o shoal ./cmd/shoal

# In-guest agent (shoal-agent)
CGO_ENABLED=0 GOOS=linux   GOARCH=amd64 go build -o shoal-agent ./cmd/shoal-agent

# Optional: vendor the 2 golang.org/x/* modules for 100% offline / Nexus-free builds
go mod vendor
go build -mod=vendor ./cmd/shoal
```

---

## Repository Layout

```text
cmd/
  shoal/                  # Main CLI, HTTP API, Web UI, and ISO/VirtualISO server entrypoint
  shoal-agent/            # Static Linux in-guest step runner & SOL marker emitter
internal/
  agent/                  # Step plan executor, built-ins (simulate/wipe/image_write), shoal-guestd SOL RPC, PodmanRunner
  api/                    # Stdlib net/http JSON API + /v1/agent/* primitives + built-in /iso/ Range & VirtualISO server
  cli/                    # Flag-based CLI subcommands (including self-describing agentic primitives)
  common/                 # blobstore, config, directory, eventlog (segmented JSONL + reactive wait), jobport, models,
                          # ocipull, redact, redfish (+ ipmi & raw client), secrets, seediso (ISO9660 + VirtualISO overlays),
                          # telemetry, validate, watchport
  core/                   # ai (Ollama/OpenAI), fewshot, ocr, profile, reconcile
  deploy/                 # job (Orchestrator, stages, validation) + jobstore (FileStore/Memory)
  discover/               # Hybrid discovery pipeline, live Redfish probe, adapters, gate, merge
  observe/                # Status aggregator, OCR workflow, poll (SEL/sensors/fw), sol (full-duplex redfish_sol + tcp_sol)
  primitives/             # Safety & Lease Kernel, VirtualISO composer, SOL console/guest RPC, OOB verifiers, guidance/ store
  ui/                     # Server-rendered built-in Web UI (/ui/*)
live-image/               # Reproducible Debian Dockerfile + build.sh for UEFI+BIOS live ISO & bundle
lab/                      # Reproducible Ansible KVM + sushy-tools bare-metal testbed (Ubuntu 24.04)
prompts/                  # Embedded AI prompts, JSON schemas, and few-shot seeds
.github/workflows/        # CI (Ubuntu + Windows matrix) and Live Image release workflow
docs/                     # Quickstart, Live Image, API, and BMC Compatibility guides
```

## License

Licensed under **AGPL-3.0**. See [LICENSE](./LICENSE) and [NOTICE](./NOTICE).
