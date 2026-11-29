# AGENTS.md — Shoal Contributor & Agent Guide

Shoal is a single-binary (`CGO_ENABLED=0`) bare-metal lifecycle capability kernel in Go (`github.com/mattcburns/shoal`, Go 1.24+, AGPL-3.0-or-later). It exposes atomic out-of-band Redfish/IPMI/SOL, Virtual Media, and in-band `shoal-guestd` primitives behind a unified REST API (`/v1/*`), CLI (`shoal`), and portable Operator Script runner.

---

## Architecture Map

- `cmd/shoal/` — Main single binary (`shoal serve`, CLI subcommands).
- `cmd/shoal-agent/` — In-band guest daemon (`shoal-guestd`) bundled into `shoal-live`.
- `internal/primitives/` — Core **Primitives Kernel** (device leases, `PlanLedger`, `flash_lock`, Redfish/SOL/guest orchestration, OOB verification).
  - `internal/primitives/script/` — Portable Operator Script validator, Layer 0/1/2 store, seeded packs (`seeds/`), and pure-Go runner.
  - `internal/primitives/bundle/` — Immutable unextracted `.tar.gz` bundle overlay (`Layer 2 local > Layer 1 bundles > Layer 0 builtin`).
  - `internal/primitives/guidance/` — Vendor/model guidance store + `.feedback.json` sidecars.
- `internal/agent/` — `shoal-guestd` RPC protocol (`GuestHello`, `GuestRPCRequest`, `GuestRPCResponse`) and sysfs hardware tag discovery.
- `internal/api/` — HTTP server, auth middleware, REST endpoints, `/metrics`, `/readyz`, `/v1/admin/drain`.
- `internal/cli/` — CLI command handlers mirroring `/v1/*`.
- `internal/common/` — Shared packages: `blobstore` (CAS + LRU), `directory`, `eventlog`, `ocipull`, `observability` (pure-Go W3C tracer + OTLP), `redfish`, `redact`, `secrets`, `seediso`, `telemetry`.
- `prompts/` — Embedded JSON schemas (`prompts/schemas/script.v1.json`, `bundle_manifest.v1.json`).
- `live-image/` — `shoal-live` ISO build assets.
- `lab/ansible/` — Local KVM + `sushy-tools` + `otel-lgtm` test lab.

---

## Hard Invariants & Conventions

1. **Cross-Platform `CGO_ENABLED=0` Binary:**
   - Must build cleanly on Linux, macOS, and Windows with `CGO_ENABLED=0`.
   - Keep `go.mod` minimal—prefer Go stdlib over adding dependencies unless explicitly approved in a design doc (e.g., `modernc.org/sqlite`).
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
5. **Clean Cutover Preference:**
   - When implementing major storage/architecture upgrades (such as the SQLite cutover), prefer clean cutovers over carrying legacy flat-file migration code unless explicitly requested.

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
  - `primitives-foundation-and-playbooks.md` — Milestones A (kernel hardening/observability), B (portable scripts), C (bundle overlay & PCI tags).
  - `os-provisioning-recipes.md`, `resilience-and-failure-modes.md`, `app-observability.md`, `firmware-and-config.md` (core features implemented; minor follow-ups noted inline).
- **Proposed (Next Up):**
  - `storage-and-secrets.md` — Clean-cutover `modernc.org/sqlite` state store + external-first `secrets.Backend` (`vault` / `exec` / AES-256-GCM encrypted `sqlite`).
  - `mcp-interface.md` — Pure-Go Streamable HTTP `POST /mcp` (~16 curated tools + resources) and `shoal mcp` stdio bridge.
  - `federation-and-multitenancy.md` — Autonomous `shoal serve` + outbound `shoal relay` sidecar (WebSocket + mTLS + `yamux`) + regional/global `shoal hub`.
- **Exploratory / Longer-Horizon (Lower Priority):**
  - `inband-http-transport.md` — Optional BYO-iPXE + in-band HTTPS `shoal-guestd` transport. Do not over-complicate near-term work for this; just respect its lightweight guardrails.
