# Implementation Roadmap: Shoal Next-Phase Execution Plan

**Status:** Phases 1–6 and S1–S4 Complete (Implemented)  
**Related:** [design-parity-and-hardening-plan.md](./design-parity-and-hardening-plan.md), [deterministic-kernel-ai-removal.md](./deterministic-kernel-ai-removal.md), [vendor-behavior-as-data.md](./vendor-behavior-as-data.md), [access-control-rbac-audit.md](./access-control-rbac-audit.md), [inband-http-transport.md](./inband-http-transport.md), [confidential-computing-and-security.md](./confidential-computing-and-security.md), [switch-deployment.md](./switch-deployment.md), [scaling-and-sqlite-persistence.md](./scaling-and-sqlite-persistence.md)  
**Scope:** Single source of truth for execution order, cross-phase dependencies, PR breakdown, task checklists, and exit criteria across Phases 1–6 (Implemented) and Scaling & SQLite Persistence Phases S1–S4 (Implemented). Follow-up security hardening, bug fixes, and design-audit gap closure (Phases H1–H5) plus the deferred/optional backlog are tracked in [design-parity-and-hardening-plan.md](./design-parity-and-hardening-plan.md).

---

## 1. Dependency Graph & Sequencing Rationale

Each phase builds directly on the primitives and invariants delivered by the previous phase:

```text
Phase 1: Deterministic Kernel & Local AI Removal
   │  Removes internal/core/{ai,ocr,fewshot,reconcile}; upgrades screenshots to blobs + MCP image blocks.
   ▼
Phase 2: Vendor Behavior as Data (vendor_profile.v1.json)
   │  Replaces hardcoded Dell/HPE/Supermicro Go branches with Layer 0/1/2 JSON profiles.
   │  Provides declarative OEM paths for Secure Boot, TPM clear, CC BIOS attrs, and Drive Purge.
   ▼
Phase 3: Access Control, Scoped RBAC & Auditing
   │  Adds scoped API keys, pure-Go OIDC/JWT, device labels, capability ceilings, and audit JSONL.
   │  Provides verified principal attribution for Sanitization Certificates & Attestation Receipts.
   ▼
Phase 4: In-Band HTTPS Guest Transport (Alongside Primary SOL)
   │  Keeps Virtual Media + SOL primary; adds dual/https mode & streaming blob GET/PUT.
   │  Lifts 128 KiB / 80-col SOL limits for TPM event logs, SEV-SNP/TDX quotes, and SPDM bundles.
   ▼
Phase 5: Confidential Computing, Secure Boot, TPM 2.0 & NIST SP 800-88
   │  a) Signed Secure Boot + dm-verity shoal-live & server OS Secure Boot
   │  b) Pure-Go TPM 2.0 attestation & TCG event-log replay
   │  c) NIST SP 800-88 Clear/Purge + Certificates of Sanitization
   │  d) AMD SEV-SNP, Intel TDX, PCIe TDISP, NVIDIA CC + offline HW Trust Bundles
   ▼
Phase 6: Switch-as-a-Service Deployment (SONiC & Open-Source Linux Whitebox)
      Switch VRF test lab (local + CI), multi-arch (amd64/arm64), Linux VRF split listeners,
      flash-sparing profile, pass-through-only HTTP Range VirtualISO streaming, and SONiC/Linux whitebox packaging.
   │
   ▼  (Scaling & SQLite Persistence Track — Implemented, Strict Clean Cutover)
Phase S1: Runtime Hot-Path & Concurrency Fixes (Zero Added Deps)
   │  Concurrent poller, VirtualISO FD + lock-free stats + multi-slot RangeReader, API-key cache, O(1) eventlog ring.
   ▼
Phase S2: Clean-Cutover Embedded SQLite Persistence (modernc.org/sqlite, Pure-Go CGO_ENABLED=0)
   │  Dual-DB WAL (shoal.db + telemetry.db / :memory: on switch), JobStore interface, delete legacy JSON/JSONL stores.
   ▼
Phase S3: Native SQL Cursor Pagination, Hot/Cold Job Cache & Async Execution
   │  Keyset cursor pagination in SQL, bounded hot/cold Kernel.jobs LRU, async scripts & admission limits.
   ▼
Phase S4: Scale Benchmarks & CI/Lab Stress Verification
      2,000–5,000 device benchmarks, 100 concurrent VirtualISO readers, switch pass-through stress & backup/recovery tests.
```

### Progress Overview

