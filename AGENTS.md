# AGENTS.md — Shoal Contributor & Agent Guide

Shoal is an **AI-native bare-metal management platform and capability kernel** shipped as a single `CGO_ENABLED=0` Go binary (`github.com/mattcburns/shoal`, Go 1.24+, AGPL-3.0-or-later). It pairs a zero-trust, hardware-safe **Primitives Kernel** (Redfish/IPMI/SOL, zero-copy Virtual Media, in-band `shoal-guestd` over SOL, causal event stream, and OOB verification receipts) with a **Guidance Store** (tagged hardware quirks & runbooks) and a **Portable Operator Script & Bundle Engine** (`shoal script` / `shoal bundle`) so AI agents can onboard unfamiliar hardware ("0 → 1") and graduate proven workflows into zero-LLM deterministic automation ("1 → 1,000").

---

## Architecture Map

- `cmd/shoal/` — Main single binary (`shoal serve`, CLI subcommands).
- `cmd/shoal-agent/` — In-band guest daemon (`shoal-guestd`) bundled into `shoal-live`.
- `internal/primitives/` — Core **Primitives Kernel** (device leases, `PlanLedger`, `flash_lock`, `ReconcileOrphans`, `cleanup_pending` sweeper, Redfish/SOL/guest orchestration, OOB verification).
  - `internal/primitives/script/` — Portable Operator Script validator, Layer 0/1/2 store, seeded packs (`seeds/`), and pure-Go runner.
  - `internal/primitives/bundle/` — Immutable unextracted `.tar.gz` bundle overlay (`Layer 2 local > Layer 1 bundles > Layer 0 builtin`).
  - `internal/primitives/guidance/` — Vendor/model guidance store + `.feedback.json` sidecars.
- `internal/agent/` — `shoal-guestd` RPC protocol (`GuestHello`, `GuestRPCRequest`, `GuestRPCResponse`) and sysfs hardware tag discovery.
- `internal/api/` — HTTP server, auth middleware, REST endpoints, `/iso/*` Range & VirtualISO server, `/metrics`, `/readyz`, `/v1/admin/drain`.
- `internal/ui/` — Zero-build embedded Web UI (`//go:embed all:assets`) served at `/` and `/ui/*` (Fleet Overview, Live Job Inspector with SOL + W3C Trace Waterfall, Device Diagnostics, Library/Script Runner, Events, and opt-in Demo/Fault Injection pane).
- `internal/cli/` — CLI command handlers mirroring `/v1/*`.
- `internal/discover/` — Live Redfish BMC probing and deterministic ingestion pipeline.
- `internal/observe/` — Background Redfish poller (`poll/`), full-duplex SOL transports (`sol/`), and status aggregator.
- `internal/common/` — Shared packages: `blobstore` (CAS + LRU), `config`, `directory`, `eventlog`, `models`, `ocipull`, `observability` (pure-Go W3C tracer + OTLP), `redfish`, `redact`, `secrets`, `seediso`, `telemetry`, `validate`.
- `prompts/` — Embedded JSON schemas (`prompts/schemas/script.v1.json`, `bundle_manifest.v1.json`).
- `live-image/` — `shoal-live` ISO build assets.
- `packaging/` & `scripts/install.sh` — `systemd` unit (`shoal.service`), environment template, and release installer script.
- `lab/ansible/` — Local KVM + `sushy-tools` + `otel-lgtm` test lab.

---

## Hard Invariants & Conventions

1. **Cross-Platform `CGO_ENABLED=0` Binary:**
   - Must build cleanly on Linux, macOS, and Windows with `CGO_ENABLED=0`.
   - Keep `go.mod` strictly minimal (`golang.org/x/crypto` + `golang.org/x/sys` only)—use Go stdlib instead of adding third-party dependencies.
2. **Windows CI Hygiene:**
   - Never use `:` or other Windows-illegal characters in test fixture filenames or directories.
   - Always close open file handles and cancel active jobs/SOL sessions **before** `httptest.Server.Close()` and `t.TempDir()` cleanup (prefer LIFO `defer` before `ts.Close()` rather than `t.Cleanup` after it).
   - When parsing `:`-delimited CLI flags that include file paths, preserve Windows drive-letter prefixes (`C:\...`, `C:/...`).
3. **Licensing:**
   - Every `.go` file must begin with:
     ```go
     // SPDX-License-Identifier: AGPL-3.0-or-later
     ```
