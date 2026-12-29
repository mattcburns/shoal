# Design: In-Band HTTPS Guest Transport & Dual-Mode Operation (Primary SOL)

**Status:** Implemented (Phase 4)  
**Related:** [access-control-rbac-audit.md](./access-control-rbac-audit.md), [confidential-computing-and-security.md](./confidential-computing-and-security.md), [primitives-foundation-and-playbooks.md](./primitives-foundation-and-playbooks.md), [os-provisioning-recipes.md](./os-provisioning-recipes.md)  
**Scope:** Adding an optional outbound-only HTTPS guest transport (and optional Bring-Your-Own-iPXE boot delivery) alongside Shoal's **primary** Virtual Media + Serial-over-LAN (SOL) path, enabling line-rate 10G/25G image streaming and large attestation/evidence payloads without lifting air-gap compatibility.

> **Primary Transport Invariant:** **Virtual Media + SOL remains Shoal's primary default.** In-band HTTPS is strictly additive (`dual` or `https` mode) and never replaces SOL for zero-transit-network deployments, early boot visibility, or out-of-band recovery when a host NIC resets.

---

## 1. Why Add In-Band HTTPS Alongside SOL

1. **Line-rate throughput:** Streaming multi-GiB OS images (`stream_image`) and OCI container tarballs over a 10G/25G transit NIC directly from `shoal serve`'s `blobstore` CAS is orders of magnitude faster than BMC Virtual Media.
2. **Unconstrained RPC & evidence payloads:** SOL frames RPC payloads in 36-byte base64 chunks with a 128 KiB capture cap. Phase 5's TPM 2.0 binary event logs, AMD SEV-SNP / Intel TDX quotes, NVIDIA SPDM attestation bundles, and firmware dumps transfer cleanly and untruncated over HTTPS.
3. **Broader hardware coverage:** Works on servers with license-gated or flaky Redfish Virtual Media (e.g., iLO Standard, iDRAC Basic, older Supermicro/edge boards) or missing/broken SOL.
4. **Automatic resilience in `dual` mode:** When both SOL and HTTPS are active, bulk operations use HTTPS while early boot, heartbeats, and fallback RPCs stay available over SOL—surviving NIC driver reloads or firmware flashes.

---

## 2. Decoupled Matrix: Boot Delivery × Guest Transport

Decoupling **Boot Delivery** from **Guest Transport** lets operators mix and match cleanly:

| Mode | Boot Delivery | Guest Control & Data Plane | Best For |
|---|---|---|---|
| `sol` *(Default)* | Virtual Media (`VirtualISO`) | SOL (`redfish_sol` / `tcp_sol`) | Zero-transit-network, strict air-gap |
| `dual` | Virtual Media (`VirtualISO`) | **SOL primary** + **HTTPS side-channel** | Fast 10G/25G streaming & large TPM/CC evidence with zero iPXE setup |
| `https` | Virtual Media or BYO-iPXE | Outbound HTTPS only | License-gated Virtual Media or missing/broken SOL |

---

## 3. Identical RPC Contract (`GuestTransport` Abstraction)

The existing `shoal-guestd` JSON structs (`GuestHello`, `GuestRPCRequest`, `GuestRPCResponse`, `InbandCheckSpec`, `InbandCheckResult` in `internal/agent/guestd.go`) remain identical across transports. Only the 36-byte base64 + CRC32 + NACK framing (`SHOAL_RPC_PART`) is SOL-specific.

### 3.1 `shoal-guestd` Modes
- Flags/config: `-transport sol|https|dual`, `-api-url`, `-bootstrap-token`, `-ca-sha256`.
- In `dual` mode (Virtual Media boot), `shoal-live` reads bootstrap config from the VirtualISO seed file **`/mnt/cdrom/shoal/guestd.json`**—**never** placing tokens on `/proc/cmdline`:
  ```json
  {
    "transport": "dual",
    "api_url": "https://10.0.10.5:8088",
    "bootstrap_token": "gtok_...",
    "ca_sha256": "<hex-sha256>",
    "network": { "mode": "dhcp" },
    "read_only_disks": false
  }
  ```
  *(Static IP/CIDR, gateway, and VLAN ID are also supported under `network` when DHCP is unavailable.)*
