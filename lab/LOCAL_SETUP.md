# Local KVM Lab Setup & Verification Runbook

Step-by-step commands to bootstrap, converge, and verify the Shoal KVM virtual bare-metal lab on an x86_64 Linux host using **Ubuntu (`apt`)** or **Arch/CachyOS (`pacman`)**. Run all commands from the repository root.

---

## Prerequisites & Defaults

- **OS & Virtualization:** x86_64 Linux (`apt` or `pacman`) with hardware virtualization exposed at `/dev/kvm` (`ls -l /dev/kvm`).
- **Resources:** Recommended 16+ GiB RAM and 20+ GiB free disk space (40+ GiB if seeding upstream OS images).
- **Privileges:** `sudo` / root access on the host.
- **Safe defaults in [group_vars/all.yml](ansible/group_vars/all.yml):**
  - `lab_format_storage_device: false` — stores lab state under `/srv/shoal-lab` on the existing filesystem without formatting any block devices.
  - Uses the system `go` package on `pacman` hosts (must satisfy `go.mod` `go 1.26.0`) or installs the pinned Go `1.26.0` tarball on `apt` hosts.
  - OVMF firmware paths are auto-detected across `/usr/share/OVMF`, `/usr/share/edk2/x64`, and `/usr/share/edk2-ovmf/x64` in priority order.
- **Smoke-test-first mode (`-e lab_seed_upstream_os_images=false`):**
  - **Will download/build:** OS packages, Docker images (`sushy-tools`, `registry:2`, `seaweedfs`, `grafana/otel-lgtm`), the `shoal-live` Buildx bundle, a small mock OCI hardware container, and a 64 MiB sparse `.raw.gz` smoke image.
  - **Will skip for now:** ~3+ GB of upstream Ubuntu and Flatcar OS images.

---

## Step 1 — Bootstrap Ansible & Collections

```bash
sudo ./lab/bootstrap.sh
```

**Verify:**

```bash
ansible-playbook --version
ansible-galaxy collection list -p /usr/share/ansible/collections
```

Expected: `ansible-playbook` prints a version, and the collection list includes `ansible.posix`, `community.general`, and `community.docker`.

---

## Step 2 — Converge the Lab (Smoke-Test-Only)

```bash
sudo ANSIBLE_CONFIG=lab/ansible/ansible.cfg \
  ansible-playbook -i lab/ansible/inventory/local.yml \
  lab/ansible/site.yml \
  -e lab_seed_upstream_os_images=false
```

> **Timing:** First run takes several minutes due to package installs, companion Docker image pulls, and the `shoal-live` Docker Buildx build. Subsequent runs are fast and idempotent.

**Verify:**

```bash
# 1. Go toolchain installed (1.26+)
go version

# 2. Core systemd services active (expect 7x "active")
systemctl is-active docker libvirtd shoal-sol-mux shoal-lab ufw shoal-switch-lab-net shoal-switch-lab-proxy

# 3. Libvirt air-gap and NAT networks active + autostart
sudo virsh net-list --all

# 4. All 5 virtual bare-metal VMs defined:
#    shoal-uefi-1, shoal-uefi-2, shoal-secboot-1, shoal-hw-1, shoal-bios-1
sudo virsh list --all

# 5. Companion Docker containers running
sudo docker compose -f /srv/shoal-lab/services/docker-compose.yml ps

# 6. Shoal control plane and sushy-tools Redfish endpoints healthy
curl -fsS http://192.168.124.1:8088/healthz && echo ""
sudo bash -c 'set -a && source /etc/shoal/lab.env && set +a && curl -fsS -u "admin:${SHOAL_BMC_PASSWORD}" http://127.0.0.1:8001/redfish/v1/Systems' | jq .

# 7. Live-image symlink and smoke media present
ls -la /srv/shoal-lab/live-image-current /srv/shoal-lab/isos/
```