| Phase | Design Doc | Status | Recommended PRs | Key Dependency |
|---|---|---|---|---|
| **1** | [deterministic-kernel-ai-removal.md](./deterministic-kernel-ai-removal.md) | Implemented | 1 PR | — |
| **2** | [vendor-behavior-as-data.md](./vendor-behavior-as-data.md) | Implemented | 2 PRs | Phase 1 |
| **3** | [access-control-rbac-audit.md](./access-control-rbac-audit.md) | Implemented | 2 PRs | Phase 2 |
| **4** | [inband-http-transport.md](./inband-http-transport.md) | Implemented | 2 PRs | Phase 3 |
| **5** | [confidential-computing-and-security.md](./confidential-computing-and-security.md) | Implemented | 4–5 PRs | Phases 2, 3, 4 |
| **6** | [switch-deployment.md](./switch-deployment.md) | Implemented | 3 PRs | Phase 4 |
| **S1** | [scaling-and-sqlite-persistence.md](./scaling-and-sqlite-persistence.md) | Implemented | 1–2 PRs | Phase 6 |
| **S2** | [scaling-and-sqlite-persistence.md](./scaling-and-sqlite-persistence.md) | Implemented | 2 PRs | Phase S1 |
| **S3** | [scaling-and-sqlite-persistence.md](./scaling-and-sqlite-persistence.md) | Implemented | 1–2 PRs | Phase S2 |
| **S4** | [scaling-and-sqlite-persistence.md](./scaling-and-sqlite-persistence.md) | Implemented | 1 PR | Phase S3 |

---

## 2. Cross-Cutting Exit Criteria (Every Phase PR)

Before marking any phase task complete or merging its PR, verify:

1. **Minimal `go.mod` dependencies:** Phases 1–6 and S1 keep zero added dependencies (`golang.org/x/crypto` and `golang.org/x/sys` only; everything else uses Go stdlib). Phase S2 deliberately allowlists pure-Go `modernc.org/sqlite` (preserving `CGO_ENABLED=0`) and its exact transitive tree in `scripts/repoaudit/main.go`.
2. **Full-surface parity:** Every new or changed capability ships simultaneously across:
   - HTTP JSON API (`/v1/*` in `internal/api/`)
   - CLI (`internal/cli/`, `printUsage`, `-json`, deterministic exit codes)
   - `shoal guide` (`internal/primitives/guide.go`) and `primitives.Catalog()` (`internal/primitives/spec.go`)
   - MCP (`POST /mcp` in `internal/api/mcp_tools.go` and `shoal mcp`)
   - Docs (`docs/api.md`, `docs/primitives-kernel.md`, `README.md` `SHOAL_*` table, `AGENTS.md`)
3. **Full CRUD completeness:** Every managed entity exposes create, read/get, list, update, delete/remove (plus validate/filter/match where applicable).
4. **Test coverage & local KVM lab scenarios:**
   - Ship automated unit, contract, HTTP API, CLI, and MCP tests covering happy paths, validation/error paths, and security boundaries (passing `-race` and Windows CI hygiene).
   - Add or extend a reproducible scenario in `lab/ansible/playbooks/` (`smoke-test.yml` or a dedicated phase scenario playbook) and verify it live via `rebuild-shoal.yml` + `smoke-test.yml` (and any new playbook) before merging.
5. **Hard invariants preserved:**
   - Single `CGO_ENABLED=0` cross-platform binary; Linux-only syscalls (`/dev/tpmrm0`, `/dev/sev`, `/dev/tdx_guest`, `SO_BINDTODEVICE`) isolated behind `//go:build linux` / `//go:build !linux`.
   - No comments in `.go` files beyond `// SPDX-License-Identifier: AGPL-3.0-or-later` and standard Go compiler directives.
   - Optional Ed25519 receipt signing (`SHOAL_RECEIPT_SIGNING_KEY_FILE`) logs a startup warning and emits `"warnings": ["receipt_signing_disabled: ..."]` on every unsigned receipt/certificate and audit/event entry when unset.
   - Under `SHOAL_STORAGE_PROFILE=switch`, HTTP Range pass-through `VirtualISO` streaming is the **only** OS/ISO delivery mode (0 bytes cached on switch flash).
6. **Standard verification suite:**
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

### Phase 1 — Deterministic Kernel & Local AI Removal
**Design:** [deterministic-kernel-ai-removal.md](./deterministic-kernel-ai-removal.md)  
**Recommended PR:** `feat(kernel): remove local AI/OCR layer and expose native MCP screenshot images`

