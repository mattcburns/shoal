# Design & Implementation Plan: 4-Tier Testing Strategy (Vendor Redfish Contracts, KVM CI & Remote Lab)

**Status:** Implemented (Tiers 0–3)  
**Related:** [../primitives-kernel.md](../primitives-kernel.md), [../bmc-compatibility.md](../bmc-compatibility.md), [../../lab/README.md](../../lab/README.md), [mcp-interface.md](./mcp-interface.md)  
**Scope:** Defining a fast, high-signal 4-tier testing pyramid spanning every-PR static/unit gates, anonymized vendor Redfish contract suites, nested-KVM GitHub Actions E2E tests (`sushy-tools` + `virtualbmc`), and full OS provisioning on a cross-distro (Ubuntu `apt` / Arch `pacman`) Ansible KVM lab run locally or remotely over SSH (`lab/ansible/`).

---

## 1. The 4-Tier Testing Pyramid

| Tier | Where & When | Runtime | Status | What It Catches |
|---|---|---|---|---|
| **0. Unit, Race, Fuzz, Security & Parity** | Every PR in GitHub CI | ~1–2 min | Implemented | Races (`-race`), CodeQL, Trivy, `govulncheck`, `deadcode`, 12 native Go fuzz targets, and API/CLI/`shoal guide`/MCP/docs/`SHOAL_*`/CRUD parity (`scripts/repoaudit`) |
| **1. Vendor Redfish Contract Suite** | Every PR in `go test` | `<1s` | Implemented | Dell iDRAC9, HPE iLO6, Supermicro X13, and OpenBMC quirks (`ETag` `412`/`428` retry, Basic & Session auth, Manager- vs System-scoped `VirtualMedia`, OEM boot overrides, `Continuous+Hdd` fallback, async `202` `TaskService` + `flash_lock`, `AccountService` password rotation, `VerifyBMCHygiene` + Critical SEL) |
| **2. GitHub Actions KVM + `sushy-tools` + `vbmc` E2E & Switch VRF Sandbox** | Path-filtered PRs + nightly + `workflow_dispatch` | ~2–4 min | Implemented | Real OVMF UEFI El Torito boot, HTTP `Range` serving, `media.first_byte_read`, live Linux `shoal-guestd` UART framing, `SIGKILL` orphan recovery, MCP `POST /mcp` + `shoal mcp`, external IPMI 2.0 RMCP+ interop, plus Linux VRF switch sandbox (`switch-e2e.yml`) |
| **3. Full OS Provisioning & Fleet Lab** | Pre-release & OS/hardware recipe changes | 10–30 min | Implemented | Multi-GB OS installs (`deploy-ubuntu-cloud`, `deploy-flatcar`, `deploy-esx`, `deploy-windows-cloudbase`), Secure Boot, air-gapped `podman` hardware containers, OCI registry, S3, OTel/Grafana, and Switch VRF lab (`switch-lab.yml` + opt-in SONiC `sonic-vs`) |

---

## 2. Tier 1 — Vendor Redfish Contract Suite (Implemented)

- **Fixtures (`testdata/redfish/vendors/`):** Anonymized, Windows-safe JSON fixture trees (zero real credentials or secrets):
  - `dell-idrac9/` — `PowerEdge R750`, iDRAC9 `7.00.30.00`, `ETag` `412`, Dell OEM `ServerBoot.1.FirstBootDevice=VCD-DVD`, Manager-scoped `VirtualMedia/CD`.
  - `hpe-ilo6/` — `ProLiant DL380 Gen11`, iLO6 `1.55`, `ETag` `428`, rejects `BootSourceOverrideEnabled=Disabled` (exercises `Continuous+Hdd` fallback), Manager-scoped `VirtualMedia/2`.
  - `supermicro-x13/` — `SYS-111C-NR`, `01.02.04`, standard boot override, async `202` `UpdateService.SimpleUpdate` + `TaskService` polling, Manager-scoped `VirtualMedia/CD1`.
  - `openbmc/` — `YosemiteV4`, `2.16.0-dev`, `ETag` `412`, System-scoped `Systems/system/VirtualMedia/Slot_0`, named account `root`.
