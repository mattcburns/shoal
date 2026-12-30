# Implementation Plan: Design Parity, Security Hardening & Gap Closure (Phases H1–H5)

**Status:** Phases H1–H5 and D1, D2, D4 Implemented (D3 & D5 Deferred)  
**Related:** [implementation-roadmap.md](./implementation-roadmap.md), [access-control-rbac-audit.md](./access-control-rbac-audit.md), [mcp-interface.md](./mcp-interface.md), [app-observability.md](./app-observability.md), [confidential-computing-and-security.md](./confidential-computing-and-security.md), [firmware-and-config.md](./firmware-and-config.md), [os-provisioning-recipes.md](./os-provisioning-recipes.md), [primitives-foundation-and-playbooks.md](./primitives-foundation-and-playbooks.md), [resilience-and-failure-modes.md](./resilience-and-failure-modes.md), [storage-and-secrets.md](./storage-and-secrets.md), [inband-http-transport.md](./inband-http-transport.md), [testing-strategy-and-e2e.md](./testing-strategy-and-e2e.md)  
**Scope:** Single source of truth for closing all concrete security/RBAC gaps (Priority 1), code & seed script bugs (Priority 2), and stubbed or incomplete sub-features (Priority 3) identified during the full 15-design-doc codebase audit at `master` (`2f4658f`), while keeping explicitly deferred/optional items tracked in Section 4 until decided.

---

## 1. Dependency Graph & Progress Overview

Each phase ships as small, self-contained PRs ordered from highest risk (RBAC/security and active bugs) to observability, confidential computing depth, and operational polish:

```text
Phase H1: Security, RBAC & MCP Scope Hardening (Priority 1)
   │  H1A: Kernel AuthorizeJob, viewer/auditor permission split, REST scope checks,
   │       pprof loopback guard, OTLP URL redaction, audit redact, LastUsedAt persistence
   │  H1B: MCP tool/resource RBAC & scope checks, allow_sanitize, cc_manage evidence,
   │       audit trace_id/device_id/job_id
   ▼
Phase H2: Core Kernel, Signal & Seed Script Bug Fixes (Priority 2)
   │  RedfishWaitTask JobState shadow, flash_lock chassis reset typo, 2nd-SIGTERM exit,
   │  secrets.Cached 401 invalidation, secrets rekey -json, Layer 0 seed script fixes
   ▼
Phase H3: Observability & Metrics Completion (Priority 3A)
   │  ~18 missing Prometheus metrics + HTTP labels, slog context enrichment,
   │  incoming W3C traceparent, root agent.job + 8 missing spans, Tier 2 trace dump
   ▼
Phase H4: Confidential Computing, Sanitization & Secure Boot Depth (Priority 3B)
   │  In-band cc.attest, deeper cc.probe & VerifyTDX (CRL/QE), cc.configure BIOS verify,
   │  redfish.sanitize TaskService poll + platform purge, guest.sanitize UEFI reset, UKI
   ▼
Phase H5: Resilience, Firmware, Switch & Kernel Polish (Priority 3C)
      ReconcileOrphans FlashTaskURI re-attach, cold PowerCycle fallback, BMC-only update
      gate, script Catalog validator + <id>@<version>, switch /v1/boot/* pass-through,
      SHOAL_ISO_DEBUG_DIR, EmbeddedEFICfg, free-space reserve, VirtualISO drain refcount,
      SOL reconnect, poller threshold events, guidance counters, firmware quirks, doc sync
```

### Progress Overview

| Phase | Priority | Status | Recommended PRs | Key Focus |
|---|---|---|---|---|
| **H1** | P1 (Security & RBAC) | Implemented | 2 PRs (`H1A`, `H1B`) | Kernel `AuthorizeJob`, `viewer`/`auditor` split, MCP & REST scope checks, trace URL redaction, audit context |
| **H2** | P2 (Bugs) | Implemented | 1–2 PRs | `RedfishWaitTask` `JobState`, `flash_lock` typo, 2nd-SIGTERM exit, `401` cache invalidation, Layer 0 seeds |
| **H3** | P3A (Observability) | Implemented | 1–2 PRs | Full Prometheus metrics + labels, `slog` trace enrichment, `traceparent`, missing spans, E2E trace artifacts |
| **H4** | P3B (CC & Sanitize) | Implemented | 2 PRs | In-band `cc.attest`, `cc.probe`/`VerifyTDX` depth, `cc.configure` verify, `sanitize` TaskService/platform purge, UKI |
| **H5** | P3C (Polish) | Implemented | 2–3 PRs | `FlashTaskURI` re-attach, cold `PowerCycle`, script validator/pinning, switch `/v1/boot/*`, SOL reconnect, quirks, doc sync |