- [x] Delete `internal/core/ai/`, `internal/core/ocr/`, `internal/core/fewshot/`, `internal/core/reconcile/` and their tests.
- [x] Delete `prompts/failure_screen_ocr.v1.md`, `prompts/reconcile_asset.v1.md`, `prompts/fewshot/*.jsonl`, `prompts/schemas/failure_screen_ocr.v1.json`, `prompts/schemas/normalization_result.v1.json`.
- [x] Remove `SHOAL_AI_PROVIDER`, `SHOAL_AI_MODEL`, `SHOAL_AI_VISION_MODEL`, `SHOAL_OLLAMA_URL`, `SHOAL_CLOUD_AI_BASE_URL`, `SHOAL_CLOUD_AI_API_KEY`, `SHOAL_FEWSHOT_DIR` from `internal/common/config/config.go`, `packaging/systemd/shoal.env.example`, and `README.md`.
- [x] Remove `kvmOCRVerifier` (`SchemeOOBKVM`) from `internal/primitives/verifiers.go` and `-ocr` flags / `OCR` field from `internal/primitives/console_guest.go`.
- [x] Replace `internal/observe/ocr.go` / `shoal observe ocr` with deterministic `CaptureScreenshot` / `shoal observe screenshot` (`?inline=true` / `-inline`).
- [x] Expose MCP `console_screenshot` returning both structured JSON metadata and native MCP `image` content blocks (`internal/api/mcp_tools.go`).
- [x] Strip `photo` ingest kind, `Reconciler`, `FewShot`, and `discover confirm` from `internal/discover/`, `internal/api/`, `internal/cli/`, and `internal/observe/poll/poller.go`; return structured missing-field validation errors.
- [x] Update `guide.go`, `spec.go`, `docs/api.md`, `docs/primitives-kernel.md`, `internal/cli/cli.go` `printUsage`, and clean up affected tests.
- [x] **Local Lab Scenario:** Add live Phase 1 API/MCP verification (`console_screenshot` in MCP `tools/list`, `/v1/discover/confirm` `404`, incomplete `/v1/discover/ingest` `422` + secret redaction, `shoal guide -online`) to `lab/ansible/playbooks/smoke-test.yml` and pass `rebuild-shoal.yml` + `smoke-test.yml`.
- [x] **Exit Gate:** `grep -rn "internal/core/ai\|internal/core/ocr\|internal/core/fewshot\|internal/core/reconcile" cmd/ internal/ scripts/` returns zero matches; full verification suite passes.

---

### Phase 2 — Vendor Behavior as Data (`vendor_profile.v1.json`)
**Design:** [vendor-behavior-as-data.md](./vendor-behavior-as-data.md)

**PR 2A — Schema, 3-Layer Registry & Redfish Interpreter**
- [x] Add `prompts/schemas/vendor_profile.v1.json` and `internal/common/redfish/profiles/` (validator, RE2 checks, template interpolation, Layer 2 > Layer 1 > Layer 0 registry, deterministic matcher).
- [x] Author Layer 0 embedded builtins: `dell-idrac`, `hpe-ilo`, `supermicro`, `openbmc`, `generic-redfish`.
- [x] Refactor `internal/common/redfish/{screenshot.go,sol.go,sol_ssh.go,client.go}` to execute profiles and remove hardcoded `switch vendor` OEM branches.
- [x] Verify existing `internal/common/redfish/vendor_contract_test.go` and `internal/primitives/vendor_contract_test.go` pass unchanged against Layer 0 JSON profiles.

**PR 2B — Bundle Integration, CRUD API/CLI/MCP & Docs**
- [x] Extend `internal/primitives/bundle/store.go` to support `ManifestEntry.Kind = "vendor_profile"` and hot-reload overlay into `profiles.Registry`.
- [x] Add `SHOAL_VENDORS_DIR` in `internal/common/config/config.go`.
- [x] Expose REST CRUD + validate/match: `GET/POST /v1/agent/vendors`, `GET/PUT/DELETE /v1/agent/vendors/{id}`, `POST /v1/agent/vendors/validate`, `POST /v1/agent/vendors/match`.
- [x] Expose CLI `shoal vendor list | get | put | delete | validate | match`.
- [x] Add MCP resource `shoal://vendors/{id}` and surface `matched_vendor_profile` on `job.start`.
- [x] Update `guide.go`, `spec.go`, `docs/api.md`, `docs/primitives-kernel.md`, `docs/bmc-compatibility.md`, `README.md`.
- [x] **Local Lab Scenario:** Add lab scenario testing Layer 2 custom vendor profile CRUD, `shoal vendor match`, and live hot-override behavior against `sushy-tools` without rebuilding Go.
- [x] **Exit Gate:** Adding a new vendor profile JSON in Layer 2 or a `.tar.gz` bundle overrides behavior with zero Go edits; full verification suite passes.

