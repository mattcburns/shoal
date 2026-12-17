#!/bin/sh
set -ceu
DISK="$1"
sgdisk -e "$DISK"
PART_NUM=$(sgdisk -p "$DISK" | awk '/^ *[0-9]+ /{n=$1} END{print n+1}')
sgdisk -n "${PART_NUM}:-32M:0" -t "${PART_NUM}:0700" -c "${PART_NUM}:cidata" "$DISK"
partprobe "$DISK" || blockdev --rereadpt "$DISK" || true
sleep 1
case "$DISK" in
  *nvme*|*mmcblk*|*loop*) PART="${DISK}p${PART_NUM}" ;;
  *) PART="${DISK}${PART_NUM}" ;;
esac
mkfs.vfat -n cidata "$PART"
mkdir -p /mnt/cidata
mount "$PART" /mnt/cidata
