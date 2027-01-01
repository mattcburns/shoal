#!/usr/bin/env bash
# build.sh — packages kernel, storage/CD/overlay modules, UEFI GRUB stub, BIOS isolinux,
# static shoal-agent, and (when SHOAL_LIVE_FLAVOR=containers) a Debian glibc + podman
# squashfs rootfs into:
#   - shoal-live-<arch>.iso          (dual-boot UEFI+BIOS on amd64; UEFI-only on arm64)
#   - shoal-live-image-<arch>.tar.gz (reusable vmlinuz + initrd.gz + efiboot.img + shoal-agent)
#   - SHA256SUMS
set -euo pipefail

export PATH="/usr/sbin:/sbin:/usr/local/sbin:$PATH"

OUT_DIR="${1:-/out}"
AGENT_BIN="${SHOAL_AGENT_BIN:-/build/shoal-agent}"
ROOTFS_DIR="${SHOAL_ROOTFS_DIR:-/build/rootfs}"
FLAVOR="${SHOAL_LIVE_FLAVOR:-containers}"
ARCH="${SHOAL_LIVE_ARCH:-amd64}"
case "$ARCH" in
  amd64)
    GRUB_FMT="x86_64-efi"
    EFI_BOOT_NAME="BOOTX64.EFI"
    GRUB_EFI_NAME="grubx64.efi"
    MM_EFI_NAME="mmx64.efi"
    CMDLINE="console=tty0 console=ttyS1,115200n8 console=ttyS0,115200n8 quiet"
    ;;
  arm64)
    GRUB_FMT="arm64-efi"
    EFI_BOOT_NAME="BOOTAA64.EFI"
    GRUB_EFI_NAME="grubaa64.efi"
    MM_EFI_NAME="mmaa64.efi"
    CMDLINE="console=ttyAMA0,115200n8 console=tty0 quiet"
    ;;
  *)
    echo "error: unsupported SHOAL_LIVE_ARCH '$ARCH' (want amd64 or arm64)" >&2
    exit 1
    ;;
esac

mkdir -p "$OUT_DIR"
WORK="$(mktemp -d)"
trap 'rm -rf "$WORK"' EXIT

if [[ ! -x "$AGENT_BIN" ]]; then
  echo "error: shoal-agent binary not found at $AGENT_BIN" >&2
  exit 1
fi

KERNEL="$(printf '%s\n' /boot/vmlinuz-* | sort -V | tail -n 1)"
KVER="${KERNEL##*/vmlinuz-}"
MOD_DIR="/lib/modules/${KVER}"
echo "Building Shoal live image (flavor=$FLAVOR, kver=$KVER)"

# 1. Assemble initramfs (shared by both flavors; containers flavor switches root into squashfs).
INITRD_ROOT="$WORK/initrd"
mkdir -p "$INITRD_ROOT"/{bin,sbin,dev,proc,sys,tmp,run,mnt/cdrom,mnt/seed,mnt/squash,mnt/overlay,newroot,lib/modules/"$KVER"}

cp /bin/busybox "$INITRD_ROOT/bin/busybox"
chmod 0755 "$INITRD_ROOT/bin/busybox"
for applet in sh mount umount mkdir sleep poweroff reboot cat dmesg ls modprobe insmod switch_root grep tr ln stty ip udhcpc; do
  ln -sf busybox "$INITRD_ROOT/bin/$applet"
done
cp "$AGENT_BIN" "$INITRD_ROOT/bin/shoal-agent"
chmod 0755 "$INITRD_ROOT/bin/shoal-agent"