---

## 2. Cross-Cutting Exit Criteria (Every Phase PR)

Before merging any PR in Phases H1–H5:

1. **Full-surface parity:** Keep API (`/v1/*`), CLI (`internal/cli/` + `printUsage`, `-json`), `shoal guide` (`internal/primitives/guide.go`), `primitives.Catalog()` (`internal/primitives/spec.go`), MCP (`POST /mcp` + `shoal mcp`), and docs (`docs/api.md`, `docs/primitives-kernel.md`, `README.md`, `AGENTS.md`) aligned for any changed behavior, flag, or env var.
2. **Minimal `go.mod` dependencies:** Zero new third-party dependencies beyond existing `go.mod` (`golang.org/x/crypto`, `golang.org/x/sys`, and pure-Go `modernc.org/sqlite` allowlist).
3. **Code & Windows hygiene:**
   - Single `CGO_ENABLED=0` cross-platform binary; Linux-only syscalls isolated behind `//go:build linux` / `//go:build !linux`.
   - Zero prose comments or `//nolint` directives in `.go` files (only `// SPDX-License-Identifier: AGPL-3.0-or-later` and Go compiler directives).
   - LIFO `defer` closing SQLite/HTTP/file handles before `t.TempDir()` cleanup; no `:` in test fixture filenames.
4. **Tests & live KVM lab verification:**
   - Unit, contract, HTTP API, CLI, and MCP tests covering happy paths, error/validation paths, and security boundaries (`-race`).
   - Re-verify affected flows live on the KVM lab (`rebuild-shoal.yml` + `smoke-test.yml`, plus `os-provision-test.yml`, `switch-lab.yml`, or `scale-stress.yml` as applicable).
5. **Standard verification suite:**
   ```bash
   go run ./scripts/repoaudit
   golangci-lint fmt --diff
   golangci-lint run ./...
   go run golang.org/x/tools/cmd/deadcode@latest -test ./...
   govulncheck ./...
   go mod tidy -diff
   go vet ./...
   go test -shuffle=on -count=1 ./...
   CGO_ENABLED=1 go test -race -shuffle=on -count=1 ./...
   CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build ./...
   ```

---

## 3. Phase-by-Phase Task Checklists

### Phase H1 — Security, RBAC & MCP Scope Hardening (Priority 1)

**PR H1A — Kernel `AuthorizeJob`, Role Split, REST Scope Checks & Secret Hygiene**
- [x] Enforce `Kernel.AuthorizeJob(ctx, jobID)` (`internal/primitives/kernel.go:647`) across every active-job primitive that currently only calls `getActiveOrPausedJob(jobID)`: `RedfishMap`, `RedfishRequest`, `RedfishWaitTask`, `RedfishRotatePassword`, `ComposeISO`, `MediaInsert`, `MediaEject`, `GuestBootLive`, `CallGuestRPC`, `ConsoleScreenshot`, `Verify*`, `AttestTPM`, `CCConfigure`, `CCProbe`, `CCAttest`, and `VerifyConfidentialCompute` (`internal/primitives/kernel.go`, `console_guest.go`, `security.go`, `verifiers.go`).
- [x] Split read vs. write security permissions in `internal/common/auth/roles.go` and `internal/api/auth.go:132-148`:
  - Grant `viewer` read-only access to trust bundles, attestation receipts, and sanitization certificates (fixes unexpected `403`).
  - Remove mutating `POST` security permissions (`attest/tpm`, `cc/probe`, `cc/attest`, `guest|redfish/sanitize`) from read-only `auditor`, and verify `MaxCapabilities` inside `AttestTPM`, `CCProbe`, and `CCAttest`.