- `shoal-live-init` configures the transit NIC when `network` is present, starts HTTPS registration, **and keeps SOL running concurrently** so `guest.ready` reports both channels.

### 3.2 Outbound-Only Guest HTTP Endpoints on `shoal serve`
Shoal never needs to know the guest's DHCP IP or route into a provisioning VLAN:

| Method | Path | Purpose |
|---|---|---|
| `POST` | `/v1/guest/ready` | Validates single-use `gtok_...` (TTL 15m, bound to `job_id` + `device_id`), immediately invalidates it, returns in-memory `gsess_...` session token, and emits `guest.ready` with `transport=https`. |
| `GET` | `/v1/guest/poll` | Standard HTTP long-poll (e.g., `30s`) returning the next `GuestRPCRequest` JSON (or `204 No Content` to re-poll). Pure stdlib `net/http`. |
| `POST` | `/v1/guest/rpc/{id}/result` | Posts untruncated `GuestRPCResponse` JSON (configurable limit, default `16 MiB` — supporting TPM event logs and CC quotes). |
| `GET` | `/v1/guest/blobs/{blob_id}` | Streams staged OS images, OCI tarballs, and HW Trust Bundles directly from `blobstore` CAS (or pass-through upstream on switches) using `gsess_...`. |
| `PUT` | `/v1/guest/blobs/{upload_id}` | Streams large guest-produced artifacts (attestation evidence bundles, firmware dumps, sanitization logs) straight into `blobstore`. |

Because the RPC schema is unchanged, all existing Kernel primitives (`guest.exec`, `guest.stream-image`, `guest.put-file`, `guest.get-file`, `verify.inband`), Operator Scripts, `/v1/*`, and `/mcp` work identically across `sol`, `dual`, and `https`.

---

## 4. Automatic Routing & SOL Fallback in `dual` Mode

When a job holds both an active SOL session and an active HTTPS guest session:
1. **Control & interactive diagnostics** (`console.read`, `console.expect`, `console.send`, early boot markers) stay on **SOL**.
2. **Bulk data & evidence RPCs** (`stream_image`, `put_file`, `get_file`, `tpm_attest`, `cc_attest`, and large `exec` outputs) automatically route over **HTTPS**.
3. **Healthy `dual` routing & graceful degradation:** While HTTPS is healthy in `dual` mode, **all guest RPCs route over HTTPS** with SOL held in warm standby. If the HTTPS long-poll disconnects or misses its heartbeat (for example, during a NIC firmware update), the kernel emits a `guest.transport_fallback` event and transparently routes eligible RPCs back over **SOL** until HTTPS reconnects.

---

## 5. Bring-Your-Own-Netboot (No DHCP/TFTP/iPXE Server in Shoal)

Shoal will **not** implement or manage a DHCP, TFTP, or iPXE server. That infrastructure stays owned by the facility.

1. **One static rule in the user's existing iPXE server** (configured once, never modified per job):
   ```ipxe
   chain https://<shoal-host>:8088/v1/boot/ipxe?mac=${net0/mac}&uuid=${uuid}
   ```
2. **Per-job activation:** When a job requests `boot_delivery=ipxe`, Shoal mints `gtok_...` (TTL 15m), uses the Vendor Profile `boot.one_time_pxe` action (`BootSourceOverrideTarget = Pxe`, `Once`), and reboots the host.
3. **Dynamic endpoints:**
   - `GET /v1/boot/ipxe?mac={mac}&uuid={uuid}` — If an active leased job matches that MAC or SMBIOS UUID, returns:
     ```ipxe
     #!ipxe
     kernel https://<shoal-host>:8088/v1/boot/kernel shoal.url=https://<shoal-host>:8088 shoal.token=gtok_... shoal.ca_sha256=<pin>
     initrd https://<shoal-host>:8088/v1/boot/initrd
     boot
     ```
     Otherwise returns `exit` so the host falls through to normal local disk boot.
   - `GET /v1/boot/kernel` and `GET /v1/boot/initrd` — Serve `vmlinuz` and `initrd.gz` from `SHOAL_LIVE_IMAGE_DIR` (or pass-through upstream when configured on switches).

