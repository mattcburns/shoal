# Design: In-Band HTTP Guest Transport & Bring-Your-Own-Netboot (iPXE)

**Status:** Exploratory / Longer-Horizon (Lower Priority)  
**Related:** [primitives-foundation-and-playbooks.md](./primitives-foundation-and-playbooks.md), [os-provisioning-recipes.md](./os-provisioning-recipes.md), [federation-and-multitenancy.md](./federation-and-multitenancy.md)  
**Scope:** Future optional support for booting `shoal-live` via a user's existing netboot/iPXE infrastructure and communicating with `shoal-guestd` over an in-band HTTPS transit link instead of (or in addition to) BMC Virtual Media and SOL.

> **Priority & Design Guidance:** This is a **longer-horizon, lower-priority** capability. Near-term features and designs should **not** build this yet or add complexity for it—simply keep the **Boot Delivery** (Virtual Media vs. netboot) and **Guest Transport** (SOL vs. HTTP) boundaries clean when convenient so this remains a straightforward drop-in later.

---

## 1. Why Consider This Later

Virtual Media + SOL remains Shoal's primary zero-network, air-gap-friendly path. However, adding an optional in-band HTTP transport later unlocks:

1. **Broader hardware coverage:** Works on servers with license-gated or flaky Redfish Virtual Media (e.g., iLO Standard, iDRAC Basic, older Supermicro/edge/consumer boards) or missing/broken SOL.
2. **Line-rate throughput:** Streaming multi-GiB OS images (`stream_image`) and container tarballs over a 10G/25G transit NIC directly from `shoal serve`'s `blobstore` CAS is orders of magnitude faster than BMC Virtual Media, and removes the 80-column/128 KiB SOL RPC constraints.
3. **Mix-and-match flexibility:** Decoupling **Boot Delivery** from **Guest Transport** allows combinations such as Virtual Media boot + HTTP transport (fast disk streaming with no iPXE required) or iPXE boot + HTTP transport (no Virtual Media or SOL required).

---

## 2. Keeping the Protocol Identical (`GuestTransport` Abstraction)

The existing `shoal-guestd` RPC contract (`GuestHello`, `GuestRPCRequest`, `GuestRPCResponse`, `InbandCheckSpec`, `InbandCheckResult` in `internal/agent/guestd.go`) is already pure JSON. Only the 36-byte base64 + CRC32 + NACK framing (`SHOAL_RPC_PART`) is SOL-specific.

When implemented, both `shoal-guestd` and `internal/primitives` only need a thin `GuestTransport` boundary (`sol` vs. `http`) carrying the **exact same JSON payloads**:

- **Outbound-only from `shoal-guestd` → `shoal serve`** (Shoal never needs to know the guest's DHCP IP or route into a provisioning VLAN):
  1. `POST /v1/guest/ready` — Sends `GuestHello` (including `hardware_tags`), emitting the existing `guest.ready` event into `eventlog`.
  2. `GET /v1/guest/poll` — Standard HTTP long-poll (e.g., 30s) returning the next `GuestRPCRequest` JSON (or `204 No Content` to re-poll). Pure stdlib `net/http`, zero new dependencies, simple retry semantics.
  3. `POST /v1/guest/rpc/{id}/result` — Posts `GuestRPCResponse` JSON.
  4. `GET /v1/guest/blobs/{blob_id}` — Streams staged artifacts directly from `shoal serve`'s `blobstore` CAS using the same job-scoped session token.

Because the RPC contract is unchanged, all existing Kernel primitives (`guest.exec`, `guest.stream_image`, `guest.put_file`, `guest.get_file`, `verify.inband`), Layer 0/1/2 Operator Scripts, `/v1/*`, and `/mcp` tools work identically across both transports.

---

## 3. Bring-Your-Own-Netboot (No DHCP/TFTP/iPXE Server in Shoal)

Shoal will **not** implement or manage a DHCP, TFTP, or iPXE server. That infrastructure remains owned by the user/facility.

Instead, Shoal only serves a tiny dynamic text response over its existing HTTP server:

1. **One static rule in the user's existing iPXE server** (configured once, never modified per job):
   ```ipxe
   chain https://<shoal-host>:8088/v1/boot/ipxe?mac=${net0/mac}&uuid=${uuid}
   ```
2. **Per-job activation:** When a job opts into netboot mode, Shoal mints a single-use, short-lived bootstrap token (`gtok_...`, TTL ~15m, bound to `job_id` + `device_id`), sets Redfish `BootSourceOverrideTarget = Pxe` (Once), and reboots the host.
3. **Dynamic iPXE script response:** When the host chains to `/v1/boot/ipxe?mac=...&uuid=...`:
   - If an active leased job matches that MAC or SMBIOS UUID, Shoal returns:
     ```ipxe
     #!ipxe
     kernel https://<shoal-host>:8088/v1/boot/kernel shoal.url=https://<shoal-host>:8088 shoal.token=gtok_... shoal.ca_sha256=<pin>
     initrd https://<shoal-host>:8088/v1/boot/initrd
     boot
     ```
   - If no active job matches, Shoal returns `exit` so the host falls through to normal local disk boot.

*(Optional manual/USB variant: the same `shoal.url`, `shoal.token`, and `shoal.ca_sha256` parameters can be supplied via kernel cmdline or a seed file without iPXE.)*

---

## 4. Ephemeral Token & TLS Security Model

- **Pinned TLS (`shoal.ca_sha256`):** `shoal-guestd` pins Shoal's TLS CA/cert SHA-256 from the boot parameters so transit-network MITM cannot intercept tokens or inject commands.
- **Single-use bootstrap → session exchange:** On the first `POST /v1/guest/ready`, Shoal validates `gtok_...`, immediately invalidates the single-use bootstrap token (preventing replay from `/proc/cmdline`), and returns an in-memory session token scoped strictly to `(job_id, device_id)`.
- **Automatic teardown:** The session token is revoked automatically on `job.complete`, `job.cancel`, or lease expiration.

---

## 5. Lightweight Guardrails for Near-Term Work

While this feature remains unscheduled, other designs and implementations can keep the door open at zero extra cost by:
- Keeping `GuestHello` / `GuestRPCRequest` / `GuestRPCResponse` free of SOL-specific framing fields.
- Storing optional NIC MACs and SMBIOS UUIDs on `devices` when discovered (already natural in `extra_json` / Redfish probe).
- Avoiding assumptions in Operator Scripts (`script.v1.json`) that `guest.*` primitives require a Virtual Media CD-ROM mount to exist when fetching artifacts or running commands.

---

## 6. Non-Goals

- **No built-in DHCP, TFTP, or PXE/iPXE server** in Shoal.
- **No replacement of Virtual Media + SOL:** Virtual Media + SOL remains the default, zero-transit-network path.
- **No near-term implementation commitment:** Deferred until core storage/secrets, `/mcp`, and federation foundations are in place.