- [x] Enforce `device_selector` filtering/authorization on `handleCreateDevice` (`internal/api/directory.go:142-182`, checking `p.MatchesDevice(req.Labels)`), `GET /v1/sanitization/certificates[/{id}]`, `GET /v1/attest/receipts[/{id}]`, and `/v1/events/{since,wait}`.
- [x] Enforce loopback-only access on `/debug/pprof/*` (`internal/api/auth.go:95-99`) when auth is disabled (anonymous local dev mode).
- [x] Sanitize URL query strings/userinfo on `shoal.blob_source` span attributes (`internal/primitives/kernel.go:1721`) and add URL value redaction helper so presigned URLs (e.g. `?X-Amz-Signature=...`) never land in OTLP spans or `GET /v1/agent/jobs/{id}/trace`.
- [x] Replace local `secretValueRe` in `internal/common/audit/store.go:19-23` with `internal/common/redact`.
- [x] Persist `APIKeyRecord.LastUsedAt` (`internal/common/auth/store.go:456-458`) to SQLite using throttled/periodic updates to avoid hot-path write contention.

**PR H1B — MCP Authorization, Tool Schema Parity & Audit Context**
- [x] Enforce `AuthorizeJob` and `device_selector`/RBAC filtering in MCP tools (`internal/api/mcp_tools.go`): `mcpJobStatus`, `mcpScriptList` (`match_job`), `mcpEventsWait`, `mcpAttestVerify` (`list_receipts`/`get_receipt`), and `mcpSanitize` (`list_certs`/`get_cert`).
- [x] Enforce RBAC permissions and device/job scope checks inside `handleMCPResourcesRead` / `readMCPResource` (`internal/api/mcp.go:342-498`) across all 9 resource templates (especially `shoal://jobs/{id}/trace`, `shoal://sanitization/{id}`, and `shoal://attest/receipts/{id}`).
- [x] Add `allow_sanitize` to MCP `job_start` input schema and handler (`internal/api/mcp_tools.go:118-131, 727-751`).
- [x] Decode and forward `evidence` in MCP `cc_manage` (`internal/api/mcp_tools.go:360, 1284-1317`) to `CCAttest`.
- [x] Populate `audit.Record.TraceID` in `Server.recordAudit` (`internal/api/auth.go:236-254`) and `Kernel.emitSecurityAudit` (`internal/primitives/security.go:925-950`), and pass `device_id` and `job_id` in `handleMCPToolsCall` (`internal/api/mcp.go:296`).
- [x] **Tests & Lab:** Add cross-scope `403` tests for mid-job HTTP/MCP primitives and resources, `viewer`/`auditor` matrix tests, presigned-URL span redaction test, `LastUsedAt` restart persistence test, and extend `lab/ansible/playbooks/smoke-test.yml` Layer 6.
- [x] **Exit Gate:** Full verification suite passes with `-race`, zero unauthenticated/cross-scope bypasses across HTTP and MCP, and `smoke-test.yml` passes live.

---

### Phase H2 — Core Kernel, Signal & Seed Script Bug Fixes (Priority 2)

- [x] Fix `RedfishWaitTask` inner-scope variable shadowing (`state, _ := m["JobState"].(string)`) at `internal/primitives/kernel.go:1349-1354` so Dell `JID_*` jobs resolve terminal states cleanly (add vendor contract test).
- [x] Fix stray space in `flash_lock` chassis reset policy (`"/actions/ chassis.reset"` → `"/actions/chassis.reset"`) at `internal/primitives/kernel.go:1291` (add unit test).
- [x] Fix second `SIGTERM`/`SIGINT` handling during graceful drain (`internal/cli/cli.go:299`): call `stop()` immediately after receiving the first signal so a second signal terminates immediately during `drainAndShutdown()` (add signal/drain test).
- [x] Wire `(*secrets.Cached).Invalidate(ref)` (`internal/common/secrets/cached.go:68`) on Redfish `401` auth failures before retry so rotated credentials refresh immediately (add unit test).
- [x] Add `-json` output flag to `shoal secrets rekey` (`internal/cli/secrets_cmd.go`) for CLI parity.
- [x] Fix Layer 0 seed scripts (`internal/primitives/script/seeds/`):
  - `deploy-esx/script.json`: overlay `/efi/boot/boot.cfg` and `/boot.cfg` using `boot_cfg_text` / `ks=cdrom:/KS.CFG` instead of leaving `boot_cfg_text` unused.
  - `deploy-windows-cloudbase/script.json`: write OpenStack Cloudbase-Init layout (`/openstack/latest/{meta_data.json,network_data.json,user_data}`) and verify `partlabel_exists:config-2` + `json_valid` on `meta_data.json`.
  - `deploy-flatcar/script.json`: run `sgdisk -e` before mounting/writing OEM and touch `flatcar/first_boot` on `PARTLABEL=EFI-SYSTEM`.
  - `deprovision-wipe/script.json`: add `"when": "{{param.power_off}}"` guard on the `power-off` step.
