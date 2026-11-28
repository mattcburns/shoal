#!/usr/bin/env bash
# build.sh — packages kernel, storage/CD/overlay modules, UEFI GRUB stub, BIOS isolinux,
# static shoal-agent, and (when SHOAL_LIVE_FLAVOR=containers) a Debian glibc + podman
# squashfs rootfs into:
#   - shoal-live-amd64.iso       (dual-boot UEFI + BIOS El Torito ISO)
#   - shoal-live-image-amd64.tar.gz (reusable vmlinuz + initrd.gz + efiboot.img + isolinux + shoal-agent)
#   - SHA256SUMS
set -euo pipefail

export PATH="/usr/sbin:/sbin:/usr/local/sbin:$PATH"

OUT_DIR="${1:-/out}"
AGENT_BIN="${SHOAL_AGENT_BIN:-/build/shoal-agent}"
ROOTFS_DIR="${SHOAL_ROOTFS_DIR:-/build/rootfs}"
DEFAULT_MODE="${SHOAL_INSTALL_MODE:-simulate}"
FLAVOR="${SHOAL_LIVE_FLAVOR:-containers}"

mkdir -p "$OUT_DIR"
WORK="$(mktemp -d)"
trap 'rm -rf "$WORK"' EXIT

if [[ ! -x "$AGENT_BIN" ]]; then
  echo "error: shoal-agent binary not found at $AGENT_BIN" >&2
  exit 1
fi

KERNEL="$(ls -1 /boot/vmlinuz-* | sort -V | tail -n 1)"
KVER="$(basename "$KERNEL" | sed 's/^vmlinuz-//')"
MOD_DIR="/lib/modules/${KVER}"
echo "Building Shoal live image (flavor=$FLAVOR, mode=$DEFAULT_MODE, kver=$KVER)"

# 1. Assemble initramfs (shared by both flavors; containers flavor switches root into squashfs).
INITRD_ROOT="$WORK/initrd"
mkdir -p "$INITRD_ROOT"/{bin,sbin,dev,proc,sys,tmp,run,mnt/cdrom,mnt/seed,mnt/squash,mnt/overlay,newroot,lib/modules/"$KVER"}

cp /bin/busybox "$INITRD_ROOT/bin/busybox"
chmod 0755 "$INITRD_ROOT/bin/busybox"
for applet in sh mount umount mkdir sleep poweroff reboot cat dmesg ls modprobe insmod switch_root grep tr ln stty; do
  ln -sf busybox "$INITRD_ROOT/bin/$applet"
done
cp "$AGENT_BIN" "$INITRD_ROOT/bin/shoal-agent"
chmod 0755 "$INITRD_ROOT/bin/shoal-agent"

MODULES=(
  xhci_hcd xhci_pci ehci_hcd ehci_pci uhci_hcd usb_storage uas usbhid
  ahci libahci libata sd_mod sr_mod cdrom isofs nls_utf8 nls_iso8859-1 vfat fat ext4 btrfs
  nvme nvme-core virtio_pci virtio_blk virtio_scsi scsi_mod
  megaraid_sas mpt3sas smartpqi hpsa
  loop squashfs overlay
  e1000e igb ixgbe i40e ice tg3 bnxt_en mlx5_core virtio_net
)
copy_mod() {
  local mod="$1"
  local path
  path="$(modinfo -k "$KVER" -n "$mod" 2>/dev/null || true)"
  if [[ -z "$path" || "$path" == "(builtin)" || ! -f "$path" ]]; then
    return 0
  fi
  local rel="${path#"$MOD_DIR"/}"
  if [[ -f "$INITRD_ROOT/lib/modules/$KVER/$rel" ]]; then
    return 0
  fi
  mkdir -p "$(dirname "$INITRD_ROOT/lib/modules/$KVER/$rel")"
  cp "$path" "$INITRD_ROOT/lib/modules/$KVER/$rel"
  local deps
  deps="$(modinfo -k "$KVER" -F depends "$mod" 2>/dev/null | tr ',' ' ' || true)"
  for d in $deps; do
    copy_mod "$d"
  done
}
for m in "${MODULES[@]}"; do
  copy_mod "$m"
done
depmod -b "$INITRD_ROOT" "$KVER" 2>/dev/null || true

ISO_ROOT="$WORK/iso"
mkdir -p "$ISO_ROOT/boot/isolinux" "$ISO_ROOT/live"