---

### Phase 3 — Access Control, Scoped RBAC & Auditing
**Design:** [access-control-rbac-audit.md](./access-control-rbac-audit.md)

**PR 3A — Device Labels, Auth Package & Audit Log Store**
- [x] Add `Labels map[string]string` to `DeviceIdentity` (`internal/common/models/models.go`) and label CRUD/filtering (`?label=k=v`) on `/v1/devices`.
- [x] Build `internal/common/auth/` (salted Argon2id scoped API key store `shoal_ak_<id>_<secret>`, bootstrap `SHOAL_API_TOKEN` compatibility, `SHOAL_AUTH_REQUIRED`, pure-Go stdlib OIDC/JWKS verifier for RS/ES/EdDSA with rate-limited `kid` rotation refresh and `alg:none` rejection, claim mapping rules).
- [x] Build built-in roles (`viewer`, `operator`, `provisioner`, `security-officer`, `auditor`, `admin`), custom roles (`auth/roles.json`), `device_selector`, and capability ceiling evaluator.
- [x] Build `internal/common/audit/` (segmented append-only JSONL separate from `eventlog`, `SHOAL_AUDIT_RETENTION_DAYS`, redaction, optional `SHOAL_AUDIT_WEBHOOK_URL` and RFC 5424 `SHOAL_AUDIT_SYSLOG_ADDR` forwarders).

**PR 3B — Kernel/MCP Enforcement, CRUD Surface & Docs**
- [x] Wire `auth.Principal` middleware into `internal/api/server.go`, isolate `/iso/*`, `/v1/boot/*`, `/v1/guest/*`, `/healthz`, `/readyz`, and `/metrics` (`SHOAL_METRICS_PUBLIC`).
- [x] Enforce `device_selector` and capability ceilings (`allow_disruptive`, `allow_destructive`, `allow_credential_mutation`, `allow_sanitize`, `allow_trust_write`) inside `primitives.Kernel` and filter MCP `device_list`.
- [x] Expose REST CRUD: `/v1/auth/whoami`, `/v1/auth/keys*` (+ `/revoke`), `/v1/auth/roles*`, `/v1/auth/oidc-mappings*`, `GET /v1/audit`.
- [x] Expose CLI `shoal auth whoami | key ... | role ... | oidc-mapping ...`, `shoal audit query`, and MCP `whoami`.
- [x] Update `guide.go`, `spec.go`, `docs/api.md`, `docs/primitives-kernel.md`, `README.md`.
- [x] **Local Lab Scenario:** Add lab scenario testing scoped API keys (`viewer` denied `403` on disruptive/destructive jobs, device-label-scoped `provisioner` allowed on `shoal-uefi-1` and denied on out-of-scope nodes) and `shoal audit query` verification.
- [x] **Exit Gate:** Tests cover RS256/ES256/EdDSA JWTs + key rotation, `alg:none` rejection, expired/revoked keys, cross-scope `403` denials, audit log redaction, and full verification suite.

---

### Phase 4 — In-Band HTTPS Guest Transport (Primary SOL)
**Design:** [inband-http-transport.md](./inband-http-transport.md)

**PR 4A — `GuestTransport` Abstraction & Outbound Guest/Boot Endpoints**
- [x] Define `GuestTransport` (`sol` | `https` | `dual`) in `internal/agent/` and `internal/primitives/` reusing identical `GuestHello`, `GuestRPCRequest`, `GuestRPCResponse` structs.
- [x] Implement single-use `gtok_...` (TTL 15m) → in-memory `gsess_...` session exchange bound to `(job_id, device_id)`, pinned `ca_sha256` TLS verification, and automatic revocation on job end/expiry.
- [x] Implement `/v1/guest/ready`, `/v1/guest/poll` (30s long-poll), `/v1/guest/rpc/{id}/result` (`SHOAL_GUEST_RPC_MAX_BYTES`, default `16 MiB`), `GET /v1/guest/blobs/{blob_id}`, and `PUT /v1/guest/blobs/{upload_id}`.
- [x] Implement BYO-iPXE endpoints: `GET /v1/boot/ipxe?mac=...&uuid=...`, `/v1/boot/kernel`, `/v1/boot/initrd` (no DHCP/TFTP server in Shoal).

