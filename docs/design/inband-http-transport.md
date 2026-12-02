# Design: In-Band HTTP Guest Transport & Bring-Your-Own-Netboot (iPXE)

**Status:** Implemented  
**Related:** [primitives-foundation-and-playbooks.md](./primitives-foundation-and-playbooks.md), [os-provisioning-recipes.md](./os-provisioning-recipes.md)  
**Scope:** Optional support for booting `shoal-live` via Virtual Media or a user's existing netboot/iPXE infrastructure and communicating with `shoal-guestd` over an in-band HTTPS transit link (with optional static IP / VLAN networking and pinned native TLS) instead of (or in addition to) BMC SOL.

---

## 1. Overview & Supported Modes

Virtual Media + SOL remains Shoal's default zero-network, air-gap-friendly path. Decoupling **Boot Delivery** (`virtual_media` | `ipxe`) from **Guest Transport** (`sol` | `http`) unlocks three combinations:

1. **`virtual_media` + `sol` (default):** Zero transit network required; works air-gapped over BMC Redfish/IPMI.
2. **`virtual_media` + `http` (hybrid):** Boots `shoal-live` via BMC Virtual Media with `shoal/guestd.json` embedded on the VirtualISO (supporting DHCP or explicit static IP, MAC/interface matching, and 802.1Q VLAN via `GuestNetConfig`), requiring no SOL and no iPXE infrastructure.
3. **`ipxe` + `http` (BYO-Netboot):** Boots `shoal-live` via the facility's existing iPXE server chaining to `GET /v1/boot/ipxe?mac=${net0/mac}&uuid=${uuid}`, requiring neither Virtual Media nor SOL.

In HTTP transport mode, `guest.stream-image` and `guest.exec` (`container_tar`) accept `blob://<blob_id>` URIs to stream staged artifacts at line rate directly from `shoal serve`'s `blobstore` CAS over `GET /v1/guest/blobs/{blob_id}` (with automatic magic-byte gzip/bzip2/zstd decompression).

Optional native TLS on `shoal serve` (`SHOAL_TLS_CERT_FILE` + `SHOAL_TLS_KEY_FILE`, or `-tls-cert` / `-tls-key`) automatically derives the SHA-256 certificate pin (`SHOAL_GUEST_CA_SHA256`) when not explicitly overridden.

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
- **No near-term implementation commitment:** Deferred until core storage/secrets and `/mcp` foundations are in place.