if [[ "$FLAVOR" == "containers" ]]; then
  if [[ ! -d "$ROOTFS_DIR" ]]; then
    echo "error: rootfs dir $ROOTFS_DIR missing for containers flavor" >&2
    exit 1
  fi

  # Copy kernel modules into squashfs rootfs so vendor containers can modprobe.
  mkdir -p "$ROOTFS_DIR/lib/modules"
  cp -a "$MOD_DIR" "$ROOTFS_DIR/lib/modules/"

  # Configure podman/crun for non-systemd PID-1 live environment.
  mkdir -p "$ROOTFS_DIR/etc/containers"
  cat > "$ROOTFS_DIR/etc/containers/containers.conf" <<'CEOF'
[engine]
cgroup_manager = "cgroupfs"
events_logger = "file"
runtime = "crun"
CEOF

  # Install live init entrypoint inside the squashfs rootfs.
  cat > "$ROOTFS_DIR/sbin/shoal-live-init" <<EOF
#!/bin/sh
export PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin
mount -t devtmpfs none /dev || true
mount -t proc none /proc 2>/dev/null || true
mount -t sysfs none /sys 2>/dev/null || true
mount -t tmpfs -o mode=0755,exec,dev,suid tmpfs /run 2>/dev/null || true
mkdir -p /sys/fs/cgroup /dev/pts /dev/shm /run/udev /run/containers/storage /run/containers/runroot /tmp /shoal/work
ln -sfn /mnt/cdrom /cdrom 2>/dev/null || true
mount -t cgroup2 none /sys/fs/cgroup 2>/dev/null || true
mount -t devpts devpts /dev/pts 2>/dev/null || true
mount -t tmpfs tmpfs /dev/shm 2>/dev/null || true

# Start udevd so lsblk/blkid/nvme-cli/vendor tools see populated /run/udev.
if [ -x /lib/systemd/systemd-udevd ]; then
  /lib/systemd/systemd-udevd --daemon 2>/dev/null || true
  udevadm trigger --action=add 2>/dev/null || true
  udevadm settle --timeout=15 2>/dev/null || true
fi

# Optional host-networked servicing (enable with shoal.net=dhcp on kernel cmdline).
if grep -q "shoal.net=dhcp" /proc/cmdline 2>/dev/null; then
  ip link set lo up 2>/dev/null || true
  for iface in \$(ls /sys/class/net 2>/dev/null | grep -v '^lo\$'); do
    ip link set "\$iface" up 2>/dev/null || true
    dhclient -1 "\$iface" 2>/dev/null || true
  done
fi

