# Shoal simplification review

This review is based on the current `mattcburns/shoal` tree at `master` (`e23b669`, merge of PR #35). It does not change code, packaging, or repository settings.

## Recorded decisions (2026-12-31)

These decisions are finalized and recorded together with a phased implementation plan below. **Phase 1 is implemented and verified (CI + live KVM lab). Phases 2–5 are implemented and verified in CI; live KVM lab playbooks still need the laptop lab.**

1. **Repo & scope:** Shoal stays on `mattcburns/shoal` as a single-site BMC lifecycle capability kernel. Fleet orchestration, rolling batches, desired-state hardware profiles, and embedded UI napkins remain unscheduled.
2. **Operator scripts & examples:** Remove operator scripts, the script runner, and all shipped seeds (`internal/primitives/script/`, API, CLI, MCP). Shoal exposes primitives only; examples belong in a separate Ansible repo. *(Note: in-daemon `{{secret:<ref>}}` interpolation already lives in `Kernel.BlobPut` / `media.compose-iso` and stays even without the script runner.)*
3. **Bulk rotation & single-device password rotation rollback (`[Phase 1 single-device: Done; bulk removal: Phase 2]`):** Remove the bulk rotation engine (`internal/primitives/rotation*.go`, `internal/api/rotation_handlers.go`, `internal/cli/rotate_cmd.go`, `rotation_runs`/`rotation_items` DB tables). Harden single-device `redfish.rotate-password` to:
   - `[Done]` Always allocate a new `credential_ref`, repoint the device to it, and leave the previous ref untouched (fixing current in-place overwrite when `new_credential_ref` is omitted).
   - `[Done]` Persist a `previous_credentials` metadata list (**last 3** rotations: `credential_ref`, `username`, `rotated_at` — never plaintext passwords) on `DeviceIdentity`, returned by `GET /v1/devices/{id}/credentials` and `shoal device credentials-get`.
   - `[Done]` Support rollback via pointer swap (`credential_ref` field on `PUT /v1/devices/{id}/credentials`) when the BMC still expects the old password, and BMC-side rollback (`from_credential_ref` on `redfish.rotate-password`) when the BMC already accepted the new password.
4. **Leased power/boot & removing direct CLI-to-BMC bypasses (`[Phase 1 leased primitives: Done; legacy removal: Phase 2]`):**
   - `[Done]` Promote `redfish.power` (currently only inside `internal/primitives/script/runner.go`) and `redfish.boot-override` to first-class leased kernel primitives honoring `flash_lock`, `maintenance_mode`, and `allow_disruptive`.
   - Remove unleased `POST /v1/devices/{id}/power` (`internal/api/power.go`) and direct-BMC `shoal observe power|screenshot` (`internal/cli/observe.go`). Route CLI inspection and mutation through `shoal serve`; keep `shoal discover probe` as the explicitly offline helper.
   - Screenshots (`console.screenshot`), status, sensors, SEL events, inventory, and on-demand poll remain available via `shoal serve`.
5. **Job/lease ergonomics (`[Done]`):**
   - `[Done]` Make `intent` optional on `job.start`.
   - `[Done]` Gate `job.complete` on `verify.bmc-hygiene` only when `LastMediaBootMutSeq > 0`, instead of blocking read-only, power, or rotation jobs.
   - `[Done]` Add CLI ephemeral one-shot leases (`-device <id>` transparently acquires, executes, and releases a lease when `-job` is omitted).
6. **Plan ledger:** Delete `PlanLedger` (`PUT .../plan`, `POST .../plan/checkpoint`, `POST .../plan/pause`, `shoal plan`); keep an optional single `POST /v1/jobs/{id}/pause` verb if manual approval holds are needed.
7. **Bundles & Guidance:** Delete both `bundle` (`internal/primitives/bundle/`) and `guidance` (`internal/primitives/guidance/`). Fold the 3 built-in hardware quirks (`dell-idrac-bios-jobs`, `hpe-ilo-fwpkg`, `supermicro-sft-oob-lic`) into `vendor_profile.v1.json` notes/quirks, and manage `$SHOAL_VENDORS_DIR` externally via Git/Ansible.
8. **Single-source-of-truth OpenAPI + explicit list + `guide`:**
   - Make `openAPIOperations()` (`internal/api/openapi_spec.go`, augmented with `Primitive` / `CLI` metadata) the single explicit manifest.
   - Auto-derive `GET /v1/primitives`, `shoal primitives list|describe`, and the explicit operation list in `shoal guide` / `GET /v1/guide` (plus optional OpenAPI schema inclusion/link), retiring hand-maintained `internal/primitives/spec.go` (~1,551 LOC).
   - Simplify `scripts/repoaudit/parity.go` and `AGENTS.md` to check registered HTTP routes against `openAPIOperations()`.
9. **API path cleanup & alias collapse:**
   - Flatten `/v1/agent/*` to `/v1/*` (`/v1/jobs`, `/v1/blobs`, `/v1/vendors`).
   - Collapse `/v1/devices/{id}/{firmware,bios,storage,network,bmc}` into `/v1/devices/{id}/inventory[/{kind}]`.
   - Drop `sanitize.run` / `sanitize.redfish` aliases in favor of canonical `guest.sanitize` / `redfish.sanitize`.
10. **MCP surface:** Keep 100% of remaining Shoal capabilities reachable via MCP using domain-grouped action tools (~18–22 tools) plus on-demand `shoal://` resources. Drop tools for deleted features (`script_list`, `script_run`, bulk `bmc_rotate`) and add tools for promoted primitives (`redfish_power`, `redfish_boot_override`, single-device `redfish_rotate_password`, `redfish_cert`).
11. **Attestation, Confidential Computing & Trust Material:**
    - Keep TPM 2.0 attestation, Confidential Computing (`cc.configure|probe|attest`, `verify.confidential-compute`), UEFI Secure Boot (`redfish.secure-boot`), and NIST SP 800-88 sanitization (`guest.sanitize`, `redfish.sanitize`, Certificates of Sanitization) in Shoal.
    - Replace the `.tar.gz` `trust-bundle` CRUD store (8 routes, 8 CLI verbs) and SQLite `attest/policies` CRUD store (5 routes, 5 CLI verbs) with a plain-file `$SHOAL_TRUST_DIR` directory (`tpm-cas/*.pem`, `secure-boot/*.pem`, `amd-sev/*.pem`, `intel-tdx/*.pem`, `nvidia-cc/*.pem`, `tdisp/*.pem`, `bmc-cas/*.pem`, `policies/*.json`, optional `tcb.json`) plus inline policy support on requests.
    - Unify attestation verification behind a `SHOAL_ATTEST_VERIFIER=builtin|http|exec` backend interface (modeled on `secrets.Backend`) covering both `attest.tpm` and `cc.attest`, so `builtin` works standalone with zero external services while Trustee/KBS, Intel Trust Authority, OPA, or Keylime bridges plug in over `http`/`exec`.
12. **BMC TLS verification & cert primitives (`[Done]`):**
    - `[Done]` Replace `SHOAL_REDFISH_TLS_MODE` (`off|insecure|custom_ca`) with default-on TLS verification using `SHOAL_REDFISH_CA_FILE` + `$SHOAL_TRUST_DIR/bmc-cas/*.pem` + system roots, plus a single `SHOAL_REDFISH_INSECURE=true` escape hatch.
    - `[Done]` Fix `InspectLiveTLS` (`internal/common/redfish/cert.go`) to dial with `InsecureSkipVerify: true` (via `tlsutil.InspectTLSConfig`) and run `leaf.Verify(...)` in Go so factory self-signed BMCs return full cert metadata (Subject, SANs, fingerprint, expiry, crypto info) alongside accurate `chain_valid`.
    - `[Done]` Default `verify_tls` to `true` on `redfish.cert.install` (symmetric with `verify_login` on password rotation).
    - `[Done]` Drop `SHOAL_CERT_SIGNER_CMD` / `SHOAL_CERT_SIGNER_TIMEOUT` / `auto_sign` (`internal/common/redfish/cert_signer.go`) — external callers sign CSRs between `redfish.cert.csr` and `redfish.cert.install`.
    - `[Done]` Collapse `SHOAL_BMC_TLS_PQC_MODE` into a single `SHOAL_TLS_PQC_MODE` and quiet PQC/classical-ECC warnings on standard TLS 1.3 BMCs unless `strict_pq`/`cnsa2` is enabled (keep true weakness warnings such as `<TLS 1.3`, `RSA < 2048`, `DSA`, `SHA-1`).
13. **Auth / RBAC / OIDC simplification:**
    - Keep static token, mTLS, scoped API keys, fixed built-in roles (`readonly`, `operator`, `admin`), per-job capability gates, and append-only audit log.
    - Remove dynamic custom-role CRUD (`/v1/auth/roles*`) and dynamic OIDC-mapping CRUD (`/v1/auth/oidc-mappings*`); keep OIDC config/mappings static if needed.
14. **OCI puller:** Remove `blob.pull-oci` (`internal/common/ocipull/`, `SHOAL_OCI_*`); stage images externally (`oras`/`skopeo`) into `blob.put` or `blob.fetch`.
15. **Internal modularity:** Split the 3,413-line `internal/primitives/kernel.go` into focused domain files (`jobs.go`, `redfish.go`, `media.go`, `blobs.go`, `verify.go`).

Shoal today is a single-site BMC lifecycle kernel: inventory, leases, Redfish, Virtual Media, SOL, guest RPC, firmware, sanitize, attestation, and receipts. Around that kernel it also stores operator scripts, per-job plan steps, Markdown guidance, content bundles, and several overlapping control paths. The first question is whether saved workflows and steps belong in Shoal, or in Terraform and Ansible.

## Direct answer: expose primitives only

**Remove operator scripts.** Shoal should expose the primitives: inventory, leases, power, boot, Virtual Media, SOL, firmware, sanitize, and the rest of the kernel API. Sequencing stays outside Shoal. OS image examples, inspect flows, and wipe flows can live in a separate Ansible repo that calls those primitives.

**Decision (2026-12-31):** Operator scripts are a no. Shoal exposes primitives only. Examples stay in a separate Ansible repo. This is a recorded decision only. No code change yet.

Shoal should keep persisting **jobs**. A job is a device lease plus live hardware handles: VirtualISO mounts, SOL sessions, `flash_lock`, capability gates, and a verification receipt. Those are kernel state. They are not a workflow engine.

A client disconnect must not lose the lease or the live boot. That is job state. It does not require a saved script runner.

Shoal does **not** need a saved-workflow system. Terraform is the wrong tool for boot, wipe, and firmware sequences. Ansible and a shell script can already call the Shoal API. What they cannot do is hold the BMC session, serve Range reads to Virtual Media, keep SOL framed between steps, or refuse a power-cycle mid-flash. That is the kernel.

The shipped seeds (`inspect-hardware`, wipe, sanitize, Ubuntu, Flatcar, ESX, Windows) all leave with the script runner. The lab playbook that currently runs `shoal script run` would call the primitives instead, from a separate Ansible repo if examples are kept.

## What Shoal currently saves

There is no `/v1/workflows` resource. The saved-workflow surface is split across jobs, plans, scripts, guidance, and bundles.

### Jobs

`POST /v1/agent/jobs` starts an exclusive lease. The job record lives in SQLite `shoal.db` (`jobs.data_json`) and includes device identity, BMC endpoint, capability flags, `flash_lock`, mounts, assertions, receipt, and the embedded plan. CLI: `shoal job start|status|list|trace|complete|cancel`. MCP: `job_start`, `job_status`, `job_list`, `job_complete`, `job_cancel`. Guide: the workflow section tells the operator to start a lease first.

A saved job is what lets a later caller inspect an in-flight or finished lease, resume interactive work on the same `job_id`, and recover after a daemon crash. On restart, `ReconcileOrphans` fails ordinary interrupted jobs and cleans Virtual Media. A job that is mid-flash keeps `flash_lock` and the lease. Scripts do **not** resume after a daemon restart.

### Plan steps

`PUT /v1/agent/jobs/{id}/plan`, `POST .../plan/checkpoint`, and `POST .../plan/pause` write a `PlanLedger` onto the job: task ids, titles, status, evidence, replan log, and an approval prompt. CLI: `shoal plan set|checkpoint|pause`. The script runner copies `script.steps[]` into this ledger and checkpoints each step. MCP has no plan tools; `job_status` returns the plan. Guide still tells agents to initialize the ledger by hand.

A one-shot primitive call does not require a plan. The ledger is a progress notebook. Pause is the one plan verb with real kernel effect: it parks the job in `awaiting_approval` without tearing down guest or media.

### Operator scripts

Scripts are the closest thing Shoal has to saved workflows. Each script is `script.json` plus optional `files/`, validated against `script.v1.json`. Layers: embedded seeds, imported bundles, local `$SHOAL_DATA_DIR/scripts/`.

API: schema, list, get, validate, save, delete, run. CLI: `shoal script schema|list|show|validate|save|run|delete`. MCP: `script_list`, `script_run`, resource `shoal://scripts/{id}`. Guide lists scripts and prefers `shoal script run` when a matching seed exists.

Shipped seeds: `inspect-hardware` (2 steps), `deprovision-wipe` (5), `deprovision-sanitize-nist800-88` (5), `deploy-esx` (9), `deploy-flatcar` (18), `deploy-ubuntu-cloud` (19), `deploy-windows-cloudbase` (19). The lab’s `os-provision-test.yml` drives those seeds through Ansible calling `shoal script run`.

Run requires a **saved id**. Validate can take a local file. There is no “run this unsaved document once” API. Sync run holds the HTTP request; `"async": true` returns `202` and continues in the daemon. Dry-run validates params without taking a lease.

### Guidance and bundles

Guidance is Markdown quirks and runbooks under `$SHOAL_DATA_DIR/knowledge/`, matched by hardware fingerprint at job start. Runbooks are notes for an agent, not an executable workflow. Bundles are `.tar.gz` packs of scripts, guidance, and vendor profiles, with list/export/import/sync. They exist to move that content between `shoal serve` instances.

### What a saved script can do that a one-shot run cannot

A one-shot sequence of `/v1/agent/jobs/{id}/...` calls can already power, boot, stream an image, sanitize, and complete a job. The daemon holds VirtualISO and SOL across those calls even if the client is Ansible.

A saved script adds:

- In-daemon sequencing after the client disconnects (`async` or a dropped sync request while `shoal serve` stays up).
- Automatic plan checkpoints and `on_error: pause` without media teardown.
- `{{secret.*}}` interpolation inside the daemon, so Kickstart/cloud-init secrets never enter the client.
- Catalog validation, capability declarations, and a hygiene-ending check before save/run.
- Named, versioned, fingerprint-ranked recipes, including the shipped OS seeds.
- Cross-platform execution with no host shell on the control plane.

A saved script does **not** add crash-resume, fleet batching, desired-state drift repair, or a Git history. Those remain outside Shoal.

## Terraform, Ansible, and a plain API script

| Concern | Shoal must own | External tool already does well |
|---|---|---|
| Device directory, labels, resting state, maintenance mode | Yes. Leases and safety gates key off this. | NetBox/Nautobot can be the inventory of record; Shoal still needs a local device record to talk to a BMC. |
| Exclusive lease, `flash_lock`, `maintenance_mode`, capability gates | Yes. These are hardware-safety invariants. | An orchestrator can request them. It must not reimplement them. |
| Power, boot override, Virtual Media, SOL, screenshots | Yes. Long-lived handles and vendor BMC quirks. | Ansible can *call* power. It should not open a second unleased Redfish session. |
| Firmware push, wait-task, password/cert rotation | Yes. Single-device password rotation: keep the old password and set a new one. `flash_lock` stays with firmware. | Terraform can declare “this BMC should be rotated”; Shoal still performs the mutation. Fleet rotation belongs outside Shoal. |
| Sanitize, attest, Secure Boot, CC, receipts | Yes. Durable certificates and hardware evidence. | Compliance systems can store copies. |
| Operator scripts and seed recipes | No. Decided 2026-12-31. Shoal exposes primitives only. | A separate Ansible repo holds examples and sequences those primitives. |
| Fleet fan-out, canaries, concurrency, circuit breakers | No. Bulk rotation is also out: callers can rotate one device at a time. | Ansible, Rundeck, or a small controller. The rolling-batch napkin should stay unscheduled. |
| Desired BIOS/BMC/storage profiles and drift apply | No. Cached inventory snapshots are enough. | Terraform/Ansible plus vendor profiles. The desired-state napkin should stay unscheduled. |
| Saving, versioning, and distributing custom workflows | No. Git already does this. | Ansible roles, Terraform modules, or a scripts directory in the operator’s repo. |
| Human approval, change windows, CMDB sync | No. | Existing ITSM and GitOps. |

Terraform fits Shoal as a **provider over devices, labels, and vendor profiles**. It does not fit as the place that waits on `media.first_byte_read`, `console.expect`, or a firmware task. Ansible fits as the **fleet orchestrator**, and examples belong in a separate Ansible repo rather than as Shoal scripts. A plain script calling `/v1/agent/*` is enough for one host.

The design doc argued against host-side bash scripts for three reasons: Windows/macOS/Linux, remote-code-execution on the control plane, and client disconnects. Those arguments favored an in-daemon runner. The decided shape drops that runner. Ansible or another client sequences the primitives. The kernel still keeps the lease, ISO, and SOL if the client dies mid-play. Automatic script pause goes away with the runner; however, in-daemon `{{secret:<ref>}}` interpolation already lives in `Kernel.BlobPut` / `media.compose-iso` and continues to work for Ansible/`curl` callers without exposing secrets to clients.

## Ranked simplification opportunities

Each item says what to cut or collapse, what would break, and whether it is safe before sharing the project.

### 1. Remove operator scripts; expose primitives only (high value, medium break)

**Decision (2026-12-31):** Operator scripts are a no. Shoal exposes primitives only. Examples stay in a separate Ansible repo. Recorded only; not implemented yet.

**Cut or collapse:** Remove the script store, runner, and all shipped seeds, including `inspect-hardware`, wipe, sanitize recipes, and the OS deploy seeds. Remove the matching API, CLI, guide, and MCP script surfaces. Put examples in a separate Ansible repo that calls the primitive API. Do not grow a replacement step language.

**Would break:** `shoal script *`, `/v1/agent/scripts`, MCP `script_list` and `script_run`, the lab `os-provision-test.yml` path that calls `shoal script run`, local script overrides, and bundle sync of scripts. Primitive sanitize, inspect, and boot calls remain.

**Safe before sharing:** Yes, if docs and the lab call primitives, and any examples live in the separate Ansible repo. Do not implement this until asked.

### 2. Delete the plan ledger (high value, low break)

**Decision (2026-12-31):** Delete `PlanLedger` completely (with an optional single `POST /v1/jobs/{id}/pause` verb if manual approval holds are needed). Recorded only; not implemented yet.

**Cut or collapse:** Remove `PUT .../plan`, `POST .../plan/checkpoint`, `POST .../plan/pause`, `shoal plan`, and the guide step requiring `plan set`. With scripts removed, the plan ledger is no longer a script checkpoint store.

**Would break:** Agents or docs that treat the ledger as the source of truth for “what this job is doing.”

**Safe before sharing:** Yes, once docs and guide are updated alongside removal.

### 3. Collapse unleased BMC control paths (high value, safety, medium break)

**Decision (2026-12-31):** Promote `redfish.power` and `redfish.boot-override` to leased kernel primitives, delete unleased `POST /v1/devices/{id}/power` and direct-BMC `shoal observe power|screenshot`, route CLI through `shoal serve`, and keep `shoal discover probe` as an explicitly offline helper. Recorded only; not implemented yet.

**Cut or collapse:** `POST /v1/devices/{id}/power` and `shoal observe power` talk Redfish Reset without taking a kernel lease and without checking `flash_lock`. `shoal observe power`, `shoal observe screenshot`, and `shoal discover probe` talk to the BMC from the CLI process, bypassing `shoal serve`, RBAC, and audit. Screenshots (`console.screenshot`), status, sensors, SEL events, inventory, and poll all remain available through `shoal serve`.

**Would break:** Scripts and docs that power a host with `shoal observe power` and BMC passwords on the CLI. Lab and quickstart flows that assume direct BMC flags.

**Safe before sharing:** Yes — promoting the leased primitives and adding CLI ephemeral `-device` leases replaces those workflows safely while enforcing `flash_lock` and `maintenance_mode`.

### 4. Freeze fleet orchestration napkins (high value, no break)

**Cut or collapse:** Do not implement rolling batches, desired-state hardware profiles, or an embedded operator UI before sharing. Leave the bulk rotation engine out. Keep the single-device password rotation primitive: store the old password and create a new one.

**Would break:** Nothing today. Those napkins are unscheduled.

**Safe before sharing:** Yes. Say so in the README or napkin index so the project does not look unfinished.

### 5. Collapse alias and duplicate CLI verbs (medium value, low break)

**Decision (2026-12-31):** Collapse `/v1/devices/{id}/{firmware,bios,storage,network,bmc}` into `/v1/devices/{id}/inventory[/{kind}]`, drop `sanitize.run` / `sanitize.redfish` aliases in favor of `guest.sanitize` / `redfish.sanitize`, and flatten `/v1/agent/*` to `/v1/*`. Recorded only; not implemented yet.

**Cut or collapse:** `sanitize.run` / `sanitize.redfish` alias `guest.sanitize` / `redfish.sanitize`. `shoal device firmware|bios|storage|network|bmc` overlaps `shoal observe` inventory reads. Catalog has 204 entries; aliases inflate guide, OpenAPI, and parity checks.

**Would break:** Callers of the alias names or `/v1/agent/*` prefixes.

**Safe before sharing:** Yes, as a clean pre-1.0 cutover with docs and lab playbooks updated together.

### 6. Delete bundles and guidance; keep vendor profiles as data (medium value, medium break)

**Decision (2026-12-31):** Delete both `bundle` and `guidance`. Fold the 3 built-in hardware quirks (`dell-idrac-bios-jobs`, `hpe-ilo-fwpkg`, `supermicro-sft-oob-lic`) into `vendor_profile.v1.json` notes/quirks, and manage `$SHOAL_VENDORS_DIR` externally via Git/Ansible. Recorded only; not implemented yet.

**Cut or collapse:** Four overlay systems share the same Layer 0/1/2 idea. Bundles are a second package manager beside Git. Guidance is a built-in wiki with `.feedback.json` sidecars. Vendor profiles should stay: they replaced hardcoded Dell/HPE/Supermicro branches.

**Would break:** Air-gapped sites that import a `.tar.gz` of scripts/runbooks via Shoal, and callers of `/v1/agent/bundles*` or `/v1/agent/guidance*`. Vendor profile CRUD stays.

**Safe before sharing:** Yes; Git/Ansible syncing `$SHOAL_VENDORS_DIR` replaces custom bundle distribution.

### 7. Single-source OpenAPI manifest & curated domain-grouped MCP (medium value, process)

**Decision (2026-12-31):** Make `openAPIOperations()` (`internal/api/openapi_spec.go`, with `Primitive` / `CLI` metadata) the single explicit manifest; auto-derive `GET /v1/primitives`, `shoal primitives list|describe`, and the `shoal guide` operation list from it; retire hand-maintained `internal/primitives/spec.go`; keep 100% of remaining capabilities reachable via MCP through domain-grouped tools (~18–22 tools) + `shoal://` resources. Recorded only; not implemented yet.

**Cut or collapse:** Eliminates the 4-way hand-maintained duplication across `spec.go`, `openapi_spec.go`, `guide.go`, and `mcp_tools.go`. Relaxes `scripts/repoaudit/parity.go` and `AGENTS.md` to verify registered HTTP routes against `openAPIOperations()`.

**Would break:** Callers expecting deleted primitive names or 1:1 tool-per-endpoint MCP names.

**Safe before sharing:** Yes; this keeps both the explicit capability list and exact OpenAPI schemas in sync from one source.

### 8. Clean stale docs before sharing (medium value, no product break)

**Cut or collapse:** `README.md` still cites `/v1/scripts*`; the live path is `/v1/agent/scripts`. `docs/api.md` still says 25 MCP tools and an older resource list; the server exposes 28 tools and 12 resource templates. `docs/design/mcp-interface.md` still describes a 25-tool surface. Guide workflow text still assumes plan-then-script.

**Would break:** Nothing in the binary.

**Safe before sharing:** Yes. This is the cheapest trust fix.

### 9. Leave optional transports in place, do not expand them (lower value)

**Cut or collapse:** HTTPS guest transport, `dual` mode, and BYO-iPXE are additive to Virtual Media + SOL. They earn their keep for large image streams. They also add `/v1/guest/*`, `/v1/boot/*`, and seed-script branches (`deploy-ubuntu-cloud` already has two `guest.boot-live` paths).

**Would break:** Sites that need line-rate streaming or BMCs with weak Virtual Media.

**Safe before sharing:** Keep the default SOL path obvious. Do not add more boot modes.

### 10. Drop bulk rotation; keep single-device password rotation, attestation, sanitize, and SQLite

**Decision (2026-12-31):** Leave the bulk rotation engine out. Keep the primitive that rotates one device password: store the old password just in case, and create a new one. This is a recorded decision only. No code change yet.

**Cut or collapse:** Bulk password and certificate rotation across a fleet. Keep single-device password rotation, attestation, sanitize, and SQLite. Dual `shoal.db` / `telemetry.db` and the switch storage profile are deployment shapes, not extra orchestrators. Deferred Postgres (D5) should stay deferred.

**Would break:** Callers of the bulk rotation API, CLI, and docs. Single-device rotate, security receipts, and switch installs stay.

**Safe before sharing:** Yes, once the bulk surfaces are removed and the single-device rotate primitive remains. Do not implement this until asked.

### 11. Direct CLI-to-BMC leftovers besides power (lower value after item 3)

**Cut or collapse:** After power and screenshots move behind the daemon, remaining local CLI helpers should not grow. Discover ingest already has an HTTP path; probe does not.

**Would break:** Offline laptop probing without `shoal serve`.

**Safe before sharing:** Acceptable to keep probe as a local helper if it is clearly labeled offline. Do not add more offline mutators.

## What to keep even in a smaller Shoal

Keep inventory, credentials as secret refs (with `previous_credentials` history for the last 3 rotations), leases, events, VirtualISO (`seediso`), SOL, optional HTTPS guest transport, `shoal-guestd`, firmware with `flash_lock`, leased `redfish.power` and `redfish.boot-override`, sanitize + Certificates of Sanitization, Secure Boot, TPM/CC attestation (via unified `builtin|http|exec` verifier + plain-file `$SHOAL_TRUST_DIR`), verify/complete, and receipts. Keep vendor profiles as data (absorbing the 3 built-in hardware quirks). Keep OpenAPI 3.1 (as single source of truth), `shoal guide` (derived list + safety/runtime summary), `shoal doctor`, SQLite + switch profile, static token + mTLS + scoped API keys with fixed built-in roles, and append-only audit logging.

Operator scripts, shipped seeds, bulk rotation, `PlanLedger`, `bundle`, `guidance`, `.tar.gz` `trust-bundle` CRUD, SQLite `attest/policies` CRUD, dynamic custom-role & OIDC-mapping CRUD, `SHOAL_CERT_SIGNER_CMD`, unleased `/devices/{id}/power`, direct-BMC `observe`, and `ocipull` do not stay in Shoal. Examples belong in a separate Ansible repo.

## Phased implementation plan

> Status: **Phase 1 complete** (verified across CI gates and live KVM lab); **Phases 2–5 complete in CI** (KVM lab playbooks still need the laptop lab). Each phase follows a **per-phase test-first (CI + KVM lab)** workflow: start by writing/updating CI tests (Go unit, contract, HTTP, CLI, MCP, and `.github/workflows/{ci,kvm-e2e,switch-e2e}.yml`) plus KVM lab playbooks (`smoke-test.yml`, `os-provision-test.yml`, `rotation-test.yml`, `scale-stress.yml`), then implement against them until CI and the live KVM lab are green. Do not write all 5 phases' tests in a single upfront PR — keeping tests scoped per phase keeps Go builds and CI green between phases.

### Phase 1 — Safety, rollback & primitive foundations (Done)

Build the replacements and safety fixes before deleting legacy surfaces so callers always have a clean leased path:

- **Tests first (CI + KVM lab):**
  - [x] Go unit/contract/HTTP/CLI/MCP tests for single-device rotation versioning, last-3 `previous_credentials` history, pointer-swap rollback, `from_credential_ref` rollback, leased `redfish.power` + `redfish.boot-override` (including `flash_lock`, `maintenance_mode`, and `allow_disruptive` gates), self-signed `InspectLiveTLS`, `SHOAL_REDFISH_INSECURE`, `verify_tls` default `true`, single `SHOAL_TLS_PQC_MODE`, optional `intent`, conditional hygiene on `job.complete`, and CLI ephemeral `-device` leases.
  - [x] Updated `lab/ansible/playbooks/rotation-test.yml` for single-device `redfish cert inspect -device` and fail-closed `sushy-tools` HTTP 405 rotation verification.
  - [x] Added `smoke-test.yml` and `kvm-e2e.yml` (`test/e2e/kvm_e2e_test.go`) cases for leased `redfish.power` / `redfish.boot-override`, optional `intent`, `SHOAL_REDFISH_INSECURE=true`, and CLI ephemeral `-device` leases.
- **Implementation:**
  - [x] **Single-device password rotation & rollback:** `internal/common/models/models.go`, `internal/common/directory/store.go`, `internal/api/credentials.go`, `internal/api/validate.go`, `internal/cli/credentials.go`, `internal/cli/device_cmd.go`, `internal/primitives/kernel.go` (`RedfishRotatePassword`). Allocates a versioned `credential_ref` by default, preserves the previous ref untouched, persists `previous_credentials` (last **3** rotations, zero plaintext passwords), supports pointer-swap rollback (`PUT /v1/devices/{id}/credentials` with `credential_ref`), and supports BMC-side rollback (`from_credential_ref`).
  - [x] **Leased `redfish.power` and `redfish.boot-override`:** Promoted `redfish.power` and added `redfish.boot-override` as first-class leased kernel methods enforcing `flash_lock`, `maintenance_mode`, and `allow_disruptive`; wired HTTP endpoints, OpenAPI, `spec.go`, CLI subcommands, MCP tools (30 tools), and `script/runner.go` delegation.
  - [x] **BMC TLS verification & cert simplifications:** Replaced `SHOAL_REDFISH_TLS_MODE` with default-on verification (`SHOAL_REDFISH_CA_FILE` + `$SHOAL_TRUST_DIR/bmc-cas` + system roots) + `SHOAL_REDFISH_INSECURE=true`; fixed `InspectLiveTLS` (via `tlsutil.InspectTLSConfig` + `leaf.Verify`) for full metadata on self-signed BMCs; defaulted `verify_tls` to `true` on `redfish.cert.install`; deleted `internal/common/redfish/cert_signer.go`, `SHOAL_CERT_SIGNER_CMD`, `SHOAL_CERT_SIGNER_TIMEOUT`, and `auto_sign`; collapsed `SHOAL_BMC_TLS_PQC_MODE` into `SHOAL_TLS_PQC_MODE` with quieted PQC/classical-ECC warnings in `hybrid` mode.
  - [x] **Job/lease ergonomics:** Made `intent` optional on `job.start`; gated `job.complete` on `verify.bmc-hygiene` only when `LastMediaBootMutSeq > 0`; added `withJobLease` CLI ephemeral `-device` leases on `redfish map|power|boot-override|rotate-password|cert inspect|csr|install` and `console screenshot`.

**Gate:** [x] CI (`repoaudit`, `go vet`, `golangci-lint`, `deadcode`, `govulncheck`, `go mod tidy -diff`, `go test -race -shuffle=on`, Windows `CGO_ENABLED=0` build) and live KVM lab (`rebuild-shoal.yml`, `smoke-test.yml`, `rotation-test.yml`) all green.

### Phase 2 — Major subsystem removals (Done in CI; KVM lab pending)

Migrate callers and lock in removal ("tombstone") tests first, then delete subsystems that duplicate external tools or were replaced in Phase 1:

- **Tests first (CI + KVM lab):**
  - [x] Migrated `lab/ansible/playbooks/os-provision-test.yml`, `scale-stress.yml`, and `smoke-test.yml` off `shoal script run` and unleased `power` onto Phase 1 leased primitives. Live KVM verification of those playbooks still needs the laptop lab.
  - [x] Added removal ("tombstone") tests asserting deleted HTTP routes return `404`/`405`, deleted CLI commands exit `2`, and deleted MCP tools are absent (`script`, bulk `rotate`, `plan`, `bundle`, `guidance`, unleased `/power`, direct-BMC `observe`, `blob.pull-oci`).
- **Implementation:**
  - [x] **Operator scripts & seeds:** Deleted `internal/primitives/script/`, `internal/api/scripts.go`, `internal/cli/script_cmd.go`, script schema in `prompts/schemas/`, and MCP `script_list` / `script_run` / `shoal://scripts/{id}`. Kept `{{secret:<ref>}}` interpolation in `Kernel.BlobPut` / `media.compose-iso`.
  - [x] **Bulk rotation engine:** Deleted `internal/primitives/rotation.go`, `internal/primitives/rotation_store.go`, `internal/api/rotation_handlers.go`, `internal/cli/rotate_cmd.go`, MCP `bmc_rotate`, `shoal://security/rotations/{id}`, and `rotation_runs` / `rotation_items` via `shoal.db` `user_version` 3.
  - [x] **Plan ledger:** Removed `PlanLedger` fields/methods, `PUT .../plan`, `POST .../plan/checkpoint`, `POST .../plan/pause`, and `shoal plan`. Manual job cancel remains; no separate pause verb was retained.
  - [x] **Bundles & Guidance:** Deleted `internal/primitives/bundle/`, `internal/api/bundles.go`, `internal/cli/bundle_cmd.go`, `internal/primitives/guidance/`, and guidance routes/CLI. Folded the 3 built-in hardware quirks (`dell-idrac-bios-jobs`, `hpe-ilo-fwpkg`, `supermicro-sft-oob-lic`) into `vendor_profile.v1.json` notes/quirks. Vendor profiles now overlay Layer 0 builtins with Layer 2 `$SHOAL_VENDORS_DIR`.
  - [x] **Unleased BMC bypasses:** Deleted `internal/api/power.go` (`POST /v1/devices/{id}/power`), `internal/cli/power.go`, and direct-BMC paths in `internal/cli/observe.go` (`observe power|screenshot`); remaining `observe` verbs are thin HTTP clients to `shoal serve`; `shoal discover probe` is labeled offline.
  - [x] **OCI puller:** Deleted `internal/common/ocipull/`, `blob.pull-oci` route/CLI, and `SHOAL_OCI_*` config vars.

**Gate:** [x] CI (`repoaudit`, `go vet`, `golangci-lint`, `deadcode`, `govulncheck`, `go mod tidy -diff`, `go test -race -shuffle=on`, Windows `CGO_ENABLED=0` build, tombstone tests) and laptop KVM lab verification (PR #39 follow-ups `0a8245d`–`345bf80`).

### Phase 3 — Trust/attestation & auth simplification (Done)

Simplify the remaining heavy subsystems without losing standalone capability:

- **Tests first (CI + KVM lab):**
  - [x] Updated Go tests and `lab/ansible/playbooks/smoke-test.yml` Layer 8 for plain-file `$SHOAL_TRUST_DIR`, inline policy payloads, and unified `SHOAL_ATTEST_VERIFIER=builtin|http|exec` across both TPM and CC.
  - [x] Updated auth tests for static token, mTLS, scoped API keys with fixed built-in roles (`readonly`, `operator`, `admin`), capability ceilings, and audit logs.
  - [x] Added `404` / exit-`2` removal tests for `.tar.gz` `trust-bundle` CRUD, SQLite `attest/policies` CRUD, custom-role CRUD (`/v1/auth/roles*`), and dynamic OIDC-mapping CRUD (`/v1/auth/oidc-mappings*`).
- **Implementation:**
  - [x] **Plain-file `$SHOAL_TRUST_DIR`:** Replaced `.tar.gz` `trust-bundle` CRUD and SQLite `attest/policies` CRUD with a plain directory loader (`tpm-cas/*.pem`, `secure-boot/*.pem`, `amd-sev/*.pem`, `intel-tdx/*.pem`, `nvidia-cc/*.pem`, `tdisp/*.pem`, `bmc-cas/*.pem`, `policies/*.json`, and optional `tcb.json`) with automatic reload on file change (fail-safe: malformed edits retain last-known-good snapshot). Inline policy payloads are accepted on `attest.tpm` / `cc.attest` requests.
  - [x] **Unified attestation verifier backend:** Refactored attestation behind `SHOAL_ATTEST_VERIFIER=builtin|http|exec`, reusing `SHOAL_ATTEST_VERIFIER_URL` / `SHOAL_ATTEST_VERIFIER_CMD` across both `attest.tpm` and `cc.attest`. Follow-up fix ensures `http`/`exec` truly delegate (skipping local trust-root checks), parse quoted commands safely, and fail closed on non-JSON exec output. Standalone `builtin` verification, receipt signing, and `require_attestation` enforcement remain.
  - [x] **Auth / RBAC / OIDC simplification:** Kept static token, mTLS, scoped API keys, fixed built-in roles (`readonly`, `operator`, `admin`), per-job capability gates, and append-only audit logging. Deleted custom-role CRUD and dynamic OIDC-mapping CRUD; static mappings load from `SHOAL_OIDC_MAPPINGS`. GET list/get of builtin roles and static mappings remains.

**Gate:** [x] CI (`repoaudit`, `go test -race`, Windows build, tombstone tests) and `smoke-test.yml` Layer 8 (PR #39 commits `0a8245d`–`345bf80`; follow-up removes `systemctl restart shoal-lab` after policy seed).

### Phase 4 — API unification, single-source OpenAPI/guide, MCP alignment & kernel split (Done)

Make the remaining surface uniform, self-describing from one manifest, and maintainable:

- **Tests first (CI + KVM lab):**
  - [x] Updated HTTP, OpenAPI, primitives, guide, and MCP contract tests — plus `smoke-test.yml`, `kvm-e2e.yml`, and `switch-e2e.yml` — to `/v1/*` and `/v1/devices/{id}/inventory[/{kind}]`.
  - [x] Added `404` checks for legacy `/v1/agent/*` prefixes and dropped `sanitize.run` / `sanitize.redfish` aliases.
  - [x] Added MCP reachability tests confirming remaining capabilities are accessible via domain-grouped tools and `shoal://` resources.
- **Implementation:**
  - [x] **URL flattening & alias collapse:** Flattened `/v1/agent/*` to `/v1/*` (`/v1/jobs`, `/v1/blobs`, `/v1/vendors`); collapsed `/v1/devices/{id}/{firmware,bios,storage,network,bmc}` into `/v1/devices/{id}/inventory[/{kind}]`; dropped `sanitize.run` / `sanitize.redfish` aliases in favor of canonical `guest.sanitize` / `redfish.sanitize`.
  - [x] **Single-source-of-truth OpenAPI, `primitives`, and `guide`:** Moved `Primitive` / `CLI` metadata directly onto `openAPIOperations()` (`internal/api/openapi_spec.go`), shrinking `internal/api/catalog.go` from 531 to 106 LOC; deleted hand-maintained `internal/primitives/spec.go`; simplified `scripts/repoaudit/parity.go` to check registered HTTP routes and CLI commands against `openAPIOperations()`.
  - [x] **MCP alignment:** Remaining capabilities are reachable via 23 domain-grouped action tools (including full `device_manage` CRUD/credentials/poll and `vendor_manage`, plus `redfish_power`, `redfish_boot_override`, single-device `redfish_rotate_password`, `redfish_cert`) and `shoal://` read resources.
  - [x] **Split `internal/primitives/kernel.go`:** Split into `jobs.go`, `redfish.go`, `media.go`, `blobs.go`, `verify.go` with package API unchanged.

**Gate:** [x] CI (`shoal openapi validate`, `repoaudit`, MCP reachability checks, `go test -shuffle=on -race ./...`), `kvm-e2e.yml`, and `switch-e2e.yml`.

### Phase 5 — Docs, OpenAPI snapshot & full regression (Done)

- [x] Regenerated and committed `docs/openapi.json`.
- [x] Updated `README.md`, `docs/api.md`, `docs/primitives-kernel.md`, `AGENTS.md`, and affected `docs/design/*.md` files (removing stale `/v1/scripts*` paths, outdated MCP counts, and deleted `SHOAL_*` vars).
- [x] Ran the full CI gate:
  - `go run ./scripts/repoaudit`
  - `golangci-lint fmt --diff && golangci-lint run ./...`
  - `go run golang.org/x/tools/cmd/deadcode@latest -test ./...`
  - `govulncheck ./... && go mod tidy -diff && go vet ./...`
  - `CGO_ENABLED=1 go test -race -shuffle=on -count=1 ./...`
  - `CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build ./...`
- [x] KVM lab smoke/provisioning fixes landed in PR #39 (`0a8245d`–`345bf80`) and all 5 GitHub Actions workflows (`CI`, `CodeQL`, `Scorecard`, `KVM E2E`, `Switch VRF E2E`) passed. Bulk-rotation `rotation-test.yml` is no longer applicable after Phase 2.

### Actual impact summary

| Metric | Before (`3d584f7`) | Original Estimate | Actual (post-review cleanup) |
|---|---:|---:|---:|
| Non-test Go LOC | 68,045 | ~48,000–52,000 | **56,887** (−16.4%) |
| HTTP routes | 161 | ~75–85 | **110** (−31.7%) |
| Top-level CLI commands | 36 | ~18–22 | **27** |
| `SHOAL_*` env vars (`config.go`) | 98 | ~60–68 | **92** (Attestation/CC, Vault/OIDC, Switch VRF, and Observability vars intentionally retained) |
| MCP surface | 28 tools (incl. deleted features) | ~18–22 domain-grouped tools + resources | **23** domain-grouped tools + 8 `shoal://` resources/templates |
| Manifest sources | 4 (`spec.go`, `openapi_spec.go`, `guide.go`, `mcp_tools.go`) | 1 (`openAPIOperations()` + MCP layer) | **1** (`openAPIOperations()` + 106-LOC `api/catalog.go` + MCP layer) |

## Sharing posture

With the decisions above recorded, the sharing story is clean and consistent: **Shoal is a self-contained single-site hardware lifecycle kernel** — leases, `flash_lock`, VirtualISO, SOL, guest RPC, vendor profiles, BMC rotation/TLS, sanitize, and attestation — not a workflow server. Fleet orchestration, OS recipes, and examples belong in Ansible/Terraform/Git.

When implementing, Phases 1–5 can land as separate PRs in order so each step stays reviewable and safe.

## Sources

Current tree: `AGENTS.md`, `docs/api.md`, `docs/primitives-kernel.md`, `docs/design/primitives-foundation-and-playbooks.md`, `docs/design/os-provisioning-recipes.md`, `docs/design/mcp-interface.md`, `docs/napkins/`, `internal/primitives/script/`, `internal/primitives/bundle/`, `internal/primitives/guidance/`, `internal/primitives/trustbundle/`, `internal/primitives/attest/`, `internal/primitives/cc/`, `internal/primitives/cert.go`, `internal/primitives/kernel.go`, `internal/primitives/spec.go`, `internal/common/redfish/cert.go`, `internal/common/redfish/cert_signer.go`, `internal/common/redfish/client.go`, `internal/common/tlsutil/tlsutil.go`, `internal/common/ocipull/`, `internal/api/openapi_spec.go`, `internal/api/mcp_tools.go`, `internal/api/scripts.go`, `internal/api/power.go`, `internal/api/credentials.go`, `internal/cli/cli.go`, `internal/cli/observe.go`, `scripts/repoaudit/parity.go`, `lab/ansible/playbooks/os-provision-test.yml`.