**PR 4B — `dual` Mode, `shoal-live` Seed Bootstrap & Surface Parity**
- [x] Update `live-image/build.sh` to read `/mnt/cdrom/shoal/guestd.json` (never `/proc/cmdline`), bring up transit NICs when configured (`dhcp` or static/VLAN), and run HTTPS alongside active SOL.
- [x] Add automatic bulk/evidence routing (`stream_image`, `put_file`, `get_file`, `tpm_attest`, `cc_attest`) over HTTPS with transparent fallback to SOL (`guest.transport_fallback` event) on disconnect.
- [x] Add `SHOAL_GUEST_TRANSPORT`, `SHOAL_GUEST_BASE_URL`, `SHOAL_GUEST_RPC_MAX_BYTES`, and `-transport` / `-boot-delivery` flags on `guest.boot-live`.
- [x] Update `guide.go`, `spec.go`, MCP `guest_boot_live`, `docs/api.md`, `docs/primitives-kernel.md`, `docs/live-image.md`, `README.md`.
- [x] **Local Lab Scenario:** Add lab scenario booting `shoal-uefi-1` in `dual` mode (VirtualISO seed `guestd.json` over transit NIC), streaming OS image over HTTPS, and verifying automatic SOL fallback on HTTPS disconnect.
- [x] **Exit Gate:** Tests verify single-use `gtok` burn, `gsess` isolation from `/v1/agent/*` & `/mcp`, `ca_sha256` pin mismatch rejection, 16 MiB upload, `dual` fallback on HTTPS drop, and full verification suite.

---

### Phase 5 — Confidential Computing, Secure Boot, TPM 2.0 & NIST SP 800-88
**Design:** [confidential-computing-and-security.md](./confidential-computing-and-security.md)

**PR 5A — Receipt Signing Helper & Native Secure Boot**
- [x] Implement pure-Go Ed25519 receipt signer (`SHOAL_RECEIPT_SIGNING_KEY_FILE`, `GET /v1/security/signing-key`) that logs a startup warning and attaches explicit `"warnings": ["receipt_signing_disabled: ..."]` whenever unset.
- [x] Upgrade `live-image/Dockerfile` and `build.sh` to Microsoft-signed `shim-signed` + `grub-efi-{amd64,arm64}-signed` + signed kernel + `dm-verity` rootfs Merkle tree + optional customer-PK UKI (`SHOAL_LIVE_SIGN_KEY` / `SHOAL_LIVE_SIGN_CERT`).
- [x] Add `redfish.secure-boot` (`status|enable|disable|reset-keys|enroll-key|delete-key`), `verify.inband` `secure_boot_state`, and `secure_boot` param in Layer 0 OS seeds (`deploy-ubuntu-cloud`, `deploy-flatcar`, `deploy-esx`, `deploy-windows-cloudbase`).

**PR 5B — Pure-Go TPM 2.0 Attestation**
- [x] Build `internal/agent/tpm/` (`//go:build linux` `/dev/tpmrm0` client + `!linux` stub): `ReadPublic`, `NV_Read` (EK cert chain), `CreatePrimary`/`Create` (AK), `Quote` (fresh 32-byte nonce), TCG binary event log reader, and `tpm_attest` RPC.
- [x] Build `internal/primitives/attest/` verifier (EK chain vs. HW Trust Bundle, `TPMS_ATTEST` signature/nonce/PCR check, TCG event-log replay, Attestation Policies CRUD, optional `SHOAL_ATTEST_VERIFIER_URL` / `SHOAL_ATTEST_VERIFIER_CMD`).
- [x] Add `attest.tpm`, policy CRUD (`/v1/attest/policies*`, `/v1/attest/receipts*`), and `require_attestation` script/secret-release gates.

**PR 5C — NIST SP 800-88 Sanitization & Certificates**
- [x] Add `hdparm`, `sg3-utils`, `mokutil`, `sbsigntool`, `cryptsetup-bin` to `live-image/Dockerfile`.
- [x] Implement `guest.sanitize` and `redfish.sanitize` (`clear` / `purge` for NVMe/SATA/SAS/Opal SED + `-include-platform` TPM/UEFI/BMC purge + mandatory status & random-sector verification).
- [x] Implement durable Certificates of Sanitization (`$SHOAL_DATA_DIR/sanitization/`, Appendix G fields, JSON + Markdown export, RBAC principal attribution, optional Ed25519 signature or unsigned warning) + Layer 0 seed `deprovision-sanitize-nist800-88`.

