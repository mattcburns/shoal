# Napkin: Embedded Minimal Operator Web UI

**Status:** Napkin (Unscheduled) · **Complexity:** Medium

## Problem
Operators who do not live in the CLI or an MCP agent lack a quick visual view of rack health, active jobs, live consoles, and compliance receipts.

## Sketch
- Opt-in, zero-Node-build-dependency SPA embedded via `//go:embed` and enabled explicitly (e.g., `-ui` / `SHOAL_UI_ENABLED=true`).
- Disabled by default on `SHOAL_STORAGE_PROFILE=switch` to preserve flash and memory budgets.
- Thin client over existing `/v1/*` APIs (and SSE from [live-sse-and-console-attach.md](./live-sse-and-console-attach.md)):
  - Rack / device health matrix and lifecycle states
  - Active leases, `flash_lock`, and `maintenance_mode` indicators
  - Live SOL console tail + KVM screenshot viewer
  - Job W3C trace waterfall
  - Attestation receipts, sanitization certificates, rotation runs, and audit log viewer
- Strictly gated by existing OIDC / API-key RBAC (no separate auth system).

## Fit with Shoal Invariants
- Zero npm/Node toolchain required to build the single `CGO_ENABLED=0` binary.
- Pure thin layer over `/v1/*` so API/CLI/MCP parity stays primary.

## Open Questions
- Keep strictly read-only in v1 or allow guarded power/drain/retry actions?
- Serve CSP headers tight enough to eliminate inline script/style risks when embedded?
