# AGENTS.md — Shoal Contributor & Agent Guide

Shoal is a single-binary (`CGO_ENABLED=0`) bare-metal lifecycle capability kernel in Go (`github.com/mattcburns/shoal`, Go 1.26+, AGPL-3.0-or-later). It exposes atomic out-of-band Redfish/IPMI/SOL, Virtual Media, and in-band `shoal-guestd` primitives behind a unified REST API (`/v1/*`), CLI (`shoal`), and portable Operator Script runner.

---

## Development Directives

1. **Full-Surface Parity (API, CLI, `shoal guide`, MCP & Docs):**
   - Every new or changed capability must be:
     - Implemented in the HTTP JSON API (`/v1/*` in `internal/api/`).
     - Exposed in the CLI (`internal/cli/`, including `printUsage` in `internal/cli/cli.go`) with structured `-json` output and deterministic exit codes.
     - Updated in **`shoal guide` / `GET /v1/guide`** (`internal/primitives/guide.go`, `internal/api/guide.go`, `internal/cli/guide_cmd.go`) and **`primitives.Catalog()`** in `internal/primitives/spec.go` (backing `GET /v1/primitives[/{name}]`, `shoal primitives list | describe`, and `shoal guide`) whenever features, flags, config vars, workflows, safety rules, or runtime fields change. Use `shoal guidance` to record operational hardware/OS quirks and verified runbooks when a feature introduces new hardware or OS workflows.
     - Exposed in the MCP server (`POST /mcp` in `internal/api/mcp.go` / `mcp_tools.go` and `shoal mcp` in `internal/cli/mcp_cmd.go`).
     - Documented in `docs/api.md`, `docs/primitives-kernel.md`, `README.md` (including `SHOAL_*` env vars), `AGENTS.md`, and relevant `docs/design/*.md` files.
2. **Composable Primitives & Configurability Over Hardcoded Paths:**
   - Decompose features into explicit configuration options (`SHOAL_*` environment variables, CLI flags, and structured API request fields) and discrete, orthogonal, individually invocable actions/tools rather than monolithic workflows or hardcoded paths/assumptions.
   - Higher-level automations (such as Operator Scripts in `internal/primitives/script/seeds/`) must compose those atomic primitives and keep paths, targets, timeouts, and parameters configurable so operators and agents can script, override, and debug steps dynamically without modifying Go code or relying on hardcoded paths.
3. **Complete Action & Lifecycle Coverage (e.g., Full CRUD):**
   - Whenever a feature manages a resource or domain entity, expose all expected standard operations (such as create, read/get, list, update, delete/remove — plus validate/filter/describe where applicable) consistently across the API, CLI, `shoal guide` / `primitives.Catalog()`, MCP, and docs so operators and agents can script and debug full lifecycles dynamically without missing verbs or workarounds.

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
- `internal/cli/` — CLI command handlers mirroring `/v1/*`.
- `internal/discover/` — Live Redfish BMC probing, deterministic/AI ingestion, and confirmation pipeline.
- `internal/observe/` — Background Redfish poller (`poll/`), full-duplex SOL transports (`sol/`), status aggregator, and KVM screenshot OCR.
- `internal/core/` — Optional AI provider clients (`ai/`: Ollama / OpenAI-compatible), `fewshot`, `ocr`, and `reconcile`.
- `internal/common/` — Shared packages: `blobstore` (CAS + LRU), `config`, `directory`, `eventlog`, `models`, `ocipull`, `observability` (pure-Go W3C tracer + OTLP), `redfish`, `redact`, `secrets`, `seediso`, `telemetry`, `tlsutil` (PQC-aware TLS + handshake telemetry), `validate`.
- `prompts/` — Embedded AI prompts, few-shot seeds, and JSON schemas (`prompts/schemas/script.v1.json`, `bundle_manifest.v1.json`).
- `scripts/repoaudit/` — Zero-dependency AST, SPDX, `go.mod`, crypto/PQC, Windows-filename, surface-parity (API/CLI/`shoal guide`/docs/`SHOAL_*`), and CRUD CI gate.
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
   - Every `.go` file must begin with (after any `//go:build` line):
     ```go
     // SPDX-License-Identifier: AGPL-3.0-or-later
     ```
4. **No Comments in Go Code (Hard Gate):**
   - Never write prose comments (`// ...`, `/* ... */`), doc comments, or `//nolint` directives in `.go` files. Keep code self-explanatory via clear naming and small functions.
   - Only two comment forms are permitted in `.go` files:
     1. The required license header `// SPDX-License-Identifier: AGPL-3.0-or-later` before `package`.
     2. Standard Go compiler directives (`//go:build`, `//go:embed`, `//go:generate`, `//go:noinline`, `//go:nosplit`, `//go:linkname`).
   - Fix linter findings cleanly in code rather than suppressing them with `//nolint`.
