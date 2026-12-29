#!/bin/sh
set -eu
DISK="$1"
PTTYPE="$(blkid -o value -s PTTYPE "$DISK" 2>/dev/null || true)"
if [ "$PTTYPE" = "gpt" ]; then
  sgdisk -e "$DISK"
  N="$(sgdisk -p "$DISK" | awk '/^ *[0-9]+ /{n=$1} END{print n+1}')"
  sgdisk -n "${N}:-32M:0" -t "${N}:0700" -c "${N}:config-2" "$DISK"
elif [ "$PTTYPE" = "dos" ]; then
  LAST_END="$(sfdisk -d "$DISK" | awk -F'[:,= ]+' '/^\/dev\//{s=0;sz=0;for(i=1;i<=NF;i++){if($i=="start")s=$(i+1);if($i=="size")sz=$(i+1)}; if(s+sz>m)m=s+sz} END{print m+0}')"
  DISK_SECTORS="$(blockdev --getsz "$DISK")"
  START="$((DISK_SECTORS - 65536))"
  if [ "$START" -lt "$LAST_END" ]; then
    echo "insufficient trailing space on MBR disk $DISK" >&2
    exit 1
  fi
  echo "start=${START}, size=65536, type=c" | sfdisk --append "$DISK"
  N="$(sfdisk -d "$DISK" | grep -c '^/dev/' || true)"
else
  sgdisk -e "$DISK"
  N="$(sgdisk -p "$DISK" | awk '/^ *[0-9]+ /{n=$1} END{print n+1}')"
  sgdisk -n "${N}:-32M:0" -t "${N}:0700" -c "${N}:config-2" "$DISK"
fi
partprobe "$DISK" || true
if command -v udevadm >/dev/null 2>&1; then
  udevadm settle || true
fi
sleep 1
case "$DISK" in
  *nvme*|*mmcblk*) PART="${DISK}p${N}" ;;
  *) PART="${DISK}${N}" ;;
esac
mkfs.vfat -F 32 -n config-2 "$PART"
mkdir -p /mnt/cfg
mount "$PART" /mnt/cfg
mkdir -p /mnt/cfg/openstack/latest