MODULES=(
  xhci_hcd xhci_pci ehci_hcd ehci_pci uhci_hcd usb_storage uas usbhid
  ahci libahci libata sd_mod sr_mod cdrom isofs nls_utf8 nls_iso8859-1 vfat fat ext4 btrfs
  nvme nvme-core virtio_pci virtio_blk virtio_scsi scsi_mod
  megaraid_sas mpt3sas smartpqi hpsa
  loop squashfs overlay dm_mod dm_verity sha256_generic efivarfs
  tpm tpm_tis tpm_tis_core tpm_crb
  ccp sev-guest tdx-guest
  e1000e igb ixgbe i40e ice tg3 bnxt_en mlx5_core virtio_net 8021q
)
copy_bin_with_libs() {
  local bin="$1"
  local dest="$2"
  [[ -x "$bin" ]] || return 0
  mkdir -p "$(dirname "$dest")"
  cp "$bin" "$dest"
  chmod 0755 "$dest"
  ldd "$bin" 2>/dev/null | awk '{for(i=1;i<=NF;i++) if($i ~ /^\//) print $i}' | while read -r lib; do
    [[ -f "$lib" ]] || continue
    if [[ ! -f "$INITRD_ROOT$lib" ]]; then
      mkdir -p "$(dirname "$INITRD_ROOT$lib")"
      cp -L "$lib" "$INITRD_ROOT$lib"
    fi
  done
}
VERITY_BIN="$(command -v veritysetup || true)"
if [[ -n "$VERITY_BIN" ]]; then
  copy_bin_with_libs "$VERITY_BIN" "$INITRD_ROOT/sbin/veritysetup"
fi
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
  read -ra dep_arr <<< "$deps"
  for d in "${dep_arr[@]}"; do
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
modprobe efivarfs 2>/dev/null || true
modprobe tpm 2>/dev/null || true
modprobe tpm_tis 2>/dev/null || true
modprobe tpm_tis_core 2>/dev/null || true
modprobe tpm_crb 2>/dev/null || true
modprobe e1000e 2>/dev/null || true
modprobe virtio_net 2>/dev/null || true
[ -d /sys/firmware/efi/efivars ] && mount -t efivarfs efivarfs /sys/firmware/efi/efivars 2>/dev/null || true
mkdir -p /sys/kernel/security
mount -t securityfs securityfs /sys/kernel/security 2>/dev/null || true
mkdir -p /var/lib/shoal
if [ ! -s /var/lib/shoal/tpm-eventlog ]; then
  for attempt in 1 2 3 4 5 6 7 8 9 10; do
    for log in /sys/kernel/security/tpm*/binary_bios_measurements; do
      if [ -r "\$log" ]; then
        cat "\$log" > /var/lib/shoal/tpm-eventlog 2>/dev/null || true
        if [ -s /var/lib/shoal/tpm-eventlog ]; then
          break
        fi
      fi
    done
    [ -s /var/lib/shoal/tpm-eventlog ] && break
    sleep 1
  done
fi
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
  udevadm settle --timeout=30 2>/dev/null || true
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

# Launch interactive shoal-guestd responder over SOL / dual / HTTPS (reading guestd.json config when present).
GUESTD_CFG=""
for gcand in /mnt/cdrom/shoal/guestd.json /mnt/cdrom/SHOAL/GUESTD.JSON /mnt/seed/shoal/guestd.json; do
  if [ -f "\$gcand" ]; then
    GUESTD_CFG="\$gcand"
    break
  fi
done
CFG_ARG=""
if [ -n "\$GUESTD_CFG" ]; then
  CFG_ARG="-config \$GUESTD_CFG"
fi
RO_ARG=""
if [ -n "\$GUESTD_CFG" ] && grep -qi '"read_only_disks":true' "\$GUESTD_CFG" 2>/dev/null; then
  RO_ARG="-ro-disks"
fi
if [ -n "\$SOL_TTY" ]; then
  stty -F "\$SOL_TTY" 115200 -echo -icanon min 1 time 0 2>/dev/null || stty -F "\$SOL_TTY" -echo 2>/dev/null || true
  /usr/local/bin/shoal-agent -mode guestd \$CFG_ARG \$RO_ARG -work-dir /shoal/work -sol-in "\$SOL_TTY" -sol-out "\$SOL_OUT"
else
  /usr/local/bin/shoal-agent -mode guestd \$CFG_ARG \$RO_ARG -work-dir /shoal/work -sol-in - -sol-out -
