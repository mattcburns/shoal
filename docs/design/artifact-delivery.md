# Design: Pull-and-Cache Artifact Delivery (ISOs, Disk Images & Firmware)

**Status:** Approved  
**Related:** [virtual-iso-overlay.md](./virtual-iso-overlay.md), [lifecycle-workflows.md](./lifecycle-workflows.md), [firmware-and-config.md](./firmware-and-config.md)  
**Scope:** Defining how Shoal resolves, downloads, verifies, and caches external ISOs, compressed OS disk images, and firmware payloads from customer-specified URLs without turning Shoal into a file-hosting/upload/RBAC service.

---

## 1. Philosophy: Pull-and-Cache, Not File Hosting

Shoal deliberately does **not** implement a multipart file-upload API, blob storage service, or user/RBAC management layer. Operators already run Artifactory, Nexus, Harbor, S3/MinIO, or internal HTTP servers with their own auth, retention, and replication.

Instead, Shoal mirrors the exact same pattern it already uses for OCI container images (`ocipull` → `~/.shoal/oci-cache/`):
- **Callers pass a local filename OR a customer-specified URL** (`http://` / `https://`, including S3/MinIO/GCS/Azure presigned URLs) + optional `sha256`.
- **Shoal pulls once, verifies checksum, and caches locally** under `~/.shoal/artifact-cache/`.
- **BMCs stream zero-copy from Shoal's local disk** (`VirtualISO` via `File.ReadAt`, or `/iso/firmware/<file>` for Redfish `SimpleUpdate`) — BMCs never need upstream network access, and short-lived presigned URLs never expire mid-deploy.

---

## 2. Unified `ArtifactRef` Schema

Every workflow stage field that references an ISO, disk image, or firmware file (`iso_overlay.base_iso`, `live_agent.disk_image`, `live_agent.payloads[]`, `redfish.firmware_update.file`, `static_iso.iso`) accepts a unified **`ArtifactRef`** with custom JSON unmarshaling (accepting either a shorthand string or `{url, file, sha256, filename}`):

```json
// Shorthand string: local filename in SHOAL_ISO_DIR OR bare http(s):// URL
"VMware-VMvisor-Installer-9.0.0.iso"
"https://artifactory.corp/isos/windows-2022-cloudbase.raw.gz"

// Full object (recommended for remote URLs):
{
  "url": "https://s3.corp/bucket/windows-2022-cloudbase.raw.gz?X-Amz-Signature=...",
  "sha256": "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855",
  "filename": "windows-2022-cloudbase.raw.gz"
}
```

- **Local resolution:** If `url` is absent or not `http(s)://`, Shoal resolves the filename safely inside `SHOAL_ISO_DIR` (`filepath.Clean` + root-containment check; no `../` traversal).
- **Remote resolution:** If `http://` or `https://`, Shoal resolves it through `ArtifactCache.Ensure(ctx, ref)`.
- **`filename` (optional):** Preserves clean extension detection (`.raw.gz`, `.bin.bz2`, `.fwpkg`, `.exe`) when a presigned URL has query strings or opaque object paths.

---

## 3. Singleflight Cache, Verification & Eviction (`internal/common/artifactcache`)

Pure Go stdlib (~200 LOC, zero external dependencies):

1. **Cache Keying:**
   - When `sha256` is provided: keyed directly by `sha256` (content-addressed — identical files from different presigned URLs hit the exact same cached file!).
   - When `sha256` is omitted: keyed by `sha256(normalized_url_without_query)` + optional `ETag`/`Last-Modified` conditional revalidation (`If-None-Match`).
2. **Singleflight Download & Atomic Commit:**
   - Concurrent jobs requesting the same artifact deduplicate onto a **single in-flight HTTP download** (50 servers deploying a 5 GB Windows image download it once, not 50 times).
   - Streams directly to `<cache_dir>/.tmp-<id>` while computing `sha256` on the fly (constant ~1 MB RAM), verifies `sha256` if provided, then atomically `os.Rename`s into place alongside a tiny `<key>.meta.json` (original URL redacted of query params, size, sha256, filename, `last_used_at`).
