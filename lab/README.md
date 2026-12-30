# Shoal Ansible KVM Bare-Metal Virtual Lab

Reproducible, idempotent Ansible automation that turns a dedicated **x86_64 Ubuntu (`apt`) or Arch/CachyOS (`pacman`) KVM host** into a full bare-metal lifecycle testbed — covering **Shoal's Primitives Kernel, `shoal-guestd` SOL RPC, Guidance Store, and every specification in [`docs/design/`](../docs/design/)**.

> **OS-Neutral Boundary:** Everything outside `lab/` (`cmd/`, `internal/`, `prompts/`, `live-image/`, CI) remains 100% OS-neutral (Windows, macOS, and Linux). Only `lab/` targets Ubuntu or Arch/CachyOS KVM hosts, and you can drive the lab either directly on the Linux host or remotely from a Windows/macOS/Linux workstation over SSH.

---

## Table of Contents

1. [Architecture & Remote-Server Security Model](#1-architecture--remote-server-security-model)
2. [Directory Structure](#2-directory-structure)
3. [Quickstart (Local on Server or Remote via SSH)](#3-quickstart-local-on-server-or-remote-via-ssh)
4. [Storage Layout & Companion Services (`/srv/shoal-lab`)](#4-storage-layout--companion-services-srvshoal-lab)
5. [Virtual Bare-Metal Hardware Fleet (`lab_nodes`)](#5-virtual-bare-metal-hardware-fleet-lab_nodes)
6. [Day-2 Operational Playbooks & Ansible Tags](#6-day-2-operational-playbooks--ansible-tags)
7. [Testing Guide: Current Codebase](#7-testing-guide-current-codebase)
8. [Testing Guide: Primitives Kernel & `docs/design/` Architecture Suite](#8-testing-guide-primitives-kernel--docsdesign-architecture-suite)
9. [Configuration Reference (`group_vars/all.yml`)](#9-configuration-reference-group_varsallyml)
10. [Diagnostics, Debugging & Teardown](#10-diagnostics-debugging--teardown)

---

## 1. Architecture & Remote-Server Security Model

Dedicated bare-metal cloud/colocation servers typically carry a public IP on `bond0`/`eth0` (and Docker's default `ports: - "8001:8001"` bypasses `ufw` iptables chains). This lab enforces a **strict zero-public-port rule**:

- **`ufw` Firewall (`role: host_security`):** Default `deny incoming` on public interfaces (`bond0`), explicitly allowing `22/tcp` (SSH) **before** enabling `ufw` so you are never locked out.
- **Loopback & Air-Gap Bridge Binding:** Every service (`shoal serve`, `sushy-tools`, QEMU `tcp_sol` serial consoles, TLS OCI `registry:2`, `minio`, and Grafana `otel-lgtm`) binds strictly to **`127.0.0.1`** or the isolated `libvirt` air-gap bridge IP (**`192.168.124.1`**) — never `0.0.0.0`.
- **True Air-Gapped Provisioning Network (`shoal-airgap`):** Test VMs attach by default to `virbr-shoal0` (`192.168.124.1/24`) with **no DHCP and no NAT**, guaranteeing that provisioning relies 100% on Redfish Virtual Media + Serial-over-LAN (SOL) with zero guest network callbacks.

```mermaid
flowchart TB
    subgraph Dev["Developer Workstation (Windows / macOS / Linux)"]
        Browser["Browser (Grafana, SeaweedFS Filer)"]
        LocalCLI["Optional local `shoal` CLI / Ansible"]
    end

    subgraph Server["Ubuntu 24.04 KVM Server (Public NIC: SSH :22 ONLY via UFW)"]
        subgraph Loopback["127.0.0.1 (Loopback Only)"]
            Reg["OCI Registry v2 (TLS)<br/>127.0.0.1:5000"]
            MinIO["MinIO Object Store<br/>127.0.0.1:9000 / :9001"]
            OTel["Grafana + Tempo + Prom + Loki<br/>127.0.0.1:3000 / OTLP :4318"]
            SOL["QEMU Bidirectional TCP SOL<br/>127.0.0.1:4401..4405 (+ :4414)"]
        end

        subgraph Airgap["virbr-shoal0 (192.168.124.1/24 — Isolated Bridge, No DHCP/NAT)"]
            Shoal["shoal-lab.service<br/>192.168.124.1:8088 (/v1, /iso)"]
            Sushy["sushy-tools Redfish BMC<br/>127.0.0.1:8001 & 192.168.124.1:8001"]
            VMs["KVM Bare-Metal Fleet<br/>shoal-uefi-1/2 · shoal-secboot-1 · shoal-hw-1 · shoal-bios-1"]
        end

        SSD["Dedicated Lab SSD (/dev/sda -> /srv/shoal-lab)<br/>libvirt qcow2 + OVMF NVRAM · ISOs · live-images · Docker · caches"]
    end

    Browser -- "SSH -L Tunnel (:22)" --> Shoal
    Browser -- "SSH -L Tunnel (:22)" --> OTel
    Shoal -- "Redfish Virtual Media + Power" --> Sushy
    Shoal -- "Pure-Go tcp_sol" --> SOL
    Shoal -- "ocipull (HTTPS)" --> Reg
    Sushy -- "HTTP Range /iso/jobs/<id>.iso" --> Shoal
    Sushy -- "libvirtd (/var/run/libvirt)" --> VMs
```

---

## 2. Directory Structure

```text
lab/
├── README.md                              # This operator & developer guide
├── LOCAL_SETUP.md                         # Step-by-step local smoke-test-first bring-up runbook
├── bootstrap.sh                           # Installs ansible-core + pinned Galaxy collections (apt or pacman)
└── ansible/
    ├── ansible.cfg                        # Local defaults, YAML output, SSH pipelining
    ├── requirements.yml                   # Pinned: ansible.posix, community.general, community.docker
    ├── inventory/
    │   ├── local.yml                      # Run directly on the Ubuntu or Arch/CachyOS host
    │   └── remote.example.yml             # Copy to hosts.yml (gitignored) to run over SSH from laptop
    ├── group_vars/
    │   └── all.yml                        # Single source of truth: storage, network, VM fleet, services
    ├── site.yml                           # Full Day-0 / idempotent convergence playbook
    ├── playbooks/
    │   ├── reset-nodes.yml                # Fast (~2s) wipe of VM qcow2 disks + UEFI NVRAM vars
    │   ├── rebuild-shoal.yml              # Rebuild shoal + content-hashed live-image + symlink swap
    │   ├── smoke-test.yml                 # 9-layer unit + Redfish + live KVM E2E smoke test (Phases 1–6)
    │   ├── switch-lab.yml                 # Linux VRF switch sandbox + live KVM wiring + e2e_switch suite
    │   ├── scale-stress.yml               # Phase S4 polling, staggered waves, backup, retention, orphan recovery
    │   └── teardown.yml                   # Stop services and undefine VMs (optional data purge)
    └── roles/
        ├── host_security/                 # UFW anti-lockout SSH rule + private bridge isolation
        ├── host_storage/                  # Optional ext4 format + UUID fstab mount at /srv/shoal-lab
        ├── host_toolchain/                # Go (1.26 tarball on Ubuntu / repo go on Arch), Docker, KVM, libvirt, OVMF
        ├── libvirt_infra/                 # OVMF auto-detect, pool, networks, 4-archetype VM XMLs
        ├── lab_services/                  # Self-signed OCI TLS cert, sushy-tools, registry:2, MinIO, OTel
        ├── shoal_seed/                    # Build binaries & live-image, systemd unit, OS media & mock OCI
        └── switch_lab/                    # shoal-switch VRF netns, 64 MiB flash, tmpfs, Range proxy & optional sonic-vs
```

---

## 3. Quickstart (Local on Server or Remote via SSH)

> **Setting up locally (smoke-test-first)?** Follow the step-by-step verification checklist in [`lab/LOCAL_SETUP.md`](LOCAL_SETUP.md).

### Prerequisites
- An **x86_64 Ubuntu (`apt`) or Arch/CachyOS (`pacman`)** host with hardware virtualization (`/dev/kvm` via AMD-V or Intel VT-x).
- Recommended: 16+ GiB RAM. By default `lab_format_storage_device` is `false` so `/srv/shoal-lab` uses the existing root filesystem safely; servers with a dedicated scratch disk can set `lab_format_storage_device: true` and `lab_storage_device: /dev/sda` in [`group_vars/all.yml`](ansible/group_vars/all.yml).

### Option A: Converge Directly on the Linux Server (2 Commands)

```bash
# 1. Install ansible-core and pinned Galaxy collections
sudo ./lab/bootstrap.sh

# 2. Converge firewall, /srv/shoal-lab storage, toolchain, VMs, services, live-image, and OS media
ANSIBLE_CONFIG=lab/ansible/ansible.cfg ansible-playbook -i lab/ansible/inventory/local.yml lab/ansible/site.yml

# Optional: skip upstream OS image downloads (~3+ GB) for a fast initial smoke-test bring-up:
ANSIBLE_CONFIG=lab/ansible/ansible.cfg ansible-playbook -i lab/ansible/inventory/local.yml lab/ansible/site.yml -e lab_seed_upstream_os_images=false
```

Verify everything end-to-end (unit tests + Redfish integration + live Primitives Kernel + `shoal-guestd` SOL RPC E2E over `tcp_sol`):

```bash
ANSIBLE_CONFIG=lab/ansible/ansible.cfg ansible-playbook -i lab/ansible/inventory/local.yml lab/ansible/playbooks/smoke-test.yml
```

### Option B: Converge Remotely Over SSH from Your Workstation

From macOS, Linux, or Windows WSL2 with `ansible-core` installed locally:

```bash
ansible-galaxy collection install -r lab/ansible/requirements.yml -p lab/ansible/collections
cp lab/ansible/inventory/remote.example.yml lab/ansible/inventory/hosts.yml
# Edit lab/ansible/inventory/hosts.yml with your server hostname/user, then run:
ANSIBLE_CONFIG=lab/ansible/ansible.cfg ansible-playbook -i lab/ansible/inventory/hosts.yml lab/ansible/site.yml
```

### Driving the Lab Remotely Over SSH (Windows PowerShell, macOS & Linux)

Because no lab ports are exposed on the public NIC, open an SSH port-forward from your workstation.

#### Windows (PowerShell — built-in `ssh.exe`)

**1. Tunnel the Shoal API, Grafana, & SeaweedFS S3 Filer:**
```powershell
ssh.exe -N -o ServerAliveInterval=30 `
  -L 8088:192.168.124.1:8088 `
  -L 3000:127.0.0.1:3000 `
  -L 9001:127.0.0.1:9001 `
  root@<your-server-hostname>
```
*(Leave that PowerShell tab open; press `Ctrl+C` to disconnect.)*

Open Grafana or the SeaweedFS Filer UI from a second PowerShell tab:
```powershell
Start-Process "http://localhost:3000"       # Grafana / Tempo / Prometheus / Loki (login: admin / admin)
Start-Process "http://localhost:9001"       # SeaweedFS S3 Filer
```

**2. Lease & inspect jobs on the Primitives Kernel from PowerShell (`Invoke-RestMethod`):**
```powershell
Invoke-RestMethod "http://localhost:8088/healthz"
Invoke-RestMethod "http://localhost:8088/v1/primitives"

$body = @{
  device_id         = "shoal-uefi-1"
  system_id         = "shoal-uefi-1"
  bmc_endpoint      = "http://127.0.0.1:8001"
  serial_target     = "127.0.0.1:4401"
  intent            = "Inspect hardware over shoal-guestd"
  allow_disruptive  = $true
  allow_destructive = $false
} | ConvertTo-Json

$res = Invoke-RestMethod -Method Post -Uri "http://localhost:8088/v1/agent/jobs" -ContentType "application/json" -Body $body
$jobId = $res.job.job_id
Invoke-RestMethod "http://localhost:8088/v1/agent/jobs/$jobId"
```

**3. Optional — Run native Windows `shoal.exe` locally against the remote lab VMs:**

Include Redfish (`:8001`) and the `shoal-sol-mux` `tcp_sol` ports (`:4401`–`:4405`, `:4414`) in your PowerShell SSH tunnel so a locally built Windows `shoal.exe` can talk straight to the remote BMCs and VM serial consoles:
```powershell
ssh.exe -N -o ServerAliveInterval=30 `
  -L 8088:192.168.124.1:8088 `
  -L 8001:127.0.0.1:8001 `
  -L 4401:127.0.0.1:4401 `
  -L 4402:127.0.0.1:4402 `
  -L 4403:127.0.0.1:4403 `
  -L 4404:127.0.0.1:4404 `
  -L 4414:127.0.0.1:4414 `
  -L 4405:127.0.0.1:4405 `
  root@<your-server-hostname>
```
Then in a second PowerShell tab inside your local `shoal` checkout:
```powershell
go run .\cmd\shoal discover probe -bmc-url http://127.0.0.1:8001 -bmc-user admin -bmc-pass shoal-lab-password
```

#### macOS / Linux (`bash` / `zsh`)
```bash
ssh -N -o ServerAliveInterval=30 \
  -L 8088:192.168.124.1:8088 \
  -L 3000:127.0.0.1:3000 \
  -L 9001:127.0.0.1:9001 \
  root@<your-server-hostname>
```
- **Shoal HTTP API:** `http://localhost:8088/v1/...`
- **Grafana (Traces / Metrics / Logs):** `http://localhost:3000` (default login: `admin` / `admin`)
- **SeaweedFS S3 Filer:** `http://localhost:9001`

---

## 4. Storage Layout & Companion Services (`/srv/shoal-lab`)

### Storage Hierarchy
`role: host_storage` verifies `lab_storage_device` (`/dev/sda`) does **not** back `/`, `/boot`, or `[SWAP]`, formats it as `ext4` (`LABEL=shoal-lab`), mounts it by `UUID` in `/etc/fstab` at `/srv/shoal-lab`, and relocates Docker's `data-root` there so `/` stays tiny:

```text
/srv/shoal-lab/
├── certs/                        # Self-signed TLS cert & key for 127.0.0.1:5000 OCI registry
├── debug/
│   ├── iso/                      # Opt-in SHOAL_ISO_DEBUG_DIR (.iso + .layout.txt dumps)
│   └── sol/                      # SHOAL_SOL_DEBUG_DIR (raw per-session SOL byte captures)
├── docker/                       # Docker container layers & Buildx cache
├── isos/                         # SHOAL_ISO_DIR
│   ├── shoal-live-amd64.iso      # Built dual-boot (UEFI + BIOS) Shoal live ISO
│   ├── sparse-64m-test.raw.gz    # Fast 64 MiB compressed raw image for quick image_write tests
│   ├── sparse-5gib-multiextent.raw # >4 GiB sparse file (~0 physical bytes) for ISO9660 Level 3 tests
│   ├── ubuntu-24.04-cloudimg-amd64.raw.gz     # Converted Ubuntu 24.04 Cloud raw.gz (stream-image + CIDATA)
│   ├── ubuntu-24.04-live-server-amd64.iso     # Official Ubuntu 24.04 Subiquity ISO (media.compose-iso)
│   ├── flatcar_production_image.bin.bz2       # Official Flatcar image (stream-image + Ignition)
│   └── firmware/mock-nic-fw-1.0.bin           # Sample 64 KiB payload for SimpleUpdate & /cdrom/payloads/
├── libvirt/
│   ├── images/                   # Per-node .qcow2 disks (shoal-pool; shared with sushy-tools)
│   └── nvram/                    # Per-node writable OVMF_VARS_4M[.ms].fd UEFI NVRAM stores
├── live-images/
│   └── containers-<hash>/        # Content-addressed extracted shoal-live-image-amd64.tar.gz
├── live-image-current -> ...     # Atomic symlink backing SHOAL_LIVE_IMAGE_DIR
├── services/                     # Ansible-rendered docker-compose.yml, sushy-conf.py, auth.htpasswd
├── shoal-data/                   # SHOAL_DATA_DIR (devices, jobs, events, knowledge/, scripts/, bundles/, caches)
└── switch/                       # Linux VRF switch sandbox (role: switch_lab)
    ├── flash.img                 # 64 MiB loopback ext4 backing constrained switch flash
    ├── flash/                    # Mounted ext4 flash (ENOSPC-enforced)
    ├── run/                      # 128 MiB tmpfs scratch mount
    └── logs/                     # Switch lab proxy/artifact server logs
```

### Companion Services & Default Endpoints

| Service | Host Bind Address | Default Credentials | Role in Lab |
|---|---|---|---|
| **`shoal-lab.service`** (`systemd`) | `192.168.124.1:8088` | Open *(or set `SHOAL_API_TOKEN`)* | Runs `shoal serve` (`/v1/*`, `/iso/*`, `VirtualISO`) |
| **`shoal-sol-mux.service`** (`systemd`) | `127.0.0.1:4401..4405`, `:4414` | Loopback only | Always-on BMC SOL multiplexer bridging TCP `tcp_sol` to QEMU UNIX UART sockets across `PowerState=Off`, `ForceRestart`, and `PowerCycle` |
| **`sushy-tools`** (Docker) | `127.0.0.1:8001`<br>`192.168.124.1:8001` | `admin` / `shoal-lab-password` | DMTF Redfish BMC emulator driving `libvirtd` Virtual Media, Boot Override & Power |
| **`oci-registry`** (`registry:2` TLS) | `127.0.0.1:5000` | None *(TLS trusted via `/etc/docker/certs.d` + `SHOAL_OCI_INSECURE=true`)* | Hosts Tier-1 hardware action containers (seeded with `127.0.0.1:5000/shoal/mock-hw-tool:1.0`) |
| **`s3-store`** (`seaweedfs` S3, enabled by default) | `127.0.0.1:9000` (S3)<br>`127.0.0.1:9001` (Filer UI) | `shoaladmin` / `shoal-minio-password` | Bucket `shoal-artifacts` + `/usr/local/bin/shoal-s3-tool` for S3 SigV4 presigned URLs & `ETag` `ArtifactRef` caching |
| **`otel-lgtm`** (Docker, enabled by default) | `127.0.0.1:4318` (OTLP/HTTP)<br>`127.0.0.1:3000` (Grafana) | `admin` / `admin` | OpenTelemetry Collector + Tempo + Prometheus + Loki + Grafana |
| **`shoal-switch-lab-net.service`** (`systemd`) | `shoal-switch` netns (`vrf-ctrl` `10.60.1.0/24`, `mgmt` `10.60.2.0/24`, `vrf-art` `10.60.3.0/24`) | Isolated netns | Creates Linux VRFs (`tcp_l3mdev_accept=0`), `64 MiB` loopback `ext4` flash, and `128 MiB` `tmpfs` scratch |
| **`shoal-switch-lab-proxy.service`** (`systemd`) | `10.60.3.1:9080` (Range + `ETag`), `10.60.1.1:19081`, `10.60.2.1:19082`, `192.168.124.1:{8089,18089}` | Loopback / VRF / air-gap bridge | Serves RFC 9110 Range fixtures + `/srv/shoal-lab/isos`, proxies `sushy-tools`/`shoal-sol-mux`/SeaweedFS S3 across VRFs, and forwards `shoal-sushy-tools` → `mgmt` `/iso/*` |

---

## 5. Virtual Bare-Metal Hardware Fleet (`lab_nodes`)

`role: libvirt_infra` defines 5 virtual servers spanning **4 hardware archetypes** tailored to physical BMC/server quirks across current code and `docs/design/`:

| Node Name | Archetype | Firmware | vCPU / RAM | Storage & Optical Topology | NIC | TCP SOL (`127.0.0.1`) | Target Scenarios |
|---|---|---|---|---|---|---|---|
| **`shoal-uefi-1`** | `uefi` | OVMF UEFI | 4 / 4 GiB | 40G SATA (`ahci`) + SATA CD | `e1000e` | `:4401` (`ttyS0`) | Default smoke node; Ubuntu 24.04, Flatcar, Cloudbase Windows (inbox AHCI + Intel `e1000e` drivers) |
| **`shoal-uefi-2`** | `uefi` | OVMF UEFI | 4 / 4 GiB | 40G VirtIO (`vda`) + SATA CD | `virtio` | `:4402` (`ttyS0`) | Concurrent multi-node & adaptive guidance/script replay testing; Linux VirtIO path |
| **`shoal-secboot-1`** | `uefi-secboot` | OVMF **Secure Boot** (`.ms.fd` + SMM) | 4 / 8 GiB | 64G SATA (`ahci`) + SATA CD | `e1000e` | `:4403` (`ttyS0`) | **VMware ESXi 8 & ESX 9** (UEFI-only + Secure Boot + inbox `vmw_ahci`/`e1000e` — ESXi lacks VirtIO!) |
| **`shoal-hw-1`** | `hw-realism` | OVMF UEFI | 4 / 6 GiB | • 32G SCSI (`DELL` / `DELLBOSS VD`)<br>• 120G SCSI (`HPE` / `LOGICAL VOLUME`)<br>• 200G PCIe **NVMe** (`/dev/nvme0n1`)<br>• Empty SATA DVD (`/dev/sr0`) + SCSI Virtual Media CD (`/dev/sr1`) | `e1000e` | `:4404` (`ttyS0`)<br>`:4414` (`ttyS1` / `COM2`) | `select_disk` (`model_glob`, `smallest`, `transport: nvme\|sas`), `/dev/sr1` optical polling, Dell iDRAC `COM2` (`ttyS1`) SOL, deep `inspect` |
| **`shoal-bios-1`** | `bios` | Legacy SeaBIOS | 2 / 2 GiB | 20G VirtIO (`vda`) + SATA CD | `virtio` | `:4405` (`ttyS0`) | Legacy BIOS (`isolinux` Boot Info Table) El Torito regression testing |

> **Why `shoal-hw-1` puts Virtual Media on `/dev/sr1`:** `sushy-tools` inserts media into the *first* `<disk device='cdrom'>` in the domain XML (`bus='scsi'`), while Linux probes the PCI `ahci` controller (`bus='sata'`, placed second in XML and left empty) earlier than `virtio_scsi` — placing an empty physical drive at `/dev/sr0` and the Virtual Media ISO at `/dev/sr1`, matching physical HPE/Dell servers with internal DVD drives ([live-image.md](../docs/live-image.md)).

---

## 6. Day-2 Operational Playbooks & Ansible Tags

All commands below assume `ANSIBLE_CONFIG=lab/ansible/ansible.cfg -i lab/ansible/inventory/local.yml` when run from the repository root (substitute `hosts.yml` when running remotely):

### Factory-Reset Nodes (`reset-nodes.yml`, ~2 seconds)
Destroys running VMs, recreates blank `.qcow2` disks, **and overwrites UEFI/SecureBoot `_VARS.fd` NVRAM from clean OVMF templates** so stale `Boot0001` OS boot entries never carry over between runs:

```bash
# Reset all 5 nodes:
ANSIBLE_CONFIG=lab/ansible/ansible.cfg ansible-playbook -i lab/ansible/inventory/local.yml lab/ansible/playbooks/reset-nodes.yml

# Reset specific node(s) only:
ANSIBLE_CONFIG=lab/ansible/ansible.cfg ansible-playbook -i lab/ansible/inventory/local.yml lab/ansible/playbooks/reset-nodes.yml \
  -e target_nodes=shoal-uefi-1,shoal-hw-1
```

### Rebuild `shoal` & Live Image After Code Edits (`rebuild-shoal.yml`, ~10–20s)
Recompiles `/usr/local/bin/shoal` and `/usr/local/bin/shoal-agent`. Rebuilds `live-image/` via Docker Buildx **only** if files under `live-image/`, `cmd/shoal-agent/`, or `internal/agent/` changed (or pass `-e force_live_image=true`), extracts into a new `/srv/shoal-lab/live-images/<flavor>-<hash>/` directory, atomically flips `/srv/shoal-lab/live-image-current`, and restarts `shoal-lab.service`:

```bash
ANSIBLE_CONFIG=lab/ansible/ansible.cfg ansible-playbook -i lab/ansible/inventory/local.yml lab/ansible/playbooks/rebuild-shoal.yml
```

### Run Full Automated Verification (`smoke-test.yml`, 9 layers)
Runs 9 layers sequentially across unit/integration tests, live KVM provisioning (`shoal-uefi-1`), and Phases 1–6:
1. `go vet ./...` + `go test ./...`
2. `go test ./internal/common/redfish -tags=integration -count=1 -v` against live `sushy-tools`
3. Live Primitives Kernel + `shoal-guestd` SOL RPC E2E job on `shoal-uefi-1`: leases an `AgentJob`, pulls `127.0.0.1:5000/shoal/mock-hw-tool:1.0` (`blob pull-oci`), stages `sparse-64m-test.raw.gz` (`blob fetch`), boots the zero-copy `VirtualISO` (`guest boot-live`), runs the air-gapped Podman container (`guest exec`), reads `/shoal/work/vars.json` (`guest get-file`), streams the `.raw.gz` image to the detected disk (`guest stream-image`), runs `verify inband` + `media eject` + `verify bmc-hygiene`, and completes with a `VerificationReceipt`
4. Phase 1 deterministic kernel API/MCP/CLI parity (`console_screenshot`, removed `/v1/discover/confirm`, `422` ingest validation)
5. Phase 2 declarative vendor behavior profile CRUD, match, MCP resource (`shoal://vendors/{id}`), live hot-override & fallback
6. Phase 3 scoped RBAC, device labels, MCP `whoami`/filtering, and append-only audit log verification
7. Phase 4 `dual` guest transport over the live transit NIC, `blob:<id>` HTTPS streaming, >128 KiB stdout, SOL fallback, and BYO-iPXE `/v1/boot/*`
8. Phase 5 Secure Boot + `dm-verity` `shoal-live`, `swtpm` TPM 2.0 attestation on `shoal-secboot-1`, CC probe, HW trust bundle, and NIST SP 800-88 sanitization certificate
9. Phase 6 Switch VRF Test Lab (`switch-lab.yml`), `ETag` drift rejection, and live KVM pass-through boot of `shoal-uefi-1` with 0 bytes cached on flash

```bash
ANSIBLE_CONFIG=lab/ansible/ansible.cfg ansible-playbook -i lab/ansible/inventory/local.yml lab/ansible/playbooks/smoke-test.yml
```

### Run Full OS Provisioning Tests (`os-provision-test.yml`)
Tests real upstream bare-metal OS installs across both the OOB-only SOL path (`transport=sol`) and the in-band HTTPS/dual guest transport paths (`transport=https` and `transport=dual`), including enforcing UEFI Secure Boot, `dm-verity`, and `swtpm` TPM 2.0 measured-boot attestation gating (`attest.tpm` before streaming OS):
- `ubuntu_sol` / `ubuntu_https` on `shoal-uefi-1` (SATA/`e1000e`)
- `ubuntu_secboot_sol` / `ubuntu_secboot_https` on `shoal-secboot-1` (enforcing OVMF Secure Boot + `swtpm`, `secure_boot=true`, `attest_policy=os-prov-secboot-tpm`)
- `flatcar_sol` / `flatcar_dual` on `shoal-uefi-2` (VirtIO + `swtpm`, `attest_policy=os-prov-tpm-measured`)

Each scenario factory-resets the target VM, runs the Layer 0 Operator Script with configurable `transport` / `net_*` / `secure_boot` / `attest_policy` parameters, verifies attestation receipts and RPC transport routing in `guest.rpc_completed`, reboots from local disk, and confirms the OS login prompt over SOL:

```bash
ANSIBLE_CONFIG=lab/ansible/ansible.cfg ansible-playbook -i lab/ansible/inventory/local.yml lab/ansible/playbooks/os-provision-test.yml
```

Run a subset with `-e os_provision_scenarios=ubuntu_secboot_sol,ubuntu_secboot_https` (available: `ubuntu_sol`, `ubuntu_https`, `ubuntu_secboot_sol`, `ubuntu_secboot_https`, `flatcar_sol`, `flatcar_dual`).

### Run S4 Scale Stress (`scale-stress.yml`)
Exercises concurrent mock-BMC polling, staggered inspect/sanitize waves on dedicated `s4-stress-*` devices, live `shoal db backup`, retention pruning, and restart `ReconcileOrphans` recovery. The playbook leaves `shoal-uefi-1` and `shoal-secboot-1` in place.

```bash
ANSIBLE_CONFIG=lab/ansible/ansible.cfg ansible-playbook -i lab/ansible/inventory/local.yml lab/ansible/playbooks/scale-stress.yml
```

### Converge & Verify Switch VRF Lab (`switch-lab.yml`)
Converges the `switch_lab` role and validates the isolated `shoal-switch` netns (`vrf-ctrl`, `mgmt`, `vrf-art`, `tcp_l3mdev_accept=0`), `64 MiB` `ext4` flash `ENOSPC` enforcement, `128 MiB` `tmpfs` scratch, RFC 9110 Range `206` + `ETag` serving (including `oversize-flash-80m.raw`), negative cross-VRF isolation, live `mgmt` → `sushy-tools` / `vrf-art` → `/srv/shoal-lab/isos` + SeaweedFS S3 wiring, `shoal-sushy-tools` → `mgmt`-VRF listener proxy, and the Go `e2e_switch` suite (`test/e2e/switch_lab_test.go`):

```bash
ANSIBLE_CONFIG=lab/ansible/ansible.cfg ansible-playbook -i lab/ansible/inventory/local.yml lab/ansible/playbooks/switch-lab.yml

# Optional: also define a real SONiC virtual switch (`sonic-vs`) KVM VM:
ANSIBLE_CONFIG=lab/ansible/ansible.cfg ansible-playbook -i lab/ansible/inventory/local.yml lab/ansible/playbooks/switch-lab.yml \
  -e lab_enable_sonic_vs=true
```

### Selective `site.yml` Tags
```bash
ANSIBLE_CONFIG=lab/ansible/ansible.cfg ansible-playbook -i lab/ansible/inventory/local.yml lab/ansible/site.yml --tags services
# Available tags: security, storage, toolchain, libvirt, vms, services, shoal, live_image, media, switch
```

---

## 7. Testing Guide: Current Codebase

Load the lab environment variables in any shell on the server to use the `shoal` CLI directly against the lab stores and BMC defaults:

```bash
set -a && source /etc/shoal/lab.env && set +a
```

### 1. Discover & Observe a Virtual BMC Node
```bash
# Probe sushy-tools Redfish BMC and persist device + encrypted/file secret:
shoal discover probe \
  -bmc-url http://127.0.0.1:8001 \
  -bmc-user admin \
  -bmc-pass shoal-lab-password

# Poll SEL, sensors, firmware inventory, and power state:
shoal observe poll -device-id shoal-uefi-1 -bmc-url http://127.0.0.1:8001
shoal observe status -device-id shoal-uefi-1 -events 10
```

### 2. Interactive `shoal-guestd` Boot + Air-Gapped OCI Container + Disk Stream
With `shoal-lab.service` running (`SHOAL_LIVE_IMAGE_DIR=/srv/shoal-lab/live-image-current`), drive a live provisioning flow over the Primitives Kernel CLI:

```bash
JOB_ID="$(shoal job start \
  -device shoal-uefi-1 \
  -system-id shoal-uefi-1 \
  -bmc-url http://127.0.0.1:8001 \
  -serial-target 127.0.0.1:4401 \
  -intent "Interactive lab test on shoal-uefi-1" \
  -allow-disruptive \
  -allow-destructive | jq -r '.job.job_id')"

OCI_BLOB="$(shoal blob pull-oci -job "$JOB_ID" -image 127.0.0.1:5000/shoal/mock-hw-tool:1.0 | jq -r '.blob.blob_id')"
IMG_BLOB="$(shoal blob fetch -job "$JOB_ID" -source sparse-64m-test.raw.gz | jq -r '.blob.blob_id')"

shoal guest boot-live -job "$JOB_ID" \
  -overlay "oci/mock_hw_tool.tar=${OCI_BLOB}" \
  -overlay "images/smoke.raw.gz=${IMG_BLOB}"

shoal guest exec -job "$JOB_ID" -container /cdrom/oci/mock_hw_tool.tar -- /usr/local/bin/mock-hw-tool
DISK="$(shoal guest get-file -job "$JOB_ID" -path /shoal/work/vars.json | jq -r '.response.content_base64' | base64 -d | jq -r '.DETECTED_DISK')"
shoal guest stream-image -job "$JOB_ID" -src /cdrom/images/smoke.raw.gz -dst "$DISK"

shoal verify inband -job "$JOB_ID" -check "file_exists:/shoal/work/vars.json" -check "json_valid:/shoal/work/vars.json"
shoal media eject -job "$JOB_ID"
shoal verify bmc-hygiene -job "$JOB_ID"
shoal job complete -job "$JOB_ID" -summary "Verified live-image + OCI container + disk stream"
```

### 3. Running `shoal serve` Interactively During Development
Whenever you want to run `go run ./cmd/shoal serve` in your terminal with breakpoints or custom flags, stop the background `systemd` unit first so port `192.168.124.1:8088` is free:

```bash
sudo systemctl stop shoal-lab
set -a && source /etc/shoal/lab.env && set +a
go run ./cmd/shoal serve -addr 192.168.124.1:8088 -iso-dir /srv/shoal-lab/isos

# Re-enable background service when finished:
sudo systemctl start shoal-lab
```

---

## 8. Testing Guide: Primitives Kernel & `docs/design/` Architecture Suite

Every piece of infrastructure needed for [`docs/primitives-kernel.md`](../docs/primitives-kernel.md) and the [`docs/design/`](../docs/design/) suite is pre-provisioned by `site.yml`:

| Document | Lab Resources Ready to Test Against | How to Validate in This Lab |
|---|---|---|
| **[primitives-kernel.md](../docs/primitives-kernel.md)** & **[primitives-foundation-and-playbooks.md](../docs/design/primitives-foundation-and-playbooks.md)**<br>*(Capability Kernel, `shoal-guestd`, Event Log, Guidance Store & Script/Bundle Store)* | • `shoal-hw-1` (`32G DELLBOSS VD` + `120G LOGICAL VOLUME` + `200G NVMe`, `:4404` `tcp_sol`)<br>• `shoal-uefi-2` (`40G VirtIO` `/dev/vda`, `:4402` `tcp_sol`)<br>• `127.0.0.1:5000/shoal/mock-hw-tool:1.0` | Source `/etc/shoal/lab.env` and drive full provisioning via `shoal job start`, `shoal redfish map`, `shoal blob {fetch,pull-oci}`, `shoal guest boot-live`, `shoal guest exec` (`lsblk -J` + Podman `-container`), `shoal guest {stream-image,put-file,get-file}`, `shoal verify {inband,boot-evidence,bmc-hygiene}`, `shoal guidance {save,feedback}`, and `shoal job complete` (or point Gemini CLI directly at `shoal`). |
| **[os-provisioning-recipes.md](../docs/design/os-provisioning-recipes.md)**<br>*(ESXi 8, ESX 9, Cloudbase Windows, Ubuntu 24.04, Flatcar)* | • `shoal-secboot-1` (`OVMF_CODE_4M.ms.fd` + AHCI + `e1000e`)<br>• `/srv/shoal-lab/isos/ubuntu-24.04-live-server-amd64.iso`<br>• `/srv/shoal-lab/isos/ubuntu-24.04-cloudimg-amd64.raw.gz`<br>• `/srv/shoal-lab/isos/flatcar_production_image.bin.bz2`<br>• `/srv/shoal-lab/isos/sparse-5gib-multiextent.raw` (>4 GiB) | • **Vendor ISO Overlay:** Inspect & overlay ESXi 8 / ESX 9 or Ubuntu Subiquity ISOs via `shoal blob inspect-iso` + `shoal media compose-iso -base <blob>` and boot on `shoal-secboot-1`.<br>• **Live-Image Streaming:** Boot `shoal guest boot-live` with `sparse-5gib-multiextent.raw` (>4 GiB ISO9660 Level 3), `ubuntu-24.04-cloudimg-amd64.raw.gz` (`CIDATA`), or `flatcar_production_image.bin.bz2` (`PARTLABEL=OEM` `config.ign`). |
| **[firmware-and-config.md](../docs/design/firmware-and-config.md)**<br>*(OOB Redfish + In-Band Payloads & `flash_lock`)* | • `/srv/shoal-lab/isos/firmware/mock-nic-fw-1.0.bin`<br>• `sushy-tools` `Bios` & `Systems.Reset` (`PowerCycle`)<br>• Pure-Go Redfish simulator (`internal/common/redfish/fake.go`) | • Test zero-copy `-overlay payloads/mock_nic_fw.bin=<blob>` + `shoal guest exec -firmware-flash` (verifying `flash_lock` rejects `ForceOff` mid-flash) and multi-boot `PowerCycle` flows.<br>• Use `blob.expose` + `redfish.request` + `redfish.wait-task -bmc-reboot-expected` against the Redfish simulator for vendor `SimpleUpdate` & BMC self-reset windows. |
| **[resilience-and-failure-modes.md](../docs/design/resilience-and-failure-modes.md)**<br>*(Crash Recovery, Drain, Symlink Upgrades & `blobstore` Cache)* | • `shoal-lab.service` (`SIGTERM` / `SIGKILL` control)<br>• Versioned `/srv/shoal-lab/live-image-current` symlink<br>• `s3-store` (`http://127.0.0.1:9000`) + `/usr/local/bin/shoal-s3-tool` | • Mint AWS SigV4 presigned URLs via `shoal-s3-tool presign sparse-64m-test.raw.gz 3600` and test `shoal blob fetch` singleflight pull, `sha256` gating, and query-string redaction.<br>• Test `rebuild-shoal.yml -e force_live_image=true` atomic symlink swaps and `SIGKILL` / `SIGTERM` recovery on `shoal-lab.service`. |
| **[app-observability.md](../docs/design/app-observability.md)**<br>*(Pure-Go OTLP Traces, `/metrics` & Correlated `slog`)* | • `otel-lgtm` (`OTLP/HTTP` at `http://127.0.0.1:4318`, Grafana at `http://127.0.0.1:3000`)<br>• `SHOAL_OTLP_ENDPOINT` pre-set in `/etc/shoal/lab.env` | Inspect `/metrics` in Prometheus and job span waterfalls in Grafana (`localhost:3000` → Explore → **Tempo**) alongside `shoal events since` / `history`. |
| **[live-image.md](../docs/live-image.md)**<br>*(Boot Pipeline, `/dev/sr*` Polling & Dual UARTs)* | • `shoal-hw-1` (empty SATA DVD + SCSI Virtual Media CD, `:4404` `ttyS0` + `:4414` `ttyS1`) | Boot `shoal-hw-1` via `shoal guest boot-live` to verify 30s `/dev/sr*` enumeration, `virtio_pci` + NVMe + SCSI discovery, and air-gapped Podman execution. |
| **[switch-deployment.md](../docs/design/switch-deployment.md)**<br>*(SONiC & Open-Source Linux Whitebox VRF Deployment)* | • `shoal-switch` netns (`vrf-ctrl`, `mgmt`, `vrf-art`, `tcp_l3mdev_accept=0`)<br>• `64 MiB` `ext4` flash + `128 MiB` `tmpfs` under `/srv/shoal-lab/switch/`<br>• Optional `shoal-sonic-1` (`sonic-vs`) KVM VM | Run `lab/ansible/playbooks/switch-lab.yml` to verify VRF isolation, `SO_BINDTODEVICE` split listeners, `ENOSPC` flash limits, Range `206` + `ETag` pass-through against `oversize-flash-80m.raw`, and `sushy-tools`/SeaweedFS wiring (add `-e lab_enable_sonic_vs=true` for `sonic-vs`). |

---

## 9. Configuration Reference (`group_vars/all.yml`)

All defaults live in [`lab/ansible/group_vars/all.yml`](ansible/group_vars/all.yml) and can be overridden in `inventory/hosts.yml` or via `-e key=value`:

| Variable | Default | Description |
|---|---|---|
| `lab_format_storage_device` | `false` | Format and mount `lab_storage_device` at `lab_root_dir` (guarded against `/` & `[SWAP]`; opt in for dedicated scratch disks) |
| `lab_storage_device` | `/dev/sda` | Dedicated raw SSD block device when `lab_format_storage_device: true` |
| `lab_root_dir` | `/srv/shoal-lab` | Root path for all VM images, ISOs, Docker data, and Shoal stores |
| `go_version` | `"1.26.0"` | Pinned Go toolchain installed to `/usr/local/go` on Ubuntu (`pacman` installs system `go` on Arch/CachyOS) |
| `lab_ovmf_*_path` | `""` | Optional overrides for `code`, `vars`, `secboot_code`, and `secboot_vars` firmware paths (auto-detected across Ubuntu & Arch/CachyOS) |
| `lab_enable_ufw` | `true` | Configure UFW (`22/tcp` allowed on public NIC; lab bridges isolated) |
| `lab_airgap_bridge_ip` | `192.168.124.1` | Host IP on isolated `virbr-shoal0` bridge (no DHCP/NAT) |
| `lab_bmc_port` / `lab_bmc_user` / `lab_bmc_password` | `8001` / `admin` / `shoal-lab-password` | `sushy-tools` Redfish listen port and Basic Auth credentials |
| `lab_registry_addr` | `127.0.0.1:5000` | Local TLS OCI v2 registry address |
| `lab_enable_minio` | `true` | Run local MinIO S3 server (`127.0.0.1:9000` / `:9001`) |
| `lab_enable_observability` | `true` | Run `grafana/otel-lgtm` (`127.0.0.1:4318` OTLP/HTTP, `:3000` Grafana) |
| `lab_manage_shoal_service` | `true` | Install and run `shoal-lab.service` via `systemd` |
| `lab_live_image_flavor` | `containers` | `containers` (Debian `glibc` + `podman` squashfs) or `slim` (initramfs only) |
| `lab_seed_upstream_os_images` | `true` | Download Ubuntu 24.04 Cloud `.raw.gz`, Ubuntu Live-Server `.iso`, and Flatcar `.bin.bz2` |
| `lab_download_ubuntu_live_iso` | `true` | Toggle the ~2.6 GB Ubuntu Live-Server ISO download independently |
| `lab_nodes` | *(5 VMs)* | Declarative list of KVM bare-metal test nodes (CPU, RAM, firmware, disks, UARTs) |
| `lab_enable_switch_lab` | `true` | Converge the `shoal-switch` Linux VRF sandbox via `role: switch_lab` |
| `lab_switch_dir` | `"{{ lab_root_dir }}/switch"` | Root directory for switch sandbox `flash.img`, `flash/`, `run/`, and `logs/` |
| `lab_switch_netns` | `shoal-switch` | Isolated Linux network namespace for VRF switch testing |
| `lab_switch_flash_mb` | `64` | Size of loopback `ext4` mount simulating constrained switch flash |
| `lab_switch_tmpfs_mb` | `128` | Size of `tmpfs` scratch mount (`/run/shoal` equivalent) |
| `lab_switch_iso_proxy_port` | `8089` | Host port forwarding `shoal-sushy-tools` → `shoal-switch` `mgmt` `/iso/*` listener |
| `lab_enable_sonic_vs` | `false` | Opt in to defining a real SONiC virtual switch (`sonic-vs`) KVM VM |
| `lab_sonic_vs_branch` | `"202411"` | SONiC Azure Pipelines branch used when downloading `sonic-vs.img.gz` |
| `lab_sonic_vs_image_path` | `""` | Optional local path to a pre-downloaded `sonic-vs.img.gz` archive |
| `lab_sonic_vs_vm_name` | `shoal-sonic-1` | Libvirt domain name for the optional SONiC virtual switch VM |

---

## 10. Diagnostics, Debugging & Teardown

### Useful Diagnostic Commands
```bash
# Tail Shoal control-plane logs:
journalctl -u shoal-lab -f

# Inspect generated VirtualISO sector maps & contents:
# (Pass `"debug_save_iso": true` on a job with SHOAL_ISO_DEBUG_DIR=/srv/shoal-lab/debug/iso)
xorriso -indev /srv/shoal-lab/debug/iso/<job-id>.iso -report_el_torito plain

# Inspect raw captured SOL console bytes for every session:
ls -lh /srv/shoal-lab/debug/sol/

# Inspect libvirt VMs and Redfish Systems:
virsh list --all
curl -s -u "admin:${LAB_PASS}" http://127.0.0.1:8001/redfish/v1/Systems | jq .

# Inspect companion Docker containers:
docker compose -f /srv/shoal-lab/services/docker-compose.yml ps

# Inspect Switch VRF sandbox status, services, and re-run verification:
systemctl status shoal-switch-lab-net shoal-switch-lab-proxy
journalctl -u shoal-switch-lab-proxy -n 50 --no-pager
sudo ip netns exec shoal-switch ip -br addr
sudo /usr/local/bin/shoal-switch-setup verify /etc/shoal/switch-lab-runtime.env
```

### Teardown
```bash
# Stop shoal-lab + companion containers and undefine all VMs (keeps cached OS images):
ANSIBLE_CONFIG=lab/ansible/ansible.cfg ansible-playbook -i lab/ansible/inventory/local.yml lab/ansible/playbooks/teardown.yml

# Also wipe /srv/shoal-lab/shoal-data state stores:
ANSIBLE_CONFIG=lab/ansible/ansible.cfg ansible-playbook -i lab/ansible/inventory/local.yml lab/ansible/playbooks/teardown.yml -e purge_lab_data=true
```