# Pre-load any offline OCI/Docker image tarballs bundled on the seed or live ISO.
for dir in /mnt/seed /mnt/seed/images /mnt/cdrom /mnt/cdrom/images /mnt/cdrom/oci /mnt/cdrom/OCI; do
  if [ -d "\$dir" ]; then
    for tarfile in "\$dir"/*.tar "\$dir"/*.TAR; do
      [ -f "\$tarfile" ] && podman load -i "\$tarfile" >/dev/null 2>&1 || true
    done
  fi
done

# Select active serial console port (prefer console= on cmdline, fallback ttyS0 then ttyS1).
SOL_TTY=""
for tok in \$(cat /proc/cmdline 2>/dev/null); do
  case "\$tok" in
    console=ttyS0*) [ -c /dev/ttyS0 ] && SOL_TTY="/dev/ttyS0" ;;
    console=ttyS1*) [ -c /dev/ttyS1 ] && SOL_TTY="/dev/ttyS1" ;;
  esac
done
if [ -z "\$SOL_TTY" ]; then
  if [ -c /dev/ttyS0 ]; then
    SOL_TTY="/dev/ttyS0"
  elif [ -c /dev/ttyS1 ]; then
    SOL_TTY="/dev/ttyS1"
  fi
fi
SOL_OUT="-"
[ -n "\$SOL_TTY" ] && SOL_OUT="\$SOL_TTY"

# Interactive shoal-guestd mode (triggered by /cdrom/shoal/guestd.json or shoal.mode=guestd).
GUESTD_CFG=""
for gcand in /mnt/cdrom/shoal/guestd.json /mnt/cdrom/SHOAL/GUESTD.JSON /mnt/seed/shoal/guestd.json; do
  if [ -f "\$gcand" ]; then
    GUESTD_CFG="\$gcand"
    break
  fi
done
if [ -n "\$GUESTD_CFG" ] || grep -q "shoal.mode=guestd" /proc/cmdline 2>/dev/null; then
  RO_ARG=""
  if [ -n "\$GUESTD_CFG" ] && grep -qi '"read_only_disks":true' "\$GUESTD_CFG" 2>/dev/null; then
    RO_ARG="-ro-disks"
  fi
  if [ -n "\$SOL_TTY" ]; then
    stty -F "\$SOL_TTY" 115200 -echo -icanon min 1 time 0 2>/dev/null || stty -F "\$SOL_TTY" -echo 2>/dev/null || true
    /usr/local/bin/shoal-agent -mode guestd \$RO_ARG -work-dir /shoal/work -sol-in "\$SOL_TTY" -sol-out "\$SOL_OUT"
  else
    /usr/local/bin/shoal-agent -mode guestd \$RO_ARG -work-dir /shoal/work -sol-in - -sol-out -
  fi
  while true; do sleep 60; done
fi

PLAN_ARG=""
for candidate in /mnt/seed/plan.json /mnt/seed/PLAN.JSON /mnt/cdrom/shoal/plan.json /mnt/cdrom/SHOAL/PLAN.JSON /mnt/cdrom/plan.json /mnt/cdrom/PLAN.JSON; do
  if [ -f "\$candidate" ]; then
    PLAN_ARG="-plan \$candidate"
    break
  fi
done

/usr/local/bin/shoal-agent -mode "${DEFAULT_MODE}" \$PLAN_ARG -work-dir /shoal/work -sol-out "\$SOL_OUT"
RC=\$?
sync
sleep 2
if [ "\$RC" -eq 0 ]; then
  poweroff -f 2>/dev/null || reboot -f 2>/dev/null || true
fi
while true; do sleep 60; done
EOF
  chmod 0755 "$ROOTFS_DIR/sbin/shoal-live-init"

  # Pack squashfs rootfs.
  mksquashfs "$ROOTFS_DIR" "$ISO_ROOT/live/filesystem.squashfs" \
    -comp gzip -noappend -quiet \
    -e proc sys dev run tmp

  # Initramfs /init mounts ISO + squashfs + tmpfs overlay, then switch_root.
  cat > "$INITRD_ROOT/init" <<'EOF'
#!/bin/busybox sh
export PATH=/bin:/sbin:/usr/bin:/usr/sbin
mount -t proc none /proc
mount -t sysfs none /sys
mount -t devtmpfs none /dev 2>/dev/null || true

for m in xhci_hcd xhci_pci ehci_hcd ehci_pci uhci_hcd usb_storage uas isofs sr_mod cdrom loop squashfs overlay libata libahci ahci nvme-core nvme scsi_mod sd_mod virtio_pci virtio_blk virtio_scsi megaraid_sas mpt3sas smartpqi hpsa vfat ext4 btrfs e1000e igb ixgbe i40e ice tg3 bnxt_en mlx5_core virtio_net; do
  modprobe "$m" 2>/dev/null || true
done

# Poll up to 30s for BMC USB/SATA/SCSI virtual CD-ROM enumeration across all /dev/sr* devices.
MOUNTED=0
SQUASHFS_FILE=""
for attempt in $(seq 1 30); do
  for dev in /dev/sr0 /dev/sr1 /dev/sr2 /dev/sr3; do
    [ -b "$dev" ] || continue
    if mount -o ro "$dev" /mnt/cdrom 2>/dev/null; then
      if [ -f /mnt/cdrom/live/filesystem.squashfs ]; then
        SQUASHFS_FILE="/mnt/cdrom/live/filesystem.squashfs"
        MOUNTED=1
        break
      elif [ -f /mnt/cdrom/LIVE/FILESYSTEM.SQUASHFS ]; then
        SQUASHFS_FILE="/mnt/cdrom/LIVE/FILESYSTEM.SQUASHFS"
        MOUNTED=1
        break
      fi
      umount /mnt/cdrom 2>/dev/null || true
    fi
  done
  [ "$MOUNTED" -eq 1 ] && break
  sleep 1
done
if [ -b /dev/sr1 ] && ! grep -q " /mnt/cdrom " /proc/mounts 2>/dev/null; then
  mount -o ro /dev/sr1 /mnt/seed 2>/dev/null || true
fi

if [ -n "$SQUASHFS_FILE" ] && [ -f "$SQUASHFS_FILE" ]; then
  mount -t squashfs -o ro,loop "$SQUASHFS_FILE" /mnt/squash
  mount -t tmpfs tmpfs /mnt/overlay
  mkdir -p /mnt/overlay/upper /mnt/overlay/work
  mount -t overlay overlay -o lowerdir=/mnt/squash,upperdir=/mnt/overlay/upper,workdir=/mnt/overlay/work /newroot
  mkdir -p /newroot/proc /newroot/sys /newroot/dev /newroot/run /newroot/tmp /newroot/mnt/cdrom /newroot/mnt/seed
  mount --move /mnt/cdrom /newroot/mnt/cdrom 2>/dev/null || mount --bind /mnt/cdrom /newroot/mnt/cdrom 2>/dev/null || true
  mount --move /mnt/seed /newroot/mnt/seed 2>/dev/null || mount --bind /mnt/seed /newroot/mnt/seed 2>/dev/null || true
  ln -sfn /mnt/cdrom /newroot/cdrom 2>/dev/null || true
  exec switch_root /newroot /sbin/shoal-live-init
fi

ERR_LINE="SHOAL|1|1|1970-01-01T00:00:00Z|ERROR|-|ERROR|filesystem.squashfs not found on /mnt/cdrom"
echo "$ERR_LINE"
[ -c /dev/ttyS0 ] && echo "$ERR_LINE" > /dev/ttyS0 2>/dev/null || true
[ -c /dev/ttyS1 ] && echo "$ERR_LINE" > /dev/ttyS1 2>/dev/null || true
while true; do sleep 60; done
EOF
  chmod 0755 "$INITRD_ROOT/init"
else
  # Slim flavor: run shoal-agent directly from initramfs (no squashfs).
  cat > "$INITRD_ROOT/init" <<EOF
#!/bin/busybox sh
export PATH=/bin:/sbin:/usr/bin:/usr/sbin
mount -t proc none /proc
mount -t sysfs none /sys
mount -t devtmpfs none /dev 2>/dev/null || true

for m in xhci_hcd xhci_pci ehci_hcd ehci_pci uhci_hcd usb_storage uas isofs sr_mod cdrom libata libahci ahci nvme-core nvme scsi_mod sd_mod virtio_pci virtio_blk virtio_scsi megaraid_sas mpt3sas smartpqi hpsa vfat ext4; do
  modprobe "\$m" 2>/dev/null || true
done
sleep 2

for dev in /dev/sr0 /dev/sr1; do
  [ -b "\$dev" ] && mount -o ro "\$dev" /mnt/cdrom 2>/dev/null && break
done
ln -sfn /mnt/cdrom /cdrom 2>/dev/null || true

SOL_OUT="-"
SOL_TTY=""
if [ -c /dev/ttyS0 ]; then
  SOL_TTY="/dev/ttyS0"
  SOL_OUT="/dev/ttyS0"
elif [ -c /dev/ttyS1 ]; then
  SOL_TTY="/dev/ttyS1"
  SOL_OUT="/dev/ttyS1"
fi

for gcand in /mnt/cdrom/shoal/guestd.json /mnt/cdrom/SHOAL/GUESTD.JSON; do
  if [ -f "\$gcand" ]; then
    RO_ARG=""
    grep -qi '"read_only_disks":true' "\$gcand" 2>/dev/null && RO_ARG="-ro-disks"
    [ -n "\$SOL_TTY" ] && stty -F "\$SOL_TTY" -echo 2>/dev/null || true
    /bin/shoal-agent -mode guestd \$RO_ARG -sol-in "\${SOL_TTY:--}" -sol-out "\$SOL_OUT"
    while true; do sleep 60; done
  fi
done

PLAN_ARG=""
for candidate in /mnt/seed/plan.json /mnt/seed/PLAN.JSON /mnt/cdrom/shoal/plan.json /mnt/cdrom/SHOAL/PLAN.JSON /mnt/cdrom/plan.json /mnt/cdrom/PLAN.JSON; do
  if [ -f "\$candidate" ]; then
    PLAN_ARG="-plan \$candidate"
    break
  fi
done

/bin/shoal-agent -mode "${DEFAULT_MODE}" \$PLAN_ARG -sol-out "\$SOL_OUT"
RC=\$?
sleep 2
if [ "\$RC" -eq 0 ]; then
  poweroff -f 2>/dev/null || reboot -f 2>/dev/null || true
fi
while true; do sleep 60; done
EOF
  chmod 0755 "$INITRD_ROOT/init"
fi

(cd "$INITRD_ROOT" && find . | cpio -H newc -o --quiet | gzip -9 > "$WORK/initrd.gz")

# 2. Build UEFI boot image (efiboot.img) via grub-mkstandalone + mtools (no loop mount).
cp "$KERNEL" "$ISO_ROOT/boot/vmlinuz"
cp "$WORK/initrd.gz" "$ISO_ROOT/boot/initrd.gz"

CMDLINE="console=tty0 console=ttyS1,115200n8 console=ttyS0,115200n8 quiet"

cat > "$WORK/grub.cfg" <<EOF
set timeout=1
set default=0
menuentry "Shoal Live Agent (${FLAVOR})" {
    search --no-floppy --file --set=root /boot/vmlinuz
    linux /boot/vmlinuz ${CMDLINE}
    initrd /boot/initrd.gz
}
EOF

grub-mkstandalone \
  --format=x86_64-efi \
  --output="$WORK/bootx64.efi" \
  --locales="" \
  --fonts="" \
  "boot/grub/grub.cfg=$WORK/grub.cfg"

dd if=/dev/zero of="$WORK/efiboot.img" bs=1M count=8 status=none
mkfs.vfat "$WORK/efiboot.img" >/dev/null
mmd -i "$WORK/efiboot.img" ::/EFI ::/EFI/BOOT
mcopy -i "$WORK/efiboot.img" "$WORK/bootx64.efi" ::/EFI/BOOT/BOOTX64.EFI
cp "$WORK/efiboot.img" "$ISO_ROOT/boot/efiboot.img"

# 3. BIOS isolinux entry.
cp /usr/lib/ISOLINUX/isolinux.bin "$ISO_ROOT/boot/isolinux/isolinux.bin"
cp /usr/lib/syslinux/modules/bios/ldlinux.c32 "$ISO_ROOT/boot/isolinux/ldlinux.c32"
cat > "$ISO_ROOT/boot/isolinux/isolinux.cfg" <<EOF
DEFAULT shoal
TIMEOUT 10
PROMPT 0
LABEL shoal
  KERNEL /boot/vmlinuz
  APPEND initrd=/boot/initrd.gz ${CMDLINE}
EOF

# Optional pre-baked offline container tarballs (live-image/images/*.tar).
if [[ -d /build/images ]]; then
  mkdir -p "$ISO_ROOT/images"
  for t in /build/images/*.tar; do
    [[ -f "$t" ]] && cp "$t" "$ISO_ROOT/images/"
  done
fi

# 4. Stamp dual-boot UEFI + BIOS El Torito ISO.
xorriso -as mkisofs \
  -o "$OUT_DIR/shoal-live-amd64.iso" \
  -V "SHOAL_LIVE" \
  -r -J \
  -b boot/isolinux/isolinux.bin \
  -c boot/isolinux/boot.cat \
  -no-emul-boot -boot-load-size 4 -boot-info-table \
  -eltorito-alt-boot \
  -e boot/efiboot.img \
  -no-emul-boot \
  "$ISO_ROOT"

# 5. Export standalone live-image bundle tarball for zero-copy VirtualISO assembly.
LIVE_BUNDLE="$WORK/live-image"
mkdir -p "$LIVE_BUNDLE"
cp "$KERNEL" "$LIVE_BUNDLE/vmlinuz"
cp "$WORK/initrd.gz" "$LIVE_BUNDLE/initrd.gz"
cp "$WORK/efiboot.img" "$LIVE_BUNDLE/efiboot.img"
cp /usr/lib/ISOLINUX/isolinux.bin "$LIVE_BUNDLE/isolinux.bin"
cp /usr/lib/syslinux/modules/bios/ldlinux.c32 "$LIVE_BUNDLE/ldlinux.c32"
cp "$AGENT_BIN" "$LIVE_BUNDLE/shoal-agent"
if [[ -f "$ISO_ROOT/live/filesystem.squashfs" ]]; then
  cp "$ISO_ROOT/live/filesystem.squashfs" "$LIVE_BUNDLE/filesystem.squashfs"
fi
tar -czf "$OUT_DIR/shoal-live-image-amd64.tar.gz" -C "$LIVE_BUNDLE" .

(cd "$OUT_DIR" && sha256sum shoal-live-amd64.iso shoal-live-image-amd64.tar.gz > SHA256SUMS)
ls -lh "$OUT_DIR"
