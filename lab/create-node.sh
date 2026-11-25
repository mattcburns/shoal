#!/usr/bin/env bash
# create-node.sh — create or destroy a blank KVM/libvirt test VM with an empty
# SATA CD tray (for sushy-tools Virtual Media) and a raw TCP serial console
# (for Shoal's cross-platform tcp_sol transport).
#
# Usage:
#   sudo ./lab/create-node.sh create  [name=shoal-node-1] [serial_port=4401] [disk_size=20G]
#   sudo ./lab/create-node.sh destroy [name=shoal-node-1]
set -euo pipefail

ACTION="${1:-create}"
NAME="${2:-shoal-node-1}"
SERIAL_PORT="${3:-4401}"
DISK_SIZE="${4:-20G}"
SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
DISK="/var/lib/libvirt/images/${NAME}.qcow2"

case "$ACTION" in
  create)
    if [[ ! -f "$DISK" ]]; then
      qemu-img create -f qcow2 "$DISK" "$DISK_SIZE"
    fi
    TMP_XML="$(mktemp)"
    trap 'rm -f "$TMP_XML"' EXIT
    sed -e "s/__NAME__/${NAME}/g" -e "s/__SERIAL_PORT__/${SERIAL_PORT}/g" \
      "${SCRIPT_DIR}/vm-node.xml" > "$TMP_XML"
    virsh define "$TMP_XML"
    echo "Defined VM ${NAME} (disk=${DISK}, TCP serial=0.0.0.0:${SERIAL_PORT})."
    echo "Start it via Shoal or: virsh start ${NAME}"
    ;;
  destroy)
    virsh destroy "$NAME" 2>/dev/null || true
    virsh undefine "$NAME" 2>/dev/null || true
    rm -f "$DISK"
    echo "Destroyed VM ${NAME} and removed ${DISK}."
    ;;
  *)
    echo "usage: $0 <create|destroy> [name] [serial_port] [disk_size]" >&2
    exit 2
    ;;
esac