---

## 6. Ephemeral Token & TLS Security Model

- **Pinned TLS (`ca_sha256`):** `shoal-guestd` pins Shoal's TLS CA/certificate SHA-256 fingerprint so transit-network MITM cannot intercept tokens or inject RPCs.
- **Single-use bootstrap → session exchange:** `POST /v1/guest/ready` validates `gtok_...`, immediately burns it (preventing replay from `/proc/cmdline` or mounted seed files), and returns an in-memory `gsess_...` scoped strictly to `(job_id, device_id)`.
- **Strict isolation from operator RBAC:** `gsess_...` tokens are valid **only** on `/v1/guest/*` for their own `(job_id, device_id)` and can never access `/v1/agent/*`, `/v1/devices/*`, `/v1/auth/*`, `/v1/audit`, or `/mcp`.
- **Automatic teardown:** Session tokens are revoked immediately on `job.complete`, `job.cancel`, or lease expiration.

---

## 7. Configuration (`SHOAL_*`) & Surface Parity

| Variable | Default | Description |
|---|---|---|
| `SHOAL_GUEST_TRANSPORT` | `sol` | Default guest transport: `sol` (primary), `dual` (SOL + HTTPS side-channel), or `https` |
| `SHOAL_GUEST_BASE_URL` | *(falls back to `SHOAL_ISO_BASE_URL` origin)* | Distinct in-band HTTPS base URL reachable from the host transit NIC (when separate from OOB BMC network) |
| `SHOAL_GUEST_RPC_MAX_BYTES` | `16777216` (`16 MiB`) | Max HTTP body size for `/v1/guest/rpc/{id}/result` |

### Primitive, CLI, MCP & Guide Updates
- `guest.boot-live` / `POST /v1/agent/jobs/{id}/guest/boot-live` / `shoal guest boot-live`: add `-transport sol|dual|https` and `-boot-delivery virtual-media|ipxe`.
- `job.status` reports `active_transports: ["sol", "https"]` and `guest.ready` events report `transports: ["sol", "https"]`.
- Update `primitives.Catalog()`, `shoal guide`, MCP `guest_boot_live`, `docs/api.md`, `docs/primitives-kernel.md`, `docs/live-image.md`, and `README.md`.

---

## 8. Non-Goals

- **No built-in DHCP, TFTP, or PXE/iPXE server** in Shoal.
- **No replacement of Virtual Media + SOL:** `sol` remains the default and primary zero-transit-network path.
- **No unauthenticated guest access:** Every HTTPS guest request requires a job-scoped `gtok_...` or `gsess_...` token over pinned TLS.

---

## 9. Implementation Milestones & Verification

1. Add `GuestTransport` interface (`sol` and `https`) in `internal/agent/` and `internal/primitives/` preserving identical JSON RPC structs.
2. Implement `/v1/guest/*` (bootstrap exchange, long-poll, result upload, blob GET/PUT) and `/v1/boot/*` (dynamic iPXE script, kernel/initrd serving) with strict token scoping and teardown.
3. Add `dual` mode orchestration (VirtualISO `guestd.json` seed, concurrent SOL + HTTPS, automatic bulk routing & fallback).
4. Update `live-image/build.sh` to read `guestd.json` network/transport config and bring up transit NICs when requested.
5. Verify with unit/integration tests covering single-use `gtok` burn, `gsess` revocation on job end, `ca_sha256` pin mismatch rejection, 16 MiB evidence upload, `dual` fallback on HTTPS drop, and `go run ./scripts/repoaudit`.
