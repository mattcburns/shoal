# AGENTS.md — Shoal Contributor & Agent Guide

Shoal is a single-binary (`CGO_ENABLED=0`) bare-metal lifecycle capability kernel in Go (`github.com/mattcburns/shoal`, Go 1.27.5+, AGPL-3.0-or-later). It exposes atomic out-of-band Redfish/IPMI/SOL, Virtual Media, and in-band `shoal-guestd` primitives behind a unified REST API (`/v1/*`), CLI (`shoal`), and portable Operator Script runner.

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
4. **Test Coverage & Local KVM Lab Scenarios:**
   - Every new or changed capability must ship with automated unit, contract, HTTP API, CLI, and MCP tests covering happy paths, validation/error paths, and security boundaries (passing `-race` and Windows CI hygiene).
   - Every new feature/phase that adds runtime APIs, MCP tools, vendor/hardware behaviors, auth/RBAC rules, transports, security/attestation/sanitization flows, or deployment profiles must also add or extend a reproducible scenario in the local KVM lab (`lab/ansible/playbooks/smoke-test.yml` or a dedicated playbook under `lab/ansible/playbooks/`) and be verified live via `rebuild-shoal.yml` + `smoke-test.yml` (and any new scenario playbook) on KVM hosts before merging.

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
- `internal/discover/` — Live Redfish BMC probing and deterministic Redfish JSON / CSV ingestion pipeline.
- `internal/observe/` — Background Redfish poller (`poll/`), full-duplex SOL transports (`sol/`), status aggregator, and deterministic KVM screenshot capture.
- `internal/common/` — Shared packages: `blobstore` (CAS + LRU), `config`, `directory`, `eventlog`, `models`, `ocipull`, `observability` (pure-Go W3C tracer + OTLP), `redfish`, `redact`, `secrets`, `seediso`, `sqlite` (pure-Go WAL engine, split reader/writer pools, `user_version` migrations, dual-DB layout), `telemetry`, `tlsutil` (PQC-aware TLS + handshake telemetry), `validate`.
- `prompts/` — Embedded JSON schemas (`prompts/schemas/script.v1.json`, `bundle_manifest.v1.json`).
- `scripts/repoaudit/` — Zero-dependency AST, SPDX, `go.mod`, crypto/PQC, Windows-filename, surface-parity (API/CLI/`shoal guide`/docs/`SHOAL_*`), and CRUD CI gate.
- `live-image/` — `shoal-live` ISO build assets.
- `packaging/` & `scripts/install.sh` — `systemd` unit (`shoal.service`), environment template, and release installer script.
- `lab/ansible/` — Local KVM + `sushy-tools` + `otel-lgtm` test lab.

---

## Hard Invariants & Conventions