4. **Security & Hardware Safety:**
   - Never log, persist in plaintext, or return BMC passwords or secret values (use `internal/common/redact` and opaque `secret_ref` handles).
   - Preserve `flash_lock` (never power-cycle or eject media mid-firmware-flash), `hold_state=rescue`, active-host `maintenance_mode` gates, and `oob.bmc_hygiene` checks.
   - Keep `GuestHello` / `GuestRPCRequest` / `GuestRPCResponse` free of SOL-specific framing fields so future HTTP guest transport stays drop-in.
5. **Clean Cutover & Autonomous Single-Site Core:**
   - Prefer clean cutovers over carrying legacy migration shims unless explicitly requested.
   - Keep Shoal focused as a self-contained single-site capability kernel; multi-site federation/control-plane concerns belong in external consumers of `/v1/*`, `/v1/events/since`, and `/mcp`.
6. **Documentation as Definition of Done:**
   - Any change to CLI commands/flags, HTTP API endpoints, MCP tools/resources, `SHOAL_*` config vars, or install/upgrade workflows is **not complete** until the relevant user-facing docs (`README.md`, `docs/quickstart.md`, `docs/api.md`, `prompts/agent_guide.md`, `packaging/systemd/shoal.env.example`, and `docs/design/`) are updated in sync.

---

## Verification Commands

Run these before finishing any code change:

```bash
go vet ./...
go test -count=1 ./...
CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build ./...
```

### Live KVM Lab (when testing hardware/boot/Redfish/SOL changes)

Always prefix Ansible commands with `ANSIBLE_CONFIG=lab/ansible/ansible.cfg`:

```bash
ANSIBLE_CONFIG=lab/ansible/ansible.cfg ansible-playbook lab/ansible/playbooks/rebuild-shoal.yml
ANSIBLE_CONFIG=lab/ansible/ansible.cfg ansible-playbook lab/ansible/playbooks/smoke-test.yml
```

---

## Design Docs (`docs/design/`)

- **Implemented:**
  - `primitives-foundation-and-playbooks.md` — Milestones A (kernel hardening, resting states, `maintenance_mode`, `ReconcileOrphans`, `cleanup_pending`, graceful drain, W3C tracing), B (portable scripts & Layer 0 OS seeds), C (unextracted `.tar.gz` bundle overlay & PCI hardware tags).
  - `os-provisioning-recipes.md` — Zero-copy `seediso` VirtualISO overlays, `shoal-guestd` live-image streaming, and Layer 0 seed scripts (`deploy-ubuntu-cloud`, `deploy-esx`, `deploy-windows-cloudbase`, `deploy-flatcar`, `inspect-hardware`, `deprovision-wipe`).
  - `resilience-and-failure-modes.md` — Startup orphan recovery (`ReconcileOrphans`), `cleanup_pending` sweeper, `/readyz` & `/v1/admin/drain` graceful drain, `flash_lock`, `blobstore` LRU/free-space/SSRF guards, `eventlog` tail recovery, and SOL `SHOAL_NACK` retransmit.
  - `app-observability.md` — Pure-Go W3C distributed tracer + in-memory job trace ring (`GET /v1/agent/jobs/{id}/trace`) + OTLP/HTTP exporter (`internal/common/observability`) and Prometheus `/metrics` (`internal/api/metrics.go`).
  - `firmware-and-config.md` — Imperative OOB Redfish (`SimpleUpdate`, `redfish.push-firmware`, `wait-task`, `Bios/Settings`, `redfish.rotate-password`) and in-band `shoal-guestd` (`guest.exec -firmware-flash`, OCI hardware action containers, `flash_lock`) flows.
  - `storage-and-secrets.md` — Zero-dependency external-first `secrets.Backend` (`vault` / `exec` / AES-256-GCM `encrypted_file` per-ref `<ref>.enc`), `redfish.rotate-password`, and JSONL retention pruning.
  - `mcp-interface.md` — Pure-Go Streamable HTTP `POST /mcp` (22 curated tools + 5 resources) and `shoal mcp` stdio bridge.
  - `inband-http-transport.md` — Optional native TLS, in-band HTTPS `shoal-guestd` transport (`/v1/guest/*`, `blob://` streaming, static/DHCP/VLAN `GuestNetConfig`), and BYO-iPXE netboot (`/v1/boot/*`).
  - `embedded-web-ui.md` — Zero-build embedded Web UI (`internal/ui/`, `GET /{$}` & `/ui/*`, `SHOAL_UI_ENABLED`, `SHOAL_UI_READONLY`, `SHOAL_UI_DEMO_ENABLED`).
