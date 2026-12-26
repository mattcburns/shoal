#!/usr/bin/env bash
# e2e-kvm-setup.sh — Provisions a lightweight UEFI KVM VM, always-on TCP SOL mux,
# sushy-emulator (Redfish VirtualMedia + Power), and virtualbmc (IPMI 2.0 RMCP+)
# for Shoal Tier 2 E2E testing on Ubuntu 24.04 runners or local Linux hosts.
set -euo pipefail

CMD="${1:-setup}"
ENV_OUT="${2:-/tmp/shoal-e2e.env}"

BASE_DIR="/var/lib/libvirt/images/shoal-e2e"
POOL_NAME="shoal-e2e-pool"
VM_NAME="shoal-e2e-uefi"
SECBOOT_VM_NAME="shoal-e2e-secboot"
BMC_PORT="${SHOAL_E2E_BMC_PORT:-18001}"
SERIAL_PORT="${SHOAL_E2E_SERIAL_PORT:-14401}"
SECBOOT_SERIAL_PORT="${SHOAL_E2E_SECBOOT_SERIAL_PORT:-14402}"
IPMI_PORT="${SHOAL_E2E_IPMI_PORT:-6230}"
VENV_DIR="${SHOAL_E2E_VENV:-/opt/shoal-e2e-venv}"

find_ovmf() {
  local pairs=(
    "/usr/share/OVMF/OVMF_CODE_4M.fd:/usr/share/OVMF/OVMF_VARS_4M.fd"
    "/usr/share/OVMF/OVMF_CODE.fd:/usr/share/OVMF/OVMF_VARS.fd"
    "/usr/share/edk2/x64/OVMF_CODE.4m.fd:/usr/share/edk2/x64/OVMF_VARS.4m.fd"
  )
  for pair in "${pairs[@]}"; do
    local code="${pair%%:*}"
    local vars="${pair##*:}"
    if [[ -f "$code" && -f "$vars" ]]; then
      printf '%s:%s\n' "$code" "$vars"
      return 0
    fi
  done
  echo "error: OVMF firmware files not found" >&2
  return 1
}

find_ovmf_secboot() {
  local pairs=(
    "/usr/share/OVMF/OVMF_CODE_4M.ms.fd:/usr/share/OVMF/OVMF_VARS_4M.ms.fd"
    "/usr/share/edk2/x64/OVMF_CODE.secboot.4m.fd:/usr/share/edk2/x64/OVMF_VARS.ms.4m.fd"
  )
  for pair in "${pairs[@]}"; do
    local code="${pair%%:*}"
    local vars="${pair##*:}"
    if [[ -f "$code" && -f "$vars" ]]; then
      printf '%s:%s\n' "$code" "$vars"
      return 0
    fi
  done
  return 1
}

teardown() {
  pkill -f "sushy-emulator.*shoal-e2e" 2>/dev/null || true
  pkill -f "shoal-e2e-sol-mux.py" 2>/dev/null || true
  if [[ -x "${VENV_DIR}/bin/vbmc" ]]; then
    "${VENV_DIR}/bin/vbmc" delete "$VM_NAME" 2>/dev/null || true
  fi
  pkill -f "vbmcd" 2>/dev/null || true
  for vm in "$VM_NAME" "$SECBOOT_VM_NAME"; do
    virsh destroy "$vm" 2>/dev/null || true
    virsh undefine "$vm" --nvram 2>/dev/null || virsh undefine "$vm" 2>/dev/null || true
  done
  virsh pool-destroy "$POOL_NAME" 2>/dev/null || true
  virsh pool-undefine "$POOL_NAME" 2>/dev/null || true
  rm -rf "$BASE_DIR"
}