Expected:
- `docker`, `libvirtd`, `shoal-sol-mux`, `shoal-lab`, `ufw`, `shoal-switch-lab-net`, and `shoal-switch-lab-proxy` are all `active`.
- `shoal-airgap` and `shoal-verify-nat` are `active` with `Autostart: yes`.
- All 5 VMs appear in `virsh list --all`.
- `shoal-sushy-tools`, `shoal-oci-registry`, `shoal-s3-store`, and `shoal-otel-lgtm` are `Up`.
- `/healthz` succeeds and Redfish lists all 5 `Systems`.
- `/srv/shoal-lab/live-image-current` points to a `containers-<hash>` directory and `/srv/shoal-lab/isos/` contains `shoal-live-amd64.iso` and `sparse-64m-test.raw.gz`.

---

## Step 3 — Run the 9-Layer Smoke Test

```bash
sudo ANSIBLE_CONFIG=lab/ansible/ansible.cfg \
  ansible-playbook -i lab/ansible/inventory/local.yml \
  lab/ansible/playbooks/smoke-test.yml
```

This resets `shoal-uefi-1` to blank and verifies:
1. **Layer 1:** `go vet ./...` and `go test ./...` across the repository.
   After healthz, the playbook also checks Phase S2B SQLite serve (`shoal.db`, live `shoal db backup`, restart device-count recovery) and Phase S3 SQL cursor pagination, async `inspect-hardware`, and a cold job read after restart. The S3 task upserts dedicated `s3-page-a` / `s3-page-b` devices, then deletes them so later live jobs on `shoal-uefi-1` are not blocked; the lab does not require a pre-existing inventory row.
2. **Layer 2:** Live Redfish `-tags=integration` suite against `sushy-tools`.
3. **Layer 3:** Full live KVM UEFI boot on `shoal-uefi-1` via zero-copy `VirtualISO`, `shoal-guestd` SOL RPC, air-gapped Podman container (`mock-hw-tool`), `stream-image` of `sparse-64m-test.raw.gz`, `verify inband`, `media eject`, `verify bmc-hygiene`, and completion with a `VerificationReceipt`.
4. **Layer 4:** Phase 1 deterministic kernel API/MCP/CLI parity (`console_screenshot` in MCP `tools/list`, removed `/v1/discover/confirm` returns `404`/`405`, incomplete `/v1/discover/ingest` returns `422` with secret redaction, `shoal guide -online`).
5. **Layer 5:** Phase 2 declarative vendor behavior profile CRUD, match, MCP resource (`shoal://vendors/{id}`), live hot-override, and fallback to `generic-redfish`.
6. **Layer 6:** Phase 3 scoped RBAC, device labels (`-label` / `-remove-label`), MCP `whoami`/filtered `device_list`, append-only audit log deny recording with no secret leakage, and clean restoration of anonymous local-dev mode.
7. **Layer 7:** Phase 4 `dual` guest transport over the live `e1000e` transit NIC (`shoal guest boot-live -transport dual -net-mode static`), streaming `blob:<id>` over HTTPS directly to `/dev/sda`, >128 KiB untruncated stdout over HTTPS, transparent SOL fallback on HTTPS disconnect (`guest.transport_fallback`), and BYO-iPXE `/v1/boot/{ipxe,kernel,initrd}` endpoints.
8. **Layer 8:** Phase 5 Confidential Computing, Secure Boot, `dm-verity`, TPM 2.0 attestation (`swtpm` `/dev/tpmrm0` on `shoal-secboot-1`), CC probe, and NIST SP 800-88 `clear` sanitization + Certificate of Sanitization (JSON, Markdown, MCP resources, and `receipt_signing_disabled` warning).
9. **Layer 9:** Phase 6 Switch VRF Test Lab (`switch-lab.yml`): VRF isolation, `64 MiB` flash `ENOSPC`, `ETag` drift rejection, `sushy-tools`/SeaweedFS wiring, `e2e_switch` suite, and live KVM pass-through boot of `shoal-uefi-1` from `shoal-switch` with 0 bytes cached on flash.
10. **S2B / S3:** SQLite operational stores, confined `shoal db backup`, SQL `limit`/`cursor` list pages, async script `202` execution, and completed-job reads after `shoal-lab.service` restart.
11. **S4:** After smoke, run `lab/ansible/playbooks/scale-stress.yml` for concurrent mock-BMC polling, staggered inspect/sanitize waves on `s4-stress-*` fixtures, live `shoal db backup`, retention pruning, and restart orphan recovery. The playbook does not reset or rename `shoal-uefi-1`.

