# Design: Global Federation, Sidecar Relay & Multi-Tenancy

**Status:** Phase 2 implemented. The site store stays bbolt `state.db` (not SQLite). The hub read model is Postgres. `shoal relay` tails the site over loopback HTTP and does not open `state.db`. OIDC is optional. The capability JWT is inactive unless `SHOAL_HUB_CAPABILITY_PUB` is set. The signed bundle catalog, regional router (`shoal route`), and rollout controller are included. Phase 1 behavior stays when the new settings are unset.
**Related:** [storage-and-secrets.md](./storage-and-secrets.md), [mcp-interface.md](./mcp-interface.md), [primitives-foundation-and-playbooks.md](./primitives-foundation-and-playbooks.md), [resilience-and-failure-modes.md](./resilience-and-failure-modes.md)  
**Scope:** Scaling Shoal across multiple facilities, regions, and (eventually) isolated tenants using an **autonomous site kernel (`shoal serve`)**, a **decoupled outbound sidecar (`shoal relay`)**, and a **regional/global control plane (`shoal hub`)**—all shipped from the same single `CGO_ENABLED=0` binary.

---

## 1. Motivation & Bare-Metal Constraints

Distributing a bare-metal lifecycle service is fundamentally different from scaling a stateless SaaS API because physical hardware has **facility gravity**:

1. **Private, overlapping OOB networks:** BMCs (Redfish, IPMI/SOL) live on non-routable RFC1918 management VLANs. Two cages or tenants will routinely share `10.0.0.10`.
2. **Local media & callback latency:** Virtual Media ISOs (50 MB–5 GB) and `shoal-guestd` callbacks must stay on the facility management LAN; streaming Virtual Media over WAN causes BMC timeouts and failed boots.
3. **WAN partition survivability:** If a datacenter loses connectivity to the regional control plane mid-firmware-flash or mid-OS-write, the local kernel must finish and checkpoint safely—never abort.
4. **Credential custody:** BMC passwords and facility secrets should stay inside the local site's `secrets.Backend` (Vault/exec/encrypted SQLite) rather than being centralized in a global database.
5. **Zero regression for standalone deployments:** Single-DC, homelab, and air-gapped operators must continue running plain `shoal serve` with zero control-plane overhead.

Accordingly, Shoal **does not** attempt cross-WAN distributed consensus (Raft/etcd). Instead, each facility runs an autonomous Shoal kernel bridged upward by an outbound-only sidecar.

---

## 2. Topology: Single Binary, Three Services

All three roles live in the single `shoal` binary and run as **independent OS services or containers** (not subprocesses of one another):

```
   Remote AI Agents (/mcp)   |   CLI / CI / Terraform / UI (/v1/*)
                             v
   +---------------------------------------------------------------+
   |  Global / Regional Control Plane (`shoal hub`)                |
   |  - AuthN / AuthZ (OIDC, API tokens, tenant RBAC)              |
   |  - Global read-model (Postgres): devices, jobs, health, tags  |
   |  - Signed bundle & OCI digest catalog                         |
   |  - Tunnel router (transparent REST / SSE / SOL / MCP proxy)   |
   |  - Fleet-wide rollout orchestrator (canaries, windows)        |
   +-------------------------------+-------------------------------+
                                   ^
                    Outbound mTLS  |  WebSocket + stream mux (yamux)
                    Port 443 only  |  (zero inbound firewall ports)
                                   |
   +-------------------------------+-------------------------------+
   |  Sidecar Service (`shoal relay`)                              |
   |  - Separate OS user / container; NO BMC routes, NO Vault,     |
   |    NO filesystem access to SQLite/secrets                     |
   |  - Tails local event cursor -> pushes batches to Hub          |
   |  - Accepts muxed proxy streams -> forwards to 127.0.0.1:8088  |
   +-------------------------------+-------------------------------+
                                   | loopback (scoped local token)
   +-------------------------------+-------------------------------+
   |  Site Kernel (`shoal serve`)                                  |
   |  - Autonomous execution, local SQLite (`shoal.db`), CAS blobs |
   |  - Local `secrets.Backend` (Vault / exec / encrypted SQLite)  |
   |  - Redfish / IPMI / SOL / Virtual Media / `shoal-guestd`      |
   +---------------------------------------------------------------+
```

