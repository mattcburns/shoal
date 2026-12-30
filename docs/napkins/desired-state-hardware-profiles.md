# Napkin: Declarative BIOS / BMC / Storage Desired-State Profiles

**Status:** Napkin (Unscheduled) · **Complexity:** Medium

## Problem
Shoal already caches read-only inventory snapshots (`/v1/devices/{id}/{bios,storage,network,bmc}`), but detecting and remediating configuration drift across a fleet still requires ad-hoc Redfish calls per vendor.

## Sketch
- Define reusable declarative hardware profiles covering:
  - BIOS attributes (virtualization, SR-IOV, C-states/power profiles, Secure Boot baseline)
  - BMC settings (NTP, syslog, power-restore policy, service toggles)
  - Storage layout intent (JBOD vs RAID controller mode)
- Expose two core verbs across HTTP/CLI/MCP:
  - **`diff` (dry-run):** compares desired profile against cached `/v1/devices/{id}/{bios,storage,network,bmc}` snapshots (or live Redfish read) and returns a structured drift report.
  - **`apply`:** translates desired changes through `vendor_profile.v1.json` (handling Dell `Bios/Settings` + job queue vs HPE/Supermicro reboot-to-apply semantics) and gates disruptive reboots on `allow_disruptive`.
- Support 3-layer storage overlay (`Layer 2 local > Layer 1 bundles > Layer 0 builtins`) matching scripts and vendor profiles.

## Fit with Shoal Invariants
- Extends existing `vendor_profile.v1.json` and `telemetry_inventory_latest` table.
- Keeps vendor-specific attribute mappings in JSON data rather than Go branches.

## Open Questions
- How should profiles handle firmware-version-dependent BIOS attribute names without becoming brittle?
- Should drift checks run periodically inside `observe/poll` and emit events on mismatch?
