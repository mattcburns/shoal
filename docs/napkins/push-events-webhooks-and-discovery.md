# Napkin: Redfish Push Events, Outbound Webhooks & Controlled Discovery

**Status:** Napkin (Unscheduled) · **Complexity:** Medium

## Problem
Polling introduces latency on critical hardware faults and misses immediate alerts, external ticketing/CMDB tools have no push integration from Shoal, and onboarding a new rack currently requires hand-writing a CSV inventory file.

## Sketch
- **Redfish Push Event Subscriptions:** Subscribe BMCs (`EventService/Subscriptions`) to push critical SEL, thermal, PSU, and power events straight to an authenticated/scoped Shoal ingest endpoint, minimizing poll lag while keeping polling as fallback.
- **Outbound Webhooks (`/v1/webhooks`):** Full CRUD webhook registrations emitting HMAC-SHA256-signed JSON payloads for selected `eventlog` event types (Slack, PagerDuty, NetBox, CMDBs) with bounded retries, dead-letter status, and secret-ref storage for signing secrets.
- **Controlled Rack/Subnet Discovery (`shoal discover scan`):** Opt-in, rate-limited CIDR Redfish probe (and LLDP neighbor discovery on `SHOAL_STORAGE_PROFILE=switch`) feeding directly into the existing deterministic `/v1/discover/ingest` pipeline.

## Fit with Shoal Invariants
- Pure stdlib HTTP handlers + `crypto/hmac` signing; no third-party notification SDKs.
- Keeps Shoal decoupled as a single-site kernel pushing events outward to external consumers.

## Open Questions
- What default SSRF and CIDR guardrails should constrain `shoal discover scan` and outbound webhook target URLs?
- Should BMC push subscriptions auto-reconcile on startup when a BMC reboots or drops its subscription?