Expected: Playbook finishes with `failed=0` and prints the Layer 3–8 summaries ending with `Layer 8 Secure Boot, dm-verity, swtpm TPM 2.0 attestation, CC probe, and NIST SP 800-88 sanitization passed`.

---

## Step 4 — Verify the Switch VRF Test Lab

```bash
sudo ANSIBLE_CONFIG=lab/ansible/ansible.cfg \
  ansible-playbook -i lab/ansible/inventory/local.yml \
  lab/ansible/playbooks/switch-lab.yml
```

Optional — also define a real SONiC virtual switch (`sonic-vs`) KVM VM:

```bash
sudo ANSIBLE_CONFIG=lab/ansible/ansible.cfg \
  ansible-playbook -i lab/ansible/inventory/local.yml \
  lab/ansible/playbooks/switch-lab.yml \
  -e lab_enable_sonic_vs=true
```

Expected: Playbook finishes with `failed=0`, prints `switch lab verify PASSED`, confirms live wiring (`mgmt` → `sushy-tools`, `vrf-art` → `/srv/shoal-lab/isos` + SeaweedFS S3, `shoal-sushy-tools` → `mgmt`-VRF listener proxy), and passes `TestSwitchLabVRFDialIsolation`, `TestSwitchLabVRFListenIsolation`, and `TestSwitchLabRangePassthroughZeroFlashWrites`.

---

## Step 5 — Verify Repo CI Gates Locally

With Go installed, verify repository hygiene and static checks from the repo root:

```bash
go run ./scripts/repoaudit
go vet ./...
```

Expected: both exit `0` with no errors.

---

## Day-2 Local Developer Workflow

Once the lab is converged, use this loop for day-to-day Go and `live-image/` changes:

```bash
# 1. Fast rebuild of shoal/shoal-agent (+ live-image only when agent/live-image files change)
sudo ANSIBLE_CONFIG=lab/ansible/ansible.cfg \
  ansible-playbook -i lab/ansible/inventory/local.yml \
  lab/ansible/playbooks/rebuild-shoal.yml

# 2. Factory-reset VM disk(s) and UEFI NVRAM (~2s)
sudo ANSIBLE_CONFIG=lab/ansible/ansible.cfg \
  ansible-playbook -i lab/ansible/inventory/local.yml \
  lab/ansible/playbooks/reset-nodes.yml -e target_nodes=shoal-uefi-1

# 3. Re-run the 9-layer smoke test
sudo ANSIBLE_CONFIG=lab/ansible/ansible.cfg \
  ansible-playbook -i lab/ansible/inventory/local.yml \
  lab/ansible/playbooks/smoke-test.yml

# 4. Converge & verify the Linux VRF Switch Test Lab (shoal-switch netns + sushy-tools/SeaweedFS wiring)
sudo ANSIBLE_CONFIG=lab/ansible/ansible.cfg \
  ansible-playbook -i lab/ansible/inventory/local.yml \
  lab/ansible/playbooks/switch-lab.yml

# 5. Phase S4 scale/stress: mock-BMC polling, staggered inspect/sanitize waves,
#    live db backup, retention pruning, and restart orphan recovery.
#    Uses dedicated s4-stress-* devices and does not reset shoal-uefi-1.
sudo ANSIBLE_CONFIG=lab/ansible/ansible.cfg \
  ansible-playbook -i lab/ansible/inventory/local.yml \
  lab/ansible/playbooks/scale-stress.yml

# 6. End-to-end live OS provisioning (requires seeded upstream OS images):
#    Tests Ubuntu 24.04 Cloud (SATA/e1000e + enforcing Secure Boot/swtpm) and
#    Flatcar (VirtIO/swtpm) across both OOB-only SOL (transport=sol) and
#    in-band HTTPS/dual paths with TPM 2.0 measured-boot attestation gating,
#    rebooting from local disk and verifying login prompt over SOL.
sudo ANSIBLE_CONFIG=lab/ansible/ansible.cfg \
  ansible-playbook -i lab/ansible/inventory/local.yml \
  lab/ansible/playbooks/os-provision-test.yml

# Optional: also define a real SONiC virtual switch (`sonic-vs`) KVM VM:
sudo ANSIBLE_CONFIG=lab/ansible/ansible.cfg \
  ansible-playbook -i lab/ansible/inventory/local.yml \
  lab/ansible/playbooks/switch-lab.yml \
  -e lab_enable_sonic_vs=true
```