- **Stateful Contract Server (`internal/common/redfish/contractmock/`):**
  - Loads fixture trees via `os.OpenRoot`, enforces Basic and Session auth (tracking session create/logout), versioned `ETag` / `If-Match` preconditions (counting rejections so tests verify auto-retry fired), mutable `Boot`, `VirtualMedia`, `PowerState`, `AccountService` passwords, async `TaskService`, and injectable Critical SEL entries.
- **Test Coverage:**
  - `internal/common/redfish/vendor_contract_test.go` — Client-level `Open`/`Close`, `DiscoverMap`, `ListVirtualMedia`, `InsertMedia`/`EjectMedia`, `SetBootOverrideOnceCD`, `ClearBootOverride`, `Reset`, and `RawRequest` `ETag` retry across all 4 vendors.
  - `internal/primitives/vendor_contract_test.go` — Full `primitives.Kernel` flows across all 4 vendors: `StartJob` fingerprint auto-tagging, `RedfishMap`, `MediaInsert`/`MediaEject` + `VerifyBMCHygiene` (fail while mounted, pass after eject, fail after Critical SEL), `flash_lock` engagement & release around Supermicro `SimpleUpdate`, `RedfishRotatePassword` (with `ETag` retry + fresh BMC `Open()`), and `CompleteJob` `VerificationReceipt`.

---

## 3. Tier 2 — GitHub Actions KVM E2E (Implemented)

- **Location:** `test/e2e/` (`//go:build e2e`) + `.github/workflows/kvm-e2e.yml` on `ubuntu-24.04` runners (nested `/dev/kvm`, 4 vCPUs, 16 GB RAM).
- **Triggers:** `paths:` filter covering `internal/primitives/**`, `internal/common/redfish/**`, `internal/common/seediso/**`, `internal/observe/sol/**`, `internal/agent/**`, `cmd/shoal-agent/**`, and `live-image/**`, plus nightly cron and `workflow_dispatch`.
- **Fast Caching Strategy:** Cache `shoal-live` keyed on `hashFiles('live-image/**', 'cmd/shoal-agent/**', 'internal/agent/**')` (or pull latest release tarball) so typical PRs skip the 5-minute live-image build.
- **Five High-Signal Scenarios (1 lightweight UEFI VM, 1–2 GB RAM, `tcp_sol`, `sushy-emulator`, `virtualbmc`):**
  1. **CLI Happy Path:** `shoal serve` + leased primitives (`job start`, `guest boot-live`, `verify bmc-hygiene`) — verifies zero-copy `VirtualISO`, `media.first_byte_read`, `GUEST_READY` over `tcp_sol`, `<80`-col CRC32/SHA-256 `shoal-guestd` RPC, PCI tag enrichment, `verify.bmc-hygiene`, and `VerificationReceipt`.
  2. **Read-Only Disk & Hygiene Gates:** Boot `shoal-live` without `-allow-destructive`; assert local disks are locked read-only (`blockdev --setro`), `stream_image` is rejected, and `job complete` fails if `verify.bmc-hygiene` is missing.
  3. **Destructive Flow via MCP (`POST /mcp` & `shoal mcp`):** `job_start`, `guest_boot_live`, `put_file`/`get_file`, 16 MiB `.raw.gz` `stream_image` to `/dev/vda`, `verify` `inband` (`gpt_or_mbr` + `file_sha256`), `deprovision-wipe`, `verify` `bmc_hygiene`, and `job_complete`.
  4. **Crash / Orphan Recovery & Graceful Drain:** Mount VirtualMedia, `SIGKILL` `shoal serve`, restart, verify `ReconcileOrphans` ejects VirtualMedia and frees the lease; also verify `/v1/admin/drain` + `/readyz` `503`.
  5. **External IPMI 2.0 RMCP+ Interop:** Exercise `internal/common/redfish/internal/ipmi/` against OpenStack `virtualbmc` (`vbmc`) for real RAKP 1–4 auth and chassis power status.
- **Failure Artifacts:** Always upload `shoal serve` logs, `<job>.sol.raw`, `shoal.db`, and `GET /v1/jobs/{id}/trace` on failure.

