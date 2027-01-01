# Shoal simplification review

This review is based on the current `mattcburns/shoal` tree at `master` (`e23b669`, merge of PR #35). It does not change code, packaging, or repository settings.

## Recorded decisions (2026-12-31)

- Shoal stays on `mattcburns/shoal`.
- Bulk rotation can be left out if single-device password rotation stores the old password and creates a new one.
- Operator scripts are out. Shoal exposes primitives only.
- Examples belong in a separate Ansible repo.

These decisions are recorded only. This note does not implement them.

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

The design doc argued against host-side bash scripts for three reasons: Windows/macOS/Linux, remote-code-execution on the control plane, and client disconnects. Those arguments favored an in-daemon runner. The decided shape drops that runner. Ansible or another client sequences the primitives. The kernel still keeps the lease, ISO, and SOL if the client dies mid-play. Automatic script pause and in-daemon secret fill go away with the runner.

## Ranked simplification opportunities

Each item says what to cut or collapse, what would break, and whether it is safe before sharing the project.

### 1. Remove operator scripts; expose primitives only (high value, medium break)

**Decision (2026-12-31):** Operator scripts are a no. Shoal exposes primitives only. Examples stay in a separate Ansible repo. Recorded only; not implemented yet.

**Cut or collapse:** Remove the script store, runner, and all shipped seeds, including `inspect-hardware`, wipe, sanitize recipes, and the OS deploy seeds. Remove the matching API, CLI, guide, and MCP script surfaces. Put examples in a separate Ansible repo that calls the primitive API. Do not grow a replacement step language.

**Would break:** `shoal script *`, `/v1/agent/scripts`, MCP `script_list` and `script_run`, the lab `os-provision-test.yml` path that calls `shoal script run`, local script overrides, and bundle sync of scripts. Primitive sanitize, inspect, and boot calls remain.

**Safe before sharing:** Yes, if docs and the lab call primitives, and any examples live in the separate Ansible repo. Do not implement this until asked.

### 2. Stop presenting the plan ledger as a required workflow (high value, low break)

**Cut or collapse:** Stop requiring agents to `shoal plan set` before primitive work. With scripts removed, the plan ledger is no longer a script checkpoint store. Guide currently inserts the plan step. MCP already omits plan tools.

**Would break:** Agents or docs that treat the ledger as the source of truth for “what this job is doing.” Script runs still fill it.

**Safe before sharing:** Yes. This is mostly docs, guide, and catalog wording. Removing the HTTP plan API can wait.

### 3. Collapse unleased BMC control paths (high value, safety, medium break)

**Cut or collapse:** `POST /v1/devices/{id}/power` and `shoal observe power` talk Redfish Reset without taking a kernel lease and without checking `flash_lock`. `shoal observe power`, `shoal observe screenshot`, and `shoal discover probe` talk to the BMC from the CLI process, bypassing `shoal serve`, RBAC, and audit. Route power and screenshots through the leased kernel, or at least through the daemon with lease/`flash_lock` checks. Keep discover probe only as a daemon call.

**Would break:** Scripts and docs that power a host with `shoal observe power` and BMC passwords on the CLI. Lab and quickstart flows that assume direct BMC flags.

**Safe before sharing:** The **safety fix** should land before sharing if those commands stay public. Removing the commands without a leased replacement would break current operator muscle memory. This is simplification and hardening together.

### 4. Freeze fleet orchestration napkins (high value, no break)

**Cut or collapse:** Do not implement rolling batches, desired-state hardware profiles, or an embedded operator UI before sharing. Leave the bulk rotation engine out. Keep the single-device password rotation primitive: store the old password and create a new one.

**Would break:** Nothing today. Those napkins are unscheduled.

**Safe before sharing:** Yes. Say so in the README or napkin index so the project does not look unfinished.

### 5. Collapse alias and duplicate CLI verbs (medium value, low break)

**Cut or collapse:** `sanitize.run` / `sanitize.redfish` alias `guest.sanitize` / `redfish.sanitize`. `shoal device firmware|bios|storage|network|bmc` overlaps `shoal observe` inventory reads. Catalog has 203 entries; aliases inflate guide, OpenAPI, and parity checks.

**Would break:** Callers of the alias names. Keep one canonical verb and a short deprecation if the project is already public.

**Safe before sharing:** Docs can pick one name immediately. Removing aliases is safe only with a note in the changelog.

### 6. Shrink content distribution: guidance vs scripts vs bundles vs vendors (medium value, medium break)

**Cut or collapse:** Four overlay systems share the same Layer 0/1/2 idea. Guidance is useful as fingerprint-matched notes. Bundles are a second package manager beside Git. Vendor profiles should stay: they replaced hardcoded Dell/HPE/Supermicro branches. Scripts-as-bundles are the part that duplicates Git.

**Would break:** Air-gapped sites that import a `.tar.gz` of scripts and runbooks. Vendor CRUD should remain.

**Safe before sharing:** Freeze bundle features; do not add OCI push (deferred D3). Keep import for air-gap if that audience matters. Otherwise Git plus seed updates is enough.

### 7. Relax full-surface parity as a growth rule (medium value, process)

**Cut or collapse:** Every capability currently needs HTTP, CLI, guide, catalog, MCP, and docs. That is why aliases and 28 MCP tools exist. Keep parity for kernel safety operations. Allow MCP and guide to stay curated. Stop adding CLI groups for every new noun.

**Would break:** The current contributor rule in `AGENTS.md` and `scripts/repoaudit` parity gates. External users who expect every API on the CLI.

**Safe before sharing:** Yes as a stated policy change. Do not silently drop surfaces.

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

Keep inventory, credentials as secret refs, leases, events, VirtualISO, SOL, guest RPC, firmware with `flash_lock`, sanitize, verify/complete, and receipts. Keep vendor profiles as data. Keep OpenAPI, doctor, and RBAC. Operator scripts and seed recipes do not stay in Shoal. Examples belong in a separate Ansible repo.

Keep job persistence. Keep event persistence. Keep sanitization certificates and attestation receipts. Keep the previous password when a single device is rotated. Those are operational facts about hardware, not saved workflows. Bulk rotation run records can go with the bulk engine.

## Sharing posture

Safe before sharing, without a product rewrite:

- Fix stale API/MCP/README paths and counts.
- Tell readers that Ansible/Terraform/Git own fleet workflows.
- Leave batch and desired-state napkins unscheduled.
- Leave the bulk rotation engine out, and keep single-device password rotation that stores the old password and creates a new one. Recorded only; not implemented yet.
- Remove operator scripts. Shoal exposes primitives only. Put examples in a separate Ansible repo. Recorded only; not implemented yet.
- Narrow the story: Shoal runs leases and hardware primitives; it is not a workflow server.

Should happen before sharing if the public commands stay:

- Unleased `observe power` / device power must not bypass `flash_lock` and leases.

Not required before sharing:

- Deleting MCP, guide, or the catalog.
- Merging SQLite files or dropping the switch profile.

Operator scripts are decided as out of Shoal. Removing them is a later change, not part of this review.

## Sources

Current tree: `AGENTS.md`, `docs/api.md`, `docs/primitives-kernel.md`, `docs/design/primitives-foundation-and-playbooks.md`, `docs/design/os-provisioning-recipes.md`, `docs/design/mcp-interface.md`, `docs/napkins/`, `internal/primitives/script/`, `internal/primitives/types.go`, `internal/api/scripts.go`, `internal/api/power.go`, `internal/cli/cli.go`, `lab/ansible/playbooks/os-provision-test.yml`.
