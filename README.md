# Shoal — The AI-Native Bare-Metal Management Platform

Shoal is a single-binary (`CGO_ENABLED=0`), AI-native bare-metal lifecycle platform and capability kernel written in Go. It turns heterogeneous physical servers (Dell iDRAC, HPE iLO, Supermicro, Lenovo, OpenBMC) into a **safe, self-describing, verifiable capability surface** that both **AI coding/ops agents** (Claude Code, Gemini CLI, Codex, MCP clients) and **deterministic fleet automation** can drive over **Redfish Virtual Media + Serial-over-LAN (SOL)** — with zero PXE/DHCP/TFTP, zero external databases, and zero host dependencies.

---

## Why an AI-Native Bare-Metal Platform?

Traditional bare-metal tools (Ironic, MAAS, Tinkerbell, Cobbler) struggle in real datacenters because physical hardware is messy: every vendor BMC firmware revision, RAID controller (`PERC`, `SmartArray`, `BOSS`), NVMe layout, and OS installer carries brittle edge cases that break rigid pre-compiled workflows. Yet handing an AI agent raw `curl` or `ipmitool` access with plaintext BMC credentials is a non-starter for production infrastructure.

Shoal bridges that gap with a **Bare-Metal Capability Kernel** designed around the **"0 → 1 Agentic Discovery to 1 → 1,000 Deterministic Scale"** lifecycle:

```text
  ┌────────────────────────────────────────────────────────────────────────────┐
  │ 1. ONBOARD & EXPLORE ("0 → 1" — Agentic Mode)                              │
  │    Point an AI agent at an unfamiliar server or OS ISO. The agent uses     │
  │    leased primitives (`redfish`, `guest.boot-live`, `guest.exec` over SOL) │
  │    to inspect live hardware in 7ms, adapt to vendor quirks, and verify.    │
  └─────────────────────────────────────┬──────────────────────────────────────┘
                                        ▼
  ┌────────────────────────────────────────────────────────────────────────────┐
  │ 2. CAPTURE INSTITUTIONAL MEMORY (`shoal guidance`)                         │
  │    Discovered BMC quirks & proven runbooks are saved as tagged Markdown in │
  │    `~/.shoal/knowledge/` and auto-injected on Turn 0 of matching hardware  │
  │    (matched by Redfish vendor/model + in-band PCI storage/NIC tags).       │
  └─────────────────────────────────────┬──────────────────────────────────────┘
                                        ▼
  ┌────────────────────────────────────────────────────────────────────────────┐
  │ 3. GRADUATE & SCALE ("1 → 1,000" — `shoal script` & `shoal bundle`)        │
  │    Proven sequences graduate into schema-validated Operator Scripts        │
  │    (`script.json` + companion templates) and immutable `.tar.gz` bundles   │
  │    that execute across hundreds of nodes with ZERO LLM token cost.         │
  │    If node #417 hits a surprise hardware condition (`-on-error pause`),    │
  │    an AI agent attaches directly to the live `job_id` to rescue it.        │
  └────────────────────────────────────────────────────────────────────────────┘
```

### Five AI-Native Pillars

1. **Zero-Trust Credential & Safety Sandbox (`internal/primitives.Kernel`):**
   - **Agents never see BMC passwords:** Callers only pass `device_id` (or opaque `secret_ref` handles); credentials and per-job `{{secret:...}}` overlays are resolved strictly inside `shoal serve` RAM and scrubbed by `internal/common/redact`.
   - **Hard physical safety guardrails:** Exclusive per-device leases (`deviceLeases`), active-host `maintenance_mode` protection (blocking accidental destructive wipes on production nodes), anti-bricking `flash_lock` (preventing power resets mid-firmware flash even on cancel/crash), and mandatory out-of-band `VerificationReceipt` checks (`oob.bmc_hygiene`, `oob.sol`, `oob.inband_guest`).
2. **7ms Live In-Band Introspection Over Air-Gapped SOL (`shoal-guestd`):**
   - Boot any server into `shoal-live` over a single Redfish Virtual Media CD and execute structured JSON-RPC (`guest.exec`, `guest.stream-image`, `guest.put-file`, `guest.get-file`, `verify.inband`, plus air-gapped OCI hardware containers like `perccli`/`mlxconfig`/`nvme-cli`) over full-duplex Serial-over-LAN with CRC32 + `SHOAL_NACK` retransmit — no provisioning VLAN or guest-to-Shoal network route required.