1. **Cross-Platform `CGO_ENABLED=0` Binary:**
   - Must build cleanly on Linux, macOS, and Windows with `CGO_ENABLED=0`.
   - Keep `go.mod` strictly minimal. Phases 1–6 and S1 use only `golang.org/x/crypto` + `golang.org/x/sys`. Phase S2 allowlists pure-Go `modernc.org/sqlite` (`CGO_ENABLED=0`) and its exact transitive modules in `scripts/repoaudit/main.go`. Do not add other third-party dependencies.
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
ANSIBLE_CONFIG=lab/ansible/ansible.cfg ansible-playbook -i lab/ansible/inventory/local.yml lab/ansible/playbooks/os-provision-test.yml
ANSIBLE_CONFIG=lab/ansible/ansible.cfg ansible-playbook -i lab/ansible/inventory/local.yml lab/ansible/playbooks/scale-stress.yml
```

---

## Design Docs (`docs/design/`)

- **Implemented:**
  - `primitives-foundation-and-playbooks.md` — Milestones A (kernel hardening, resting states, `maintenance_mode`, `ReconcileOrphans`, `cleanup_pending`, graceful drain, W3C tracing), B (portable scripts & Layer 0 OS seeds), C (unextracted `.tar.gz` bundle overlay & PCI hardware tags).
  - `os-provisioning-recipes.md` — Zero-copy `seediso` VirtualISO overlays (incl. pure-Go UDF 1.02 + `efisys_noprompt.bin`), `shoal-guestd` live-image streaming (incl. `.xz` and Cloudbase `.qcow2`/`.vhdx`/`.vhd`/`.vmdk` conversion via `qemu-img`), and Layer 0 seed scripts (`deploy-ubuntu-cloud`, `deploy-esx`, `deploy-windows-cloudbase`, `deploy-flatcar`, `inspect-hardware`, `deprovision-wipe`).
  - `resilience-and-failure-modes.md` — Startup orphan recovery (`ReconcileOrphans`), `cleanup_pending` sweeper, `/readyz` & `/v1/admin/drain` graceful drain, `flash_lock`, `blobstore` LRU/free-space/SSRF guards, and SOL `SHOAL_NACK` retransmit.
  - `app-observability.md` — Pure-Go W3C distributed tracer + in-memory job trace ring (`GET /v1/agent/jobs/{id}/trace`) + OTLP/HTTP exporter (`internal/common/observability`) and Prometheus `/metrics` (`internal/api/metrics.go`).
  - `firmware-and-config.md` — Imperative OOB Redfish (`SimpleUpdate`, `redfish.push-firmware`, `wait-task`, `rotate-password`, `Bios/Settings`), cached `/v1/devices/{id}/{firmware,bios,storage,network,bmc}`, and in-band `shoal-guestd` (`guest.exec -firmware-flash`, OCI hardware action containers, `flash_lock`) flows.
  - `storage-and-secrets.md` — External-first `secrets.Backend` (`vault` / `exec` / AES-256-GCM `encrypted_file` + `shoal secrets rekey` + `cached`), `redfish.rotate-password`, SQLite operational stores (`shoal.db` / `telemetry.db`), indexed retention pruning, and `shoal db backup`. Secrets stay outside SQLite.
  - `mcp-interface.md` — Pure-Go Streamable HTTP `POST /mcp` (28 curated tools including `whoami`, `doctor_check`, `bmc_rotate`, `redfish_push_firmware`, multimodal `console_screenshot`, `secure_boot`, `attest_verify`, `sanitize`, `cc_manage`, `db_backup`, `job_list` & `audit_query` + 12 on-demand resources including `shoal://openapi.json`, `vendors/{id}`, `trust-bundles`, `sanitization`, `attest/receipts`, `devices/{id}/inventory/{kind}` & `security/rotations/{id}`) and `shoal mcp` stdio bridge.
  - `deterministic-kernel-ai-removal.md` — Clean cutover removing local AI/OCR/few-shot/reconcile packages, prompts, and `discover confirm`; upgrades screenshots to blob-backed captures with native MCP `image` blocks and strictly deterministic discovery.
  - `vendor-behavior-as-data.md` — Declarative `vendor_profile.v1.json` 3-layer overlay (`Layer 2 local $SHOAL_VENDORS_DIR > Layer 1 bundles > Layer 0 builtins`) replacing hardcoded Dell/HPE/Supermicro Go branches for boot, SOL, screenshots, Secure Boot, CC BIOS attributes, and sanitization, with full CRUD API/CLI (`shoal vendor`) and MCP resource `shoal://vendors/{id}`.
  - `access-control-rbac-audit.md` — Scoped API keys (salted Argon2id), pure-Go OIDC/JWT Bearer verification (`RS/ES/EdDSA`), device-label-scoped RBAC with capability ceilings across HTTP & MCP, and dedicated append-only audit log in `shoal.db` with optional webhook/RFC 5424 syslog forwarding.
  - `testing-strategy-and-e2e.md` — 4-tier testing strategy (all Tiers 0–3 implemented: Tier 0 CI gates, Tier 1 vendor Redfish contract suite, Tier 2 GitHub `/dev/kvm` + `sushy-tools` + `vbmc` & switch VRF sandbox E2E, and Tier 3 9-layer cross-distro local/remote KVM lab (`apt` + `pacman`, incl. `switch-lab.yml` and `scale-stress.yml`) documented in `lab/LOCAL_SETUP.md`).
  - `scaling-and-sqlite-persistence.md` — Phases S1–S4 implemented (concurrent poller, persistent `VirtualISO` FDs, lock-free mount stats, multi-slot `RangeReader`, API-key verification cache, O(1) eventlog ring, clean-cutover SQLite `shoal.db` + `telemetry.db`/in-memory on switch, SQL cursor pagination, hot/cold jobs, async scripts, scale benchmarks, and `scale-stress.yml`).
  - `inband-http-transport.md` — Outbound-only HTTPS guest transport alongside primary Virtual Media + SOL (`sol` default, `dual` mode with seed-file bootstrap & transparent SOL fallback, `https` + BYO-iPXE), single-use `gtok` → job-scoped `gsess` isolation, pinned TLS `ca_sha256`, streaming blob GET/PUT, and untruncated RPC responses (`SHOAL_GUEST_RPC_MAX_BYTES`, default `16 MiB`).
  - `confidential-computing-and-security.md` — Signed Secure Boot + `dm-verity` `shoal-live` and server OS Secure Boot (`redfish.secure-boot`), pure-Go TPM 2.0 attestation & TCG Crypto Agile event-log replay (`attest.tpm`), NIST SP 800-88 Clear/Purge + durable Certificates of Sanitization (`guest.sanitize`, `redfish.sanitize`, `deprovision-sanitize-nist800-88`), offline HW Trust Bundles (`trust_bundle.v1.json`), AMD SEV-SNP / Intel TDX / PCIe TDISP / NVIDIA CC (`cc.configure`, `cc.probe`, `cc.attest`, `verify.confidential-compute`), and optional FIPS 204 ML-DSA-87/65 receipt signing (`shoal security keygen`; logs warning & attaches `receipt_signing_disabled` when unset).
  - `switch-deployment.md` — Multi-arch (`amd64`/`arm64`) open-source switch-as-a-service deployment (SONiC and generic Linux whitebox NOS), local/CI Linux VRF Switch Test Lab (`scripts/e2e-switch-setup.sh`, `lab/ansible/playbooks/switch-lab.yml`, `.github/workflows/switch-e2e.yml`), `internal/common/netvrf` Linux `SO_BINDTODEVICE` split listeners, `SHOAL_STORAGE_PROFILE=switch` flash-sparing defaults, pass-through-only HTTP Range `VirtualISO` streaming, `packaging/switch/{sonic,linux-whitebox}/`, and `scripts/install.sh --switch-profile`.
  - `bmc-pki-rotation-doctor-openapi.md` — Unified `ErrorEnvelope` + `writeAPIError`, exported sentinels & `redfish.HTTPError`, zero-dependency OpenAPI 3.1.0 generator (`GET /v1/openapi.json`, `shoal openapi export|validate`, committed `docs/openapi.json`), `shoal doctor` (`internal/doctor/`, `GET /v1/admin/doctor`, MCP `doctor_check`), BMC TLS cert primitives (`redfish.cert.*`, `SHOAL_CERT_SIGNER_CMD`, `CertificateConfig`), hardened two-phase password rotation, and bulk rotation engine with emergency breach mode (`shoal.db` v2 `rotation_runs`/`rotation_items`, shared `credential_ref` splitting, `POST /v1/security/rotations*`, `shoal rotate`, MCP `bmc_rotate`, `shoal://security/rotations/{id}`).
- **Roadmap:**
  - `implementation-roadmap.md` — Execution roadmap tracking Phases 1–6 and S1–S4 (Implemented).
  - `design-parity-and-hardening-plan.md` — Implemented phases H1–H5 plus D1, D2, and D4; D3 and D5 remain in the Deferred / Optional backlog.
