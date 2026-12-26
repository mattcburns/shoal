#!/usr/bin/env bash
# bootstrap.sh — Minimal Day-0 prerequisite installer for Ubuntu (apt) and
# Arch/CachyOS (pacman) x86_64 hosts.
# Installs ansible-core and pinned Ansible Galaxy collections so `site.yml` can
# converge a fresh Linux host locally (`inventory/local.yml`).
#
# Usage:
#   sudo ./lab/bootstrap.sh
set -euo pipefail

if [[ "${EUID}" -ne 0 ]]; then
  echo "error: please run as root (e.g. sudo ./lab/bootstrap.sh)" >&2
  exit 1
fi

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"

if [[ -f /etc/os-release ]]; then
  # shellcheck disable=SC1091
  . /etc/os-release
  if [[ "${ID:-}" != "ubuntu" && "${ID:-}" != "arch" && "${ID:-}" != "cachyos" && " ${ID_LIKE:-} " != *" arch "* ]]; then
    echo "warning: expected Ubuntu or Arch/CachyOS, detected ID=${ID:-unknown} ID_LIKE=${ID_LIKE:-none} VERSION_ID=${VERSION_ID:-unknown}" >&2
  fi
fi

if command -v apt-get >/dev/null 2>&1; then
  export DEBIAN_FRONTEND=noninteractive
  echo "==> Installing ansible-core and python3-apt via apt..."
  apt-get update -qq
  apt-get install -y --no-install-recommends \
    ansible-core \
    ca-certificates \
    curl \
    git \
    python3 \
    python3-apt
elif command -v pacman >/dev/null 2>&1; then
  echo "==> Installing ansible-core and prerequisites via pacman..."
  pacman -Sy --noconfirm --needed \
    ansible-core \
    ca-certificates \
    curl \
    git \
    python
else
  echo "error: unsupported package manager (expected apt-get or pacman)" >&2
  exit 1
fi

echo "==> Installing pinned Ansible Galaxy collections..."
ansible-galaxy collection install \
  -r "${SCRIPT_DIR}/ansible/requirements.yml" \
  -p /usr/share/ansible/collections

cat <<EOF

Bootstrap complete.
Next steps (run from repository root):
  1. Inspect or customize lab/ansible/group_vars/all.yml
  2. Converge the full lab environment:
       ansible-playbook -i lab/ansible/inventory/local.yml lab/ansible/site.yml
  3. Run unit + Redfish + live UEFI KVM smoke tests:
       ansible-playbook -i lab/ansible/inventory/local.yml lab/ansible/playbooks/smoke-test.yml
EOF