fi
while true; do sleep 60; done
EOF
  chmod 0755 "$ROOTFS_DIR/sbin/shoal-live-init"

  # Pack squashfs rootfs and generate dm-verity Merkle tree.
  mksquashfs "$ROOTFS_DIR" "$ISO_ROOT/live/filesystem.squashfs" \
    -comp gzip -noappend -quiet \
    -e proc sys dev run tmp

  mkdir -p "$INITRD_ROOT/etc"
  if [[ -n "$VERITY_BIN" ]]; then
    VERITY_OUT="$("$VERITY_BIN" format "$ISO_ROOT/live/filesystem.squashfs" "$ISO_ROOT/live/filesystem.squashfs.verity")"
    ROOTHASH="$(printf '%s\n' "$VERITY_OUT" | awk '/^Root hash:/ {print $3}')"
    if [[ -n "$ROOTHASH" ]]; then
      printf '%s\n' "$ROOTHASH" > "$INITRD_ROOT/etc/shoal-verity-roothash"
      echo "Generated dm-verity root hash: $ROOTHASH"
    fi
    chmod 0644 "$ISO_ROOT/live/filesystem.squashfs.verity"
  fi

  # Initramfs /init mounts ISO + dm-verity verified squashfs + tmpfs overlay, then switch_root.
  cat > "$INITRD_ROOT/init" <<'EOF'
#!/bin/busybox sh
export PATH=/bin:/sbin:/usr/bin:/usr/sbin
mount -t proc none /proc
mount -t sysfs none /sys
mount -t devtmpfs none /dev 2>/dev/null || true

for m in xhci_hcd xhci_pci ehci_hcd ehci_pci uhci_hcd usb_storage uas isofs sr_mod cdrom loop squashfs overlay dm_mod dm_verity sha256_generic efivarfs tpm tpm_tis tpm_tis_core tpm_crb ccp sev-guest tdx-guest libata libahci ahci nvme-core nvme scsi_mod sd_mod virtio_pci virtio_blk virtio_scsi megaraid_sas mpt3sas smartpqi hpsa vfat ext4 btrfs e1000e igb ixgbe i40e ice tg3 bnxt_en mlx5_core virtio_net 8021q; do
  modprobe "$m" 2>/dev/null || true
done
mkdir -p /sys/kernel/security
mount -t securityfs securityfs /sys/kernel/security 2>/dev/null || true

# Poll up to 30s for BMC USB/SATA/SCSI virtual CD-ROM enumeration across all /dev/sr* devices.
MOUNTED=0
SQUASHFS_FILE=""
VERITY_FILE=""
for attempt in $(seq 1 30); do
  for dev in /dev/sr0 /dev/sr1 /dev/sr2 /dev/sr3; do
    [ -b "$dev" ] || continue
    if mount -o ro "$dev" /mnt/cdrom 2>/dev/null; then
      if [ -f /mnt/cdrom/live/filesystem.squashfs ]; then
        SQUASHFS_FILE="/mnt/cdrom/live/filesystem.squashfs"
        [ -f /mnt/cdrom/live/filesystem.squashfs.verity ] && VERITY_FILE="/mnt/cdrom/live/filesystem.squashfs.verity"
        MOUNTED=1
        break
      elif [ -f /mnt/cdrom/LIVE/FILESYSTEM.SQUASHFS ]; then
        SQUASHFS_FILE="/mnt/cdrom/LIVE/FILESYSTEM.SQUASHFS"
        [ -f /mnt/cdrom/LIVE/FILESYSTEM.SQUASHFS.VERITY ] && VERITY_FILE="/mnt/cdrom/LIVE/FILESYSTEM.SQUASHFS.VERITY"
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
  DM_VERITY_STATE="disabled"
  DM_VERITY_HASH=""
  if [ -f /etc/shoal-verity-roothash ] && [ -x /sbin/veritysetup ] && [ -n "$VERITY_FILE" ]; then
    DM_VERITY_HASH="$(cat /etc/shoal-verity-roothash | tr -d '[:space:]')"
    if [ -n "$DM_VERITY_HASH" ]; then
      mkdir -p /dev/mapper
      if DM_DISABLE_UDEV=1 /sbin/veritysetup open "$SQUASHFS_FILE" shoal_root "$VERITY_FILE" "$DM_VERITY_HASH"; then
        mount -t squashfs -o ro /dev/mapper/shoal_root /mnt/squash
        DM_VERITY_STATE="active"
      else
        ERR_LINE="SHOAL|1|1|1970-01-01T00:00:00Z|ERROR|-|ERROR|dm-verity verification failed"
        echo "$ERR_LINE"
        [ -c /dev/ttyS0 ] && echo "$ERR_LINE" > /dev/ttyS0 2>/dev/null || true
        [ -c /dev/ttyS1 ] && echo "$ERR_LINE" > /dev/ttyS1 2>/dev/null || true
        while true; do sleep 60; done
      fi
    else
      mount -t squashfs -o ro,loop "$SQUASHFS_FILE" /mnt/squash
    fi
  else
    mount -t squashfs -o ro,loop "$SQUASHFS_FILE" /mnt/squash
  fi
  mount -t tmpfs tmpfs /mnt/overlay
  mkdir -p /mnt/overlay/upper /mnt/overlay/work
  mount -t overlay overlay -o lowerdir=/mnt/squash,upperdir=/mnt/overlay/upper,workdir=/mnt/overlay/work /newroot
  mkdir -p /newroot/proc /newroot/sys /newroot/dev /newroot/run /newroot/tmp /newroot/etc /newroot/mnt/cdrom /newroot/mnt/seed
  printf 'dm_verity=%s\nroothash=%s\n' "$DM_VERITY_STATE" "$DM_VERITY_HASH" > /newroot/etc/shoal-verity.status 2>/dev/null || true
  mkdir -p /newroot/var/lib/shoal
  for attempt in 1 2 3 4 5 6 7 8 9 10; do
    for log in /sys/kernel/security/tpm*/binary_bios_measurements; do
      if [ -r "$log" ]; then
        cat "$log" > /newroot/var/lib/shoal/tpm-eventlog 2>/dev/null || true
        if [ -s /newroot/var/lib/shoal/tpm-eventlog ]; then
          break
        fi
      fi
    done
    [ -s /newroot/var/lib/shoal/tpm-eventlog ] && break
    sleep 1
  done
  mount --move /mnt/cdrom /newroot/mnt/cdrom 2>/dev/null || mount --bind /mnt/cdrom /newroot/mnt/cdrom 2>/dev/null || true
  mount --move /mnt/seed /newroot/mnt/seed 2>/dev/null || mount --bind /mnt/seed /newroot/mnt/seed 2>/dev/null || true
  ln -sfn /mnt/cdrom /newroot/cdrom 2>/dev/null || true
  exec switch_root /newroot /sbin/shoal-live-init