setup() {
  if [[ ! -e /dev/kvm ]]; then
    echo "error: /dev/kvm is not available on this host" >&2
    exit 1
  fi
  chmod 666 /dev/kvm

  mkdir -p /etc/libvirt
  if ! grep -q '^security_driver = "none"' /etc/libvirt/qemu.conf 2>/dev/null; then
    printf '\nsecurity_driver = "none"\nremember_owner = 0\n' >> /etc/libvirt/qemu.conf
  fi
  systemctl restart libvirtd || service libvirtd restart

  mkdir -p "$BASE_DIR"/{pool,sol,logs,nvram}
  chmod 0777 "$BASE_DIR" "$BASE_DIR/pool" "$BASE_DIR/sol" "$BASE_DIR/logs" "$BASE_DIR/nvram"

  local ovmf_pair ovmf_code ovmf_vars_src ovmf_vars_dst
  ovmf_pair="$(find_ovmf)"
  ovmf_code="${ovmf_pair%%:*}"
  ovmf_vars_src="${ovmf_pair##*:}"
  ovmf_vars_dst="${BASE_DIR}/nvram/${VM_NAME}_VARS.fd"
  cp "$ovmf_vars_src" "$ovmf_vars_dst"

  qemu-img create -f qcow2 "${BASE_DIR}/pool/${VM_NAME}-disk0.qcow2" 128M >/dev/null

  virsh pool-destroy "$POOL_NAME" 2>/dev/null || true
  virsh pool-undefine "$POOL_NAME" 2>/dev/null || true
  cat > "${BASE_DIR}/pool.xml" <<EOF
<pool type='dir'>
  <name>${POOL_NAME}</name>
  <target>
    <path>${BASE_DIR}/pool</path>
  </target>
</pool>
EOF
  virsh pool-define "${BASE_DIR}/pool.xml" >/dev/null
  virsh pool-start "$POOL_NAME" >/dev/null

  virsh destroy "$VM_NAME" 2>/dev/null || true
  virsh undefine "$VM_NAME" --nvram 2>/dev/null || virsh undefine "$VM_NAME" 2>/dev/null || true
  local sol_sock="${BASE_DIR}/sol/${VM_NAME}-com1.sock"
  cat > "${BASE_DIR}/${VM_NAME}.xml" <<EOF
<domain type='kvm'>
  <name>${VM_NAME}</name>
  <memory unit='MiB'>1536</memory>
  <vcpu placement='static'>2</vcpu>
  <os>
    <type arch='x86_64' machine='q35'>hvm</type>
    <loader readonly='yes' type='pflash'>${ovmf_code}</loader>
    <nvram>${ovmf_vars_dst}</nvram>
    <boot dev='hd'/>
  </os>
  <features>
    <acpi/>
    <apic/>
  </features>
  <cpu mode='host-passthrough' check='none'/>
  <clock offset='utc'/>
  <on_poweroff>destroy</on_poweroff>
  <on_reboot>restart</on_reboot>
  <on_crash>destroy</on_crash>
  <devices>
    <emulator>/usr/bin/qemu-system-x86_64</emulator>
    <disk type='file' device='disk'>
      <driver name='qemu' type='qcow2' discard='unmap'/>
      <source file='${BASE_DIR}/pool/${VM_NAME}-disk0.qcow2'/>
      <target dev='vda' bus='virtio'/>
    </disk>
    <disk type='file' device='cdrom'>
      <driver name='qemu' type='raw'/>
      <target dev='sdz' bus='sata'/>
      <readonly/>
    </disk>
    <controller type='sata' index='0'/>
    <controller type='usb' index='0' model='qemu-xhci' ports='4'/>
    <serial type='unix'>
      <source mode='bind' path='${sol_sock}'/>
      <target port='0'/>
    </serial>
    <console type='unix'>
      <source mode='bind' path='${sol_sock}'/>
      <target type='serial' port='0'/>
    </console>
    <memballoon model='virtio'/>
  </devices>
</domain>
EOF
  virsh define "${BASE_DIR}/${VM_NAME}.xml" >/dev/null

  cat > "${BASE_DIR}/shoal-e2e-sol-mux.py" <<'PYEOF'
import asyncio
import logging
import os
import sys

logging.basicConfig(level=logging.INFO, format="%(asctime)s %(levelname)s %(message)s")
log = logging.getLogger("sol-mux")

HOST = "127.0.0.1"
PORT = int(sys.argv[1])
SOCK_PATH = sys.argv[2]

clients = set()
vm_writer = None


async def handle_client(reader, writer):
    peer = writer.get_extra_info("peername")
    log.info("client connected: %s", peer)
    clients.add(writer)
    try:
        while True:
            data = await reader.read(4096)
            if not data:
                break
            if vm_writer is not None:
                try:
                    vm_writer.write(data)
                    await vm_writer.drain()
                except OSError:
                    pass
    finally:
        clients.discard(writer)
        writer.close()
        try:
            await writer.wait_closed()
        except OSError:
            pass
        log.info("client disconnected: %s", peer)


async def pump_unix():
    global vm_writer
    while True:
        if not os.path.exists(SOCK_PATH):
            await asyncio.sleep(0.05)
            continue
        try:
            r, w = await asyncio.open_unix_connection(SOCK_PATH)
            vm_writer = w
            log.info("attached to %s", SOCK_PATH)
            while True:
                chunk = await r.read(4096)
                if not chunk:
                    break
                for cw in list(clients):
                    try:
                        cw.write(chunk)
                        await cw.drain()
                    except OSError:
                        clients.discard(cw)
        except OSError:
            await asyncio.sleep(0.05)
        finally:
            if vm_writer is not None:
                try:
                    vm_writer.close()
                except OSError:
                    pass
                vm_writer = None
            await asyncio.sleep(0.05)


async def main():
    srv = await asyncio.start_server(handle_client, HOST, PORT)
    log.info("listening on %s:%d -> %s", HOST, PORT, SOCK_PATH)
    await asyncio.gather(srv.serve_forever(), pump_unix())


asyncio.run(main())
PYEOF

  local secboot_enabled=0
  local secboot_code=""
  local secboot_vars_src=""
  local secboot_vars_dst=""
  local secboot_sol_sock="${BASE_DIR}/sol/${SECBOOT_VM_NAME}-com1.sock"
  if command -v swtpm >/dev/null 2>&1; then
    local sb_pair
    if sb_pair="$(find_ovmf_secboot)"; then
      secboot_enabled=1
      secboot_code="${sb_pair%%:*}"
      secboot_vars_src="${sb_pair##*:}"
      secboot_vars_dst="${BASE_DIR}/nvram/${SECBOOT_VM_NAME}_VARS.fd"
      cp "$secboot_vars_src" "$secboot_vars_dst"
      qemu-img create -f qcow2 "${BASE_DIR}/pool/${SECBOOT_VM_NAME}-disk0.qcow2" 128M >/dev/null
      virsh destroy "$SECBOOT_VM_NAME" 2>/dev/null || true
      virsh undefine "$SECBOOT_VM_NAME" --nvram 2>/dev/null || virsh undefine "$SECBOOT_VM_NAME" 2>/dev/null || true
      cat > "${BASE_DIR}/${SECBOOT_VM_NAME}.xml" <<EOF
<domain type='kvm'>
  <name>${SECBOOT_VM_NAME}</name>
  <memory unit='MiB'>1536</memory>
  <vcpu placement='static'>2</vcpu>
  <os>
    <type arch='x86_64' machine='q35'>hvm</type>
    <loader readonly='yes' secure='yes' type='pflash'>${secboot_code}</loader>
    <nvram template='${secboot_vars_src}'>${secboot_vars_dst}</nvram>
    <boot dev='hd'/>
  </os>
  <features>
    <acpi/>
    <apic/>
    <smm state='on'/>
  </features>
  <cpu mode='host-passthrough' check='none'/>
  <clock offset='utc'/>
  <on_poweroff>destroy</on_poweroff>
  <on_reboot>restart</on_reboot>
  <on_crash>destroy</on_crash>
  <devices>
    <emulator>/usr/bin/qemu-system-x86_64</emulator>
    <disk type='file' device='disk'>
      <driver name='qemu' type='qcow2' discard='unmap'/>
      <source file='${BASE_DIR}/pool/${SECBOOT_VM_NAME}-disk0.qcow2'/>
      <target dev='vda' bus='virtio'/>
    </disk>
    <disk type='file' device='cdrom'>
      <driver name='qemu' type='raw'/>
      <target dev='sdz' bus='sata'/>
      <readonly/>
    </disk>
    <controller type='sata' index='0'/>
    <controller type='usb' index='0' model='qemu-xhci' ports='4'/>
    <serial type='unix'>
      <source mode='bind' path='${secboot_sol_sock}'/>
      <target port='0'/>
    </serial>
    <console type='unix'>
      <source mode='bind' path='${secboot_sol_sock}'/>
      <target type='serial' port='0'/>
    </console>
    <memballoon model='virtio'/>
    <tpm model='tpm-crb'>
      <backend type='emulator' version='2.0'/>
    </tpm>
  </devices>
</domain>
EOF
      virsh define "${BASE_DIR}/${SECBOOT_VM_NAME}.xml" >/dev/null
    fi
  fi

  nohup python3 "${BASE_DIR}/shoal-e2e-sol-mux.py" "$SERIAL_PORT" "$sol_sock" \
    > "${BASE_DIR}/logs/sol-mux.log" 2>&1 &
  if [[ "$secboot_enabled" -eq 1 ]]; then
    nohup python3 "${BASE_DIR}/shoal-e2e-sol-mux.py" "$SECBOOT_SERIAL_PORT" "$secboot_sol_sock" \
      > "${BASE_DIR}/logs/sol-mux-secboot.log" 2>&1 &
  fi

  local e2e_user="admin"
  local e2e_pass
  e2e_pass="$(openssl rand -hex 8)"

  htpasswd -nbB "$e2e_user" "$e2e_pass" > "${BASE_DIR}/auth.htpasswd"
  cat > "${BASE_DIR}/sushy.conf" <<EOF
SUSHY_EMULATOR_LISTEN_IP = "127.0.0.1"
SUSHY_EMULATOR_LISTEN_PORT = ${BMC_PORT}
SUSHY_EMULATOR_SSL_CERT = None
SUSHY_EMULATOR_SSL_KEY = None
SUSHY_EMULATOR_AUTH_FILE = "${BASE_DIR}/auth.htpasswd"
SUSHY_EMULATOR_LIBVIRT_URI = "qemu:///system"
SUSHY_EMULATOR_FEATURE_SET = "full"
SUSHY_EMULATOR_STORAGE_POOL = "${POOL_NAME}"
EOF
  if [[ "$secboot_enabled" -eq 1 ]]; then
    cat >> "${BASE_DIR}/sushy.conf" <<EOF
SUSHY_EMULATOR_BOOT_LOADER_MAP = {
    "UEFI": {"x86_64": "${secboot_code}"},
    "Legacy": {"x86_64": None},
}
SUSHY_EMULATOR_SECURE_BOOT_ENABLED_NVRAM = "${secboot_vars_src}"
SUSHY_EMULATOR_SECURE_BOOT_DISABLED_NVRAM = "${ovmf_vars_src}"
EOF
  fi

  nohup "${VENV_DIR}/bin/sushy-emulator" --config "${BASE_DIR}/sushy.conf" \
    > "${BASE_DIR}/logs/sushy.log" 2>&1 &

  local bmc_url="http://127.0.0.1:${BMC_PORT}"
  local sys_id=""
  local secboot_sys_id=""
  for _ in $(seq 1 30); do
    local resp
    resp="$(curl -fsS -u "${e2e_user}:${e2e_pass}" "${bmc_url}/redfish/v1/Systems" 2>/dev/null || true)"
    if [[ -n "$resp" ]]; then
      local resolved
      resolved="$(printf '%s' "$resp" | E2E_URL="$bmc_url" E2E_AUTH="${e2e_user}:${e2e_pass}" E2E_VM="$VM_NAME" E2E_SB_VM="$SECBOOT_VM_NAME" python3 -c '
import base64, json, os, sys, urllib.request
d = json.load(sys.stdin)
auth = base64.b64encode(os.environ["E2E_AUTH"].encode()).decode()
found = {}
for m in d.get("Members", []):
    uri = m.get("@odata.id", "")
    if not uri:
        continue
    req = urllib.request.Request(os.environ["E2E_URL"] + uri, headers={"Authorization": "Basic " + auth})
    with urllib.request.urlopen(req, timeout=5) as r:
        sys_doc = json.loads(r.read().decode())
    found[sys_doc.get("Name", "")] = sys_doc.get("Id", uri.rsplit("/", 1)[-1])
print(found.get(os.environ["E2E_VM"], "") + "|" + found.get(os.environ["E2E_SB_VM"], ""))
' 2>/dev/null || true)"
      sys_id="${resolved%%|*}"
      secboot_sys_id="${resolved#*|}"
      if [[ -n "$sys_id" && ( "$secboot_enabled" -eq 0 || -n "$secboot_sys_id" ) ]]; then
        break
      fi
    fi
    sleep 1
  done
  if [[ -z "$sys_id" ]]; then
    echo "error: sushy-emulator did not expose VM system id for ${VM_NAME} after 30s" >&2
    cat "${BASE_DIR}/logs/sushy.log" >&2 || true
    exit 1
  fi
  if [[ "$secboot_enabled" -eq 1 && -z "$secboot_sys_id" ]]; then
    echo "error: sushy-emulator did not expose VM system id for ${SECBOOT_VM_NAME} after 30s" >&2
    cat "${BASE_DIR}/logs/sushy.log" >&2 || true
    exit 1
  fi

  nohup "${VENV_DIR}/bin/vbmcd" --foreground \
    > "${BASE_DIR}/logs/vbmcd.log" 2>&1 &
  sleep 2
  "${VENV_DIR}/bin/vbmc" delete "$VM_NAME" 2>/dev/null || true
  "${VENV_DIR}/bin/vbmc" add "$VM_NAME" \
    --port "$IPMI_PORT" \
    --address 127.0.0.1 \
    --username "$e2e_user" \
    --password "$e2e_pass" >/dev/null
  "${VENV_DIR}/bin/vbmc" start "$VM_NAME" >/dev/null
  "${VENV_DIR}/bin/vbmc" show "$VM_NAME"

  umask 077
  cat > "$ENV_OUT" <<EOF
SHOAL_E2E_BMC_URL=${bmc_url}
SHOAL_E2E_BMC_USER=${e2e_user}
SHOAL_E2E_BMC_PASS=${e2e_pass}
SHOAL_E2E_SYSTEM_ID=${sys_id}
SHOAL_E2E_SERIAL_TARGET=127.0.0.1:${SERIAL_PORT}
SHOAL_E2E_SECBOOT_SYSTEM_ID=${secboot_sys_id}
SHOAL_E2E_SECBOOT_SERIAL_TARGET=$( [[ "$secboot_enabled" -eq 1 ]] && printf '127.0.0.1:%s' "$SECBOOT_SERIAL_PORT" || true )
SHOAL_E2E_IPMI_HOST=127.0.0.1
SHOAL_E2E_IPMI_PORT=${IPMI_PORT}
SHOAL_E2E_IPMI_USER=${e2e_user}
SHOAL_E2E_IPMI_PASS=${e2e_pass}
EOF
  echo "E2E environment ready: system_id=${sys_id}, secboot_system_id=${secboot_sys_id:-disabled}, bmc=${bmc_url}, serial=127.0.0.1:${SERIAL_PORT}, ipmi=127.0.0.1:${IPMI_PORT}"
}

case "$CMD" in
  setup)
    setup
    ;;
  teardown)
    teardown
    ;;
  *)
    echo "usage: $0 <setup|teardown> [env_out_path]" >&2
    exit 2
    ;;
esac
