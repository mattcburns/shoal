#!/usr/bin/env bash
# bootstrap.sh — Minimal Day-0 prerequisite installer for Ubuntu 24.04 LTS (noble).
# Installs ansible-core and pinned Ansible Galaxy collections so `site.yml` can
# converge a fresh Linux server locally (`inventory/local.yml`).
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
  if [[ "${ID:-}" != "ubuntu" ]]; then
    echo "warning: expected Ubuntu 24.04 LTS, detected ID=${ID:-unknown} VERSION_ID=${VERSION_ID:-unknown}" >&2
  fi
fi

export DEBIAN_FRONTEND=noninteractive
echo "==> Installing ansible-core and python3-apt..."
apt-get update -qq
apt-get install -y --no-install-recommends \
  ansible-core \
  ca-certificates \
  curl \
  git \
  python3 \
  python3-apt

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
