# Shoal

Shoal is a cross-platform, Go-native, BMC-centric bare-metal lifecycle capability kernel covering **self-describing agentic & scripted primitives**, **discovery**, **monitoring (`observe`)**, **AI-assisted reconciliation & failure-screen OCR**, and an **interactive air-gapped Linux responder (`shoal-guestd`)**.

It compiles as a single CGO-free binary for **Windows, Linux, and macOS**. `shoal serve` keeps site state in one bbolt file and does not need Postgres. `shoal hub` uses Postgres for its read model. Direct modules are `go.etcd.io/bbolt`, `golang.org/x/crypto`, `github.com/jackc/pgx/v5` v5.8.0, `github.com/coder/websocket`, and `github.com/hashicorp/yamux`.

### Documentation Index
- **[Quickstart Guide](docs/quickstart.md)** — Windows (PowerShell) & Linux/macOS (bash) hands-on walkthrough
- **[Primitives Kernel, Agentic Onboarding & Guidance Store](docs/primitives-kernel.md)** — Implemented capability kernel (`job`, `events`, `plan`, `redfish`, `blob`, `media`, `guest`, `console`, `verify`, `guidance`) for CLI-driven AI hardware onboarding and OOB verification
- **[Live Image & `shoal-guestd` Guide](docs/live-image.md)** — Interactive SOL JSON-RPC responder, air-gapped OCI container execution, zero-copy `VirtualISO` overlays, and debug dumps
- **[SOL Marker Protocol & Parser Spec](docs/sol-protocol.md)** — Exact `SHOAL|1|...` wire grammar, `<80`-column `shoal-guestd` framing, and OS installer snippets
- **[HTTP API Reference](docs/api.md)** — `/v1/*` JSON endpoints and `/iso/*` Range & `VirtualISO` server
- **[BMC Compatibility & Networking](docs/bmc-compatibility.md)** — Dell iDRAC, HPE iLO (`vsp`), Supermicro, firewall/NAT tips, and debug flags
- **[Ansible KVM + `sushy-tools` Lab](lab/README.md)** — Reproducible Ubuntu 24.04 KVM bare-metal testbed (UEFI/Secure Boot VMs, Redfish Virtual Media, `tcp_sol`, local OCI registry, SeaweedFS S3, and OTel/Grafana)
- **[Architecture & Design Docs](docs/design/)** — [Single-Foundation Consolidation & Script Store](docs/design/primitives-foundation-and-playbooks.md), [OS Provisioning Recipes](docs/design/os-provisioning-recipes.md), [Firmware & BMC Config](docs/design/firmware-and-config.md), [Resilience & Cache Hygiene](docs/design/resilience-and-failure-modes.md), and [Service Self-Observability](docs/design/app-observability.md)

---

## Architecture

Shoal stays **100% Virtual Media + Serial-over-LAN (SOL)** over the BMC management network — no PXE, no TFTP, no provisioning VLAN, and no guest-to-Shoal HTTP callback.

