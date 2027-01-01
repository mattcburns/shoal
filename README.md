# Shoal

Shoal is a cross-platform, Go-native, BMC-centric bare-metal lifecycle capability kernel covering **self-describing agentic & scripted primitives**, **deterministic discovery**, **monitoring (`observe`)**, and an **interactive air-gapped Linux responder (`shoal-guestd`)**.

It compiles as a single CGO-free binary for **Windows, Linux, and macOS** (`amd64`/`arm64`) with a strictly minimal dependency footprint (`golang.org/x/crypto`, `golang.org/x/sys`, and pure-Go `modernc.org/sqlite` plus its exact transitive modules; everything else is Go standard library) and zero external infrastructure required (no Postgres, NetBox, nginx, Docker, or Linux host tools required to develop or run).

### Documentation Index
- **[Quickstart Guide](docs/quickstart.md)** — Windows (PowerShell) & Linux/macOS (bash) hands-on walkthrough
- **[Primitives Kernel, Agentic Onboarding & Guidance Store](docs/primitives-kernel.md)** — Implemented capability kernel (`job`, `events`, `plan`, `redfish`, `blob`, `media`, `guest`, `console`, `verify`, `guidance`) for CLI-driven AI hardware onboarding and OOB verification
- **[Live Image & `shoal-guestd` Guide](docs/live-image.md)** — Interactive SOL JSON-RPC responder, air-gapped OCI container execution, zero-copy `VirtualISO` overlays, and debug dumps
- **[SOL Marker Protocol & Parser Spec](docs/sol-protocol.md)** — Exact `SHOAL|1|...` wire grammar, `<80`-column `shoal-guestd` framing, and OS installer snippets
- **[HTTP API Reference](docs/api.md)** — `/v1/*` JSON endpoints and `/iso/*` Range & `VirtualISO` server
- **[BMC Compatibility & Networking](docs/bmc-compatibility.md)** — Dell iDRAC, HPE iLO (`vsp`), Supermicro, firewall/NAT tips, and debug flags
- **[Ansible KVM + `sushy-tools` Lab](lab/README.md)** — Reproducible Ubuntu (`apt`) & Arch/CachyOS (`pacman`) KVM bare-metal testbed (UEFI/Secure Boot VMs, Redfish Virtual Media, `tcp_sol`, local OCI registry, SeaweedFS S3, OTel/Grafana, and the Linux VRF Switch Test Lab `switch-lab.yml` with opt-in SONiC `sonic-vs`); see also [Local Developer Lab Workflow](lab/LOCAL_SETUP.md)
- **[Architecture & Design Docs](docs/design/)** ([Implementation Roadmap](docs/design/implementation-roadmap.md), [Design Parity & Hardening Plan (H1–H5 + D1/D2/D4)](docs/design/design-parity-and-hardening-plan.md)) — **Implemented:** [Single-Foundation Consolidation & Script Store](docs/design/primitives-foundation-and-playbooks.md), [OS Provisioning Recipes](docs/design/os-provisioning-recipes.md), [Firmware & BMC Config](docs/design/firmware-and-config.md), [Resilience & Cache Hygiene](docs/design/resilience-and-failure-modes.md), [Service Self-Observability](docs/design/app-observability.md), [Storage & Secrets](docs/design/storage-and-secrets.md), [MCP Interface](docs/design/mcp-interface.md), [4-Tier Testing Strategy](docs/design/testing-strategy-and-e2e.md), [Deterministic Kernel & AI Removal](docs/design/deterministic-kernel-ai-removal.md), [Vendor Behavior as Data](docs/design/vendor-behavior-as-data.md), [Access Control, RBAC & Audit](docs/design/access-control-rbac-audit.md), [In-Band HTTPS Guest Transport](docs/design/inband-http-transport.md), [Confidential Computing & Security](docs/design/confidential-computing-and-security.md), [Switch Deployment](docs/design/switch-deployment.md), [S1–S4 SQLite Persistence](docs/design/scaling-and-sqlite-persistence.md), [BMC PKI Rotation, `shoal doctor` & OpenAPI 3.1](docs/design/bmc-pki-rotation-doctor-openapi.md) · **Proposed / Backlog:** [Napkin Ideas](docs/napkins/)
- **[Security Policy](SECURITY.md)** — Vulnerability reporting, supported versions, and artifact attestation verification (`gh attestation verify`)

---

## Architecture