fi

if grep -q "shoal.url=" /proc/cmdline 2>/dev/null; then
  SOL_TTY=""
  for tok in $(cat /proc/cmdline 2>/dev/null); do
    case "$tok" in
      console=ttyS0*) [ -c /dev/ttyS0 ] && SOL_TTY="/dev/ttyS0" ;;
      console=ttyS1*) [ -c /dev/ttyS1 ] && SOL_TTY="/dev/ttyS1" ;;
    esac
  done
  if [ -z "$SOL_TTY" ]; then
    if [ -c /dev/ttyS0 ]; then
      SOL_TTY="/dev/ttyS0"
    elif [ -c /dev/ttyS1 ]; then
      SOL_TTY="/dev/ttyS1"
    fi
  fi
  [ -n "$SOL_TTY" ] && stty -F "$SOL_TTY" 115200 -echo -icanon min 1 time 0 2>/dev/null || true
  /bin/shoal-agent -mode guestd -sol-in "${SOL_TTY:--}" -sol-out "${SOL_TTY:--}"
  while true; do sleep 60; done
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
modprobe efivarfs 2>/dev/null || true
modprobe tpm 2>/dev/null || true
modprobe tpm_tis 2>/dev/null || true
modprobe tpm_crb 2>/dev/null || true
[ -d /sys/firmware/efi/efivars ] && mount -t efivarfs efivarfs /sys/firmware/efi/efivars 2>/dev/null || true
mkdir -p /sys/kernel/security
mount -t securityfs securityfs /sys/kernel/security 2>/dev/null || true

for m in xhci_hcd xhci_pci ehci_hcd ehci_pci uhci_hcd usb_storage uas isofs sr_mod cdrom libata libahci ahci nvme-core nvme scsi_mod sd_mod virtio_pci virtio_blk virtio_scsi megaraid_sas mpt3sas smartpqi hpsa vfat ext4 efivarfs; do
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

