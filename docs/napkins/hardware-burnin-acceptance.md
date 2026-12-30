# Napkin: Hardware Burn-In & Signed Acceptance Receipts

**Status:** Napkin (Unscheduled) · **Complexity:** Medium

## Problem
Shoal already emits signed TPM/CC **Attestation Receipts** and NIST SP 800-88 **Sanitization Certificates**, but lacks the Day-0 / post-RMA **Hardware Acceptance** bookend verifying a server is healthy before placing it into service.

## Sketch
- Add a composable `shoal-live` script (`burnin-validate`) and receipt type covering:
  - ECC / EDAC memory error checks
  - NVMe / SSD SMART health + quick bounded I/O check
  - NIC link speed + LLDP switch-port verification
  - CPU thermal stress window
  - Optional GPU diagnostics (via OCI container action on `shoal-guestd`)
- Persist a signed **Hardware Acceptance Receipt** (using existing optional Ed25519 receipt signing) in `shoal.db` before transitioning `DeviceIdentity.LifecycleState` to `ready`.
- Expose pass/fail thresholds as script parameters so operators can tailor short RMA checks vs deep Day-0 burn-ins.

## Fit with Shoal Invariants
- Reuses `shoal-guestd`, `verify.*`, OCI hardware action containers, and Ed25519 signing.
- Zero new third-party Go dependencies; stays `CGO_ENABLED=0`.

## Open Questions
- Should acceptance receipts live in a dedicated `acceptance_receipts` table or share a generalized `receipts` store alongside `attest_receipts`?
- What default stress duration balances catching flaky DIMMs/NVMe without slowing lab or RMA pipelines?
