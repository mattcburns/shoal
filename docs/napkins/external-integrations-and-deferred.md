# Napkin: External Integrations & Carried-Forward Deferred Items

**Status:** Napkin (Unscheduled) · **Complexity:** Medium–High

## Problem
Shoal intentionally stays a self-contained single-site capability kernel, so ecosystem orchestration and multi-site control-plane concerns belong in companion tools built on `/v1/*`, `/v1/events/since`, OpenAPI 3.1, and `/mcp`. Meanwhile, two earlier optional design items remain deferred.

## Sketch — External Companion Integrations (Separate Repos)
All enabled cleanly once the OpenAPI 3.1 spec ([`bmc-pki-rotation-doctor-openapi.md`](../design/bmc-pki-rotation-doctor-openapi.md)) ships:
- **Terraform / OpenTofu Provider (`terraform-provider-shoal`):** Manage devices, labels, vendor profiles, scripts, attest policies, and provisioning lifecycles declaratively.
- **Kubernetes Cluster API (CAPI) Bare-Metal Provider:** Bridge CAPI `Machine` lifecycles to Shoal leases, OS provisioning, and sanitization.
- **NetBox / Nautobot Sync Adapter:** Bidirectional inventory/rack/label synchronization consuming Shoal events and `/v1/devices`.

## Carried-Forward Deferred Items
Tracked originally in [`docs/design/design-parity-and-hardening-plan.md`](../design/design-parity-and-hardening-plan.md) §4:

| # | Item | Source Design Doc | Decision Notes / Trade-offs |
|---|---|---|---|
| **D3** | OCI Registry Push/Pull for bundles (`shoal bundle push` / `shoal bundle pull` + optional Cosign/Sigstore verification) | [`primitives-foundation-and-playbooks.md`](../design/primitives-foundation-and-playbooks.md) | Bundles currently ship as `.tar.gz` archives via local/HTTP import/export/sync. Revisit if fleets standardize on registry-distributed packs alongside `shoal-live`. |
| **D5** | Optional external `SHOAL_DB_BACKEND=postgres` adapter | [`scaling-and-sqlite-persistence.md`](../design/scaling-and-sqlite-persistence.md) §4.2 | Pure-Go SQLite WAL (`shoal.db` + `telemetry.db`) covers single-site fleets through 5,000+ devices with zero external DB operations. Revisit only if multi-writer HA clustering is required. |