- [x] **Tests & Lab:** Validate all seed packs via `script.Validate(...)`, add regression tests for each bug fix, and run `rebuild-shoal.yml` + `os-provision-test.yml` + `smoke-test.yml` live.
- [x] **Exit Gate:** Full verification suite passes with `-race`, and all 6 OS provisioning scenarios + 9 smoke layers pass live.

---

### Phase H3 — Observability & Metrics Completion (Priority 3A)

- [x] Complete `GET /metrics` (`internal/api/metrics.go`):
  - Restore `{method,route,status_class}` labels on `shoal_http_requests_total` (currently dropped at lines 91–92).
  - Add missing metrics designed in `app-observability.md`: `shoal_devices_by_state{state}`, `shoal_devices_maintenance_mode`, `shoal_devices_cleanup_pending`, `shoal_agent_jobs_total{outcome}`, `shoal_script_runs_total{script,outcome}`, `shoal_script_duration_seconds{script,outcome}`, `shoal_virtual_isos_active`, `shoal_iso_bytes_served_total{kind}`, `shoal_iso_requests_total{kind,method,status_class}`, `shoal_blob_pulls_total{outcome}`, `shoal_oci_pulls_total{outcome}`, `shoal_redfish_requests_total{op,vendor,outcome}`, `shoal_redfish_request_duration_seconds{op,vendor}`, `shoal_sol_sessions_active{kind}`, `shoal_sol_reconnects_total`, `shoal_sol_nack_retransmits_total`, `go_memstats_heap_inuse_bytes`, `process_uptime_seconds`.
- [x] Wrap `newLoggerWithFormat` (`internal/cli/cli.go:792-815`) with a context-aware `slog.Handler` injecting `trace_id`, `span_id`, `job_id`, and `device_id` when present on `context.Context`.
- [x] Parse incoming W3C `traceparent` headers in `internal/api/` into `StartJobInput` / `AgentJob.TraceID` (`internal/primitives/kernel.go:810`).
- [x] Emit a root `agent.job` span for `AgentJob.RootSpanID` and add child spans for `redfish.request`, `redfish.map`, `redfish.wait-task`, `redfish.rotate-password`, `console.expect`, `verify.redfish`, `verify.inband`, and `verify.boot-evidence`.
- [x] In Tier 2 failure artifact collection (`test/e2e/kvm_e2e_test.go:190`), fetch `GET /v1/agent/jobs/{id}/trace` from the in-memory ring and persist it under the artifact directory before shutdown.
- [x] **Tests & Lab:** Unit/API tests validating Prometheus metric names/labels, `traceparent` propagation, root+child span continuity, and `slog` JSON field injection; confirm OTel traces and `/metrics` scrape cleanly in live lab.
- [x] **Exit Gate:** Full verification suite passes with `-race`, and `/metrics` + job trace ring expose all designed signals.

---

### Phase H4 — Confidential Computing, Sanitization & Secure Boot Depth (Priority 3B)

