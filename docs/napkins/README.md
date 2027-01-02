# Shoal Napkins

Back-of-the-napkin ideas kept for future reference — unscheduled, lightweight, and intentionally brief. When an idea is selected for implementation, it graduates to a full technical design under [`docs/design/`](../design/).

Every napkin notes how the idea fits Shoal's core invariants: single `CGO_ENABLED=0` binary (Linux/macOS/Windows), minimal dependencies (`golang.org/x/crypto`, `golang.org/x/sys`, pure-Go `modernc.org/sqlite`), composable atomic primitives, and an autonomous single-site core.

## Napkin Index

| Napkin | Area | Complexity | Summary |
|---|---|---|---|
| [hardware-burnin-acceptance.md](./hardware-burnin-acceptance.md) | Lifecycle / Verify | Medium | Day-0 / post-RMA hardware burn-in (`burnin-validate`) emitting a signed Hardware Acceptance Receipt. |
| [rolling-fleet-batches.md](./rolling-fleet-batches.md) | Fleet Ops | Medium | Label-selector rolling batches (`/v1/batches`, `shoal batch`) with canary, concurrency, and circuit-breaker controls. |
| [live-sse-and-console-attach.md](./live-sse-and-console-attach.md) | Observability / Debug | Low–Medium | Pure-stdlib SSE event streaming (`GET /v1/events/stream`) and interactive `shoal console attach`. |
| [desired-state-hardware-profiles.md](./desired-state-hardware-profiles.md) | Config / Drift | Medium | Declarative BIOS / BMC / Storage profiles with dry-run `diff` and vendor-profile-driven `apply`. |
| [os-seeds-and-vendor-ecosystem.md](./os-seeds-and-vendor-ecosystem.md) | OS / Vendors | Low–Medium | Talos, RHEL/Rocky/Alma, Proxmox VE seeds; Lenovo/Cisco/MegaRAC/ARM64 profiles; `shoal redfish record`. |
| [push-events-webhooks-and-discovery.md](./push-events-webhooks-and-discovery.md) | Events / Discovery | Medium | Redfish push event subscriptions, HMAC-signed outbound webhooks, and controlled CIDR/LLDP discovery. |
| [embedded-operator-ui.md](./embedded-operator-ui.md) | UX / Ops | Medium | Opt-in `go:embed` SPA web UI with zero Node build deps, gated by existing OIDC/API-key RBAC. |
| [external-integrations-and-deferred.md](./external-integrations-and-deferred.md) | Ecosystem / Deferred | Medium–High | Terraform/OpenTofu, CAPI, NetBox/Nautobot adapters, plus deferred backlog `D3` (OCI bundles) and `D5` (Postgres). |

## Promoted to `docs/design/`

The following ideas graduated to a phased implementation guide in [`docs/design/bmc-pki-rotation-doctor-openapi.md`](../design/bmc-pki-rotation-doctor-openapi.md):

1. **BMC TLS Certificate & Password Rotation** — vendor-profile `CertificateConfig`, `redfish.cert.*`, and two-phase single-device password rotation. Bulk rotation was removed.
2. **`shoal doctor`** — shared `internal/doctor/` preflight and live operational diagnostics.
3. **OpenAPI 3.1 Specification & Unified Error Handling** — unified `ErrorEnvelope`, exported sentinels & `redfish.HTTPError`, swallowed-error/CLI/MCP fixes, zero-dependency `GET /v1/openapi.json`, committed `docs/openapi.json`, and `scripts/repoaudit` parity gate.
4. **AI Agent-Driven BIOS & RAID Menu Control** — promoted to [`docs/design/ai-agent-menu-control.md`](../design/ai-agent-menu-control.md) (deterministic VT100 screen emulator, key dialects, secret echo scrubbing, `redfish.capabilities`, vendor-profile `firmware_menu`, and `console.trace`).
