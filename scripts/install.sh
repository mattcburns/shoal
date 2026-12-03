#!/bin/sh
# SPDX-License-Identifier: AGPL-3.0-or-later
#
# Shoal installer for Linux and macOS.
#
# Usage:
#   curl -fsSL https://raw.githubusercontent.com/mattcburns/shoal/master/scripts/install.sh | sh
#   curl -fsSL https://raw.githubusercontent.com/mattcburns/shoal/master/scripts/install.sh | sudo sh -s -- --server
#   curl -fsSL https://raw.githubusercontent.com/mattcburns/shoal/master/scripts/install.sh | sudo sh -s -- --uninstall [--purge]
#
# Options:
#   --version <vX.Y.Z>  Install a specific release tag (default: latest)
#   --bin-dir <path>    Destination for the shoal binary (default: /usr/local/bin or ~/.local/bin)
#   --server            Also download shoal-live-image-amd64.tar.gz into /var/lib/shoal/live-image
#                       and install the systemd unit (/etc/systemd/system/shoal.service) on Linux
#   --uninstall         Stop/disable shoal.service (if present) and remove the shoal binary and unit file
#                       (preserves /etc/shoal and /var/lib/shoal unless --purge is also passed)
#   --purge             With --uninstall: also remove /etc/shoal, /var/lib/shoal, and the shoal system user

set -eu

REPO="mattcburns/shoal"
VERSION="latest"
BIN_DIR=""
INSTALL_SERVER=0
UNINSTALL=0
PURGE=0

while [ $# -gt 0 ]; do
  case "$1" in
    --version)
      VERSION="$2"
      shift 2
      ;;
    --bin-dir)
      BIN_DIR="$2"
      shift 2
      ;;
    --server)
      INSTALL_SERVER=1
      shift
      ;;
    --uninstall)
      UNINSTALL=1
      shift
      ;;
    --purge)
      PURGE=1
      shift
      ;;
    -h|--help)
      sed -n '3,18p' "$0"
      exit 0
      ;;
    *)
      echo "Unknown option: $1" >&2
      exit 1
      ;;
  esac
done

if [ "$UNINSTALL" -eq 1 ]; then
  if [ -z "$BIN_DIR" ]; then
    if [ -f /usr/local/bin/shoal ]; then
      BIN_DIR="/usr/local/bin"
    elif [ -f "${HOME}/.local/bin/shoal" ]; then
      BIN_DIR="${HOME}/.local/bin"
    else
      BIN_DIR="/usr/local/bin"
    fi
  fi

  if [ -f /etc/systemd/system/shoal.service ]; then
    if [ "$(id -u)" -ne 0 ]; then
      echo "Error: removing /etc/systemd/system/shoal.service requires root (run with sudo)" >&2
      exit 1
    fi
    if command -v systemctl >/dev/null 2>&1; then
      systemctl disable --now shoal 2>/dev/null || true
    fi
    rm -f /etc/systemd/system/shoal.service
    if command -v systemctl >/dev/null 2>&1; then
      systemctl daemon-reload
    fi
    echo "Removed /etc/systemd/system/shoal.service"
  fi

  if [ -f "${BIN_DIR}/shoal" ]; then
    rm -f "${BIN_DIR}/shoal"
    echo "Removed ${BIN_DIR}/shoal"
  else
    echo "No shoal binary found at ${BIN_DIR}/shoal"
  fi

  if [ "$PURGE" -eq 1 ]; then
    if [ "$(id -u)" -ne 0 ]; then
      echo "Error: --purge requires root (run with sudo)" >&2
      exit 1
    fi
    rm -rf /etc/shoal /var/lib/shoal
    if id -u shoal >/dev/null 2>&1; then
      userdel shoal 2>/dev/null || deluser shoal 2>/dev/null || true
    fi
    echo "Purged /etc/shoal, /var/lib/shoal, and the shoal system user"
  elif [ -d /etc/shoal ] || [ -d /var/lib/shoal ]; then
    echo "Preserved /etc/shoal and /var/lib/shoal (re-run with --uninstall --purge to remove all config and state)"
  fi

  echo "Shoal uninstalled."
  exit 0
fi

need_cmd() {
  if ! command -v "$1" >/dev/null 2>&1; then
    echo "Error: required command '$1' not found" >&2
    exit 1
  fi
}

need_cmd curl
need_cmd tar

OS="$(uname -s | tr '[:upper:]' '[:lower:]')"
ARCH="$(uname -m)"
case "$OS" in
  linux|darwin) ;;
  *) echo "Error: unsupported OS '$OS'" >&2; exit 1 ;;
esac
case "$ARCH" in
  x86_64|amd64) ARCH="amd64" ;;
  aarch64|arm64) ARCH="arm64" ;;
  *) echo "Error: unsupported architecture '$ARCH'" >&2; exit 1 ;;
esac

if [ -z "$BIN_DIR" ]; then
  if [ "$(id -u)" -eq 0 ] || [ -w /usr/local/bin ]; then
    BIN_DIR="/usr/local/bin"
  else
    BIN_DIR="${HOME}/.local/bin"
  fi
