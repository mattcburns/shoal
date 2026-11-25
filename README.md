# Shoal

Shoal is a cross-platform, Go-native, BMC-centric bare-metal lifecycle tool covering **discovery**, **monitoring (observe)**, **provisioning (deploy)**, **AI-assisted reconciliation / OCR / profile generation**, and an **in-guest step runner (`shoal-agent`)**.

It compiles as a single CGO-free binary for **Windows, Linux, and macOS** with a strictly minimal dependency footprint (`golang.org/x/crypto` + `golang.org/x/sys` only; everything else is Go standard library) and zero external infrastructure required (no Postgres, NetBox, nginx, or Linux host tools required to develop or run).

> New to Shoal? Start with the **[Quickstart Guide](docs/quickstart.md)** or the **[Live Image & Agent Guide](docs/live-image.md)**.

---

## Architecture

Shoal splits bare-metal lifecycle management into two pure-Go binaries and a reproducible live ISO built in CI:

```text
┌──────────────────────────────────────────────────────────────────────────┐
│  cmd/shoal  (Windows / Linux / macOS — single CGO-free binary)           │
│                                                                          │
│  CLI (`shoal ...`)   HTTP API (`/v1/*`)   Web UI (`/ui/*`)   ISO (`/iso/`)│
│                                                                          │
│  ┌──────────────┐   ┌──────────────────┐   ┌──────────────────────────┐  │
│  │   Discover   │   │     Observe      │   │          Deploy          │  │
│  │ probe/ingest │   │ SEL/sensors/fw   │   │ Virtual Media + SOL      │  │
│  │ hybrid AI    │   │ SOL watch + OCR  │   │ multi-stage + cleanup    │  │
│  └──────┬───────┘   └────────┬─────────┘   └────────────┬─────────────┘  │
│         │                    │                          │                │
│         └────────────────────┴──────────┬───────────────┘                │
│                                         ▼                                │
│  Local File Stores (~/.shoal/)   Hand-written Redfish / WS / SSH / IPMI  │
│  devices · jobs · telemetry      Core AI (Ollama / OpenAI-compatible)    │
│  secrets · profiles · fewshot                                            │
└─────────────────────────────────────────┬────────────────────────────────┘
                                          │ Redfish Virtual Media + SOL
                                          ▼
┌──────────────────────────────────────────────────────────────────────────┐
│  Bare-Metal Host (booting shoal-live-amd64.iso — UEFI + BIOS)            │
│                                                                          │
│  cmd/shoal-agent (static Linux Go binary)                                │
│  • Built-in steps: simulate, wipe (BLKDISCARD/zero), image_write (.gz)   │
│  • OCI container steps (podman hardware mount profile)                   │
│  • Emits SHOAL|1|... progress + heartbeat markers over Serial-over-LAN   │
└──────────────────────────────────────────────────────────────────────────┘
```

### Key Design Choices
- **Minimal dependencies**: Only `golang.org/x/crypto` (for SSH SOL) and `golang.org/x/sys` (transitive + Linux `BLKDISCARD` ioctl). Redfish, WebSocket SOL, IPMI 2.0 RMCP+ SOL, console screenshot capture, Ollama/OpenAI HTTP clients, JSON/JSONL persistence, HTTP API, ISO file server, and Web UI are all pure Go stdlib.
- **No sibling coupling**: `observe` and `deploy` never import each other; they communicate through neutral interfaces in `internal/common/jobport` and `internal/common/watchport`.
- **Zero external services required**: Durable local file stores (atomic JSON + append-only JSONL) default to `~/.shoal/` (or `SHOAL_DATA_DIR`), and `shoal serve -iso-dir ./isos` serves Virtual Media directly with HTTP `Range`/`HEAD` support.

---

## Core Capabilities

| Domain | CLI / Surface | What It Does |
|---|---|---|
| **Discover** | `shoal discover probe \| ingest \| confirm`<br>`POST /v1/discover/ingest`, `/confirm` | Live Redfish BMC probing, deterministic Redfish JSON & CSV ingestion, optional AI fallback & photo vision ingest, few-shot learning loop, local device directory. |
| **Observe** | `shoal observe status \| poll \| ocr \| power`<br>`GET /v1/devices/{id}/status\|events\|sensors\|firmware`<br>`POST /v1/devices/{id}/poll\|power` | Background & on-demand Redfish polling (SEL, thermal/power sensors, firmware inventory, power state), native `redfish_sol` (WebSocket → SSH → stdlib IPMI 2.0), byte-level SOL stall detection, host power control, Redfish screenshot capture + vision OCR. |
| **Deploy** | `shoal deploy run \| status \| cancel \| deprovision`<br>`POST /v1/jobs`, `GET /v1/jobs/{id}[/log]`, `POST /v1/jobs/{id}/cancel` | Multi-stage provisioning & deprovision disk wipe over Redfish Virtual Media + SOL, Dell OEM `VCD-DVD` one-time boot override, mandatory cleanup finalizers (eject media + clear boot override), orphan reconciliation on startup. |
| **Profiles & AI** | `shoal profile generate \| save \| show \| list \| approve`<br>`GET /v1/profiles` | AI-assisted provisioning profile generation with human approval gates for destructive steps; works with local Ollama or OpenAI-compatible cloud endpoints. |
| **Web UI & ISO Server** | `shoal serve -addr :8088 -iso-dir ./isos`<br>`/ui/*`, `/iso/*` | Built-in server-rendered Web UI (devices, status, events, jobs, sensors, firmware) and BMC-compatible HTTP ISO server (`GET`/`HEAD`/`Range` `206`). |
| **In-Guest Agent** | `cmd/shoal-agent` + `live-image/` | Static Linux Go step runner that executes built-in disk/image operations and OCI vendor containers (`podman` with hardware mounts) while streaming `SHOAL\|1\|...` markers over SOL. |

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

See **[docs/quickstart.md](docs/quickstart.md)** for a full Windows & Linux walkthrough (live BMC probing, polling, provisioning, deprovisioning, AI setup, and vendoring).

---

## Configuration (`SHOAL_*`)

All settings are optional; by default Shoal stores state under `~/.shoal/`.

| Variable | Default | Description |
|---|---|---|
| `SHOAL_DATA_DIR` | `~/.shoal` | Root directory for `devices`, `jobs`, `telemetry`, `secrets`, `profiles`, and `fewshot`. Individual `SHOAL_*_DIR` vars override it. |
| `SHOAL_HTTP_ADDR` | `:8088` | HTTP listen address for `shoal serve`. |
| `SHOAL_API_TOKEN` | *(empty)* | Optional Bearer token protecting `/v1/*` and login password for `/ui/*`. Does **not** gate `/iso/` so BMCs can mount media. |
| `SHOAL_ISO_DIR` | *(empty)* | Local directory served at `/iso/` by `shoal serve` (also `-iso-dir`). |
| `SHOAL_BOOTKIT_DIR` | *(empty)* | Extracted `shoal-bootkit-amd64.tar.gz` directory. Enables **zero-copy single-ISO VirtualISOs** (`/iso/jobs/<id>.iso`) that work on every single-CD BMC (HPE iLO, Supermicro, Dell, OpenBMC, `sushy-tools`) with 0 duplicated disk storage. |
| `SHOAL_ISO_DEBUG_DIR` | *(empty)* | Opt-in global debug directory (off by default). When set (or when `-debug-save-iso` / `debug_save_iso: true` is passed per job), writes the generated ISO and its `.layout.txt` sector map to disk for inspection. |
| `SHOAL_ISO_BASE_URL` | *(empty)* | Public HTTP prefix used to resolve profile `iso_base` filenames and per-job ISO URLs (e.g. `http://192.168.1.10:8088/iso`). |
| `SHOAL_OCI_CACHE_DIR` | `~/.shoal/oci-cache` | Local cache for pure-Go pulled OCI container `.tar` archives bundled into per-job seed ISOs. |
| `SHOAL_OCI_USERNAME` / `SHOAL_OCI_PASSWORD` | *(empty)* | Optional registry credentials (Basic or Bearer token exchange) for private Nexus / OCI registries. |
| `SHOAL_OCI_INSECURE` | `false` | Allow insecure TLS / self-signed certificates for lab OCI registries. |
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

## Cross-Platform Builds

```bash
# Control plane (shoal)
CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -o shoal.exe ./cmd/shoal
CGO_ENABLED=0 GOOS=linux   GOARCH=amd64 go build -o shoal ./cmd/shoal
CGO_ENABLED=0 GOOS=darwin  GOARCH=arm64 go build -o shoal ./cmd/shoal

# In-guest agent (shoal-agent)
CGO_ENABLED=0 GOOS=linux   GOARCH=amd64 go build -o shoal-agent ./cmd/shoal-agent
```

### Offline / Corporate Nexus Builds
Because `go.mod` only requires `golang.org/x/crypto` and `golang.org/x/sys`, you can vendor them once and build completely offline with zero proxy lookups:

```bash
go mod vendor
go build -mod=vendor ./cmd/shoal
```

---

## Repository Layout

```text
cmd/
  shoal/                  # Main CLI, HTTP API, Web UI, and ISO server entrypoint
  shoal-agent/            # Static Linux in-guest step runner & SOL marker emitter
internal/
  agent/                  # Step plan executor, built-ins (simulate/wipe/image_write), PodmanRunner
  api/                    # Stdlib net/http JSON API + built-in /iso/ Range file server
  cli/                    # Flag-based CLI subcommands + OS-specific signal helpers
  common/                 # config, directory, jobport, models, redact, redfish (+ ipmi), secrets, telemetry, validate, watchport
  core/                   # ai (Ollama/OpenAI), fewshot, ocr, profile, reconcile
  deploy/                 # job (Orchestrator, stages, validation) + jobstore (FileStore/Memory)
  discover/               # Hybrid discovery pipeline, live Redfish probe, adapters, gate, merge
  observe/                # Status aggregator, OCR workflow, poll (SEL/sensors/fw), sol (watch/parser/RedfishTransport)
  ui/                     # Server-rendered built-in Web UI (/ui/*)
live-image/               # Reproducible Debian Dockerfile + build.sh for UEFI+BIOS live ISO & bootkit
prompts/                  # Embedded AI prompts, JSON schemas, and few-shot seeds
.github/workflows/        # CI (Ubuntu + Windows matrix) and Live Image & Bootkit release workflow
docs/                     # Quickstart and Live Image guides
```

## License

Licensed under **AGPL-3.0**. See [LICENSE](./LICENSE) and [NOTICE](./NOTICE).