### Why `shoal relay` Runs as a Separate Service (Not a Subprocess)
- **Tight blast radius:** `shoal-relay.service` (or a Kubernetes sidecar container using the same image) runs unprivileged with **no** OOB/BMC network access, **no** access to `$SHOAL_DATA_DIR/shoal.db`, and **no** Vault credentials. Its only permissions are loopback HTTP to `127.0.0.1:8088` and outbound `443` to the Hub.
- **Independent lifecycle:** Restarting or upgrading `shoal relay` (cert rotation, Hub failover, config reload) never interrupts an in-flight firmware flash, OS image stream, or SOL session inside `shoal serve`.
- **Single-binary ergonomics:** One artifact to build, sign, and deploy across every host and container (`shoal serve`, `shoal relay`, `shoal hub`).

---

## 3. Hierarchy & Multi-Tenancy Progression

Shoal will start **single-tenant** (one organization operating across multiple facilities/regions) and evolve cleanly into **multi-tenant** without schema or ID rewrites.

### 3.1 Scoping Model
Every managed resource sits in a three-level hierarchy:

```
region_id (e.g. "us-east", "eu-central")
  └── site_id (e.g. "iad1-cage4", "fra2-rack12")
        └── tenant_id (defaults to "default" in single-tenant deployments)
```

- **Plumb now, enforce later:** Adding `site_id` and `tenant_id` columns (defaulting `tenant_id = "default"`) to SQLite (`devices`, `agent_jobs`, `events`), Hub Postgres tables, and auth claims costs almost nothing upfront and prevents a breaking migration when productizing.
- **Globally unique IDs:** `device_id` and `job_id` use **ULID / UUIDv7** (or site-prefixed opaque IDs) instead of bare auto-increment integers so records projected from dozens of sites never collide at the Hub.

### 3.2 Supporting Both Bare-Metal Tenancy Models
Because bare-metal providers and enterprises need both isolation tiers, the `site_id` + `tenant_id` model supports both without special cases:

| Model | Deployment | Isolation Mechanism |
|---|---|---|
| **Hard isolation (Dedicated Site / Enclave)** | One `shoal serve` + `shoal relay` per tenant VLAN/cage | Network-level isolation; overlapping RFC1918 BMC IPs are trivial; zero noisy-neighbor risk |
| **Soft isolation (Shared Facility, Logical Tenancy)** | One `shoal serve` per rack/DC; devices carry `tenant_id` | Hub enforces tenant RBAC on every call; Site verifies signed capability claims; `deprovision-wipe` + `cleanup_pending` guarantees clean hardware handoff between tenants |

---

## 4. Source-of-Truth Split & Event-Cursor Sync

| Concern | Owner | Notes |
|---|---|---|
| **Live operational state** (active leases, `flash_lock`, `hold_state`, SOL buffers, local `events`, CAS blobs, BMC secrets) | **Site (`shoal serve`)** | Authoritative even when disconnected from the Hub |
| **Global desired state & read-model** (tenants, RBAC, cross-site inventory index, signed bundle catalog, fleet rollouts) | **Hub (`shoal hub`)** | Eventually consistent projection of site state |

### Event-Cursor Sync (`events` Table Tailing)
Building directly on the monotonic `seq` column in `shoal.db` ([storage-and-secrets.md](./storage-and-secrets.md)):
1. `shoal relay` tracks `last_acked_seq` from the Hub.
2. It tails `shoal serve`'s local event stream (`after_seq=last_acked_seq`) and ships compact JSON batches (device state transitions, job lifecycle updates, `hardware_tags`, health/telemetry summaries) over the tunnel's control stream.
3. The Hub upserts its regional Postgres read-model and ACKs the new `seq`.
4. **WAN partition recovery:** If the tunnel drops for minutes or hours, `shoal serve` keeps running locally. On reconnect, `shoal relay` automatically replays missed events from `last_acked_seq` until caught up.