- [x] Implement in-band `cc_attest` evidence collection in `internal/agent/guestd.go:524-525` (`/dev/sev-guest`, `/dev/tdx_guest`, PCIe DOE/CMA-SPDM, and optional cached air-gapped `nvtrust` OCI container invocation), and update `Kernel.CCAttest` (`internal/primitives/security.go:689-691`) & `VerifyConfidentialCompute` (`security.go:753-813`) to collect in-band when caller-supplied evidence is omitted.
- [x] Expand `internal/agent/cc/probe_linux.go` to collect `/dev/sev` ioctl platform status (API version, TCB, ASID, RMP), TDX module version / TME-MK / SEAMRR, and NVIDIA PPCIE / GPU IDE link state.
- [x] Expand `VerifyTDX` (`internal/primitives/cc/verifier.go:137-194`) to verify Intel PCK CRLs and QE Identity JSON from the active HW Trust Bundle.
- [x] Update `cc.configure` (`internal/primitives/security.go:629-636`) to optionally wait for reboot and re-read active `/Bios` attributes to confirm settings took effect.
- [x] Complete `redfish.sanitize` (`internal/primitives/security.go:529-560`): poll `202 Accepted` `TaskURI` to completion before recording media verification, and execute Redfish `ClearTPM` / UEFI Secure Boot reset when `include_platform=true`.
- [x] Complete `guest.sanitize` UEFI NVRAM reset coordination (`internal/agent/sanitize_linux.go:349-364`) and add an optional `redfish.sanitize` fallback/supplementary step in `internal/primitives/script/seeds/deprovision-sanitize-nist800-88/script.json`.
- [x] Upgrade optional customer-PK build path in `live-image/build.sh:421-432` to assemble a true signed Unified Kernel Image (UKI) via `ukify`/`objcopy` + `sbsign` when `SHOAL_LIVE_SIGN_KEY` and `SHOAL_LIVE_SIGN_CERT` are set.
- [x] **Tests & Lab:** Fixture tests for SEV-SNP/TDX/TDISP/PCK CRL/QE Identity, `redfish.sanitize` `202` task polling & platform purge contract tests, `cc.configure` reboot-confirm tests, and live `smoke-test.yml` Layer 8 + `os-provision-test.yml` Secure Boot / measured-boot verification.
- [x] **Exit Gate:** Full verification suite passes with `-race`, `CGO_ENABLED=0` cross-builds pass, and live lab Layer 8 + `ubuntu_secboot_*` pass.

---

### Phase H5 — Resilience, Firmware, Switch & Kernel Polish (Priority 3C)

- [x] **Orphan flash task re-attachment:** Update `Kernel.ReconcileOrphans` (`internal/primitives/kernel.go:469-482`) to re-attach to persisted `FlashTaskURI` and poll Redfish `TaskService` to completion before releasing `flash_lock` and the lease (leaving host power untouched if the task is unreachable/in-progress).
- [x] **Cold `PowerCycle` fallback & BMC-only update gate:**
  - Add `ForceOff` → poll `Off` → 10s capacitor drain → `On` fallback in `internal/common/redfish/client.go:695-727` when `PowerCycle` is rejected or absent from `AllowableValues`.
  - Allow non-disruptive BMC-only updates (`Managers/*` and BMC-only `SimpleUpdate`) on `active` hosts without requiring `maintenance_mode` (`evaluateRedfishPolicy` in `internal/primitives/kernel.go:1306-1308`).
- [x] **Script runner & validator parity:**
  - Expose `redfish.rotate-password` in `script/validate.go`, `script/runner.go`, and `prompts/schemas/script.v1.json`.
  - Drive `script/validate.go` allowed-primitive checks from `primitives.Catalog()`, validate per-primitive required `with` fields, and flag `redfish.request` storage volume deletes as `allow_destructive`.
  - Support pinned `<id>@<version>` lookup in `script.Store.Get` (`internal/primitives/script/store.go:230-233`) and retain multiple versions in `bundle.Store.rebuildOverlayLocked` (`internal/primitives/bundle/store.go:639-705`).
- [x] **Switch BYO-iPXE upstream pass-through:** Allow `SHOAL_LIVE_IMAGE_DIR=http(s)://...` on switches so `/v1/boot/kernel` and `/v1/boot/initrd` (`internal/api/boot_handlers.go:59-64`) stream via HTTP Range pass-through without requiring local `os.Stat` in `internal/primitives/console_guest.go:986-996`.
- [x] **ISO, blobstore, drain & SOL polish:**
  - Wire `cfg.ISODebugDir` (`SHOAL_ISO_DEBUG_DIR`) into `Kernel`/`seediso` to dump generated VirtualISOs + sector maps and emit a `WARN` when jobs interpolate `{{secret:...}}`.
  - Add `BaseISOIndex.EmbeddedEFICfg` detection in `internal/common/seediso/overlay.go` (`blob.inspect-iso`).
  - Add a pre-download free-disk-space reserve check in `internal/common/blobstore/store.go`.
  - Track active `VirtualISO` HTTP `Range` stream refcounts in `VirtualISORegistry` (`internal/api/iso_server.go`) and include them in `drainAndShutdown()` (`internal/cli/cli.go:617-644`).
  - Add automatic SOL reconnect loops on transient disconnect during in-flight `ConsoleExpect` and `sendGuestRPCOnSession`.
