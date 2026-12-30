# Napkin: Safe Rolling Fleet Batches

**Status:** Napkin (Unscheduled) · **Complexity:** Medium

## Problem
Operators and agents currently have to script multi-device fan-out externally, even for routine single-rack provisioning, inspection, or sanitization waves.

## Sketch
- Add a general-purpose rolling batch controller (`/v1/batches` and `shoal batch`) capable of running any Operator Script or primitive against a label selector (e.g., `rack=r04,role=worker`).
- Controls:
  - `canary_count` (run a small subset first, verify, then proceed)
  - `max_concurrency`
  - `max_failures` circuit-breaker
  - Full lifecycle: `create` (with `dry_run`), `list`, `get`, `items`, `pause`, `resume`, `cancel`, `retry`, `delete`
- Built directly on top of existing per-device kernel leases and `PlanLedger`.
- Respects `flash_lock` and `maintenance_mode` (marking busy/locked targets for retry rather than preempting them).

## Fit with Shoal Invariants
- Shares concurrency and state-machine patterns with `/v1/security/rotations` in [`bmc-pki-rotation-doctor-openapi.md`](../design/bmc-pki-rotation-doctor-openapi.md).
- Autonomous single-site controller using existing SQLite `shoal.db` persistence.

## Open Questions
- Should `/v1/batches` and `/v1/security/rotations` share a single internal wave-runner package from day one?
- Should batch execution support per-wave soak/wait delays between canary and full fleet rollout?
