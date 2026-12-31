# Napkin: Live Event Streaming (SSE) & Interactive Console Attach

**Status:** Napkin (Unscheduled) · **Complexity:** Low–Medium

## Problem
External UIs, agents, and operators currently poll `/v1/events/since` (or long-poll `/v1/events/wait`) and `/v1/agent/jobs/{id}/console/read` to track progress and debug hung BIOS or OS installer screens.

## Sketch
- **SSE Event Stream:** Pure-stdlib `GET /v1/events/stream` (`text/event-stream`) + `shoal events watch` subscribing directly to the existing O(1) `eventlog` ring, with optional `device_id`, `job_id`, and `since_seq` filters plus `Last-Event-ID` reconnect support.
- **Interactive Console Attach:** `shoal console attach <device|job>` (backed by SSE/WebSocket live SOL tail) for live debugging when a host hangs in firmware or installer prompts, respecting existing RBAC device scoping and active job leases.
- Keep read-only tailing safe alongside active `shoal-guestd` or automation jobs without interrupting protocol framing.

## Fit with Shoal Invariants
- Pure Go stdlib for SSE; zero new third-party dependencies.
- Reuses existing `eventlog` ring, `observe/sol`, and auth/RBAC middleware.

## Open Questions
- Should interactive write-back on `console attach` require a separate capability/flag when a job already owns the SOL lease?
- What heartbeat interval and slow-consumer drop policy prevent stalled clients from buffering memory?
