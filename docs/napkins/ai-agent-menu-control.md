# Napkin: AI Agent-Driven BIOS & RAID Menu Control

**Status:** Napkin (Unscheduled) · **Complexity:** Medium–High

## Problem
Operators and agents still hit machines whose BIOS setup and RAID option-ROM menus hold the settings that actually decide boot, virtualization, and disk layout. Shoal already applies many of those settings through Redfish `Bios/Settings` and in-band vendor CLIs (`perccli`, `storcli`, `ssacli`) after `guest.boot-live`, but a large class of hosts never expose the needed knobs as writable Redfish resources. Today that gap is closed by a human on a KVM console.

## Why Redfish Is Insufficient
- Redfish `Bios` attributes are a vendor-filtered subset of Setup. Hidden, locked, or license-gated options (Supermicro `SFT-OOB-LIC`, older iLO/iDRAC firmware, whitebox AMI menus) exist only on the firmware screen.
- RAID controllers often publish volumes after they exist, while create-array, import-foreign-config, and HBA/RAID mode switches live in a POST option ROM (`Ctrl-R`, `F10`, `Ctrl-A`) or a graphical utility with no Redfish action.
- Storage inventory can look complete while the writable RAID API is missing. A 404 or empty `Actions` block is indistinguishable from "this controller has no RAID surface."
- In-band CLIs help after Linux is up. They cannot run when the disk layout must be correct before the installer boots, and they are absent on hosts that never reach `shoal-guestd`.

## Sketch
Keep the kernel deterministic. An external AI agent (MCP / CLI / REST caller) drives firmware menus with existing primitives; vision and menu reasoning stay in the caller, matching [`deterministic-kernel-ai-removal.md`](../design/deterministic-kernel-ai-removal.md).

1. Acquire a leased job. Request `allow_disruptive` for setup boots and reboots. Request `allow_destructive` only after a human has approved the change.
2. Enter firmware Setup via `redfish.boot-override` (`bios-setup`), or catch the RAID option-ROM prompt during POST.
3. Observe with `console.screenshot` (blob + MCP `image` block) and `console.read` / `console.expect`.
4. Navigate with `console.send` keystrokes (`F2`, `DEL`, arrows, `ENTER`, `ESC`).
5. Confirm the result after reboot with a fresh screenshot plus any Redfish inventory that does exist (`/v1/devices/{id}/inventory/bios|storage`).
6. Prefer Redfish or in-band vendor CLIs whenever those surfaces actually expose the setting; use menu control as the fallback.

No local VLM or OCR inside `shoal`. The kernel captures frames, buffers SOL, and injects keys.

## Safety Constraints
- Exclusive device leases. Menu keystrokes require ownership of the job SOL session.
- Honor `flash_lock`, `maintenance_mode`, `hold_state=rescue`, and `allow_disruptive` for setup boots and reboots.
- Never log, persist, or return BIOS, BMC, or RAID passwords or other secrets. Redact console captures and SOL transcripts that echo typed secrets.
- Destructive menu actions (array delete, foreign-config clear, Secure Boot key reset, BIOS password change) require explicit human approval before the confirming keystroke. An agent-set `allow_destructive` flag is the capability gate; human approval is a separate step.
- Stop and hand off when the screen does not match the expected menu, a stall timeout fires, or the agent cannot prove the current selection.

## Fit with Shoal Invariants
- Reuses SOL, KVM screenshots, boot override, leases, and RBAC. Zero new third-party dependencies; stays `CGO_ENABLED=0`.
- Kernel remains a capability surface. Menu policy, vision, and approval workflow live outside Shoal.

## Open Questions
- Should destructive menu confirmation become a first-class kernel gate (approval token or two-person rule), or remain an external operator workflow?
- How should agents distinguish a graphical RAID option ROM (screenshot-only) from a serial-redirected text menu?
- When Redfish later exposes the same setting, should menu control refuse to run and force the structured path?
- What lab fixture can exercise BIOS Setup and RAID POST menus without real option-ROM hardware?