3. **Reactive Causal Event Stream (No Token-Burning Poll Loops):**
   - Instead of an agent polling Redfish in a loop, `shoal events wait` blocks reactively (<1 ms wakeup) until ground-truth hardware milestones fire (`media.first_byte_read` when the BMC firmware actually reads sector 0 of the VirtualISO, `guest.ready` with discovered PCI hardware tags, `bmc.sel_entry`, etc.).
4. **Zero-Copy Single-CD `VirtualISO` Composer (`internal/common/seediso`):**
   - Synthesizes per-job bootable UEFI+BIOS ISOs (ISO9660 + El Torito + Level 3 multi-extent >4 GiB files) in ~200 KB of RAM by overlaying per-host Kickstart / Autoinstall / Ignition / Cloudbase-Init configs, OS disk images, and OCI `.tar` containers onto shared base files via `io.ReaderAt` — **0 bytes of duplicated disk storage**.
5. **Self-Describing Surface for Any Agent or Orchestrator:**
   - Every capability is discoverable via `shoal primitives list|describe`, schema-constrained via `shoal script schema` (`prompts/schemas/script.v1.json`), traced end-to-end with pure-Go W3C distributed tracing (`GET /v1/agent/jobs/{id}/trace`), and exposed uniformly over the `shoal` CLI and `/v1/*` HTTP JSON API.

---

## Documentation Index

- **[Quickstart Guide](docs/quickstart.md)** — Windows (PowerShell) & Linux/macOS (bash) walkthrough for both deterministic scripts and interactive AI agent workflows
- **[Primitives Kernel, Agentic Onboarding & Guidance Store](docs/primitives-kernel.md)** — Capability kernel (`job`, `events`, `plan`, `redfish`, `blob`, `media`, `guest`, `console`, `verify`, `guidance`, `script`, `bundle`)
- **[Live Image & `shoal-guestd` Guide](docs/live-image.md)** — Interactive SOL JSON-RPC responder, air-gapped OCI container execution, zero-copy `VirtualISO` overlays, and PCI hardware tag discovery
- **[SOL Marker Protocol & Parser Spec](docs/sol-protocol.md)** — `SHOAL|1|...` wire grammar, `<80`-column `shoal-guestd` framing, and OS installer snippets
- **[HTTP API Reference](docs/api.md)** — `/v1/*` JSON endpoints, `/iso/*` Range & `VirtualISO` server, `/metrics`, and `/readyz` graceful drain
- **[BMC Compatibility & Networking](docs/bmc-compatibility.md)** — Dell iDRAC, HPE iLO (`vsp`), Supermicro, firewall/NAT tips, and debug flags
- **[Ansible KVM + `sushy-tools` Lab](lab/README.md)** — Reproducible Ubuntu 24.04 KVM bare-metal testbed (UEFI/Secure Boot VMs, Redfish Virtual Media, `tcp_sol`, local OCI registry, SeaweedFS S3, and OTel/Grafana)
- **[Architecture & Design Docs](docs/design/)** —
  - *Implemented:* [Single-Foundation Kernel, Script Store & Bundles](docs/design/primitives-foundation-and-playbooks.md), [Zero-Copy OS Provisioning Recipes](docs/design/os-provisioning-recipes.md), [Firmware & BIOS/RAID Config](docs/design/firmware-and-config.md), [Resilience & Crash Recovery](docs/design/resilience-and-failure-modes.md), [Service Self-Observability (W3C OTLP & Prometheus)](docs/design/app-observability.md), [External-First Secrets & State Hygiene](docs/design/storage-and-secrets.md), [Streamable HTTP MCP Interface (`/mcp`)](docs/design/mcp-interface.md), [In-Band HTTP Guest Transport & BYO-iPXE](docs/design/inband-http-transport.md), [Embedded Zero-Build Web UI](docs/design/embedded-web-ui.md)

---

## Architecture

Shoal compiles as a single `CGO_ENABLED=0` binary for **Linux, macOS, and Windows** with a strictly minimal dependency footprint (`golang.org/x/crypto` + `golang.org/x/sys` only; everything else is Go standard library).