Shoal defaults to **100% Virtual Media + Serial-over-LAN (SOL)** over the BMC management network — no PXE, no TFTP, no provisioning VLAN, and no guest-to-Shoal HTTP callback required. For large evidence/image transfers or environments with transit networking, it optionally enables an outbound-only **HTTPS guest transport** (`dual` or `https` mode) and **BYO-iPXE** boot endpoints (`/v1/boot/*`).

```text
┌──────────────────────────────────────────────────────────────────────────┐
│  cmd/shoal  (Windows / Linux / macOS — single CGO-free binary)           │
│                                                                          │
│  CLI (`shoal ...`)          HTTP API (`/v1/*`)          ISO (`/iso/*`)   │
│                                                                          │
│  ┌──────────────┐   ┌──────────────────┐   ┌──────────────────────────┐  │
│  │   Discover   │   │     Observe      │   │    Primitives Kernel     │  │
│  │ probe/ingest │   │ SEL/sensors/fw   │   │ Leases · Blobs · Media   │  │
│  │deterministic │   │power + screenshot│   │ Guest RPC · OOB Verify   │  │
│  └──────┬───────┘   └────────┬─────────┘   └────────────┬─────────────┘  │
│         │                    │                          │                │
│         └────────────────────┴──────────┬───────────────┘                │
│                                         ▼                                │
│  SQLite + File Stores (~/.shoal/) Hand-written Redfish / WS / SSH / IPMI  │
│  devices · jobs · events         Pure-Go OCI v2 puller (`ocipull`)       │
│  blobs · knowledge · secrets     Pure-Go Streamable HTTP MCP (`/mcp`)    │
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
- **Minimal dependencies**: `golang.org/x/crypto` (for SSH SOL and Argon2id API key hashing), `golang.org/x/sys`, and pure-Go `modernc.org/sqlite` (`CGO_ENABLED=0`) plus its exact transitive modules. Redfish, WebSocket SOL, IPMI 2.0 RMCP+ SOL, `tcp_sol`, OCI Registry v2 puller, El Torito ISO9660 Level 3 & UDF 1.02 `VirtualISO` (`io.ReadSeeker`), console screenshot capture, HTTP API, MCP server, and ISO Range server remain pure Go. Operational state lives in `$SHOAL_DATA_DIR/shoal.db` and `telemetry.db` (or in-memory SQLite under `SHOAL_STORAGE_PROFILE=switch`).
- **Zero-copy single-ISO provisioning**: With `SHOAL_LIVE_IMAGE_DIR` configured (local `amd64`/`arm64` bundle or `http(s)://...` pass-through URL on switches), Shoal composes shared live-image or vendor ISO files (including **ISO9660 Level 3 `>4 GiB`** images and unmodified **Microsoft Windows Setup UDF 1.02** ISOs with automatic `efisys_noprompt.bin` patching) + cached OCI `.tar` containers + RAM-interpolated configs into a single bootable UEFI+BIOS `VirtualISO` served at `/iso/mounts/<mount-id>.iso` — **0 bytes of duplicated disk storage** and works on every single-CD BMC (HPE iLO, Supermicro, Dell iDRAC, OpenBMC, `sushy-tools`).
- **Zero external services required**: Operational state defaults to `~/.shoal/` (or `SHOAL_DATA_DIR`) in SQLite (`shoal.db` and `telemetry.db`). Remaining files stay on disk: CAS blob cache (`blobs/`), Markdown guidance store (`knowledge/`), scripts, vendors, bundles, trust bundles, `jobs/*.sol.raw`, and `secrets/`. Secrets never enter SQLite.

---

## Core Capabilities

| Domain | CLI / Surface | What It Does |
|---|---|---|
| **Primitives Kernel** | `shoal guide \| openapi \| doctor \| rotate \| primitives \| job \| plan \| events \| redfish \| blob \| media \| guest \| console \| verify \| vendor \| guidance \| script \| bundle \| device \| secrets \| auth \| audit \| security \| attest \| sanitize \| trust-bundle \| cc \| db`<br>`/v1/guide`, `/v1/openapi.json`, `/v1/admin/doctor`, `/v1/security/rotations*`, `/v1/primitives*`, `/v1/events/*`, `/v1/agent/*`, `/v1/devices*`, `/v1/auth/*`, `/v1/audit`, `/v1/admin/db/backup` | Single-command agent context loader (`shoal guide` / `GET /v1/guide`), deterministic OpenAPI 3.1.0 spec (`shoal openapi export\|validate` / `docs/openapi.json`), preflight & live operational diagnostics (`shoal doctor` / `GET /v1/admin/doctor`), bulk BMC password & TLS cert rotation with emergency breach mode (`shoal rotate` / `/v1/security/rotations*`, shared `credential_ref` splitting, explicit retry), self-describing CLI & HTTP capability kernel: leased Redfish `map`/`request`/`wait-task`/`push-firmware`/`rotate-password`/`cert`/`secure-boot`/`sanitize`, CAS + RAM `-secret` blobs, zero-copy `VirtualISO` overlays (`media.first_byte_read` hooks), interactive `shoal-guestd` JSON-RPC (`exec`, `stream-image`, `put-file`, `get-file`, `sanitize`), OOB verification receipts (`bmc-hygiene`, `redfish`, `inband`, `boot-evidence`, `confidential-compute`), declarative vendor behavior profiles, SQLite causal event log, Markdown `~/.shoal/knowledge/` guidance store, portable scripts (`<id>@<version>` pinned lookup), `.tar.gz` bundles, device inventory CRUD with label filtering, encrypted secret rekeying, scoped API keys/OIDC RBAC, append-only audit logging, and online `shoal db backup -out <dir>` (`POST /v1/admin/db/backup`). Backup destinations must resolve inside `SHOAL_BACKUP_DIR`. |
| **OS Provisioning & Media** | `shoal script run \| media compose-iso \| blob inspect-iso`<br>`/v1/scripts*`, `/v1/agent/jobs/{id}/media/*` | Turnkey Layer 0 seed scripts for **Ubuntu 22.04/24.04**, **Flatcar**, **VMware ESXi 8 / ESX 9**, and **Cloudbase Windows Server** (OpenStack/bare-metal `.raw`/`.gz`/`.bz2`/`.zst`/`.xz`/`.qcow2`/`.vhdx`/`.vhd`/`.vmdk` + GPT/MBR `config-2` drive), plus zero-copy **ISO9660 Level 3 (`>4 GiB`)** and pure-Go **Microsoft Windows Setup UDF 1.02** ISO overlays (`autounattend.xml` + automatic `efisys_noprompt.bin` El Torito patching). |
| **Security, Attestation & Confidential Computing** | `shoal attest \| sanitize \| trust-bundle \| cc \| security \| auth \| audit`<br>`/v1/agent/attest/*`, `/v1/agent/sanitize/*`, `/v1/agent/trust-bundles*`, `/v1/agent/cc/*` | Signed Secure Boot + `dm-verity` `shoal-live` (optional customer-PK UKI build), pure-Go TPM 2.0 measured-boot attestation & TCG Crypto Agile event-log replay, NIST SP 800-88 Clear/Purge Certificates of Sanitization, offline HW Trust Bundles, AMD SEV-SNP / Intel TDX (PCK CRL + QE Identity) / PCIe TDISP / NVIDIA CC, optional FIPS 204 ML-DSA-87/65 receipt signing (`shoal security keygen`), scoped API keys/OIDC RBAC, append-only audit log (webhook/RFC 5424 syslog), and PQC-aware TLS (`ML-KEM`, `cnsa2`) + SSH KEX/host-key hardening. |
| **Switch-as-a-Service & Fleet Scale** | `SHOAL_STORAGE_PROFILE=switch`<br>`/readyz`, `/metrics`, `/v1/admin/drain` | Multi-arch (`amd64`/`arm64`) open-source whitebox switch profile (SONiC and generic Linux NOS), Linux `SO_BINDTODEVICE` VRF split listeners (`mgmt`/`ctrl`/`artifact`), zero-flash HTTP Range pass-through VirtualISOs, SQLite WAL with keyset cursor pagination, concurrent BMC polling with exponential backoff and edge-deduped thermal/PSU alerts, low-cardinality Prometheus `/metrics`, pure-Go W3C tracing + OTLP/HTTP export, and graceful drain. |
| **Discover** | `shoal discover probe \| ingest`<br>`POST /v1/discover/ingest` | Live Redfish BMC probing and deterministic Redfish JSON & CSV ingestion (returns HTTP `422` with `missing_fields` when incomplete so calling agents can supply normalized fields). |
| **Observe** | `shoal observe status \| poll \| screenshot \| power`<br>`shoal device firmware \| bios \| storage \| network \| bmc`<br>`GET /v1/devices/{id}/status\|events\|jobs\|sensors\|firmware\|bios\|storage\|network\|bmc`<br>`POST /v1/devices/{id}/poll\|power` | Background & on-demand Redfish polling (SEL, sensors, firmware, cached `bios`/`storage`/`network`/`bmc` snapshots, power), native `redfish_sol` (WS with `basic` & `session` auth → Dell/HPE SSH or generic shell fallback → IPMI 2.0) + `tcp_sol` (QEMU/KVM lab), host power control, and raw Redfish screenshot capture for operator/agent inspection. |
| **MCP Interface** | `shoal mcp`<br>`POST /mcp` | Pure-Go Streamable HTTP MCP endpoint exposing 28 curated tools (including `whoami`, `doctor_check`, `bmc_rotate`, `redfish_push_firmware`, `console_screenshot` returning native MCP `image` blocks, `secure_boot`, `attest_verify`, `sanitize`, `cc_manage`, `db_backup`, `job_list`, and `audit_query`) and 12 on-demand resources (`shoal://guide`, `openapi.json`, `scripts`, `guidance`, `vendors`, `trace`, `primitives`, `trust-bundles`, `sanitization`, `attest/receipts`, `devices/{id}/inventory/{kind}`, `security/rotations/{id}`), plus a local stdio-to-HTTP bridge. |
| **ISO & VirtualISO Server** | `shoal serve -addr :8088 -iso-dir ./isos`<br>`/iso/*` | Built-in BMC-compatible HTTP ISO, `VirtualISO`, and capability-token blob server (`GET`/`HEAD`/`Range` `206`). |
| **In-Guest Responder** | `cmd/shoal-agent` + `live-image/` | Static Linux Go `shoal-guestd` daemon over `sol` (default), `dual` (SOL + HTTPS side-channel with automatic SOL fallback), or `https` + BYO-iPXE: chunked CRC32/SHA-256 RPC, disk streaming (`.raw`/`.gz`/`.bz2`/`.zst`/`.xz` + Cloudbase `.qcow2`/`.vhdx`/`.vhd`/`.vmdk` conversion via `qemu-img`), TPM 2.0/CC attestation, NIST SP 800-88 sanitization, and air-gapped `podman` hardware containers. |

---

## Install & Quick Start

### 1. Install CLI (Linux / macOS)

```bash
curl -fsSL https://raw.githubusercontent.com/mattcburns/shoal/master/scripts/install.sh | sh
shoal version
```

*(Windows amd64 `.zip` and Linux/macOS `.tar.gz` archives are also available on the [Releases](https://github.com/mattcburns/shoal/releases) page.)*

### 2. Run as a Linux Service (`systemd` + `shoal-live`)

Installs `shoal`, downloads and extracts `shoal-live-image-amd64.tar.gz` into `/var/lib/shoal/live-image`, and installs `shoal.service` + `/etc/shoal/shoal.env`:

```bash
curl -fsSL https://raw.githubusercontent.com/mattcburns/shoal/master/scripts/install.sh | sudo sh -s -- --server
sudo $EDITOR /etc/shoal/shoal.env   # set SHOAL_ISO_BASE_URL and SHOAL_API_TOKEN
sudo systemctl enable --now shoal
curl -fsS http://127.0.0.1:8088/readyz
```

For open-source Linux whitebox switches (pass-through-only; no OS images stored on switch flash), pass `--switch-profile`:

```bash
curl -fsSL https://raw.githubusercontent.com/mattcburns/shoal/master/scripts/install.sh | sudo sh -s -- --switch-profile
sudo $EDITOR /etc/shoal/shoal-switch.env
sudo systemctl enable --now shoal-switch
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

### 4. Build & Run from Source

```bash
go test ./...
go run ./cmd/shoal serve -addr :8088 -iso-dir ./isos
go run ./cmd/shoal guide
go run ./cmd/shoal primitives list
go run ./cmd/shoal db backup -out "$SHOAL_DATA_DIR/backups/manual"
```

`shoal db backup` asks the running `shoal serve` process to write `VACUUM INTO` copies of `shoal.db` and durable `telemetry.db`. `-out` must resolve inside `SHOAL_BACKUP_DIR` (default `$SHOAL_DATA_DIR/backups`). The same operation is `POST /v1/admin/db/backup` and MCP `db_backup`.

See **[docs/quickstart.md](docs/quickstart.md)** for the full Windows & Linux walkthrough.

---

## Configuration (`SHOAL_*`)

All settings are optional; by default Shoal stores state under `~/.shoal/`.

| Variable | Default | Description |
|---|---|---|
| `SHOAL_DATA_DIR` | `~/.shoal` | Root directory for `shoal.db`, `telemetry.db`, `jobs/*.sol.raw`, `blobs`, `vendors`, `knowledge`, `scripts`, `bundles`, `secrets`, and `oci-cache`. Override individually with `SHOAL_JOBS_DIR`, `SHOAL_BLOBS_DIR`, `SHOAL_VENDORS_DIR`, `SHOAL_KNOWLEDGE_DIR`, or `SHOAL_SECRETS_DIR`. |
| `SHOAL_BACKUP_DIR` | `$SHOAL_DATA_DIR/backups` | Root directory that `shoal db backup -out` destinations must resolve inside. |
| `SHOAL_VENDORS_DIR` | `$SHOAL_DATA_DIR/vendors` | Directory for Layer 2 local `vendor_profile.v1.json` overrides (`Layer 2 local > Layer 1 bundles > Layer 0 builtins`). |
| `SHOAL_AUTH_REQUIRED` | `false` | Fail closed with `401` on `/v1/*` and `/mcp` when no API token, API keys, or OIDC issuer are configured. |
| `SHOAL_METRICS_PUBLIC` | `false` | Allow unauthenticated Prometheus scrapes on `/metrics` when auth is enabled. |
| `SHOAL_OIDC_ISSUER` / `SHOAL_OIDC_AUDIENCE` | *(empty)* | Enable pure-Go OIDC/JWT Bearer verification (`RS256/384/512`, `PS256/384/512`, `ES256/384/512`, `EdDSA`) and expected `aud` claim. |
| `SHOAL_OIDC_JWKS_URL` / `SHOAL_OIDC_CA_FILE` | *(auto)* / *(empty)* | Override JWKS endpoint URL or supply a custom PEM CA bundle for OIDC TLS. |
| `SHOAL_OIDC_ALLOWED_ALGS` | *(auto)* | Optional comma-separated allowlist of accepted OIDC JWT algorithms (e.g., `ES384,ES512,PS384,PS512`); defaults to 384-bit+ and RSA >= 3072 when `SHOAL_TLS_PQC_MODE=cnsa2`. |
| `SHOAL_OIDC_ROLES_CLAIM` / `SHOAL_OIDC_SCOPE_CLAIM` | `roles` / *(empty)* | JWT claim names carrying role IDs and optional `k=v` device scope tags. |
| `SHOAL_AUDIT_RETENTION_DAYS` | `365` | Audit log row retention days in `shoal.db` (`0` disables pruning). |
| `SHOAL_AUDIT_WEBHOOK_URL` / `SHOAL_AUDIT_WEBHOOK_TOKEN` | *(empty)* | Optional HTTP endpoint and Bearer token for async batched SIEM audit forwarding. |
| `SHOAL_AUDIT_SYSLOG_ADDR` | *(empty)* | Optional RFC 5424 syslog forwarder address (`udp://...`, `tcp://...`, `tls://...`). |
| `SHOAL_HTTP_ADDR` | `:8088` | HTTP listen address for `shoal serve`. |
| `SHOAL_HTTP_VRF` | *(empty)* | Linux VRF interface binding for northbound `/v1/*` and `/mcp` listener. |
| `SHOAL_ISO_HTTP_ADDR` | *(empty)* | Optional dedicated listen address for BMC-facing `/iso/*` traffic (splits `/iso/*` off `SHOAL_HTTP_ADDR`). |
| `SHOAL_ISO_HTTP_VRF` | *(empty)* | Linux VRF interface binding for the dedicated `/iso/*` listener (requires `SHOAL_ISO_HTTP_ADDR`). |
| `SHOAL_BMC_VRF` | *(empty)* | Linux VRF interface binding for outbound Redfish, IPMI, WebSocket SOL, SSH SOL, and TCP SOL dialers. |
| `SHOAL_ARTIFACT_VRF` | *(empty)* | Linux VRF interface binding for outbound HTTP Range pass-through and OCI artifact fetches. |
| `SHOAL_STORAGE_PROFILE` | `standard` | `standard` or `switch` (flash-sparing: disables local OS/ISO disk caching, keeps `telemetry.db` in-memory SQLite, enables pass-through-only ISOs). |
| `SHOAL_EPHEMERAL_DIR` | *(empty)* | Optional `tmpfs` directory (e.g., `/run/shoal`) for ephemeral scratch files (SOL raw logs, OCI cache). |
| `SHOAL_TELEMETRY_STORE` | `sqlite` | `sqlite` (`telemetry.db` on `standard`, in-memory SQLite under `SHOAL_STORAGE_PROFILE=switch`) or `memory` (bounded in-RAM ring). |
| `SHOAL_PASSTHROUGH_BUFFER_MB` | `4` | Per-stream bounded RAM multi-slot block cache (`1`–`64` MiB) for HTTP Range pass-through `VirtualISO` streams. |
| `SHOAL_MAX_CONCURRENT_POLLS` | `32` | Max simultaneous background BMC polls (defaults to `8` under `SHOAL_STORAGE_PROFILE=switch`). Unreachable BMCs back off exponentially from the watch interval up to 15 minutes. |
| `SHOAL_MAX_CONCURRENT_JOBS` | `0` | Optional admission limit for concurrent lease-holding jobs (`0` disables the limit). Excess starts return HTTP `429`. |
| `SHOAL_MAX_CONCURRENT_BOOTS` | `0` | Optional admission limit for concurrent `guest.boot-live` waves (`0` disables the limit). |
| `SHOAL_HOT_JOB_CACHE` | `500` | Max recent terminal jobs kept hot in `Kernel.jobs`; older completed jobs load on demand from SQLite. |
| `SHOAL_API_URL` | *(derived from `SHOAL_HTTP_ADDR`)* | Base URL targeted by stateless `shoal` CLI primitive commands (`job`, `events`, `redfish`, `guest`, etc.). |
| `SHOAL_API_TOKEN` | *(empty)* | Optional Bearer token protecting `/v1/*` and `/mcp`. Does **not** gate `/iso/`. |
| `SHOAL_MCP_ENABLED` | `true` | Enable Streamable HTTP MCP endpoint at `POST /mcp` when the Primitives Kernel is active. |
| `SHOAL_ISO_DIR` | *(empty)* | Local directory served at `/iso/` by `shoal serve` (also `-iso-dir`). |
| `SHOAL_LIVE_IMAGE_DIR` | *(empty)* | Extracted `shoal-live-image-{amd64,arm64}.tar.gz` directory (or `http(s)://...` pass-through base URL on switches). Enables **zero-copy single-ISO VirtualISOs** for every single-CD BMC with 0 duplicated disk storage. |
| `SHOAL_ISO_BASE_URL` | *(empty)* | Public BMC-reachable HTTP prefix for Virtual Media (e.g. `http://192.168.1.10:8088/iso`). |
| `SHOAL_GUEST_TRANSPORT` | `sol` | Default `shoal-guestd` transport: `sol` (primary default), `dual` (SOL + HTTPS side-channel), or `https`. |
| `SHOAL_GUEST_BASE_URL` | *(origin of `SHOAL_ISO_BASE_URL`)* | Distinct in-band HTTPS base URL reachable from the host transit NIC for `dual`/`https` and BYO-iPXE boot. |
| `SHOAL_GUEST_RPC_MAX_BYTES` | `16777216` | Maximum HTTP body size (`16 MiB` default) accepted on `POST /v1/guest/rpc/{id}/result`. |
| `SHOAL_ISO_DEBUG_DIR` | *(empty)* | Opt-in global debug directory (off by default) dumping `<mount_id>.iso` + `<mount_id>.map.json` sector maps (logs a `WARN` when `{{secret:...}}` is interpolated). |
| `SHOAL_OCI_CACHE_DIR` | `~/.shoal/oci-cache` | Local cache for pure-Go pulled OCI container `.tar` archives bundled into per-job VirtualISOs. |
| `SHOAL_OCI_USERNAME` / `SHOAL_OCI_PASSWORD` | *(empty)* | Optional registry credentials (Basic or Bearer token exchange) for private Nexus / OCI registries. |
| `SHOAL_OCI_INSECURE` | `false` | Allow insecure TLS / self-signed certificates for lab OCI registries. |
| `SHOAL_ARTIFACT_ALLOWED_HOSTS` | *(empty)* | Comma-separated host allowlist for remote `blob.fetch` artifact downloads (SSRF guard). |
| `SHOAL_ARTIFACT_CACHE_MAX_GB` | `0` | Maximum CAS blob cache size in GiB before LRU eviction (`0` disables cap). |
| `SHOAL_ARTIFACT_USER` / `SHOAL_ARTIFACT_PASS` / `SHOAL_ARTIFACT_BEARER_TOKEN` / `SHOAL_ARTIFACT_CA_FILE` | *(empty)* | Optional authentication credentials and custom CA PEM bundle for remote artifact downloads. |
| `SHOAL_SERIAL_TRANSPORT` | `redfish_sol` | Default SOL transport: `redfish_sol` (real BMCs) or `tcp_sol` (KVM/QEMU lab). |
| `SHOAL_SOL_DEBUG_DIR` | *(empty)* | Opt-in directory to tee raw per-session SOL console bytes for debugging (off by default). |
| `SHOAL_REDFISH_AUTH_MODE` | `basic` | `basic` or `session`. |
| `SHOAL_REDFISH_INSECURE` | `false` | Set `true` to skip BMC Redfish TLS certificate verification (lab/factory self-signed BMCs only). |
| `SHOAL_REDFISH_CA_FILE` | *(empty)* | Optional PEM CA bundle for BMC Redfish TLS verification (combined with `$SHOAL_TRUST_DIR/bmc-cas` and system roots). |
| `SHOAL_TRUST_DIR` | `$SHOAL_DATA_DIR/trust` | Plain-file trust directory (including `bmc-cas/*.pem` for BMC Redfish TLS verification). |
| `SHOAL_SECRETS_BACKEND` | `encrypted_file` | Secret store backend: `encrypted_file` (AES-256-GCM), `vault` (KV v2), or `exec` (external helper). |
| `SHOAL_SECRETS_KEY` / `SHOAL_SECRETS_KEY_FILE` | *(auto `master.key`)* | 32-byte hex/base64 encryption key (or file path) for `encrypted_file`; set `SHOAL_SECRETS_REQUIRE_EXTERNAL_KEY=true` to refuse auto-generation. |
| `SHOAL_SECRETS_CMD` / `SHOAL_SECRETS_CACHE_TTL` | *(empty)* / `60s` | External helper executable for `SHOAL_SECRETS_BACKEND=exec`, and in-RAM secret cache TTL. |
| `SHOAL_VAULT_ADDR` | *(empty)* | Vault / OpenBao base URL when `SHOAL_SECRETS_BACKEND=vault` (with `SHOAL_VAULT_TOKEN`, `SHOAL_VAULT_TOKEN_FILE`, or AppRole `SHOAL_VAULT_ROLE_ID` + `SHOAL_VAULT_SECRET_ID`). |
| `SHOAL_VAULT_MOUNT` / `SHOAL_VAULT_PREFIX` / `SHOAL_VAULT_NAMESPACE` / `SHOAL_VAULT_CA_FILE` | `secret` / `shoal/bmc` / *(empty)* / *(empty)* | Optional Vault KV v2 mount path, key prefix, namespace header, and custom CA PEM bundle. |
| `SHOAL_TLS_PQC_MODE` | `hybrid` | TLS key-exchange policy for `shoal serve` and outbound clients (including BMCs): `hybrid` (TLS 1.2+ with Go 1.27 ML-KEM hybrid default & quieted classical ECC warnings on TLS 1.3), `strict_pq` (TLS 1.3 + ML-KEM hybrid/pure only), or `cnsa2` (TLS 1.3 + `MLKEM1024`/`SecP384r1MLKEM1024` only, plus CNSA 2.0 OIDC/SSH rules). |
| `SHOAL_TLS_CERT_FILE` / `SHOAL_TLS_KEY_FILE` / `SHOAL_TLS_CLIENT_CA_FILE` | *(empty)* | Native TLS 1.3 listener (and optional mTLS client CA) for `shoal serve`. |
| `SHOAL_BMC_SSH_HOST_KEY_FINGERPRINT` / `SHOAL_BMC_SSH_STRICT_HOST_KEY` | *(empty)* / `false` | Pin BMC SSH SOL host key (`SHA256:...`); strict mode fails closed when unpinned. |
| `SHOAL_BMC_SSH_REQUIRE_PQ_KEX` | `false` | Restrict BMC SSH SOL key exchange exclusively to `mlkem768x25519-sha256`. |
| `SHOAL_EVENT_RETENTION_DAYS` / `SHOAL_TELEMETRY_RETENTION_DAYS` | `30` / `14` | Daily indexed SQLite retention pruning for expired events and telemetry rows, followed by WAL checkpoint and incremental vacuum (`0` disables). |
| `SHOAL_BMC_USERNAME` / `SHOAL_BMC_PASSWORD` | *(empty)* | Optional default BMC credentials when not stored per-device. |
| `SHOAL_POLL_IDLE_INTERVAL` | `5m` | Background SEL/sensor/firmware/power poll interval. |
| `SHOAL_POLL_WATCH_INTERVAL` | `30s` | Elevated poll interval while an active job lease is open on a device. |
| `SHOAL_LOG_LEVEL` | `info` | `debug`, `info`, `warn`, or `error`. |
| `SHOAL_LOG_FORMAT` | `json` | Structured log format: `json` or `text`. |
| `SHOAL_OTLP_ENDPOINT` / `SHOAL_TRACE_RING_SIZE` | *(empty)* / `200` | Optional OTLP/HTTP trace export URL and in-memory job trace ring buffer capacity. |
| `SHOAL_PPROF_ENABLED` | `false` | Mount Go `pprof` profiling endpoints under `/debug/pprof/` (protected by auth, or loopback-only when unauthenticated). |
| `SHOAL_DRAIN_TIMEOUT` | `30m` | Maximum wait time for active jobs and VirtualISO streams during graceful drain. |
| `SHOAL_RECEIPT_SIGNING_KEY_FILE` | *(empty)* | Optional FIPS 204 ML-DSA-87 (CNSA 2.0) or ML-DSA-65 private key file (`shoal security keygen`) for signing attestation receipts and sanitization certificates (logs warning & attaches `receipt_signing_disabled` when unset). |
| `SHOAL_TRUST_BUNDLES_DIR` | `$SHOAL_DATA_DIR/trust-bundles` | Directory for immutable offline HW Trust Bundle `.tar.gz` archives. |
| `SHOAL_ATTEST_VERIFIER_URL` | *(empty)* | Optional external attestation verifier HTTP endpoint (Keylime / Trustee / Intel Trust Authority). |
| `SHOAL_ATTEST_VERIFIER_CMD` | *(empty)* | Optional external attestation verifier exec helper. |

---

## Cross-Platform & Offline Builds

```bash
# Control plane (shoal)
CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -o shoal.exe ./cmd/shoal
CGO_ENABLED=0 GOOS=linux   GOARCH=amd64 go build -o shoal ./cmd/shoal
CGO_ENABLED=0 GOOS=darwin  GOARCH=arm64 go build -o shoal ./cmd/shoal

# In-guest responder (shoal-agent)
CGO_ENABLED=0 GOOS=linux   GOARCH=amd64 go build -o shoal-agent ./cmd/shoal-agent

# Optional: vendor golang.org/x/* and modernc.org/sqlite for 100% offline / Nexus-free builds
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
  agent/                  # shoal-guestd SOL/HTTPS JSON-RPC server, marker emitter, PodmanRunner, tpm/, cc/
  api/                    # Stdlib net/http JSON API + /v1/agent/* primitives + /iso/* Range & VirtualISO server
  cli/                    # Flag-based CLI subcommands & self-describing Primitives Kernel clients
  common/                 # audit, auth, blobstore, config, directory, eventlog (SQLite + in-RAM ring + reactive wait),
                          # models, netvrf (Linux SO_BINDTODEVICE), observability (pure-Go W3C tracer + OTLP),
                          # ocipull, redact, redfish (+ profiles/, ipmi & raw client), secrets (encrypted_file/vault/
                          # exec/cached), seediso (ISO9660 Level 3 + UDF 1.02 VirtualISO overlays), sqlite (WAL shoal.db + telemetry.db),
                          # telemetry, tlsutil (PQC-aware TLS), validate
  discover/               # Deterministic discovery pipeline, live Redfish probe, adapters, gate, merge
  observe/                # Status aggregator, screenshot capture, poll (SEL/sensors/fw), sol (full-duplex redfish_sol + tcp_sol)
  primitives/             # Safety & Lease Kernel, VirtualISO composer, SOL/HTTPS guest RPC, attest/, sanitize, guidance/
live-image/               # Reproducible multi-arch (amd64/arm64) Dockerfile + build.sh (Secure Boot + dm-verity)
packaging/                # systemd/ unit & env template + switch/{sonic,linux-whitebox}/ switch profiles
lab/                      # Cross-distro (Ubuntu apt & Arch/CachyOS pacman) Ansible KVM + sushy-tools + switch VRF testbed
prompts/                  # Embedded JSON schemas (script, bundle_manifest, vendor_profile, trust_bundle)
scripts/repoaudit/        # Zero-dependency AST, SPDX, go.mod, crypto/PQC, Windows-filename, parity & CRUD CI gate
.github/workflows/        # CI, CodeQL, Scorecard, release, live-image, kvm-e2e, and switch-e2e workflows
docs/                     # Quickstart, Primitives Kernel, Live Image, API, BMC Compatibility, and Design guides
```

## License

Licensed under **AGPL-3.0**. See [LICENSE](./LICENSE) and [NOTICE](./NOTICE).