---

## 5. Tunnel Transport: Outbound WebSocket + mTLS + Stream Mux

### 5.1 Why WebSocket + `yamux` Instead of gRPC
- **Transparent HTTP/SSE/SOL/MCP proxying:** Because `shoal serve` already speaks HTTP/JSON, SSE, and Streamable HTTP `/mcp` on `127.0.0.1:8088`, multiplexing raw streams over a reversed WebSocket connection (e.g. `coder/websocket` + `hashicorp/yamux`, the same pattern used by `cloudflared`, `chisel`, and `revdial`) lets the Hub use Go's standard `http.Transport` / `httputil.ReverseProxy` to dial the site directly. Adding a new endpoint to `shoal serve` works through the Hub automatically with **zero `.proto` duplication or codegen**.
- **Survives hostile outbound proxies:** Standard HTTPS port `443` with `Upgrade: websocket` passes through corporate and colo L7 firewalls that often strip HTTP/2 trailers and break gRPC.
- **Lean, pure-Go binary:** Keeps `CGO_ENABLED=0` and avoids pulling in `protoc`/buf toolchains and heavy gRPC/protobuf dependencies.

### 5.2 Logical Channels Over One Port-443 Connection
Each `shoal relay` maintains a single outbound mTLS WebSocket connection to its Regional Hub, multiplexed via `yamux`:
1. **Stream 0 (Control Stream — JSON frames):**
   - Site registration (`site_id`, `region_id`, `shoal_version`, capabilities, allowed `tenant_id`s).
   - Periodic heartbeats (drain status, active job count, blob cache usage, `latest_seq`).
   - Event-cursor batch uploads + Hub ACKs.
   - Bundle/policy sync notifications ("new signed bundle `dell-idrac@1.4.0` available").
2. **Streams 1..N (On-Demand Proxied HTTP Streams):**
   - Hub opens a muxed stream whenever a client calls `/v1/*` or `/mcp` targeting a device or job on that site.
   - `shoal relay` dials `127.0.0.1:8088` and splices the stream—preserving HTTP status codes, headers, chunked streaming, SSE `events/wait`, SOL streams, and `/mcp` JSON-RPC calls verbatim.

### 5.3 Resilience & Drain
- Exponential backoff with jitter on reconnect (`1s` → `30s` cap) + per-stream `yamux` flow control so a noisy SOL stream cannot starve heartbeats.
- When `shoal serve` enters drain mode (`POST /v1/admin/drain`), `shoal relay` advertises `draining: true` in its heartbeat so the Hub stops scheduling new fleet rollout work onto that site while allowing in-flight streams to finish.

---

## 6. Zero-Trust Identity & Defense-in-Depth Auth

1. **Site Enrollment & Rotating mTLS:**
   - A new facility enrolls `shoal relay` using a short-lived bootstrap token (or SPIFFE/SPIRE / cloud IAM attestation).
   - The Hub CA issues a short-lived **mTLS client certificate** (auto-rotated by `shoal relay` before expiry) whose SAN/extensions bind `(region_id, site_id, allowed_tenants)`.
2. **Per-Request Capability Tokens (Defense in Depth):**
   - When the Hub proxies a caller's request down a site tunnel, it attaches a short-lived signed JWT (`X-Shoal-Capability`) asserting `actor`, `tenant_id`, `scopes`, and target `device_id`/`job_id`.
   - `shoal serve` validates the Hub's public key and verifies that the target device belongs to `tenant_id`. Even a routing bug in the Hub cannot leak cross-tenant access inside a shared facility.
3. **Secret Locality:**
   - BMC credentials and provisioning secrets remain in the site's local `secrets.Backend` (Vault / exec / encrypted SQLite).
   - The Hub only ever sees opaque `credential_ref` / `secret_ref` identifiers—never plaintext passwords.

---

## 7. Artifact & Bundle Locality