**PR 5D — Offline HW Trust Bundle & AMD SEV-SNP / Intel TDX / PCIe TDISP / NVIDIA CC**
- [x] Add `prompts/schemas/trust_bundle.v1.json`, Layer 0/1/2 immutable HW Trust Bundle overlay (`SHOAL_TRUST_BUNDLES_DIR`, CRUD + import/export/verify).
- [x] Add `tpm_tis`, `tpm_crb`, `dm_verity`, `ccp`, `sev-guest`, `tdx-guest` kernel modules to `live-image/build.sh` (keep heavy `nvtrust` / `nvidia-smi` tools as air-gapped OCI containers).
- [x] Implement `cc.configure` (Vendor Profile BIOS attrs), `cc.probe` (SEV-SNP, TDX, PCIe DOE/IDE/CMA-SPDM/ACS/IOMMU, NVIDIA CC/PPCIE/NVSwitch), `cc.attest`, and `verify.confidential-compute` emitting composite Confidential Compute Attestation Receipts.
- [x] Update `guide.go`, `spec.go`, MCP (`secure_boot`, `attest_verify`, `sanitize`, `cc_manage` + resources), `docs/api.md`, `docs/primitives-kernel.md`, `docs/live-image.md`, `README.md`.
- [x] **Local Lab Scenario:** Add lab scenarios on `shoal-secboot-1` (OVMF Secure Boot) + `swtpm` virtual TPM 2.0: Secure Boot + `dm-verity` `shoal-live` boot, `attest.tpm` against a local HW Trust Bundle, `deprovision-sanitize-nist800-88` (Certificate of Sanitization with unsigned-receipt warning and Ed25519 signed receipt), and `cc.probe`.
- [x] **Exit Gate:** OVMF Secure Boot KVM boot, `swtpm` attestation test in Tier 2 E2E, NIST 800-88 loop/emulated sanitize + cert verification, fixture-based SEV-SNP/TDX/TDISP/NVIDIA crypto tests, Windows `CGO_ENABLED=0` build, and full verification suite.

---

### Phase 6 — Switch-as-a-Service Deployment (SONiC & Open-Source Linux Whitebox)
**Design:** [switch-deployment.md](./switch-deployment.md)

**PR 6A — Switch Test Lab (Local & CI)**
- [x] Add `scripts/e2e-switch-setup.sh` creating isolated `shoal-switch` netns (`vrf-ctrl`, `mgmt`, `vrf-art`, `tcp_l3mdev_accept=0`), `64 MiB` loopback `ext4` flash, `128 MiB` `tmpfs`, and RFC 9110 Range + `ETag` artifact server with `oversize-flash-80m.raw`.
- [x] Add `test/e2e/switch_lab_test.go` (`//go:build e2e_switch && linux`) verifying VRF dial isolation, `SO_BINDTODEVICE` split-listener isolation, and zero-byte flash writes while streaming >64 MiB via HTTP Range.
- [x] Add `lab/ansible/roles/switch_lab/` and `lab/ansible/playbooks/switch-lab.yml` wiring `mgmt` to `sushy-tools`/`shoal-sol-mux`, `vrf-art` to `/srv/shoal-lab/isos`/SeaweedFS, and opt-in **SONiC `sonic-vs`** KVM VM (`-e lab_enable_sonic_vs=true`).
- [x] Add `.github/workflows/switch-e2e.yml` running the VRF switch sandbox + `e2e_switch` suite in CI and add `scripts/e2e-switch-setup.sh` to `shellcheck` in `.github/workflows/ci.yml`.

**PR 6B — VRF Split Listeners, Pass-Through VirtualISO & Switch Profile**
- [x] Build `internal/common/netvrf/` (`//go:build linux` `SO_BINDTODEVICE` + `!linux` stub) and wire `SHOAL_HTTP_VRF`, `SHOAL_ISO_HTTP_ADDR`, `SHOAL_ISO_HTTP_VRF`, `SHOAL_BMC_VRF`, `SHOAL_ARTIFACT_VRF`.
- [x] Implement HTTP Range pass-through `io.ReaderAt` in `internal/common/seediso/` and `internal/common/blobstore/` (bounded RAM buffer `SHOAL_PASSTHROUGH_BUFFER_MB`, `ETag`/`Content-Length` drift checks).
- [x] Implement `SHOAL_STORAGE_PROFILE=switch` (refuse local OS/ISO disk caching, default `SHOAL_TELEMETRY_STORE=memory`, `SHOAL_EPHEMERAL_DIR`, `SHOAL_MAX_CONCURRENT_POLLS=8`, `SHOAL_TRACE_RING_SIZE=50`).