---

## 4. Tier 3 — Full OS Provisioning Lab (Implemented — Dedicated KVM Host)

Keep multi-GB OS installations and full companion services out of GitHub CI and run them on a dedicated **x86_64 KVM host (16–32+ GB RAM)** running either **Ubuntu (`apt`)** or **Arch/CachyOS (`pacman`)**, locally or remotely over SSH. All 9 layers in `lab/ansible/playbooks/smoke-test.yml` (Phases 1–6, including the Switch VRF Test Lab and live KVM pass-through boot) are implemented and verified:

- **Cross-Distro `lab/ansible/`:** Supports both Ubuntu (`apt`, pinned Go `1.26.0` tarball) and Arch/CachyOS (`pacman`, repo `go`), auto-detects OVMF UEFI/Secure Boot firmware paths (`/usr/share/OVMF` and `/usr/share/edk2/x64`), and defaults to `lab_format_storage_device: false` so single-disk hosts safely use `/srv/shoal-lab` on the existing filesystem.
- **Fast Smoke Bring-Up:** Pass `-e lab_seed_upstream_os_images=false` to `site.yml` to skip multi-GB upstream OS image downloads when bringing up the lab solely for `smoke-test.yml`. See [`lab/LOCAL_SETUP.md`](../../lab/LOCAL_SETUP.md) for the step-by-step checklist.
- **Remote Workflow:** Copy `lab/ansible/inventory/remote.example.yml` to `hosts.yml` (gitignored), run Ansible over SSH, and forward `shoal serve` (`:8088`) and Grafana (`:3000`) via `ssh -L` tunnels (`ufw` keeps only `:22` open).
- **Headless Host Prep (Laptops):** Set `HandleLidSwitch=ignore` and `HandleLidSwitchExternalPower=ignore` in `/etc/systemd/logind.conf.d/` so closing the lid never suspends running VMs.
- **Tier 3 Coverage:** `deploy-ubuntu-cloud`, `deploy-flatcar` (6 live scenarios in `lab/ansible/playbooks/os-provision-test.yml` covering OOB-only `sol`, in-band `https`/`dual`, enforcing UEFI Secure Boot + `dm-verity` on `shoal-secboot-1`, and `swtpm` TPM 2.0 measured-boot attestation gating prior to OS streaming with local-disk reboot verification), `deploy-esx`, `deploy-windows-cloudbase`, air-gapped `podman` hardware containers, local TLS OCI registry, SeaweedFS S3, OTel/Grafana traces, the Switch VRF lab (`lab/ansible/playbooks/switch-lab.yml` with opt-in SONiC `sonic-vs` KVM VM), and Phase S4 scale stress (`lab/ansible/playbooks/scale-stress.yml`).

## 5. Switch VRF Test Sandbox (Tier 2 CI & Tier 3 Local Lab)

- **Sandbox Script (`scripts/e2e-switch-setup.sh`):** Creates an isolated `shoal-switch` network namespace with `vrf-ctrl` (table `101`), `mgmt` (table `102`), and `vrf-art` (table `103`), enforces `tcp_l3mdev_accept=0`, mounts a `64 MiB` loopback `ext4` flash image and `128 MiB` `tmpfs` scratch mount, and runs an RFC 9110 Range + strong `ETag` HTTP artifact server serving `test-image-8m.bin` and `oversize-flash-80m.raw`.
- **Tier 2 CI (`.github/workflows/switch-e2e.yml` + `test/e2e/switch_lab_test.go`):** Validates VRF dial isolation, `SO_BINDTODEVICE` split-listener isolation, and zero-byte flash writes while HTTP Range-streaming an 80 MiB upstream artifact.
- **Tier 3 Local Lab (`lab/ansible/playbooks/switch-lab.yml`):** Wires `mgmt` to live `sushy-tools` + `shoal-sol-mux` (plus host-side `/iso/*` proxies for `shoal-sushy-tools`), wires `vrf-art` to `/srv/shoal-lab/isos` + SeaweedFS S3, and supports an opt-in real SONiC `sonic-vs` KVM VM (`-e lab_enable_sonic_vs=true`).