**Rule:** Never stream multi-GiB OS images or Virtual Media reads through `shoal hub`.

- **Bundles (Milestone C `.tar.gz`):** The Hub hosts a signed catalog of approved operator scripts and vendor guidance bundles. When a new version is published, the Hub notifies connected sites on the control stream; each `shoal serve` fetches and verifies the signed `.tar.gz` directly from object storage / CDN into its immutable `$SHOAL_DATA_DIR/bundles/` overlay.
- **OS Images & OCI Artifacts:** Scripts reference immutable digests (`sha256:...`). Each site pulls artifacts directly from a regional mirror, CDN, or in-facility pull-through registry into its local `blobstore` CAS cache, honoring `SHOAL_ARTIFACT_ALLOWED_HOSTS` and LRU eviction.

---

## 8. Unified REST (`/v1/*`) & MCP (`/mcp`) Surface at the Hub

External consumers—humans (`shoal` CLI), CI/Terraform (`/v1/*`), and remote AI agents (`/mcp`)—point at **one** Regional or Global Hub endpoint:

- **Cross-site discovery & search:** List endpoints (`GET /v1/devices`, `device_list` in MCP) query the Hub's Postgres read-model with filters for `region`, `site_id`, `tenant_id`, `lifecycle_state`, `maintenance_mode`, and `hardware_tags` (e.g., *"find all `available` hosts with `pci:10de:...` in `us-east`"*).
- **Transparent single-device / job routing:** Once a caller targets a `device_id` or `job_id`, the Hub resolves `id → site_id`, checks tenant RBAC, and proxies the exact `/v1/*` or `/mcp` operation down that site's tunnel.
- **Data residency (Multi-Region):** Regional Hubs (`us-east`, `eu-central`, `ap-northeast`) keep regional inventory, audit logs, and tunnels inside their jurisdiction. An optional thin Global Router/UI aggregates read-only search and directs writes to the owning Regional Hub.

---

## 9. Phased Implementation Plan

### Phase 0 — Low-Cost Prep in `shoal serve` (Alongside SQLite Cutover)
- Add `site_id` (from `SHOAL_SITE_ID`, default `"local"`) and `tenant_id` (default `"default"`) columns to `devices`, `agent_jobs`, and `events` in [storage-and-secrets.md](./storage-and-secrets.md).
- Switch `device_id` and `job_id` generation to globally unique ULID/UUIDv7.
- Expose an authenticated local event-cursor stream endpoint (`GET /v1/internal/events/tail?after_seq=...`) for `shoal relay` to consume.

### Phase 1 — `shoal relay` + Single Regional `shoal hub` (Single-Tenant)
- Implement `shoal relay` subcommand: bootstrap enrollment, rotating mTLS client cert, outbound WebSocket + `yamux` tunnel, event-cursor batcher, and loopback HTTP splicer to `127.0.0.1:8088`.
- Implement `shoal hub` subcommand (Postgres-backed): site registry, tunnel manager, device/job read-model projection, and transparent `/v1/*` + `/mcp` reverse proxy.
- Ship systemd unit templates (`shoal.service` + `shoal-relay.service`) and a two-container sidecar Pod example using the same image.

### Phase 2 — Global Federation, Multi-Tenancy & Fleet Rollouts
- Enable full OIDC/SSO + tenant RBAC enforcement at the Hub and `X-Shoal-Capability` verification on `shoal serve`.
- Add signed bundle catalog push/pull sync across sites.
- Add multi-region Hub routing (data residency) and a fleet-wide rollout controller (canary/wave execution of Milestone B scripts across sites with automatic pause on failure thresholds).

---

## 10. Non-Goals

- **No cross-WAN distributed consensus (Raft/etcd):** Facilities remain autonomous failure domains.
- **No proxying Virtual Media or multi-GiB image downloads through `shoal hub`:** Blobs stay local to the facility or regional mirror.
- **No central plaintext credential vault in the Hub:** Secret resolution stays local to the site's `secrets.Backend`.
- **No breaking changes to standalone `shoal serve`:** Federation is strictly additive.