fi

if [ "$VERSION" = "latest" ]; then
  VERSION="$(curl -fsSL "https://api.github.com/repos/${REPO}/releases/latest" \
    | sed -n 's/.*"tag_name"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p' | head -n 1)"
  if [ -z "$VERSION" ]; then
    echo "Error: could not resolve latest release tag from GitHub" >&2
    exit 1
  fi
fi

VER_CLEAN="${VERSION#v}"
ARCHIVE="shoal_${VER_CLEAN}_${OS}_${ARCH}.tar.gz"
BASE_URL="https://github.com/${REPO}/releases/download/${VERSION}"

TMPDIR="$(mktemp -d)"
trap 'rm -rf "$TMPDIR"' EXIT

echo "Downloading ${ARCHIVE} (${VERSION})..."
curl -fsSL "${BASE_URL}/${ARCHIVE}" -o "${TMPDIR}/${ARCHIVE}"
curl -fsSL "${BASE_URL}/shoal-SHA256SUMS" -o "${TMPDIR}/shoal-SHA256SUMS"

verify_sha256() {
  file="$1"
  sums="$2"
  expected="$(awk -v f="$file" '$2 == f { print $1 }' "$sums")"
  if [ -z "$expected" ]; then
    echo "Error: checksum for ${file} not found in ${sums}" >&2
    exit 1
  fi
  if command -v sha256sum >/dev/null 2>&1; then
    actual="$(sha256sum "${TMPDIR}/${file}" | awk '{ print $1 }')"
  elif command -v shasum >/dev/null 2>&1; then
    actual="$(shasum -a 256 "${TMPDIR}/${file}" | awk '{ print $1 }')"
  else
    echo "Warning: sha256sum/shasum not found, skipping checksum verification" >&2
    return 0
  fi
  if [ "$actual" != "$expected" ]; then
    echo "Error: checksum mismatch for ${file}" >&2
    echo "  expected: ${expected}" >&2
    echo "  actual:   ${actual}" >&2
    exit 1
  fi
}

verify_sha256 "$ARCHIVE" "${TMPDIR}/shoal-SHA256SUMS"

tar -C "$TMPDIR" -xzf "${TMPDIR}/${ARCHIVE}" shoal
mkdir -p "$BIN_DIR"
install -m 0755 "${TMPDIR}/shoal" "${BIN_DIR}/shoal"

echo "Installed shoal to ${BIN_DIR}/shoal ($("${BIN_DIR}/shoal" version))"

if [ "$INSTALL_SERVER" -eq 1 ]; then
  if [ "$OS" != "linux" ]; then
    echo "Note: --server systemd setup is Linux-only; skipping service installation."
    exit 0
  fi
  if [ "$(id -u)" -ne 0 ]; then
    echo "Error: --server requires root (run with sudo)" >&2
    exit 1
  fi

  if ! id -u shoal >/dev/null 2>&1; then
    useradd --system --home-dir /var/lib/shoal --shell /usr/sbin/nologin shoal 2>/dev/null \
      || adduser --system --home /var/lib/shoal --shell /sbin/nologin shoal
  fi

  mkdir -p /var/lib/shoal/live-image /var/lib/shoal/isos /etc/shoal

  echo "Downloading shoal-live-image-amd64.tar.gz (${VERSION})..."
  curl -fsSL "${BASE_URL}/shoal-live-image-amd64.tar.gz" -o "${TMPDIR}/shoal-live-image-amd64.tar.gz"
  curl -fsSL "${BASE_URL}/shoal-live-SHA256SUMS" -o "${TMPDIR}/shoal-live-SHA256SUMS"
  verify_sha256 "shoal-live-image-amd64.tar.gz" "${TMPDIR}/shoal-live-SHA256SUMS"

  rm -rf /var/lib/shoal/live-image/*
  tar -C /var/lib/shoal/live-image -xzf "${TMPDIR}/shoal-live-image-amd64.tar.gz"
  chown -R shoal:shoal /var/lib/shoal

  RAW_BASE="https://raw.githubusercontent.com/${REPO}/${VERSION}"
  curl -fsSL "${RAW_BASE}/packaging/systemd/shoal.service" -o /etc/systemd/system/shoal.service
  if [ ! -f /etc/shoal/shoal.env ]; then
    curl -fsSL "${RAW_BASE}/packaging/systemd/shoal.env.example" -o /etc/shoal/shoal.env
    chmod 600 /etc/shoal/shoal.env
    chown shoal:shoal /etc/shoal/shoal.env
  fi

  if command -v systemctl >/dev/null 2>&1; then
    systemctl daemon-reload
  fi

  cat <<'EOF'

Shoal server components installed!
Next steps:
  1. Edit /etc/shoal/shoal.env (set SHOAL_ISO_BASE_URL to this host's BMC-reachable IP and set SHOAL_API_TOKEN)
  2. Start the service:
       sudo systemctl enable --now shoal
  3. Check status and open the embedded Web UI:
       sudo systemctl status shoal
       curl -fsS http://127.0.0.1:8088/readyz
       # Web UI: http://<this-host>:8088/
EOF
fi
