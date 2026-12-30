# Napkin: Additional OS Seeds, Vendor Profiles & Fixture Recorder

**Status:** Napkin (Unscheduled) · **Complexity:** Low–Medium

## Problem
Broadening turnkey OS provisioning and hardware vendor coverage delivers immediate operator value while reusing Shoal's existing `seediso`, `shoal-guestd`, and `vendor_profile.v1.json` machinery.

## Sketch
- **Layer 0 OS Seed Scripts (`internal/primitives/script/seeds/`):**
  - **Talos Linux** (immutable Kubernetes bare metal — strong natural fit for Shoal)
  - **RHEL / Rocky / Alma** (Kickstart over zero-copy ISO overlay)
  - **Proxmox VE** (automated answer-file ISO overlay)
  - **Debian / NixOS**
- **Builtin `vendor_profile.v1.json` Profiles:**
  - **Lenovo XCC**
  - **Cisco CIMC**
  - **AMI MegaRAC** (ASUS, Gigabyte, ASRock Rack)
  - **ARM64 Ampere / NVIDIA Grace-DGX-HGX**
- **Redacting Fixture Recorder (`shoal redfish record`):**
  - Walk a live BMC's Redfish tree and emit an anonymized fixture bundle suitable for contract tests and vendor profile authoring.
  - Auto-redact serial numbers, asset tags, MAC addresses, IP addresses, hostnames, and credentials via `internal/common/redact`.

## Fit with Shoal Invariants
- Pure data additions for seeds and vendor profiles; no core kernel changes required.
- Fixture recorder strengthens Tier 1 vendor contract tests without leaking sensitive fleet identifiers.

## Open Questions
- Should `shoal redfish record` cap crawl depth / skip large log collections by default to keep fixture sizes small and fast?