```text
┌──────────────────────────────────────────────────────────────────────────┐
│  cmd/shoal  (Windows / Linux / macOS — single CGO-free binary)           │
│                                                                          │
│  CLI (`shoal ...`)          HTTP API (`/v1/*`)          ISO (`/iso/*`)   │
│                                                                          │
│  ┌──────────────┐   ┌──────────────────┐   ┌──────────────────────────┐  │
│  │   Discover   │   │     Observe      │   │    Primitives Kernel     │  │
│  │ probe/ingest │   │ SEL/sensors/fw   │   │ Leases · Blobs · Media   │  │
│  │ hybrid AI    │   │ power + KVM OCR  │   │ Guest RPC · OOB Verify   │  │
│  └──────┬───────┘   └────────┬─────────┘   └────────────┬─────────────┘  │
│         │                    │                          │                │
│         └────────────────────┴──────────┬───────────────┘                │
│                                         ▼                                │
│  state.db + files (~/.shoal/)    Hand-written Redfish / WS / SSH / IPMI  │
│  devices · jobs · events         Pure-Go OCI v2 puller (`ocipull`)       │
│  blobs · knowledge · bundles     Core AI (Ollama / OpenAI-compatible)    │
└─────────────────────────────────────────┬────────────────────────────────┘
                                          │ Redfish Virtual Media + SOL
                                          ▼
┌──────────────────────────────────────────────────────────────────────────┐
│  Bare-Metal Host (booting single El Torito UEFI+BIOS VirtualISO)         │
│                                                                          │
│  cmd/shoal-agent (`shoal-guestd` static Linux Go responder)              │
│  • Full-duplex <80-col SOL JSON-RPC (`exec`, `stream_image`, `put/get`)  │
│  • Air-gapped OCI container execution (`podman` hardware mount profile)  │
│  • Deterministic pre-reboot `inband_check` & read-only disk guards       │
└──────────────────────────────────────────────────────────────────────────┘
```

### Key Design Choices
- **Minimal dependencies**: `golang.org/x/crypto` (SSH SOL), `go.etcd.io/bbolt` (one `state.db` for devices, jobs, events, and telemetry), and `golang.org/x/sys` (indirect). Redfish, WebSocket SOL, IPMI 2.0 RMCP+ SOL, `tcp_sol`, OCI Registry v2 puller, El Torito `VirtualISO` (`io.ReadSeeker`), console screenshot capture, Ollama/OpenAI HTTP clients, the HTTP API, and the ISO Range server are pure Go.
- **Zero-copy single-ISO provisioning**: With `SHOAL_LIVE_IMAGE_DIR` configured, Shoal composes shared live-image or vendor ISO files + OS images + cached OCI `.tar` containers + RAM-interpolated configs into a single bootable UEFI+BIOS `VirtualISO` served at `/iso/mounts/<mount-id>.iso` — **0 bytes of duplicated disk storage** and works on every single-CD BMC (HPE iLO, Supermicro, Dell iDRAC, OpenBMC, `sushy-tools`).
- **Zero external services required for a site**: One bbolt file, `state.db`, holds devices, jobs, the causal event log, telemetry, and (when `SHOAL_SECRETS_BACKEND=local`) AES-256-GCM BMC credentials under `~/.shoal/` (or `SHOAL_DATA_DIR`). The secrets key stays outside that file. Blobs (`blobs/`), guidance (`knowledge/`), few-shot learning (`fewshot/`), scripts, and bundles stay as files. There is no import from older JSON/JSONL stores. Copying a live `state.db` is not a backup; use `shoal admin backup`. `shoal hub` is the process that needs Postgres. `shoal relay` does not open `state.db`.

---

## Core Capabilities

| Domain | CLI / Surface | What It Does |
|---|---|---|
| **Primitives Kernel** | `shoal primitives \| job \| plan \| events \| redfish \| blob \| media \| guest \| console \| verify \| guidance`<br>`/v1/primitives*`, `/v1/events/*`, `/v1/agent/*` | Self-describing CLI & HTTP capability kernel: leased Redfish `map`/`request`/`wait-task`, CAS + RAM `-secret` blobs, zero-copy `VirtualISO` overlays (`media.first_byte_read` hooks), interactive `shoal-guestd` SOL JSON-RPC (`exec`, `stream-image`, `put-file`, `get-file`), OOB verification receipts (`bmc-hygiene`, `redfish`, `inband`, `boot-evidence`), causal event log in `state.db`, and Markdown `~/.shoal/knowledge/` guidance store. |
| **Discover** | `shoal discover probe \| ingest \| confirm`<br>`POST /v1/discover/ingest`, `/confirm` | Live Redfish BMC probing, deterministic Redfish JSON & CSV ingestion, optional AI fallback & photo vision ingest, local JSONL few-shot learning loop. |
| **Observe** | `shoal observe status \| poll \| ocr \| power`<br>`GET /v1/devices/{id}/status\|events\|jobs\|sensors\|firmware`<br>`POST /v1/devices/{id}/poll\|power` | Background & on-demand Redfish polling (SEL, sensors, firmware, power), native `redfish_sol` (WS → Dell/HPE SSH → IPMI 2.0) + `tcp_sol` (QEMU/KVM lab), host power control, Redfish screenshot capture + vision OCR. |
| **ISO & VirtualISO Server** | `shoal serve -addr :8088 -iso-dir ./isos`<br>`/iso/*` | Built-in BMC-compatible HTTP ISO, `VirtualISO`, and capability-token blob server (`GET`/`HEAD`/`Range` `206`). |
| **Federation** | `shoal hub`, `shoal relay`, `shoal route` | Hub (Postgres read model, mTLS + yamux, optional OIDC, signed catalog, rollouts) and an outbound relay that tails loopback HTTP. `shoal route` fans reads out to regional hubs. `/iso` stays on the site. |
| **In-Guest Responder** | `cmd/shoal-agent` + `live-image/` | Static Linux Go `shoal-guestd` daemon serving chunked CRC32/SHA-256 SOL JSON-RPC, disk streaming (`.raw`/`.gz`/`.bz2`/`.zst`), and air-gapped `podman` hardware containers. |

---

## Install & Quick Start

### 1. Install CLI (Linux / macOS)

```bash
curl -fsSL https://raw.githubusercontent.com/mattcburns/shoal/main/scripts/install.sh | sh
shoal version
```

*(Windows amd64 `.zip` and Linux/macOS `.tar.gz` archives are also available on the [Releases](https://github.com/mattcburns/shoal/releases) page.)*

### 2. Run as a Linux Service (`systemd` + `shoal-live`)

Installs `shoal`, downloads and extracts `shoal-live-image-amd64.tar.gz` into `/var/lib/shoal/live-image`, and installs `shoal.service` + `/etc/shoal/shoal.env`:

```bash
curl -fsSL https://raw.githubusercontent.com/mattcburns/shoal/main/scripts/install.sh | sudo sh -s -- --server
sudo $EDITOR /etc/shoal/shoal.env   # set SHOAL_ISO_BASE_URL, SHOAL_API_TOKEN, and SHOAL_SECRETS_KEY
sudo systemctl enable --now shoal
curl -fsS http://127.0.0.1:8088/readyz
```

### 3. Run via Docker (GHCR)

```bash
docker run -d --name shoal --restart unless-stopped \
  --network host \
  -v shoal-data:/var/lib/shoal \
  -e SHOAL_ISO_BASE_URL=http://<host-oob-ip>:8088/iso \
  -e SHOAL_API_TOKEN=<secret-token> \
  -e SHOAL_SECRETS_KEY=<32-byte-hex-or-base64> \
  ghcr.io/mattcburns/shoal:latest
```

### 4. Build & Run from Source

```bash
go test ./...
go run ./cmd/shoal serve -addr :8088 -iso-dir ./isos
go run ./cmd/shoal primitives list
```

`shoal serve` uses the `local` secrets backend by default and exits unless `SHOAL_SECRETS_KEY` or `SHOAL_SECRETS_KEY_FILE` is set. For a lab, `SHOAL_SECRETS_ALLOW_DEV_KEY=true` starts with a built-in key. Do not use that key in production.

See **[docs/quickstart.md](docs/quickstart.md)** for the full Windows & Linux walkthrough.

---

## Configuration (`SHOAL_*`)

All settings are optional; by default Shoal stores state under `~/.shoal/`.

| Variable | Default | Description |
|---|---|---|
| `SHOAL_DATA_DIR` | `~/.shoal` | Root for `state.db`, `blobs`, `knowledge`, `fewshot`, `jobs` (SOL raw logs), `scripts`, `bundles`, and `oci-cache`. Upgrading does not import old `devices.json`, `events/*.jsonl`, `telemetry/*.jsonl`, or `jobs/*.json`. |
| `SHOAL_STATE_PATH` | `$SHOAL_DATA_DIR/state.db` | bbolt operational database. `shoal serve` holds the file lock. |
| `SHOAL_SITE_ID` | `local` | Facility id stamped on new devices and events. |
| `SHOAL_TENANT_ID` | `default` | Tenant stamped on new devices and events. |
| `SHOAL_EVENT_RETENTION_DAYS` | `30` | Delete causal events older than this many days when every export cursor has passed them and no lease-holding job references them. `0` disables pruning. |
| `SHOAL_TELEMETRY_RETENTION_DAYS` | `14` | Delete old sensor rows and normalized telemetry events. `0` disables pruning. The latest firmware snapshot and power row stay. |
| `SHOAL_HTTP_ADDR` | `:8088` | HTTP listen address for `shoal serve`. |
| `SHOAL_API_URL` | *(derived from `SHOAL_HTTP_ADDR`)* | Base URL targeted by stateless `shoal` CLI primitive commands (`job`, `events`, `redfish`, `guest`, etc.). |
| `SHOAL_API_TOKEN` | *(empty)* | Optional Bearer token protecting `/v1/*` and `POST /mcp`, including `GET /v1/admin/backup`. Does **not** gate `/iso/`. |
| `SHOAL_MCP_ENABLED` | `true` | `POST /mcp` for remote MCP clients. Set `false` to leave the route unmounted. Requires the primitives kernel, which `shoal serve` always attaches. |
| `SHOAL_HUB_ADDR` | `:8443` | HTTPS listen address for `shoal hub`. |
| `SHOAL_HUB_DATABASE_URL` | *(required)* | Postgres DSN for the hub read model. |
| `SHOAL_HUB_API_TOKEN` | *(empty)* | Bearer token for hub `/v1/*` and `POST /mcp`. |
| `SHOAL_HUB_BOOTSTRAP_TOKEN` | *(required for hub and relay)* | Enrollment token. The relay sends it once over the hub TLS connection. |
| `SHOAL_HUB_DATA_DIR` | *(empty)* | Hub CA and capability key (`ca.pem`, `ca.key`, `capability.key`, `capability.pub`). Empty keeps both in memory. This is not the site data directory. |
| `SHOAL_HUB_CERT_TTL` | `24h` | Hub-issued client certificate lifetime. |
| `SHOAL_HUB_SERVER_NAMES` | *(empty)* | Comma-separated extra DNS names or IPs on the hub certificate. |
| `SHOAL_HUB_URL` | *(required for relay)* | Hub base URL, `https://…`. |
| `SHOAL_HUB_CA_FILE` | *(required for relay)* | PEM file of the hub CA. The relay needs it before the first enroll. |
| `SHOAL_REGION_ID` | *(empty)* | Region stamped by `shoal relay`. |
| `SHOAL_RELAY_API_URL` | `http://127.0.0.1:8088` | Loopback `shoal serve` URL. The relay does not open `state.db`. |
| `SHOAL_RELAY_CERT_DIR` | *(empty)* | Optional client certificate cache. Must not be `SHOAL_DATA_DIR`. |
| `SHOAL_HUB_CAPABILITY_PUB` | *(empty)* | PEM file of the hub capability public key. Empty leaves `X-Shoal-Capability` ignored on the site. |
| `SHOAL_HUB_OIDC_ISSUER` | *(empty)* | Hub OIDC issuer. Unset keeps the break-glass bearer (or an open hub when that bearer is also unset). |
| `SHOAL_HUB_OIDC_AUDIENCE` | *(empty)* | Required `aud` on hub access tokens when the issuer is set. |
| `SHOAL_SITE_TENANTS` | *(empty)* | Comma-separated tenants on the relay client certificate. Empty uses `SHOAL_TENANT_ID`. |
| `SHOAL_ROUTER_ADDR` | `:8444` | Listen address for `shoal route`. |
| `SHOAL_ROUTER_UPSTREAMS` | *(required for route)* | `region=https://hub` pairs, comma-separated. |
| `SHOAL_ROUTER_TOKEN` | *(empty)* | Optional bearer for the router itself. |
| `SHOAL_ISO_DIR` | *(empty)* | Local directory served at `/iso/` by `shoal serve` (also `-iso-dir`). |
| `SHOAL_LIVE_IMAGE_DIR` | *(empty)* | Extracted `shoal-live-image-amd64.tar.gz` directory. Enables **zero-copy single-ISO VirtualISOs** for every single-CD BMC with 0 duplicated disk storage. |
| `SHOAL_ISO_BASE_URL` | *(empty)* | Public BMC-reachable HTTP prefix for Virtual Media (e.g. `http://192.168.1.10:8088/iso`). |
| `SHOAL_ISO_DEBUG_DIR` | *(empty)* | Opt-in global debug directory (off by default) for dumping composed VirtualISOs and `.layout.txt` sector maps. |
| `SHOAL_OCI_CACHE_DIR` | `~/.shoal/oci-cache` | Local cache for pure-Go pulled OCI container `.tar` archives bundled into per-job VirtualISOs. |
| `SHOAL_OCI_USERNAME` / `SHOAL_OCI_PASSWORD` | *(empty)* | Optional registry credentials (Basic or Bearer token exchange) for private Nexus / OCI registries. |
| `SHOAL_OCI_INSECURE` | `false` | Allow insecure TLS / self-signed certificates for lab OCI registries. |
| `SHOAL_SERIAL_TRANSPORT` | `redfish_sol` | Default SOL transport: `redfish_sol` (real BMCs) or `tcp_sol` (KVM/QEMU lab). |
| `SHOAL_SOL_DEBUG_DIR` | *(empty)* | Opt-in directory to tee raw per-session SOL console bytes for debugging (off by default). |
| `SHOAL_REDFISH_AUTH_MODE` | `basic` | `basic` or `session`. |
| `SHOAL_REDFISH_TLS_MODE` | `off` | `off`, `insecure`, or `custom_ca` (requires `SHOAL_REDFISH_CA_FILE`). |
| `SHOAL_REDFISH_CA_FILE` | *(empty)* | PEM CA bundle when `SHOAL_REDFISH_TLS_MODE=custom_ca`. |
| `SHOAL_BMC_USERNAME` / `SHOAL_BMC_PASSWORD` | *(empty)* | Optional default BMC credentials when not stored per-device. |
| `SHOAL_SECRETS_BACKEND` | `local` | `local` (AES-256-GCM in `state.db`), `vault` (HashiCorp Vault or OpenBao KV over HTTP), or `exec`. |
| `SHOAL_SECRETS_KEY` | *(empty)* | 32-byte key for `local`, hex or standard/raw base64. Not stored in `state.db`. Wins over `SHOAL_SECRETS_KEY_FILE`. |
| `SHOAL_SECRETS_KEY_FILE` | *(empty)* | File containing that 32-byte key. |
| `SHOAL_SECRETS_ALLOW_DEV_KEY` | `false` | Lab-only. Lets `local` start with a built-in key when neither key source is set. |
| `SHOAL_SECRETS_CMD` | *(empty)* | Single executable for `exec`. Args are `get`, `put`, or `delete` plus the ref. JSON is stdin/stdout. Exit `78` on a write is HTTP 501. Exit `2` means not found. |
| `SHOAL_VAULT_ADDR` | *(empty)* | Vault or OpenBao address when the backend is `vault`. |
| `SHOAL_VAULT_TOKEN` | *(empty)* | Static Vault token. Used instead of AppRole when set. |
| `SHOAL_VAULT_ROLE_ID` / `SHOAL_VAULT_SECRET_ID` | *(empty)* | AppRole login. A 401 logs in once and retries. |
| `SHOAL_VAULT_MOUNT` | `secret` | KV mount path. |
| `SHOAL_VAULT_KV_VERSION` | `2` | `1` or `2`. |
| `SHOAL_POLL_IDLE_INTERVAL` | `5m` | Background SEL/sensor/firmware/power poll interval. |
| `SHOAL_POLL_WATCH_INTERVAL` | `30s` | Elevated poll interval while an active job lease is open on a device. |
| `SHOAL_LOG_LEVEL` | `info` | `debug`, `info`, `warn`, or `error`. |
| `SHOAL_AI_PROVIDER` | *(empty)* | Optional: `ollama` or `cloud` (OpenAI-compatible). |
| `SHOAL_AI_MODEL` / `SHOAL_AI_VISION_MODEL` | *(empty)* | Text and optional vision model names. |
| `SHOAL_OLLAMA_URL` | *(empty)* | Ollama base URL (e.g. `http://localhost:11434`). |
| `SHOAL_CLOUD_AI_BASE_URL` / `SHOAL_CLOUD_AI_API_KEY` | *(empty)* | OpenAI-compatible endpoint URL and API key. |

`shoal admin backup -out snap.db` takes a consistent `state.db` snapshot from the running server (`GET /v1/admin/backup`). Stop serve and pass `-db path` only when the process is down. Restore by stopping serve and replacing `state.db`. Also copy `blobs/`, `bundles/`, `scripts/`, `knowledge/`, and `fewshot/`. With `SHOAL_SECRETS_BACKEND=local`, BMC passwords are AES-256-GCM ciphertext inside that snapshot. The key (`SHOAL_SECRETS_KEY` or the key file) is not in the snapshot and must be kept separately. `vault` and `exec` keep passwords off this host. Labs may set `SHOAL_SECRETS_ALLOW_DEV_KEY=true`.

`SHOAL_DEVICE_STORE_DIR`, `SHOAL_EVENTS_DIR`, `SHOAL_TELEMETRY_DIR`, and `SHOAL_SECRETS_DIR` are ignored. While serve holds `state.db`, `shoal observe` and `shoal discover` cannot open it; use the HTTP API.

`shoal relay` is a separate process. Give it `/etc/shoal/relay.env`, not the site env file, so `SHOAL_DATA_DIR` and `SHOAL_SECRETS_KEY` stay out of the relay. It tails `GET /v1/internal/events/tail` and acks with `POST /v1/internal/events/ack`. `shoal hub` answers `GET /v1/devices` and MCP `device_list` from Postgres. Other `/v1` and `/mcp` calls that name a `device_id` or `job_id` are proxied to the owning site with an `X-Shoal-Capability` token. The site checks that token only when `SHOAL_HUB_CAPABILITY_PUB` is set. `GET /iso/*` on the hub is 404 and is not forwarded. `shoal route` is a separate front in front of regional hubs. Rollout status is kept in hub memory. See `packaging/systemd/shoal-relay.service` and `packaging/examples/`.

---

## Cross-Platform & Offline Builds

```bash
# Control plane (shoal)
CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -o shoal.exe ./cmd/shoal
CGO_ENABLED=0 GOOS=linux   GOARCH=amd64 go build -o shoal ./cmd/shoal
CGO_ENABLED=0 GOOS=darwin  GOARCH=arm64 go build -o shoal ./cmd/shoal

# In-guest responder (shoal-agent)
CGO_ENABLED=0 GOOS=linux   GOARCH=amd64 go build -o shoal-agent ./cmd/shoal-agent

# Optional: vendor the golang.org/x/* modules for 100% offline / Nexus-free builds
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
  agent/                  # shoal-guestd SOL JSON-RPC server, SHOAL|1|... marker emitter, PodmanRunner
  api/                    # Stdlib net/http JSON API + /v1/agent/* primitives + POST /mcp + /iso/* Range & VirtualISO server
  cli/                    # Flag-based CLI subcommands, including shoal hub, shoal relay, and shoal route
  federation/             # Tunnel frames, hub CA, capability JWT, OIDC, yamux and TLS helpers
  hub/                    # Postgres read model, enrollment, tunnel, RBAC, catalog, rollouts
  relay/                  # Outbound sidecar. Loopback HTTP only. Does not open state.db
  route/                  # Regional read fan-out and write routing. No database.
  common/                 # blobstore, config, directory, eventlog (segmented JSONL + reactive wait), models,
                          # ocipull, redact, redfish (+ ipmi & raw client), secrets, seediso (ISO9660 + VirtualISO overlays),
                          # telemetry, validate
  core/                   # ai (Ollama/OpenAI), fewshot, ocr, reconcile
  discover/               # Hybrid discovery pipeline, live Redfish probe, adapters, gate, merge
  observe/                # Status aggregator, OCR workflow, poll (SEL/sensors/fw), sol (full-duplex redfish_sol + tcp_sol)
  primitives/             # Safety & Lease Kernel, VirtualISO composer, SOL console/guest RPC, OOB verifiers, guidance/ store
live-image/               # Reproducible Debian Dockerfile + build.sh for UEFI+BIOS live ISO & bundle
lab/                      # Reproducible Ansible KVM + sushy-tools bare-metal testbed (Ubuntu 24.04)
prompts/                  # Embedded AI prompts, JSON schemas, and few-shot seeds
.github/workflows/        # CI (Ubuntu + Windows matrix) and Live Image release workflow
docs/                     # Quickstart, Primitives Kernel, Live Image, API, BMC Compatibility, and Design guides
```

## License

Licensed under **AGPL-3.0**. See [LICENSE](./LICENSE) and [NOTICE](./NOTICE).