CFG_ARG=""
RO_ARG=""
for gcand in /mnt/cdrom/shoal/guestd.json /mnt/cdrom/SHOAL/GUESTD.JSON; do
  if [ -f "\$gcand" ]; then
    CFG_ARG="-config \$gcand"
    grep -qi '"read_only_disks":true' "\$gcand" 2>/dev/null && RO_ARG="-ro-disks"
    break
  fi
done
[ -n "\$SOL_TTY" ] && stty -F "\$SOL_TTY" -echo 2>/dev/null || true
/bin/shoal-agent -mode guestd \$CFG_ARG \$RO_ARG -sol-in "\${SOL_TTY:--}" -sol-out "\$SOL_OUT"
while true; do sleep 60; done
EOF
  chmod 0755 "$INITRD_ROOT/init"
fi

(cd "$INITRD_ROOT" && find . | cpio -H newc -o --quiet | gzip -9 > "$WORK/initrd.gz")

# 2. Build UEFI boot image (efiboot.img) using signed shim + signed GRUB (or optional customer-PK UKI).
cp "$KERNEL" "$ISO_ROOT/boot/vmlinuz"
cp "$WORK/initrd.gz" "$ISO_ROOT/boot/initrd.gz"
mkdir -p "$ISO_ROOT/boot/grub"

LINUX_CMD="linux"
INITRD_CMD="initrd"
if [[ "$ARCH" == "amd64" ]]; then
  LINUX_CMD="linuxefi"
  INITRD_CMD="initrdefi"
fi
cat > "$WORK/grub.cfg" <<EOF
set timeout_style=hidden
set timeout=0
set default=0
menuentry "Shoal Live Agent (${FLAVOR})" {
    search --no-floppy --file --set=root /boot/vmlinuz
    ${LINUX_CMD} /boot/vmlinuz ${CMDLINE}
    ${INITRD_CMD} /boot/initrd.gz
}
EOF
cp "$WORK/grub.cfg" "$ISO_ROOT/boot/grub/grub.cfg"
mkdir -p "$ISO_ROOT/EFI/debian" "$ISO_ROOT/EFI/BOOT" "$ISO_ROOT/.disk"
cp "$WORK/grub.cfg" "$ISO_ROOT/EFI/debian/grub.cfg"
cp "$WORK/grub.cfg" "$ISO_ROOT/EFI/BOOT/grub.cfg"
printf 'Shoal Live Agent (%s)\n' "$FLAVOR" > "$ISO_ROOT/.disk/info"

SHIM_BIN=""
for cand in /usr/lib/shim/shimx64.efi.signed /usr/lib/shim/shimx64.efi /usr/lib/shim/shimaa64.efi.signed /usr/lib/shim/shimaa64.efi; do
  [[ -f "$cand" ]] && SHIM_BIN="$cand" && break
done
GRUB_SIGNED=""
for cand in /usr/lib/grub/x86_64-efi-signed/grubx64.efi.signed /usr/lib/grub/x86_64-efi-signed/grubnetx64.efi.signed /usr/lib/grub/arm64-efi-signed/grubaa64.efi.signed /usr/lib/grub/arm64-efi-signed/grubnetaa64.efi.signed; do
  [[ -f "$cand" ]] && GRUB_SIGNED="$cand" && break
done
MM_BIN=""
for cand in /usr/lib/shim/mmx64.efi /usr/lib/shim/mmaa64.efi; do
  [[ -f "$cand" ]] && MM_BIN="$cand" && break
done

EFI_IMG_MB=16
if [[ -n "${SHOAL_LIVE_SIGN_KEY:-}" && -n "${SHOAL_LIVE_SIGN_CERT:-}" && -f "${SHOAL_LIVE_SIGN_KEY}" && -f "${SHOAL_LIVE_SIGN_CERT}" ]] && command -v sbsign >/dev/null 2>&1; then
  KERN_BYTES="$(stat -c%s "$KERNEL" 2>/dev/null || echo 16777216)"
  INITRD_BYTES="$(stat -c%s "$WORK/initrd.gz" 2>/dev/null || echo 67108864)"
  EFI_IMG_MB=$(( (KERN_BYTES + INITRD_BYTES) / 1048576 + 24 ))
fi