```text
┌──────────────────────────────────────────────────────────────────────────┐
│  cmd/shoal  (Linux / macOS / Windows — single CGO_ENABLED=0 binary)      │
│                                                                          │
│  AI Agents & CLI (`shoal ...`)  REST (`/v1/*`)  MCP (`/mcp`)  Web UI (`/`)│
│                                                                          │
│  ┌──────────────────────────────┐  ┌────────────────┐  ┌──────────────┐  │
│  │      Primitives Kernel       │  │  Script Runner │  │   Discover   │  │
│  │ Leases · Safety Gates · Plan │  │  & 3-Layer     │  │   & Observe  │  │
│  │ Blobs · Zero-Copy VirtualISO │  │  .tar.gz       │  │ SEL/Sensors  │  │
│  │ Guest SOL/HTTP · OOB Verify  │  │  Bundle Store  │  │ Screenshots  │  │
│  └──────────────┬───────────────┘  └───────┬────────┘  └──────┬───────┘  │
│                 └──────────────────────────┼──────────────────┘          │
│                                            ▼                             │
│  Causal Event Ring + Local Stores (~/.shoal/)   Pure-Go Redfish/WS/IPMI  │
│  devices · jobs · events · blobs · knowledge    Pure-Go OCI v2 (`ocipull`)│
│  scripts · bundles · telemetry · W3C traces     Secrets (Vault/Exec/AES) │
└────────────────────────────────────────────┬─────────────────────────────┘
                                             │ Redfish Virtual Media + SOL
                                             ▼
┌──────────────────────────────────────────────────────────────────────────┐
│  Bare-Metal Host (booting single El Torito UEFI+BIOS VirtualISO)         │
│                                                                          │
│  cmd/shoal-agent (`shoal-guestd` static Linux Go responder)              │
│  • Full-duplex <80-col SOL JSON-RPC (`exec`, `stream_image`, `put/get`)  │
│  • Automatic sysfs PCI / storage / NIC hardware tag discovery            │
│  • Air-gapped OCI container execution (`podman` hardware mount profile)  │
│  • Deterministic pre-reboot `inband_check` & read-only disk guards       │
└──────────────────────────────────────────────────────────────────────────┘
```

---

## Core Capabilities

| Domain | CLI / API Surface | What It Does |
|---|---|---|
| **Agentic Primitives Kernel** | `shoal primitives \| job \| plan \| events \| redfish \| blob \| media \| guest \| console \| verify`<br>`/v1/primitives*`, `/v1/events/*`, `/v1/agent/*` | Self-describing capability kernel: exclusive device leases, active-host `maintenance_mode` & `flash_lock` guards, leased Redfish `map`/`request`/`wait-task`, CAS + RAM `-secret` blobs, zero-copy `VirtualISO` overlays (`media.first_byte_read` hooks), interactive `shoal-guestd` SOL JSON-RPC (`exec`, `stream-image`, `put-file`, `get-file`), OOB verification receipts (`bmc-hygiene`, `redfish`, `inband`, `boot-evidence`), reactive causal event stream, and W3C job trace waterfalls (`/v1/agent/jobs/{id}/trace`). |
| **Guidance Store (Agent Memory)** | `shoal guidance list \| show \| match \| save \| feedback`<br>`/v1/agent/guidance*` | Hardware-indexed Markdown quirks and runbooks (`~/.shoal/knowledge/`) automatically matched at job start against Redfish vendor/model and in-band PCI storage/NIC tags (`hardware_tags`), with confidence & staleness tracking (`.feedback.json`). |
| **Operator Scripts & OS Seeds** | `shoal script schema \| list \| show \| validate \| save \| run \| delete`<br>`/v1/agent/scripts*` | Pure-Go deterministic runner for schema-validated `script.json` + `files/` playbooks (zero LLM cost at scale, `-on-error pause` live agent handoff). Ships with embedded Layer 0 seed packs: `deploy-ubuntu-cloud`, `deploy-esx`, `deploy-windows-cloudbase`, `deploy-flatcar`, `inspect-hardware`, and `deprovision-wipe`. |
| **Immutable Bundle Overlay** | `shoal bundle list \| export \| import \| sync \| remove`<br>`/v1/agent/bundles*` | Distributes verified scripts and hardware quirks across `shoal serve` instances as unextracted, secret-scrubbed `.tar.gz` bundles indexed in RAM behind a 3-layer SemVer overlay (`Layer 2 local > Layer 1 bundles > Layer 0 builtin`). |
| **Device Directory & Observe** | `shoal device list \| enroll \| state \| credentials \| status \| sensors \| firmware \| poll \| power`<br>`shoal discover probe \| ingest`<br>`/v1/discover/*`, `/v1/devices/*` | Enroll and manage bare-metal nodes on `shoal serve` (with custom names, resting states, maintenance mode, and server-side BMC credentials), background Redfish polling (SEL edge events routed to `eventlog`, sensors, firmware, power), native `redfish_sol` (WS → Dell/HPE SSH → IPMI 2.0) + `tcp_sol`, and raw BMC KVM screenshot capture over REST & MCP. |
| **Streamable HTTP MCP** | `POST /mcp`, `shoal mcp` | Pure-Go Model Context Protocol server exposing 22 curated bare-metal tools and 5 on-demand resources (including `shoal://guide`) for remote AI agents, plus a local stdio-to-HTTP bridge (`shoal mcp`). |
| **ISO & VirtualISO Server** | `shoal serve -addr :8088 -iso-dir ./isos`<br>`/iso/*` | Built-in BMC-compatible HTTP ISO, zero-copy `VirtualISO`, and capability-token blob server (`GET`/`HEAD`/`Range` `206`) with graceful drain (`/readyz`, `/v1/admin/drain`). |
| **Embedded Web UI** | `http://<shoal-host>:8088/`<br>`SHOAL_UI_ENABLED`, `SHOAL_UI_READONLY`, `SHOAL_UI_DEMO_ENABLED` | Zero-build, air-gap-safe demo & diagnostics console embedded via `//go:embed`: Fleet Overview, Live Job Inspector (PlanLedger, ANSI SOL console + interactive send bar, W3C trace waterfall), Device Diagnostics (sensors/firmware/power), Library + Script Runner, Live Events, and opt-in Demo/Fault Injection pane. |

---

## Install & Quick Start

### 1. Install CLI (Linux / macOS)

```bash
curl -fsSL https://raw.githubusercontent.com/mattcburns/shoal/master/scripts/install.sh | sh
shoal version
# Optional: save your server URL & API token once (~/.shoal/token, 0600) so CLI & AI agents authenticate automatically
shoal auth login -api http://<shoal-host>:8088
shoal auth status
```

*(Windows amd64 `.zip` and Linux/macOS `.tar.gz` archives are also available on the [Releases](https://github.com/mattcburns/shoal/releases) page.)*

### 2. Run as a Linux Service (`systemd` + `shoal-live`)

Installs `shoal`, downloads and extracts `shoal-live-image-amd64.tar.gz` into `/var/lib/shoal/live-image`, and installs `shoal.service` + `/etc/shoal/shoal.env`:

```bash
curl -fsSL https://raw.githubusercontent.com/mattcburns/shoal/master/scripts/install.sh | sudo sh -s -- --server
sudo $EDITOR /etc/shoal/shoal.env   # set SHOAL_ISO_BASE_URL and SHOAL_API_TOKEN
sudo systemctl enable --now shoal
curl -fsS http://127.0.0.1:8088/readyz
# Open the embedded Web UI at http://<host>:8088/
```

To **upgrade** an existing `--server` installation (preserves `/etc/shoal/shoal.env` and `/var/lib/shoal`):
```bash
curl -fsSL https://raw.githubusercontent.com/mattcburns/shoal/master/scripts/install.sh | sudo sh -s -- --server
sudo systemctl restart shoal
```

### 3. Run via Docker (GHCR)

```bash
docker run -d --name shoal --restart unless-stopped \
  --network host \
  -v shoal-data:/var/lib/shoal \
  -e SHOAL_ISO_BASE_URL=http://<host-oob-ip>:8088/iso \
  -e SHOAL_API_TOKEN=<secret-token> \
  ghcr.io/mattcburns/shoal:latest
```

### 4. Uninstall

```bash
# CLI only (Linux / macOS)
curl -fsSL https://raw.githubusercontent.com/mattcburns/shoal/master/scripts/install.sh | sh -s -- --uninstall

# Linux server (stops/disables shoal.service and removes binary + unit; preserves /etc/shoal and /var/lib/shoal)
curl -fsSL https://raw.githubusercontent.com/mattcburns/shoal/master/scripts/install.sh | sudo sh -s -- --uninstall

# Full purge (also removes /etc/shoal, /var/lib/shoal, and the shoal system user)
curl -fsSL https://raw.githubusercontent.com/mattcburns/shoal/master/scripts/install.sh | sudo sh -s -- --uninstall --purge
```

### 5. Two Ways to Drive Shoal

#### Mode A: Run a Built-In Operator Script (Zero-LLM Deterministic Fast Path)
```bash
# List built-in Layer 0 seed scripts (Ubuntu, ESX, Windows Cloudbase, Flatcar, Hardware Inspect, Wipe)
shoal script list

# Run an end-to-end Ubuntu 24.04 cloud-image deployment (or pass -on-error pause for live AI rescue)
shoal script run \
  -script deploy-ubuntu-cloud \
  -device node-1 \
  -param hostname=edge-01 \
  -param image_src=ubuntu-24.04-cloudimg-amd64.raw.gz \
  -on-error pause
```

#### Mode B: Interactive AI Agent Onboarding ("0 → 1" Hardware Discovery)
```bash
# 0. Give any AI agent (Claude Code, Gemini CLI, Codex) full operational context in one command
shoal guide            # offline operational mental model, safety rails, and CLI patterns
shoal guide -live      # also appends live server status, devices, active jobs, and scripts

# 1. Enroll a server (or list existing ones) and self-discover primitives
shoal device enroll -name node-1 -bmc-ip 192.168.1.50 -bmc-user root -bmc-pass-file ./bmc.pass
shoal primitives list
shoal primitives describe guest.boot-live

# 2. Acquire an exclusive device lease & retrieve Turn-0 matched hardware guidance
shoal job start -device node-1 -intent "Onboard new server and inspect RAID/disks" -allow-disruptive

# 3. Boot into shoal-guestd over Virtual Media + SOL and inspect live hardware in milliseconds
shoal guest boot-live -job <job_id>
shoal guest exec -job <job_id> -- lsblk -J -b -o NAME,SIZE,TYPE,MODEL,TRAN

# 4. Save any newly discovered BMC/hardware quirk for future jobs, verify hygiene, and complete
shoal guidance save -id dell-r750-vcd-boot -kind quirk -title "iDRAC9 VCD-DVD boot override" \
  -tags vendor:dell,model:poweredge-r750 -body-file ./quirk.md
shoal media eject -job <job_id>
shoal verify bmc-hygiene -job <job_id>
shoal job complete -job <job_id> -summary "Hardware inspected and quirk recorded"
```

See **[docs/quickstart.md](docs/quickstart.md)** for the complete Windows & Linux walkthrough.

---

## Configuration (`SHOAL_*`)

All settings are optional; by default Shoal stores state under `~/.shoal/`.

| Variable | Default | Description |
|---|---|---|
| `SHOAL_DATA_DIR` | `~/.shoal` | Root directory for `devices`, `jobs`, `events`, `blobs`, `knowledge`, `scripts`, `bundles`, `telemetry`, `secrets`, and `oci-cache`. |
| `SHOAL_HTTP_ADDR` | `:8088` | HTTP listen address for `shoal serve`. |
| `SHOAL_TLS_CERT_FILE` / `SHOAL_TLS_KEY_FILE` | *(empty)* | Optional native TLS cert and key for `shoal serve` (both must be set together). |
| `SHOAL_GUEST_URL` / `SHOAL_GUEST_CA_SHA256` | *(derived)* | Externally reachable URL and optional 64-hex SHA-256 cert pin for in-band HTTP/HTTPS `shoal-guestd` transport. |
| `SHOAL_API_URL` | *(derived from `~/.shoal/api_url` or `SHOAL_HTTP_ADDR`)* | Base URL targeted by stateless `shoal` CLI commands (`device`, `job`, `script`, `bundle`, `events`, `redfish`, `guest`, `mcp`, etc.). |
| `SHOAL_API_TOKEN` / `SHOAL_API_TOKEN_FILE` | *(empty; CLI falls back to `~/.shoal/token`)* | Optional Bearer token protecting `/v1/*`, `/mcp`, and `/debug/pprof/*`. Does **not** gate `/`, `/ui/*`, `/iso/*`, `/v1/boot/*`, or `/v1/guest/*`. Use `shoal auth login` to save `~/.shoal/token` (`0600`) once. |
| `SHOAL_UI_ENABLED` / `SHOAL_UI_READONLY` / `SHOAL_UI_DEMO_ENABLED` | `true` / `false` / `false` | Controls the embedded zero-build Web UI (`/`, `/ui/*`), read-only demo mode, and opt-in `#/demo` fault-injection pane. |
| `SHOAL_MCP_ENABLED` / `SHOAL_MCP_ALLOWED_ORIGINS` | `true` / *(empty)* | Enable/disable `POST /mcp` and optional `Origin` allowlist. |
| `SHOAL_SECRETS_BACKEND` | `encrypted_file` | BMC credential backend: `encrypted_file` (AES-256-GCM), `vault` (HashiCorp Vault KV v2), or `exec` (external helper binary). |
| `SHOAL_ISO_DIR` | *(empty)* | Local directory served at `/iso/` by `shoal serve` (also `-iso-dir`). |
| `SHOAL_LIVE_IMAGE_DIR` | *(empty)* | Extracted `shoal-live-image-amd64.tar.gz` directory. Enables **zero-copy single-ISO VirtualISOs** for every single-CD BMC with 0 duplicated disk storage. |
| `SHOAL_ISO_BASE_URL` | *(empty)* | Public BMC-reachable HTTP prefix for Virtual Media (e.g. `http://192.168.1.10:8088/iso`). |
| `SHOAL_ISO_DEBUG_DIR` | *(empty)* | Opt-in global debug directory (off by default) for dumping composed VirtualISOs and `.layout.txt` sector maps. |
| `SHOAL_ARTIFACT_CACHE_MAX_GB` | `0` *(unlimited)* | Optional max GiB for remote CAS `blobstore` cache (evicts unpinned blobs in LRU order). |
| `SHOAL_ARTIFACT_MIN_FREE_GB` | `0` | Optional minimum free disk space reserve (GiB) enforced before pulling remote blobs. |
| `SHOAL_ARTIFACT_ALLOWED_HOSTS` | *(empty)* | Optional comma-separated hostname/suffix allowlist for remote `blob.fetch` URLs (SSRF guard). |
| `SHOAL_OCI_CACHE_DIR` | `~/.shoal/oci-cache` | Local cache for pure-Go pulled OCI container `.tar` archives bundled into per-job VirtualISOs. |
| `SHOAL_OCI_USERNAME` / `SHOAL_OCI_PASSWORD` | *(empty)* | Optional registry credentials (Basic or Bearer token exchange) for private OCI registries. |
| `SHOAL_OCI_INSECURE` | `false` | Allow insecure TLS / self-signed certificates for lab OCI registries. |
| `SHOAL_SERIAL_TRANSPORT` | `redfish_sol` | Default SOL transport: `redfish_sol` (real BMCs) or `tcp_sol` (KVM/QEMU lab). |
| `SHOAL_SOL_DEBUG_DIR` | *(empty)* | Opt-in directory to tee raw per-session SOL console bytes for debugging (off by default). |
| `SHOAL_REDFISH_AUTH_MODE` | `basic` | `basic` or `session`. |
| `SHOAL_REDFISH_TLS_MODE` | `off` | `off`, `insecure`, or `custom_ca` (requires `SHOAL_REDFISH_CA_FILE`). |
| `SHOAL_REDFISH_CA_FILE` | *(empty)* | PEM CA bundle when `SHOAL_REDFISH_TLS_MODE=custom_ca`. |
| `SHOAL_BMC_USERNAME` / `SHOAL_BMC_PASSWORD` | *(empty)* | Optional default BMC credentials when not stored per-device. |
| `SHOAL_POLL_IDLE_INTERVAL` | `5m` | Background SEL/sensor/firmware/power poll interval. |
| `SHOAL_POLL_WATCH_INTERVAL` | `30s` | Elevated poll interval while an active job lease is open on a device. |
| `SHOAL_OTLP_ENDPOINT` | *(empty)* | Optional OTLP/HTTP collector base URL (e.g. `http://localhost:4318`) for exporting W3C job trace spans (`/v1/traces`). |
| `SHOAL_TRACE_RING_SIZE` | `200` | Number of completed job trace waterfalls kept in the always-on in-memory trace ring (`GET /v1/agent/jobs/{id}/trace`). |
| `SHOAL_DRAIN_TIMEOUT` | `30m` | Maximum wait for active jobs and `/iso/mounts/*` streams to finish on `SIGTERM` or `POST /v1/admin/drain`. |
| `SHOAL_PPROF_ENABLED` | `false` | Mount `/debug/pprof/*` behind `SHOAL_API_TOKEN` auth when `true`. |
| `SHOAL_EVENT_RETENTION_DAYS` / `SHOAL_TELEMETRY_RETENTION_DAYS` | `30` / `14` | Retention age in days for pruning closed eventlog and telemetry JSONL files (`0` disables). |
| `SHOAL_LOG_LEVEL` | `info` | `debug`, `info`, `warn`, or `error`. |

---

## Cross-Platform & Offline Builds

```bash
# Control plane (shoal)
CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -o shoal.exe ./cmd/shoal
CGO_ENABLED=0 GOOS=linux   GOARCH=amd64 go build -o shoal ./cmd/shoal
CGO_ENABLED=0 GOOS=darwin  GOARCH=arm64 go build -o shoal ./cmd/shoal

# In-guest responder (shoal-agent)
CGO_ENABLED=0 GOOS=linux   GOARCH=amd64 go build -o shoal-agent ./cmd/shoal-agent

# Optional: vendor golang.org/x/* for 100% offline / air-gapped builds
go mod vendor
go build -mod=vendor ./cmd/shoal
```

---

## Repository Layout

```text
cmd/
  shoal/                  # Main CLI, HTTP API (/v1/*), and ISO/VirtualISO server (/iso/*) entrypoint
  shoal-agent/            # Static Linux shoal-guestd SOL JSON-RPC responder entrypoint
internal/
  agent/                  # shoal-guestd SOL JSON-RPC server, sysfs PCI hardware tags, SHOAL|1|... markers, PodmanRunner
  api/                    # Stdlib net/http JSON API + /v1/agent/* + /v1/guest/* + /v1/boot/* + /mcp + /iso/*
  ui/                     # Zero-build embedded Web UI (//go:embed all:assets) served at / and /ui/*
  cli/                    # Flag-based CLI subcommands & self-describing Primitives Kernel / Script / Bundle / MCP clients
  common/                 # blobstore (CAS + LRU), config, directory, eventlog (segmented JSONL + reactive wait),
                          # models, observability (pure-Go W3C tracer + OTLP), ocipull, redact, redfish (+ ipmi & raw),
                          # secrets (Vault/exec/AES-256-GCM), seediso (ISO9660 + El Torito + Level 3 VirtualISO), telemetry, validate
  discover/               # Deterministic Redfish BMC probe & ingestion pipeline
  observe/                # Status aggregator, poll (SEL/sensors/fw), sol (full-duplex redfish_sol + tcp_sol)
  primitives/             # Safety & Lease Kernel, VirtualISO composer, SOL console/guest RPC, OOB verifiers,
                          # guidance/ store, script/ (Layer 0/1/2 store, validator, runner, seeds/), bundle/ (.tar.gz overlay)
live-image/               # Reproducible Debian Dockerfile + build.sh for UEFI+BIOS live ISO & bundle
lab/                      # Reproducible Ansible KVM + sushy-tools bare-metal testbed (Ubuntu 24.04)
packaging/                # systemd service unit (shoal.service) and environment template (shoal.env.example)
prompts/                  # Embedded AI prompts, JSON schemas (script.v1.json, bundle_manifest.v1.json), and few-shot seeds
scripts/                  # Release installer script (install.sh)
.github/workflows/        # CI (Ubuntu + Windows matrix), Live Image build, and multi-arch Release workflow
docs/                     # Quickstart, Primitives Kernel, Live Image, API, BMC Compatibility, and Design guides
```

## License

Licensed under **AGPL-3.0-or-later**. See [LICENSE](./LICENSE) and [NOTICE](./NOTICE).