**PR 6C — Multi-Arch CI, Open-Source Switch Packaging & Live Lab Verification**
- [x] Extend `.github/workflows/` to build `linux/amd64` and `linux/arm64` binaries, multi-arch GHCR container manifest, and `shoal-live` bundles.
- [x] Add `packaging/switch/sonic/` (Docker/systemd unit + `config_db.json` snippet).
- [x] Add `packaging/switch/linux-whitebox/` (`shoal-switch.service`, `shoal-switch.env.example`) and `scripts/install.sh --switch-profile`.
- [x] Update `guide.go`, `spec.go`, `docs/api.md`, `docs/primitives-kernel.md`, `README.md`.
- [x] **Local Lab Scenario:** Extend `switch-lab.yml` to run `shoal serve` under `SHOAL_STORAGE_PROFILE=switch` inside `shoal-switch` with pass-through HTTP Range `VirtualISO` streaming from `vrf-art` to boot `shoal-uefi-1` over `mgmt` with 0 bytes cached on flash.
- [x] **Exit Gate:** Tests verify pass-through range serving, `ETag` mismatch rejection, switch-mode local cache refusal (0 bytes written to flash), VRF listener wiring, `CGO_ENABLED=0` builds for `linux/amd64`, `linux/arm64`, `windows/amd64`, and full verification suite.

---

## 4. Scaling & SQLite Persistence Track (Phases S1–S4 Implemented)

### Phase S1 — Runtime Hot-Path & Concurrency Fixes (Zero Added Dependencies)
**Design:** [scaling-and-sqlite-persistence.md](./scaling-and-sqlite-persistence.md)

- [x] Fan out due targets in `Poller.Run` / `pollAll()` across bounded worker goroutines using `p.sem` (`SHOAL_MAX_CONCURRENT_POLLS`) with `inFlight` tracking, exponential backoff for unreachable BMCs, clean transport reuse/close, and bounded `seenSEL` cleaned on `RemoveTarget`.
- [x] Keep persistent read-only backing file descriptors in `seediso.VirtualISO` (closed on `Unregister`) instead of `os.OpenRoot` + `Open` + `Close` per 32 KB `Read()`.
- [x] Remove `Kernel.mu` from `onMountBytesRead`; maintain lock-free atomic counters on `mountTracker` folded into job snapshots on read or milestone persist.
- [x] Upgrade `blobstore.RangeReader` to a multi-slot block cache with per-block singleflight coalescing bounded by `SHOAL_PASSTHROUGH_BUFFER_MB`, and evict unpinned `passthroughRefs` in `ReleaseJob`.
- [x] Add short-TTL bounded LRU verified-digest cache in `auth.Store` (`(keyID, HMAC-SHA256(secret))` with a process-local MAC key), invalidated immediately on `UpdateKey`/`RevokeKey`/`DeleteKey`.
- [x] Convert `eventlog.MemoryStore` to an O(1) circular buffer `(head, count)` and partition `Wait()` notification channels by `jobID`, `deviceID`, and global scope.
- [x] Replace `cloneJob` JSON round-trip with direct Go struct deep-copy and stop `seedPollTargets` from scanning all historical jobs via `jobs.ListJobs("")`.
- [x] **Exit Gate:** `-race` tests covering concurrent polling, backoff, concurrent `VirtualISO` reads, `RangeReader` multi-offset coalescing, API-key cache invalidation, and scoped `events.wait`; zero new `go.mod` deps; full verification suite passes.

---

### Phase S2 — Clean-Cutover Embedded SQLite Persistence (`modernc.org/sqlite`)
**Design:** [scaling-and-sqlite-persistence.md](./scaling-and-sqlite-persistence.md)

**PR S2A — SQLite Core, Allowlist & Schema Migrations**
- [x] Allowlist `modernc.org/sqlite` (pure-Go, `CGO_ENABLED=0`) and its exact transitive modules in `scripts/repoaudit/main.go`; update `docs/design/storage-and-secrets.md` and `AGENTS.md`.
- [x] Build `internal/common/sqlite/` with WAL pragmas (`journal_mode=WAL`, `synchronous=NORMAL`, `foreign_keys=ON`, `busy_timeout=5000`, `auto_vacuum=INCREMENTAL`), split writer (`MaxOpenConns(1)`) + read-only reader pools (`?mode=ro`), portable `database/sql` SQL, cursor helpers, and `PRAGMA user_version` migrations.
- [x] Support dual-DB layout: `$SHOAL_DATA_DIR/shoal.db` (durable operational state) and `telemetry.db` (durable on `standard`, `file::memory:?cache=shared` on `SHOAL_STORAGE_PROFILE=switch`).