3. **Active-Job Pinning & LRU Eviction:**
   - Each running job holds an in-memory pin (`Release()` called in `HandleTerminal`) so active `VirtualISO` `File.ReadAt` readers can never have their backing file evicted mid-deploy.
   - Optional `SHOAL_ARTIFACT_CACHE_MAX_GB` (e.g. `100`, `0` = unbounded) triggers LRU eviction of unpinned cached files whenever a new download would exceed the cap.
4. **Progress Visibility:**
   - Download progress emits structured job events/status (`phase: "ARTIFACT_PULL"`, percent) so `GET /v1/jobs/{id}` shows clear progress while pulling a multi-GB image before booting the BMC.
5. **HTTP Serving for Direct BMC Pulls (`/iso/cache/<key>/<filename>`):**
   - For `VirtualISO` stages (`iso_overlay`, `live_agent`), `seediso` reads cached files directly from disk via `File.ReadAt`.
   - For direct BMC pulls (`redfish` `SimpleUpdate` and `static_iso` backed by a remote URL), `internal/api/iso_server.go` exposes a read-only `/iso/cache/<key>/<filename>` route with full HTTP `Range` (`206`) support for pinned/cached items.

---

## 4. Auth, TLS & SSRF Guardrails

Mirrors `SHOAL_OCI_*` so configuration stays dead-simple:
- **Presigned URLs:** Work out of the box with zero stored credentials in Shoal (query strings are scrubbed from logs and `meta.json`).
- **Optional Static Auth:** `SHOAL_ARTIFACT_USER` / `SHOAL_ARTIFACT_PASS` (Basic) or `SHOAL_ARTIFACT_BEARER_TOKEN` for internal Artifactory/Nexus servers.
- **TLS:** `SHOAL_ARTIFACT_CA_FILE` (custom internal CA) and `SHOAL_ARTIFACT_INSECURE_TLS` (lab/dev only, off by default).
- **SSRF Protection:** Optional `SHOAL_ARTIFACT_ALLOWED_HOSTS` (comma-separated hostname/suffix allowlist, e.g. `artifactory.corp,.s3.internal`) rejects pulls from unexpected hosts when Shoal's API is shared.

---

## 5. Minimal Visibility API (No Upload/Hosting)

| Endpoint | Purpose |
|---|---|
| `GET /v1/artifacts` | List local `SHOAL_ISO_DIR` files and cached remote artifacts (key, filename, size, sha256, source, pinned, last_used_at) |
| `DELETE /v1/artifacts/{key}` | Manually evict an unpinned cached remote artifact (returns `409 Conflict` if pinned by an active job; never deletes operator files in `SHOAL_ISO_DIR`) |

---

## 6. Summary of Shoal's Complete Architecture Suite

All seven design documents fit together with zero overlap and zero external Go dependencies:
1. [virtual-iso-overlay.md](./virtual-iso-overlay.md) — Zero-copy `VirtualISO` engines (ESXi 8, ESX 9, Cloudbase Windows, Ubuntu 22.04+, Flatcar, + static ISO pass-through)
2. [lifecycle-workflows.md](./lifecycle-workflows.md) — Ironic-style state machine, self-describing primitives, unified embedded/customer workflows, multi-boot `reboot_after`, and reliable SOL `DATA` framing
3. [firmware-and-config.md](./firmware-and-config.md) — Imperative OOB Redfish (`SimpleUpdate`, `bios_set`, `bmc_set`) + in-band container/zero-copy `/cdrom/payloads/` updates & read-only Redfish inventory queries
4. [artifact-delivery.md](./artifact-delivery.md) — Pull-and-cache `ArtifactRef` (`SHOAL_ISO_DIR` + remote/presigned URLs with singleflight, SHA-256 verification, and LRU eviction)
5. [resilience-and-failure-modes.md](./resilience-and-failure-modes.md) — Crash recovery, graceful drain upgrades, anti-bricking firmware guards, SOL reconnects, and atomic persistence
6. [app-observability.md](./app-observability.md) — Pure-Go OTLP/HTTP tracing (including air-gapped SOL span reconstruction), Prometheus metrics, correlated `slog`, and local trace ring buffer
7. [live-image-architecture.md](./live-image-architecture.md) — Live-image boot sequence, unprivileged build pipeline, real-hardware drivers, and 4-tier extension model