dd if=/dev/zero of="$WORK/efiboot.img" bs=1M count="$EFI_IMG_MB" status=none
mkfs.vfat "$WORK/efiboot.img" >/dev/null
mmd -i "$WORK/efiboot.img" ::/EFI ::/EFI/BOOT ::/EFI/debian ::/.disk ::/boot ::/boot/grub
mcopy -i "$WORK/efiboot.img" "$ISO_ROOT/.disk/info" ::/.disk/info
mcopy -i "$WORK/efiboot.img" "$WORK/grub.cfg" ::/boot/grub/grub.cfg

if [[ -n "${SHOAL_LIVE_SIGN_KEY:-}" && -n "${SHOAL_LIVE_SIGN_CERT:-}" && -f "${SHOAL_LIVE_SIGN_KEY}" && -f "${SHOAL_LIVE_SIGN_CERT}" ]] && command -v sbsign >/dev/null 2>&1; then
  EFI_STUB=""
  for cand in /usr/lib/systemd/boot/efi/linuxx64.efi.stub /usr/lib/systemd/boot/efi/linuxaa64.efi.stub; do
    [[ -f "$cand" ]] && EFI_STUB="$cand" && break
  done
  if command -v ukify >/dev/null 2>&1; then
    ukify build \
      --linux="$KERNEL" \
      --initrd="$WORK/initrd.gz" \
      --cmdline="$CMDLINE" \
      --os-release="$ISO_ROOT/.disk/info" \
      --signtool=sbsign \
      --secureboot-private-key="$SHOAL_LIVE_SIGN_KEY" \
      --secureboot-certificate="$SHOAL_LIVE_SIGN_CERT" \
      --output="$WORK/boot.efi"
    echo "Signed customer-PK UKI built via ukify: $OUT_DIR/shoal-live.efi"
  elif command -v objcopy >/dev/null 2>&1 && [[ -n "$EFI_STUB" ]]; then
    printf '%s\n' "$CMDLINE" > "$WORK/uki.cmdline"
    objcopy \
      --add-section .osrel="$ISO_ROOT/.disk/info" --change-section-vma .osrel=0x20000 \
      --add-section .cmdline="$WORK/uki.cmdline" --change-section-vma .cmdline=0x30000 \
      --add-section .linux="$KERNEL" --change-section-vma .linux=0x2000000 \
      --add-section .initrd="$WORK/initrd.gz" --change-section-vma .initrd=0x3000000 \
      "$EFI_STUB" "$WORK/unsigned-uki.efi"
    sbsign --key "$SHOAL_LIVE_SIGN_KEY" --cert "$SHOAL_LIVE_SIGN_CERT" \
      --output "$WORK/boot.efi" "$WORK/unsigned-uki.efi"
    echo "Signed customer-PK UKI built via objcopy+sbsign: $OUT_DIR/shoal-live.efi"
  else
    grub-mkstandalone \
      --format="$GRUB_FMT" \
      --output="$WORK/unsigned-boot.efi" \
      --locales="" \
      --fonts="" \
      "boot/grub/grub.cfg=$WORK/grub.cfg"
    sbsign --key "$SHOAL_LIVE_SIGN_KEY" --cert "$SHOAL_LIVE_SIGN_CERT" \
      --output "$WORK/boot.efi" "$WORK/unsigned-boot.efi"
    echo "Signed customer-PK GRUB EFI emitted (install ukify or systemd-boot stub for full UKI): $OUT_DIR/shoal-live.efi"
  fi
  mcopy -i "$WORK/efiboot.img" "$WORK/boot.efi" "::/EFI/BOOT/${EFI_BOOT_NAME}"
  cp "$WORK/boot.efi" "$OUT_DIR/shoal-live.efi"
elif [[ -n "$SHIM_BIN" && -n "$GRUB_SIGNED" ]]; then
  mcopy -i "$WORK/efiboot.img" "$SHIM_BIN" "::/EFI/BOOT/${EFI_BOOT_NAME}"
  mcopy -i "$WORK/efiboot.img" "$GRUB_SIGNED" "::/EFI/BOOT/${GRUB_EFI_NAME}"
  if [[ -n "$MM_BIN" ]]; then
    mcopy -i "$WORK/efiboot.img" "$MM_BIN" "::/EFI/BOOT/${MM_EFI_NAME}"
  fi
  mcopy -i "$WORK/efiboot.img" "$WORK/grub.cfg" ::/EFI/debian/grub.cfg
  mcopy -i "$WORK/efiboot.img" "$WORK/grub.cfg" ::/EFI/BOOT/grub.cfg
  echo "Using Microsoft-signed shim + signed GRUB UEFI Secure Boot chain ($ARCH)"