**PR S2B — Store Adapters, Legacy Store Deletion, Online Backup & Lab Verification**
- [x] Extract `JobStore` interface from `primitives.Kernel`.
- [x] Implement SQLite adapters for `directory`, `jobs` (`JobStore`), `eventlog`, `telemetry`, `audit`, `auth`, `attest`, and `sanitize` using the hybrid indexed-columns + `data_json` pattern (keeping `blobs/`, `oci-cache/`, `*.sol.raw`, `scripts/`, `knowledge/`, `vendors/`, `bundles/`, `trust-bundles/`, and `secrets/` as files/external).
- [x] **Clean cutover:** delete the 8 legacy JSON/JSONL file stores outright with zero importer, zero dual-backend flag, and zero legacy file fallback.
- [x] Replace manual JSONL rewrite pruning with indexed `DELETE` + `PRAGMA wal_checkpoint(TRUNCATE)` + `PRAGMA incremental_vacuum`.
- [x] Expose `shoal db backup` (`VACUUM INTO`) across API/CLI/`shoal guide`/docs.
- [x] Ensure LIFO `Close()` ordering before `t.TempDir()` cleanup for Windows CI hygiene.
- [x] **Local Lab Scenario:** Verify `shoal serve` + `switch-lab.yml` (`SHOAL_STORAGE_PROFILE=switch` with zero flash writes for telemetry), live `shoal db backup`, and restart recovery (`ReconcileOrphans`) in KVM lab.
- [x] **Exit Gate:** `CGO_ENABLED=0` builds pass for `linux/amd64`, `linux/arm64`, `darwin/arm64`, `windows/amd64`; `-race` concurrency, crash-recovery, and full verification suite pass.

---

### Phase S3 — Native SQL Cursor Pagination, Hot/Cold Job Cache & Async Execution
**Design:** [scaling-and-sqlite-persistence.md](./scaling-and-sqlite-persistence.md)

- [x] Add uniform keyset cursor pagination (`?limit=&cursor=` returning `next_cursor`) directly in SQL across `GET /v1/devices`, `GET /v1/agent/jobs`, `GET /v1/devices/{id}/jobs`, `GET /v1/audit`, `GET /v1/attest/receipts`, and `GET /v1/sanitization/certificates` (breaking old flat 200-item unpaginated caps cleanly) with CLI/MCP/`shoal guide`/`primitives.Catalog()`/`docs/api.md` parity.
- [x] Keep only lease-holding + bounded recent LRU terminal jobs hot in `Kernel.jobs`, loading older completed jobs on demand from SQLite `JobStore`.
- [x] Add `"async": true` (`202 Accepted` + `job_id`, tracked for graceful drain) on `POST /v1/agent/scripts/{id}/run` and optional `SHOAL_MAX_CONCURRENT_JOBS` / `SHOAL_MAX_CONCURRENT_BOOTS` admission limits.
- [x] Update `guide.go`, `spec.go`, `docs/api.md`, `docs/primitives-kernel.md`, `README.md`, and `AGENTS.md`.
- [x] **Local Lab Scenario:** Verify SQL paginated device/job listing, hot/cold job reads, and async script execution against live KVM lab via `rebuild-shoal.yml` + `smoke-test.yml`.
- [x] **Exit Gate:** Unit/API/CLI/MCP tests for cursor pagination, hot/cold job loading, async script drain, and full verification suite.

---

### Phase S4 — Scale Benchmarks & CI/Lab Stress Verification
**Design:** [scaling-and-sqlite-persistence.md](./scaling-and-sqlite-persistence.md)

- [x] Add Go benchmark and `-race` stress tests covering 2,000–5,000 devices, 100 concurrent `VirtualISO` readers, 50 concurrent `shoal_ak_*` API-key clients, 10,000 historical jobs, and multi-client switch pass-through Range streaming.
- [x] Add `lab/ansible/playbooks/scale-stress.yml` exercising concurrent mock-BMC polling, staggered boot/sanitize waves, live `shoal db backup`, retention pruning, and restart orphan recovery.
- [x] **Exit Gate:** Benchmarks meet target envelope without lock stalls or memory growth, `scale-stress.yml` passes, and full verification suite passes.

---

## 5. Roadmap Maintenance Convention

When a phase completes and merges:
1. Check off its task boxes in this document and update its row in **Progress Overview** (`Planned` → `Implemented`).
2. Update the phase design doc's `**Status:**` header from `Planned (Phase N ...)` to `Implemented`.
3. Move the design doc from **Planned (Phased Roadmap)** to **Implemented** in `AGENTS.md` and `README.md`.
