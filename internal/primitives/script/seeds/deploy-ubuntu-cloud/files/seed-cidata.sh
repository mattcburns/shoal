#!/bin/sh
set -eu
DISK="$1"
sgdisk -e "$DISK"
PART_NUM=$(sgdisk -p "$DISK" | awk '/^ *[0-9]+ /{used[$1]=1} END{for(i=1;i<=128;i++) if(!used[i]){print i; exit}}')
sgdisk -n "${PART_NUM}:-32M:0" -t "${PART_NUM}:0700" -c "${PART_NUM}:cidata" "$DISK"
partprobe "$DISK" 2>/dev/null || blockdev --rereadpt "$DISK" || true
udevadm settle 2>/dev/null || true
sleep 1
case "$DISK" in
  *nvme*|*mmcblk*|*loop*) PART="${DISK}p${PART_NUM}" ;;
  *) PART="${DISK}${PART_NUM}" ;;
esac
mkfs.vfat -n cidata "$PART"
mkdir -p /mnt/cidata
mount "$PART" /mnt/cidata