else
  grub-mkstandalone \
    --format="$GRUB_FMT" \
    --output="$WORK/boot.efi" \
    --locales="" \
    --fonts="" \
    "boot/grub/grub.cfg=$WORK/grub.cfg"
  mcopy -i "$WORK/efiboot.img" "$WORK/boot.efi" "::/EFI/BOOT/${EFI_BOOT_NAME}"
fi
cp "$WORK/efiboot.img" "$ISO_ROOT/boot/efiboot.img"

# 3. BIOS isolinux entry (amd64 only).
HAS_BIOS=0
if [[ "$ARCH" == "amd64" && -f /usr/lib/ISOLINUX/isolinux.bin && -f /usr/lib/syslinux/modules/bios/ldlinux.c32 ]]; then
  HAS_BIOS=1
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
fi

# Optional pre-baked offline container tarballs (live-image/images/*.tar).
if [[ -d /build/images ]]; then
  mkdir -p "$ISO_ROOT/images"
  for t in /build/images/*.tar; do
    [[ -f "$t" ]] && cp "$t" "$ISO_ROOT/images/"
  done
fi

# 4. Stamp El Torito ISO (dual-boot UEFI+BIOS on amd64; UEFI-only on arm64).
ISO_FILE="shoal-live-${ARCH}.iso"
BUNDLE_FILE="shoal-live-image-${ARCH}.tar.gz"
if [[ "$HAS_BIOS" -eq 1 ]]; then
  xorriso -as mkisofs \
    -o "$OUT_DIR/$ISO_FILE" \
    -V "SHOAL_LIVE" \
    -r -J \
    -b boot/isolinux/isolinux.bin \
    -c boot/isolinux/boot.cat \
    -no-emul-boot -boot-load-size 4 -boot-info-table \
    -eltorito-alt-boot \
    -e boot/efiboot.img \
    -no-emul-boot \
    "$ISO_ROOT"
else
  xorriso -as mkisofs \
    -o "$OUT_DIR/$ISO_FILE" \
    -V "SHOAL_LIVE" \
    -r -J \
    -e boot/efiboot.img \
    -no-emul-boot \
    "$ISO_ROOT"
fi

# 5. Export standalone live-image bundle tarball for zero-copy VirtualISO assembly.
LIVE_BUNDLE="$WORK/live-image"
mkdir -p "$LIVE_BUNDLE"
cp "$KERNEL" "$LIVE_BUNDLE/vmlinuz"
cp "$WORK/initrd.gz" "$LIVE_BUNDLE/initrd.gz"
cp "$WORK/efiboot.img" "$LIVE_BUNDLE/efiboot.img"
if [[ "$HAS_BIOS" -eq 1 ]]; then
  cp /usr/lib/ISOLINUX/isolinux.bin "$LIVE_BUNDLE/isolinux.bin"
  cp /usr/lib/syslinux/modules/bios/ldlinux.c32 "$LIVE_BUNDLE/ldlinux.c32"
fi
cp "$AGENT_BIN" "$LIVE_BUNDLE/shoal-agent"
if [[ -f "$ISO_ROOT/live/filesystem.squashfs" ]]; then
  cp "$ISO_ROOT/live/filesystem.squashfs" "$LIVE_BUNDLE/filesystem.squashfs"
fi
if [[ -f "$ISO_ROOT/live/filesystem.squashfs.verity" ]]; then
  cp "$ISO_ROOT/live/filesystem.squashfs.verity" "$LIVE_BUNDLE/filesystem.squashfs.verity"
  chmod 0644 "$LIVE_BUNDLE/filesystem.squashfs.verity"
fi
cp "$WORK/grub.cfg" "$LIVE_BUNDLE/grub.cfg"
tar -czf "$OUT_DIR/$BUNDLE_FILE" -C "$LIVE_BUNDLE" .

(cd "$OUT_DIR" && sha256sum "$ISO_FILE" "$BUNDLE_FILE" > SHA256SUMS)
ls -lh "$OUT_DIR"