- [x] **Poller, resting states & guidance:**
  - Emit critical thermal/PSU threshold-crossing events to `eventlog` in `poll.Poller.PollOnce` (`internal/observe/poll/poller.go:500-531`).
  - Transition `DeviceIdentity.LifecycleState` to `failed` on failed script runs (`internal/primitives/script/runner.go:159`).
  - Add `helped_count`, `outdated_count`, and `bmc_fw` version-range staleness checks in `internal/primitives/guidance/store.go`, and seed Layer 0 firmware quirks (`dell-idrac` `Bios/Settings` + `Jobs`, `hpe-ilo` `.fwpkg`, `supermicro` `SFT-OOB-LIC` `403`).
- [x] **Doc-vs-code drift cleanup:**
  - `storage-and-secrets.md`: `secrets/secrets.enc` → `secrets/<ref>.enc`.
  - `confidential-computing-and-security.md`: note SQLite `shoal.db` tables (`attest_policies`, `attest_receipts`, `sanitization_certs`) instead of legacy file paths.
  - `deterministic-kernel-ai-removal.md`: `shoal observe screenshot -device-id` / `-bmc-url`.
  - `access-control-rbac-audit.md`: §7 milestone 3 segmented JSONL → SQLite `audit_log`.
  - `inband-http-transport.md`: `active_transports` field name on `job.status` and document that healthy `dual` routes all RPCs over HTTPS with SOL standby.
  - `switch-deployment.md`: note `GOMEMLIMIT=448MiB` within `--memory 512m`.
- [x] **Tests & Lab:** Unit/contract/API tests for every item plus live `switch-lab.yml`, `smoke-test.yml`, `os-provision-test.yml`, and `scale-stress.yml` checks.
- [x] **Exit Gate:** Full verification suite passes with `-race`, all design docs match code cleanly, and all lab playbooks pass.

---

## 4. Explicitly Deferred / Optional Backlog (Decision Pending)

These items were explicitly marked **optional** or **future** inside the existing design docs. They are intentionally excluded from Phases H1–H5 so they can be decided independently without blocking parity/hardening work:

| # | Item | Source Design Doc | Decision Notes / Trade-offs |
|---|---|---|---|
| **D1** | `redfish.push-firmware` (`HttpPushUri` / `MultipartHttpPushUri` helper primitive) | [firmware-and-config.md](./firmware-and-config.md) §2.1 | **Implemented.** Streams cached blobs from disk/RAM via `io.Pipe` + `multipart.Writer` (or raw `HttpPushUri`), engages `flash_lock`, persists `FlashTaskURI`, and enforces BMC-only vs `allow_disruptive` gates across HTTP/CLI/script/MCP. |
| **D2** | Cached read-only endpoints `/v1/devices/{id}/{bios,storage,network,bmc}` | [firmware-and-config.md](./firmware-and-config.md) §2.4 | **Implemented.** `telemetry.db` migration v2 `telemetry_inventory_latest`, polled best-effort by `observe/poll`, exposed via HTTP, `shoal device <bios|storage|network|bmc|firmware>`, and MCP resource `shoal://devices/{id}/inventory/{kind}`. |
| **D3** | OCI Registry Push/Pull for bundles (`shoal bundle push` / `shoal bundle pull`) | [primitives-foundation-and-playbooks.md](./primitives-foundation-and-playbooks.md) | Currently bundles are `.tar.gz` archives managed via local/HTTP import/export/sync. Add OCI distribution if fleets standardize on registry-distributed packs. |
| **D4** | Unmodified Microsoft Windows Setup UDF 1.02 ISO overlay (`autounattend.xml` + `efisys_noprompt.bin`) | [os-provisioning-recipes.md](./os-provisioning-recipes.md) | **Implemented.** Pure-Go ECMA-167 / UDF 1.02 indexer and zero-copy root-append overlay with automatic El Torito `efisys_noprompt.bin` patching (`internal/common/seediso/udf.go`), plus Cloudbase Windows `.qcow2`/`.vhdx`/`.vhd`/`.vmdk`/`.xz` streaming and GPT/MBR `config-2` seeding. |
| **D5** | Optional external `SHOAL_DB_BACKEND=postgres` adapter | [scaling-and-sqlite-persistence.md](./scaling-and-sqlite-persistence.md) §4.2 | SQLite WAL (`shoal.db` + `telemetry.db`) covers single-site scaling through 5,000+ devices with zero external DB ops. Revisit only if multi-writer HA clustering is required. |