5. **Security & Hardware Safety:**
   - Never log, persist in plaintext, or return BMC passwords or secret values (use `internal/common/redact` and opaque `secret_ref` handles).
   - Preserve `flash_lock` (never power-cycle or eject media mid-firmware-flash), `hold_state=rescue`, active-host `maintenance_mode` gates, and `oob.bmc_hygiene` checks.
   - Keep `GuestHello` / `GuestRPCRequest` / `GuestRPCResponse` free of SOL-specific framing fields so future HTTP guest transport stays drop-in.
6. **Clean Cutover & Autonomous Single-Site Core:**
   - Prefer clean cutovers over carrying legacy migration shims unless explicitly requested.
   - Keep Shoal focused as a self-contained single-site capability kernel; multi-site federation/control-plane concerns belong in external consumers of `/v1/*`, `/v1/events/since`, and `/mcp`.

---

## Verification Commands

Run these before finishing any code change:

```bash
go run ./scripts/repoaudit
golangci-lint fmt --diff
golangci-lint run ./...
go run golang.org/x/tools/cmd/deadcode@latest -test ./...
govulncheck ./...
go mod tidy -diff
go vet ./...
go test -shuffle=on -count=1 ./...
CGO_ENABLED=1 go test -race -shuffle=on -count=1 ./... # Linux/CGO hosts
CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build ./...
```

### Live KVM Lab (when testing hardware/boot/Redfish/SOL changes)

See `lab/LOCAL_SETUP.md` for initial local bring-up (`sudo ./lab/bootstrap.sh`, `site.yml -e lab_seed_upstream_os_images=false`) and the day-2 developer loop (`rebuild-shoal.yml`, `reset-nodes.yml`, `smoke-test.yml`). Always prefix Ansible commands with `ANSIBLE_CONFIG=lab/ansible/ansible.cfg`:

```bash
ANSIBLE_CONFIG=lab/ansible/ansible.cfg ansible-playbook -i lab/ansible/inventory/local.yml lab/ansible/playbooks/rebuild-shoal.yml
ANSIBLE_CONFIG=lab/ansible/ansible.cfg ansible-playbook -i lab/ansible/inventory/local.yml lab/ansible/playbooks/reset-nodes.yml -e target_nodes=shoal-uefi-1
ANSIBLE_CONFIG=lab/ansible/ansible.cfg ansible-playbook -i lab/ansible/inventory/local.yml lab/ansible/playbooks/smoke-test.yml
```

---

## Design Docs (`docs/design/`)

- **Implemented:**
  - `primitives-foundation-and-playbooks.md` — Milestones A (kernel hardening, resting states, `maintenance_mode`, `ReconcileOrphans`, `cleanup_pending`, graceful drain, W3C tracing), B (portable scripts & Layer 0 OS seeds), C (unextracted `.tar.gz` bundle overlay & PCI hardware tags).
  - `os-provisioning-recipes.md` — Zero-copy `seediso` VirtualISO overlays, `shoal-guestd` live-image streaming, and Layer 0 seed scripts (`deploy-ubuntu-cloud`, `deploy-esx`, `deploy-windows-cloudbase`, `deploy-flatcar`, `inspect-hardware`, `deprovision-wipe`).
  - `resilience-and-failure-modes.md` — Startup orphan recovery (`ReconcileOrphans`), `cleanup_pending` sweeper, `/readyz` & `/v1/admin/drain` graceful drain, `flash_lock`, `blobstore` LRU/free-space/SSRF guards, `eventlog` tail recovery, and SOL `SHOAL_NACK` retransmit.
  - `app-observability.md` — Pure-Go W3C distributed tracer + in-memory job trace ring (`GET /v1/agent/jobs/{id}/trace`) + OTLP/HTTP exporter (`internal/common/observability`) and Prometheus `/metrics` (`internal/api/metrics.go`).
  - `firmware-and-config.md` — Imperative OOB Redfish (`SimpleUpdate`, `wait-task`, `rotate-password`, `Bios/Settings`) and in-band `shoal-guestd` (`guest.exec -firmware-flash`, OCI hardware action containers, `flash_lock`) flows (optional `redfish.push-firmware` helper primitive remains a future addition).
  - `storage-and-secrets.md` — Zero-dependency external-first `secrets.Backend` (`vault` / `exec` / AES-256-GCM `encrypted_file` + `shoal secrets rekey` + `cached`), `redfish.rotate-password`, and daily event/telemetry JSONL retention pruning.
  - `mcp-interface.md` — Pure-Go Streamable HTTP `POST /mcp` (16 curated tools + 5 on-demand resources) and `shoal mcp` stdio bridge.
  - `testing-strategy-and-e2e.md` — 4-tier testing plan (Tier 0 CI gates, Tier 1 vendor Redfish contract suite & Tier 2 GitHub `/dev/kvm` + `sushy-tools` + `vbmc` E2E implemented; Tier 3 cross-distro local/remote KVM lab (`apt` + `pacman`) documented in `lab/LOCAL_SETUP.md`).
- **Exploratory / Longer-Horizon (Lower Priority):**
  - `inband-http-transport.md` — Optional BYO-iPXE + in-band HTTPS `shoal-guestd` transport. Do not over-complicate near-term work for this; just respect its lightweight guardrails.
