# Multi-stage reproducible builder for Shoal's live ISO (dual-boot UEFI+BIOS on amd64,
# UEFI-only on arm64) and standalone kernel/UEFI live-image bundle.
# No privileged mode or loop mounts required.
#
# Flavors (SHOAL_LIVE_FLAVOR):
#   - containers (default): minimal Debian glibc squashfs rootfs with podman,
#                           crun, udev, nvme-cli, and shoal-agent
#   - slim:                 fast-boot initramfs only (busybox-static + shoal-agent)

FROM golang:1.26-bookworm AS agent-build
ARG TARGETARCH=amd64
WORKDIR /src
COPY go.mod go.sum ./
COPY cmd ./cmd
COPY internal ./internal
COPY prompts ./prompts
RUN CGO_ENABLED=0 GOOS=linux GOARCH="${TARGETARCH}" \
    go build -trimpath -ldflags="-s -w" -o /out/shoal-agent ./cmd/shoal-agent

FROM debian:bookworm-slim AS rootfs-build
ENV DEBIAN_FRONTEND=noninteractive
RUN apt-get update && apt-get install -y --no-install-recommends \
      podman \
      crun \
      conmon \
      fuse-overlayfs \
      slirp4netns \
      ca-certificates \
      udev \
      kmod \
      util-linux \
      iproute2 \
      iputils-ping \
      isc-dhcp-client \
      nvme-cli \
      pciutils \
      gdisk \
      dosfstools \
      e2fsprogs \
      btrfs-progs \
      zstd \
      efibootmgr \
      smartmontools \
      ethtool \
      ipmitool \
      cryptsetup-bin \
      hdparm \
      sg3-utils \
      mokutil \
      sbsigntool \
      qemu-utils \
      xz-utils \
      busybox-static \
    && rm -rf /var/lib/apt/lists/* /var/cache/apt/* /usr/share/doc/* /usr/share/man/*

COPY --from=agent-build /out/shoal-agent /usr/local/bin/shoal-agent
RUN chmod 0755 /usr/local/bin/shoal-agent \
    && mkdir -p /etc/containers /run/containers/storage /run/containers/runroot /mnt/cdrom /mnt/seed /shoal/work
COPY live-image/storage.conf /etc/containers/storage.conf

FROM debian:bookworm-slim AS iso-build
ARG TARGETARCH=amd64
ENV DEBIAN_FRONTEND=noninteractive
RUN apt-get update && apt-get install -y --no-install-recommends \
      "linux-image-${TARGETARCH}" \
      busybox-static \
      kmod \
      cpio \
      gzip \
      squashfs-tools \
      xorriso \
      "grub-efi-${TARGETARCH}-bin" \
      "grub-efi-${TARGETARCH}-signed" \
      shim-signed \
      grub-common \
      cryptsetup-bin \
      sbsigntool \
      binutils \
      mtools \
      dosfstools \
    && if [ "${TARGETARCH}" = "amd64" ]; then \
      apt-get install -y --no-install-recommends isolinux syslinux-common; \
    fi \
    && rm -rf /var/lib/apt/lists/*

WORKDIR /build
COPY --from=agent-build /out/shoal-agent /build/shoal-agent
COPY --from=rootfs-build / /build/rootfs/
COPY live-image/build.sh /build/build.sh
RUN chmod +x /build/build.sh

ARG SHOAL_LIVE_FLAVOR=containers
ENV SHOAL_LIVE_FLAVOR=${SHOAL_LIVE_FLAVOR} \
    SHOAL_LIVE_ARCH=${TARGETARCH}

RUN /build/build.sh /out

FROM scratch AS artifacts
COPY --from=iso-build /out/ /