### Interactive CLI & Foreground Debugging

- **Run `shoal` CLI against the running `shoal-lab.service`:**
  ```bash
  set -a && source /etc/shoal/lab.env && set +a
  shoal primitives list
  ```
- **Run `shoal serve` directly in a terminal:**
  ```bash
  sudo systemctl stop shoal-lab
  set -a && source /etc/shoal/lab.env && set +a
  go run ./cmd/shoal serve -addr 192.168.124.1:8088 -iso-dir /srv/shoal-lab/isos
  # When finished:
  sudo systemctl start shoal-lab
  ```
- **Tear down services and VMs (keeps cached images under `/srv/shoal-lab`):**
  ```bash
  sudo ANSIBLE_CONFIG=lab/ansible/ansible.cfg \
    ansible-playbook -i lab/ansible/inventory/local.yml \
    lab/ansible/playbooks/teardown.yml
  ```

---

## Step 6 — Optional / Follow-Up Steps

### Seed Upstream OS Images (~3+ GB)

When ready for full OS provisioning tests (Ubuntu 24.04 Cloud, Ubuntu Live-Server ISO, Flatcar):

```bash
sudo ANSIBLE_CONFIG=lab/ansible/ansible.cfg \
  ansible-playbook -i lab/ansible/inventory/local.yml \
  lab/ansible/site.yml --tags media
```

### Non-Root `docker` / `virsh` / `kvm` Access

```bash
sudo usermod -aG docker,libvirt,kvm "$USER"
```

Log out and back in for the new group memberships to take effect.

### Keep VMs Running With Laptop Lid Closed

For laptop hosts used as a headless lab:

```bash
sudo mkdir -p /etc/systemd/logind.conf.d
sudo tee /etc/systemd/logind.conf.d/shoal-lid.conf >/dev/null <<'EOF'
[Login]
HandleLidSwitch=ignore
HandleLidSwitchExternalPower=ignore
EOF
sudo systemctl restart systemd-logind
```

*(Note: restarting `systemd-logind` may log out graphical sessions on some setups; apply when no desktop work is unsaved.)*

---

## Troubleshooting

1. **`detect_ovmf.yml` fails to locate an OVMF file:**
   ```bash
   # Debian/Ubuntu:
   dpkg -L ovmf | grep -i ovmf

   # Arch/CachyOS:
   pacman -Ql edk2-ovmf | grep -i ovmf
   ```
   Set `lab_ovmf_code_path`, `lab_ovmf_vars_path`, `lab_ovmf_secboot_code_path`, and/or `lab_ovmf_secboot_vars_path` in [group_vars/all.yml](ansible/group_vars/all.yml) (or pass them via `-e`).

2. **`sushy-tools` cannot reach `shoal serve` (`192.168.124.1:8088`):**
   ```bash
   sudo ufw status verbose
   sudo journalctl -u shoal-lab -n 50 --no-pager
   ```
   Confirm UFW allows inbound traffic on `virbr-shoal0` and to `192.168.124.1:8088/tcp`, and that `shoal-lab` is listening on `192.168.124.1:8088`.

3. **`virsh net-start` fails with a firewall / `nftables` error:**
   ```bash
   sudo journalctl -u libvirtd -n 50 --no-pager
   grep -v '^\s*#' /etc/libvirt/network.conf | grep -v '^$'
   ```
   Check whether libvirt's configured `firewall_backend` conflicts with the host's `ufw`/`nftables` setup.
