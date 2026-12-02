# Shoal Execution Plan — In-Band HTTP Guest Transport, Static/VLAN Live Networking, Optional Server TLS & BYO-iPXE

Hand this file to an implementing agent. **Do one task at a time, strictly in the order written.** Each task is a single PR-sized unit. Do not start a task until the previous one is merged and green.

Design reference: [inband-http-transport.md](./inband-http-transport.md).

---

## Scope & Supported Operating Modes

Decoupling **Boot Delivery** (`virtual_media` | `ipxe`) from **Guest Transport** (`sol` | `http`) unlocks three clean modes using the exact same `shoal-guestd` JSON-RPC contract:

| Mode | Boot Delivery | Guest Transport | Transit Network Config | When to Use |
|---|---|---|---|---|
| **Default (existing)** | `virtual_media` | `sol` | None (air-gapped) | Standard Redfish + SOL environments |
| **Hybrid (no SOL, no iPXE)** | `virtual_media` | `http` | `dhcp` or **`static`** (`address`, `gateway`, `dns`, `interface`/`mac`, `vlan`) via `shoal/guestd.json` | Missing/broken SOL, static-IP-only VLANs without DHCP, or 10G/25G `stream_image` without setting up iPXE |
| **Full BYO-Netboot** | `ipxe` | `http` | `dhcp` (or static cmdline `shoal.ip=...`) | License-gated/flaky Virtual Media (iLO Standard, iDRAC Basic, edge boards) + existing facility iPXE |

Additional capabilities included in this plan:
- **Optional native TLS** on `shoal serve` (`SHOAL_TLS_CERT_FILE` + `SHOAL_TLS_KEY_FILE`), alongside reverse-proxy TLS via `SHOAL_GUEST_URL` + `SHOAL_GUEST_CA_SHA256`.
- **Static IP / MAC-matched NIC / 802.1Q VLAN** configuration for `shoal-live`, parsed and applied in Go by `shoal-agent` (zero fragile shell JSON parsing).

Execution order: **1 → 2 → 3 → 4 → 5 → 6 → 7**. Hybrid `virtual_media` + `http` (with DHCP and static IP) works end-to-end by the end of Phase 4 before touching PXE/iPXE.

---

## Rules for Every Task

- Follow `/root/shoal/AGENTS.md`:
  - `CGO_ENABLED=0`, Go stdlib only, no new `go.mod` dependencies (`golang.org/x/crypto` + `golang.org/x/sys` only).
  - SPDX header (`// SPDX-License-Identifier: AGPL-3.0-or-later`) on every `.go` file.
  - Windows-safe tests: no `:` in fixture filenames, close file handles/sessions before `ts.Close()` and `t.TempDir()`.
  - Keep `GuestHello`, `GuestRPCRequest`, and `GuestRPCResponse` free of transport-specific framing fields.
- **Token hygiene:** Never log, persist to disk (`jobs/*.json`, `eventlog`), include in trace attributes, or return to operators any `gtok_...` bootstrap token or `gsess_...` session token. Tests must assert this.
- **Verification before finishing each task:**

```bash
go vet ./... && go test -count=1 ./... && CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build ./...
```

- **Docs ownership:** Feature tasks document only the env vars and CLI flags they add. Phase 7.2 flips `inband-http-transport.md` to `Implemented` and updates `AGENTS.md`.

---

## Facts About the Current Code (Read Before Starting)

- `internal/agent/guestd.go`: `GuestDaemon` already cleanly separates SOL framing (`Serve`, `handlePartLine`, `handleNackLine`, `sendResponse`) from command execution (`dispatch(ctx, req)`, `execCmd`, `streamImage`, `putFile`, `getFile`, `runInbandChecks`, `collectHello`).
- `cmd/shoal-agent/main.go`: already parses `shoal.*` keys from `/proc/cmdline` (`readProcCmdline`).
- `internal/primitives/console_guest.go`:
  - `GuestBootLive` currently always composes a `shoal-live` VirtualISO with `shoal/guestd.json` (`{"mode":"guestd","read_only_disks":...}`), calls `MediaInsert`, opens SOL (`ensureSOLSession`), powers on/restarts, and waits for `GUEST_READY`.
  - `CallGuestRPC` directly calls `ensureSOLSession` + `sendGuestRPCOnSession`.
- `internal/primitives/verifiers.go` (lines 29–33): `VerifyInband` also calls `ensureSOLSession` + `sendGuestRPCOnSession` directly — it **must** move onto the `GuestTransport` seam in Phase 2 so `verify.inband` works over HTTP.
- `internal/primitives/kernel.go`: `teardownJobEphemeral` (around line 2308) closes and deletes `k.solSessions[jobID]`. Hook HTTP session revocation in the same teardown path (`CompleteJob`, `CancelJob`, `ReconcileOrphans`).
- `internal/api/auth.go`: `requiresAPIAuth` currently matches **all** `/v1/` prefixes. `/v1/guest/` and `/v1/boot/` must be exempted from `SHOAL_API_TOKEN`; `/v1/guest/` enforces its own per-job guest token auth.
- `internal/cli/cli.go` (lines 383–393): `shoal serve` builds `httpSrv := &http.Server{...}` and calls `httpSrv.ListenAndServe()`.
- `internal/common/models/models.go`: `DeviceIdentity` currently has no `SMBIOSUUID`, `MACs`, or `GuestNet` fields.
- `internal/common/redfish/client.go`: has `setBoot(sys, enabled, target)` and `SetBootOverrideOnceCD`, but no `SetBootOverrideOncePXE`. `System` already has `UUID`, and `raw.go` already discovers `EthernetInterfaces`.
- `live-image/build.sh`:
  - Copies `/bin/shoal-agent` into **both** the initramfs (`$INITRD_ROOT/bin/shoal-agent`) and the squashfs rootfs (`/usr/local/bin/shoal-agent`).
  - `MODULES` does **not** yet include `8021q`, and initramfs busybox applets do **not** yet include `ip` or `udhcpc`.
  - Initramfs `/init` currently searches only `/dev/sr0..sr3` for `live/filesystem.squashfs`; there is no HTTP rootfs fetch path yet.
  - `shoal-live-init` currently only runs `dhclient` when `shoal.net=dhcp` appears in `/proc/cmdline`, and parses `guestd.json` with `grep`.

---

## Phase 1 — Optional Native Server TLS & Guest URL Config

### 1.1 Config fields & TLS certificate pin derivation (done)
- **Goal:** Add env vars to `internal/common/config`:
  - `SHOAL_TLS_CERT_FILE` and `SHOAL_TLS_KEY_FILE` (optional; if one is set without the other, fail config validation).
  - `SHOAL_GUEST_URL` (optional base URL that booted guests dial, e.g. `https://shoal.lab.internal:8443` or `http://10.20.30.10:8088`; falls back to deriving the origin from `SHOAL_ISO_BASE_URL` with `/iso` stripped, or `http(s)://<httpAddr>`).
  - `SHOAL_GUEST_CA_SHA256` (optional lowercase 64-hex SHA-256 fingerprint of the TLS cert/CA pinned by `shoal-guestd`; validated as 64 hex chars if set).
- Add a small helper (e.g. `internal/common/config/tls_pin.go` or `internal/api/tls.go`) that computes the SHA-256 hex digest of the first PEM certificate block in `SHOAL_TLS_CERT_FILE` (or the leaf/CA cert) so when native TLS is enabled and `SHOAL_GUEST_CA_SHA256` is unset, Shoal automatically derives the pin!
- **Files:** `internal/common/config/config.go`, `config_test.go`, `packaging/systemd/shoal.env.example`.
- **Done when:** Config tests cover paired/unpaired TLS cert+key validation, `SHOAL_GUEST_URL`, valid/invalid `SHOAL_GUEST_CA_SHA256`, and auto-pin derivation from a generated self-signed test cert.

### 1.2 Wire optional native TLS into `shoal serve` (done)
- **Goal:** In `internal/cli/cli.go`:
  - When `cfg.TLSCertFile != "" && cfg.TLSKeyFile != ""`, configure `httpSrv.TLSConfig = &tls.Config{MinVersion: tls.VersionTLS12}` and start `httpSrv.ListenAndServeTLS(cfg.TLSCertFile, cfg.TLSKeyFile)` instead of `ListenAndServe()`.
  - Pass resolved `GuestBaseURL` and `GuestCASHA256` into `primitives.KernelOptions`.
  - Log whether TLS is enabled (never log private key contents).
- **Files:** `internal/cli/cli.go`, `internal/primitives/kernel.go`, plus a test in `internal/cli/` verifying HTTPS serving with a generated ephemeral self-signed cert and verifying pin match.
- **Done when:** `shoal serve` serves HTTPS cleanly when configured, stays plain HTTP when unset, and passes `-race`.

---

## Phase 2 — `GuestTransport` Seam & In-Memory `GuestBroker`

### 2.1 `GuestTransport` interface + `solGuestTransport` adapter (pure refactor) (done)
- **Goal:** Introduce a narrow `GuestTransport` interface in `internal/primitives/guest_transport.go`:
  ```go
  type GuestTransport interface {
      Name() string // "sol" | "http"
      WaitReady(ctx context.Context) (agent.GuestHello, error)
      CallRPC(ctx context.Context, req agent.GuestRPCRequest) (agent.GuestRPCResponse, error)
      Close() error
  }
  ```
- Wrap the existing `jobSOLSession` flow in `solGuestTransport` (preserving `ping` fallback on `WaitReady`, SOL reconnect across UEFI resets, and `rpcMu` UART serialization).
- Update `Kernel.CallGuestRPC`, `Kernel.GuestBootLive`, and `internal/primitives/verifiers.go` (`VerifyInband`) to dispatch through `k.guestTransportForJob(ctx, jobCopy, serialTarget)` rather than calling `ensureSOLSession`/`sendGuestRPCOnSession` directly.
- Add `GuestTransport string` (`"sol"` default | `"http"`) on `AgentJob` (persisted in `jobs/<id>.json` so subsequent `CallGuestRPC` and `VerifyInband` calls automatically route to whichever transport `GuestBootLive` activated!).
- **Done when:** Zero behavior change for SOL; all existing `console_guest_test.go`, `multirun_test.go`, and `verifiers` tests pass unchanged.

### 2.2 In-memory `GuestBroker` & `httpGuestTransport` (done)
- **Goal:** Implement `GuestBroker` in `internal/primitives/guest_broker.go`:
  - `MintBootstrap(jobID, deviceID string, ttl time.Duration) (bootstrapToken string, err error)`:
    - Generates 32 random bytes (`crypto/rand`) hex-encoded with prefix `gtok_`.
    - Stores an in-memory session entry keyed by `jobID`, replacing any prior bootstrap/session token for that job (safe for multi-boot jobs that call `GuestBootLive` twice!).
    - Default bootstrap TTL: `15 * time.Minute` (injectable clock for tests).
  - `ExchangeReady(bootstrapToken string, hello agent.GuestHello) (jobID, deviceID, sessionToken string, err error)`:
    - Validates `gtok_` with constant-time compare, checks expiry, **immediately burns** `bootstrapToken` (single-use; replay returns `ErrUnauthorized`), mints `gsess_<64hex>`, records `hello`, and unblocks `WaitReady`.
    - Also emits `guest.ready` into `eventlog` and merges `hello.HardwareTags` onto the live `AgentJob` (matching SOL behavior).
  - `ValidateSession(sessionToken string) (jobID, deviceID string, ok bool)` (constant-time).
  - `Poll(ctx context.Context, sessionToken string, wait time.Duration) (*agent.GuestRPCRequest, bool, error)`:
    - Long-polls (capped at 30s) until a `GuestRPCRequest` is queued for that job or `wait`/`ctx` expires (`ok=false` → HTTP `204`).
    - Serializes one in-flight RPC at a time per job (matching `rpcMu`), or tracks by `req.ID` so a re-poll after a transient drop can safely observe/resume without losing responses.
  - `SubmitResult(sessionToken string, resp agent.GuestRPCResponse) error`:
    - Validates `sessionToken` and matches `resp.ID` to the waiting `CallRPC` channel. Unknown/duplicate `resp.ID` returns `ErrNotFound` / `ErrValidation`.
  - `RevokeJob(jobID string)`:
    - Drops bootstrap + session tokens, fails any blocked `WaitReady` / `CallRPC` / `Poll` cleanly with `ErrPolicyBlocked`/`context.Canceled`.
    - Called from `teardownJobEphemeral` (covering `CompleteJob`, `CancelJob`, `ReconcileOrphans`).
  - `httpGuestTransport` implements `GuestTransport` on top of `GuestBroker`.
- **Files:** `internal/primitives/guest_broker.go`, `guest_broker_test.go`.
- **Done when:** `-race` tests cover bootstrap TTL expiry, single-use replay rejection, multi-boot re-minting, `WaitReady` waking on `ExchangeReady`, concurrent `CallRPC` + `Poll` + `SubmitResult`, `Poll` idle timeout, `RevokeJob` unblocking waiters, and zero token appearance in events/jobs.

---

## Phase 3 — Server Guest HTTP Endpoints (`/v1/guest/*`)

### 3.1 Auth middleware exemption & guest token extraction (done)
- **Goal:** Update `internal/api/auth.go`:
  - Exempt `/v1/guest/` and `/v1/boot/` from `requiresAPIAuth` (`SHOAL_API_TOKEN`).
  - Keep `/v1/agent/*`, `/v1/devices/*`, `/v1/events/*`, `/mcp`, `/debug/pprof/*` protected identically as before.
- Add tests in `internal/api/auth_test.go` (or existing auth tests) proving:
  - `/v1/guest/*` without a valid guest token still returns `401` (enforced by guest handlers, never open!).
  - Operator `SHOAL_API_TOKEN` is rejected by `/v1/guest/*`, and guest tokens (`gtok_`/`gsess_`) are rejected by `/v1/agent/*`.

### 3.2 Implement `/v1/guest/*` handlers (done)
- **Goal:** Add `internal/api/guest.go` mounted on `Server.mux` (when `s.primitives != nil`):
  1. `POST /v1/guest/ready`:
     - Reads `Authorization: Bearer <gtok_...>` and JSON body `agent.GuestHello` (cap body size, e.g. 256 KiB).
     - Calls `broker.ExchangeReady(...)` → returns `200 {"session_token":"gsess_..."}` or `401`.
  2. `GET /v1/guest/poll`:
     - Reads `Authorization: Bearer <gsess_...>`. Optional `?wait=30s` (clamped 1s–30s, default 25s).
     - Calls `broker.Poll(r.Context(), tok, wait)` → returns `200 <GuestRPCRequest JSON>`, `204 No Content`, or `401`.
  3. `POST /v1/guest/rpc/{id}/result`:
     - Reads `Authorization: Bearer <gsess_...>` and JSON body `agent.GuestRPCResponse` (cap body size, e.g. 4 MiB). Ensures `resp.ID == r.PathValue("id")`.
     - Calls `broker.SubmitResult(...)` → returns `200 {"ok":true}`, `400`, `401`, or `404`.
  4. `GET /v1/guest/blobs/{blob_id}`:
     - Reads `Authorization: Bearer <gsess_...>`.
     - Resolves `(jobID, deviceID)` from session, verifies the blob is **pinned by that `jobID`** (or falls back to `k.BlobForJob(jobID, blobID)` — never allow a guest from job A to fetch a secret or blob belonging to job B! Never serve `EphemeralRAM` secret blobs unless explicitly pinned for that job? Better yet: reject `Meta.Secret == true` or check `IsPinnedBy(jobID, blobID)` — explicitly verify blob pinning in `internal/common/blobstore` and add `Pin`/`IsPinned` check!).
     - Streams using `http.ServeContent` (zero-copy `os.Open(res.DiskPath)` or `bytes.NewReader(res.RAMData)`), giving full HTTP `Range` + `Content-Length` support.
- **Files:** `internal/api/guest.go`, `internal/api/guest_test.go`, `internal/api/server.go`, plus `blobstore` helper if needed to check job ownership/pinning.
- **Done when:** `httptest` tests cover all 4 endpoints, `401` on bad/replayed/revoked tokens, `204` on idle poll, full RPC round-trip, cross-job blob isolation (`403`/`404` when blob isn't pinned to that job), and `Range` reads on `/v1/guest/blobs/{blob_id}`.

---

## Phase 4 — Live Guest Network Config (`GuestNetConfig`) & `shoal-guestd` HTTP Transport

### 4.1 `GuestNetConfig`, `GuestBootConfig` (`guestd.json`) & Go network configurator (done)
- **Goal:** Define shared structs in `internal/agent/netcfg.go`:
  ```go
  // GuestNetConfig specifies how shoal-live configures its transit NIC for HTTP transport.
  type GuestNetConfig struct {
      Mode      string   `json:"mode,omitempty"`      // "dhcp" (default) | "static"
      Address   string   `json:"address,omitempty"`   // CIDR, e.g. "10.20.30.40/24" (required when mode=="static")
      Gateway   string   `json:"gateway,omitempty"`   // optional default gateway, e.g. "10.20.30.1"
      DNS       []string `json:"dns,omitempty"`       // optional nameservers written to /etc/resolv.conf
      Interface string   `json:"interface,omitempty"` // optional NIC name (e.g. "eth0", "ens3f0")
      MAC       string   `json:"mac,omitempty"`       // optional NIC MAC match (case-insensitive; preferred over Interface)
      VLAN      int      `json:"vlan,omitempty"`      // optional 802.1Q VLAN ID (1..4094)
  }

  // GuestBootConfig is serialized to shoal/guestd.json on VirtualISO overlays.
  type GuestBootConfig struct {
      Mode          string          `json:"mode"`
      ReadOnlyDisks bool            `json:"read_only_disks"`
      Transport     string          `json:"transport,omitempty"` // "sol" (default) | "http"
      URL           string          `json:"url,omitempty"`
      Token         string          `json:"token,omitempty"`
      CASHA256      string          `json:"ca_sha256,omitempty"`
      Net           *GuestNetConfig `json:"net,omitempty"`
  }
  ```
- Implement `ValidateGuestNetConfig(cfg *GuestNetConfig) error` (validates `mode`, `netip.ParsePrefix` for `Address`, `netip.ParseAddr` for `Gateway` and `DNS`, `net.ParseMAC` for `MAC`, `0` or `1..4094` for `VLAN`, safe interface name regex `[a-zA-Z0-9_.-]+`).
- Implement `ParseCmdlineNet(cmdline map[string]string) (*GuestNetConfig, error)` supporting:
  - `shoal.net=dhcp` (and optional `shoal.vlan=<id>`, `shoal.mac=<mac>`, `shoal.iface=<if>`)
  - `shoal.ip=<addr/prefix>::<gw>[:<dns1,dns2>][:<iface_or_mac>][:<vlan>]` for manual/iPXE static boots.
- Implement `ConfigureNetwork(ctx context.Context, cfg GuestNetConfig, sysNetDir string, execCmd func(ctx, name, args...) error)` (Linux implementation with injectable runner & sysfs root so tests run on Linux, macOS, and Windows):
  1. Bring `lo` up.
  2. Resolve target physical NIC:
     - If `cfg.MAC != ""`: scan `<sysNetDir>/*/address` (case-insensitive normalized match).
     - Else if `cfg.Interface != ""`: verify `<sysNetDir>/<iface>` exists.
     - Else: bring all non-`lo` interfaces up, wait briefly (up to 5s) for carrier (`<sysNetDir>/<if>/carrier == "1"` or `operstate == "up"`), pick the first with carrier (fallback: first sorted non-`lo`).
  3. Bring parent NIC up (`ip link set <nic> up`).
  4. If `cfg.VLAN > 0`: `modprobe 8021q` (best-effort), `ip link add link <nic> name <nic>.<vlan> type vlan id <vlan>`, `ip link set <nic>.<vlan> up`, and target `<nic>.<vlan>` for IP config.
  5. If `mode == "static"`: `ip addr replace <cidr> dev <target>`, optional `ip route replace default via <gw> dev <target>`, optional write `/etc/resolv.conf`.
  6. If `mode == "dhcp"` (default): run `dhclient -1 <target>` (falling back to `udhcpc -i <target> -n -q` in initramfs).
- **Files:** `internal/agent/netcfg.go`, `internal/agent/netcfg_test.go`.
- **Done when:** Unit tests cover validation errors, MAC matching, carrier fallback, static + VLAN command sequence, DHCP + VLAN, `/proc/cmdline` parsing, and `guestd.json` precedence.

### 4.2 `shoal-guestd` HTTP transport client & `blob://` streaming (done)
- **Goal:** Implement `internal/agent/http_transport.go`:
  - `NewPinnedHTTPClient(caSHA256 string) (*http.Client, error)`:
    - Pure Go stdlib `tls.Config`.
    - When `caSHA256 != ""`: sets `InsecureSkipVerify: true` combined with a custom `VerifyPeerCertificate` callback that computes `sha256.Sum256(rawCert)` over the presented certificate chain and succeeds **only** if at least one cert (leaf or CA in chain) matches `caSHA256` in constant time! (Rejects mismatching certs cleanly without needing `/etc/ssl/certs`.)
  - `(*GuestDaemon).ServeHTTP(ctx context.Context, cfg HTTPTransportConfig) error`:
    1. Calls `POST <url>/v1/guest/ready` with `Authorization: Bearer <gtok_...>` and `d.collectHello()` JSON (retrying transient connection errors during initial link settle up to a bounded window, failing immediately on `401`).
    2. Stores the returned `gsess_...` token strictly in RAM and zeroes/clears `cfg.Token` (`gtok_`).
    3. Loop: `GET <url>/v1/guest/poll` → on `204`, re-poll; on `401`, exit cleanly (job ended/revoked); on `200`, decode `GuestRPCRequest`, run `resp := d.dispatch(ctx, req)`, and `POST <url>/v1/guest/rpc/<req.ID>/result` with retry on transient network blips.
  - **Blob streaming (`blob://<blob_id>`):**
    - Add an optional `BlobOpener func(ctx context.Context, blobID string) (io.ReadCloser, error)` on `GuestDaemon` (wired by `ServeHTTP` to `GET <url>/v1/guest/blobs/<blob_id>` with `Authorization: Bearer <gsess_...>` and pinned TLS).
    - In `streamImage` (`guestd.go`): when `req.Source` has prefix `blob://`, stream directly via `BlobOpener` into the decompression + disk write pipeline (constant memory, line-rate NIC speed!).
    - In `execCmd` (`guestd.go`): when `req.ContainerTar` has prefix `blob://`, stream to a temp file under `d.WorkDir`, run `podman load -i`, and remove the temp file when done.
  - **Rootfs fetcher helper (`FetchRootfs`):**
    - Reusable function `FetchFilePinned(ctx, url, caSHA256, destPath)` for initramfs `-mode fetch-rootfs` (Phase 7.1).
- **Files:** `internal/agent/http_transport.go`, `internal/agent/http_transport_test.go`, `internal/agent/guestd.go`.
- **Done when:** Tests cover TLS pin match and pin mismatch rejection (with `httptest.NewTLSServer`), `ready` → `poll` → `dispatch` → `result`, `204` re-poll, `401` clean shutdown, `blob://` `stream_image` (including gzipped image + SHA-256 verification), and `blob://` `container_tar`.

### 4.3 `cmd/shoal-agent` wiring (done)
- **Goal:** Update `cmd/shoal-agent/main.go`:
  - Add `-config` flag (auto-searching `/mnt/cdrom/shoal/guestd.json`, `/mnt/cdrom/SHOAL/GUESTD.JSON`, `/mnt/seed/shoal/guestd.json` if omitted).
  - Merge config from `guestd.json` + `/proc/cmdline` (`shoal.url`, `shoal.token`, `shoal.ca_sha256`, `shoal.ro`, `shoal.net`, `shoal.ip`, `shoal.vlan`, `shoal.mac`, `shoal.iface`).
  - If `transport == "http"` or `url != ""`:
    - Run `agent.ConfigureNetwork` (using explicit `Net` config if provided, otherwise default `dhcp`) before dialing Shoal.
    - Run `gd.ServeHTTP(ctx, ...)`.
  - Otherwise: keep the exact existing SOL `gd.Serve(ctx)` path (honoring `read_only_disks` from `guestd.json` / `shoal.ro`).
  - Support `-mode fetch-rootfs` (configures network from `/proc/cmdline`, downloads `shoal.rootfs` with `shoal.ca_sha256` to `-out /mnt/rootfs.squashfs`, exits 0).
- **Files:** `cmd/shoal-agent/main.go`, `cmd/shoal-agent/main_test.go`.
- **Done when:** Tests cover config merging (`guestd.json` + cmdline), SOL vs. HTTP mode selection, and `fetch-rootfs` against `httptest.NewTLSServer`.

### 4.4 Wire Hybrid Mode (`virtual_media` + `http` with DHCP or static IP) in `Kernel.GuestBootLive` (done)
- **Goal:** Extend `GuestBootLiveRequest` in `internal/primitives/console_guest.go`:
  ```go
  BootDelivery   string                `json:"boot_delivery,omitempty"`   // "virtual_media" (default) | "ipxe"
  GuestTransport string                `json:"guest_transport,omitempty"` // "sol" (default) | "http"
  Net            *agent.GuestNetConfig `json:"net,omitempty"`             // optional static/DHCP/VLAN config (HTTP transport)
  ```
- Validation:
  - `Net` is validated with `agent.ValidateGuestNetConfig`.
  - If `GuestTransport == "http"`: require `k.guestBaseURL != ""` (or clear `ErrValidation` message explaining `SHOAL_GUEST_URL` / `SHOAL_ISO_BASE_URL`).
  - If `req.Net == nil` and the device record in `directory` has a default `GuestNet`, apply the device's `GuestNet` automatically!
- In `Kernel.GuestBootLive` for `boot_delivery == "virtual_media"` + `guest_transport == "http"`:
  1. Mint `gtok_...` via `k.guestBroker.MintBootstrap(req.JobID, jobCopy.DeviceID, 15*time.Minute)`.
  2. Serialize `agent.GuestBootConfig{Mode: "guestd", ReadOnlyDisks: roDisks, Transport: "http", URL: k.guestBaseURL, Token: gtok, CASHA256: k.guestCASHA256, Net: netCfg}` into the `shoal/guestd.json` VirtualISO overlay.
     - **Important:** Do NOT log or include `guestd.json` contents in events or `LayoutSummary`!
  3. Compose VirtualISO (`shoal-live`), `MediaInsert`, power on/restart — **do NOT open a SOL session**!
  4. Set `job.GuestTransport = "http"` and persist.
  5. Wait via `httpGuestTransport.WaitReady(ctx)`.
- **Files:** `internal/primitives/console_guest.go`, `internal/primitives/kernel.go`, `internal/primitives/http_guest_e2e_test.go`.
- **Done when:** Full Go end-to-end test boots a job in `virtual_media` + `http` mode (no SOL transport configured!), verifies `guestd.json` on the VirtualISO contains the static `Net` config + `gtok_` + pin, starts a real `agent.GuestDaemon.ServeHTTP` against `httptest.NewTLSServer`, and runs `GuestBootLive` → `CallGuestRPC` (`exec`, `put_file`, `get_file`, `stream_image` with `blob://`) → `VerifyInband` → `CompleteJob` (asserting session token returns `401` after completion and no token appears in events or job JSON).

---

## Phase 5 — Bring-Your-Own-Netboot (`/v1/boot/*`) & Device Identity Matching

### 5.1 Device identity fields (`SMBIOSUUID`, `MACs`, optional `GuestNet`) & Redfish `SetBootOverrideOncePXE` (done)
- **Goal:**
  - Add optional fields to `models.DeviceIdentity` (`internal/common/models/models.go`):
    ```go
    SMBIOSUUID string                `json:"smbios_uuid,omitempty"`
    MACs       []string              `json:"macs,omitempty"`
    GuestNet   *agent.GuestNetConfig `json:"guest_net,omitempty"`
    ```
    *(Avoid circular imports: put `GuestNetConfig` in `internal/common/models` or a tiny shared struct aliased in `internal/agent`, so both `models` and `agent` use it cleanly!)*
  - Normalize MACs to lowercase colon-separated (`aa:bb:cc:dd:ee:ff`) and UUIDs to lowercase.
  - Populate `SMBIOSUUID` (from `redfish.System.UUID`) and `MACs` (best-effort from Redfish `EthernetInterfaces` `MACAddress` fields) during Redfish discovery / `probeFingerprint` when non-empty, preserving any operator-supplied values.
  - Add `SetBootOverrideOncePXE(ctx context.Context, systemID string) error` to `redfish.BMC`, `*client` (`c.setBoot(sys, "Once", "Pxe")`), `Fake`, and `authRetryBMC`.
- **Files:** `internal/common/models/models.go`, `internal/common/redfish/{bmc.go,client.go,fake.go,pxe_test.go}`, `internal/primitives/bmc_auth.go`, `internal/primitives/kernel.go`.
- **Done when:** Tests cover MAC/UUID normalization, `SetBootOverrideOncePXE` (including retry on 401 via `authRetryBMC`), and `DeviceIdentity` persistence round-trip.

### 5.2 `/v1/boot/*` endpoints (`ipxe`, `kernel`, `initrd`, `squashfs`) (done)
- **Goal:** Add `internal/api/boot.go` (exempt from `SHOAL_API_TOKEN`):
  - `GET /v1/boot/ipxe?mac=<mac>&uuid=<uuid>`:
    - Asks `Kernel.MatchPXEBoot(mac, uuid)` for an active leased job currently expecting an iPXE boot for a device whose `MACs` or `SMBIOSUUID` matches (case-insensitive; accept `-` or `:` MAC separators).
    - If **no match**: returns `200 text/plain` with `#!ipxe\nexit\n`.
    - If **matched**: mints/returns the active job's single-use bootstrap token (note: if the host retries `/v1/boot/ipxe` before reaching `/v1/guest/ready`, re-issuing the unburned token or minting a fresh one for the same pending boot is safe because `ExchangeReady` burns it on first boot!) and returns:
      ```ipxe
      #!ipxe
      kernel <guestBaseURL>/v1/boot/kernel console=tty0 console=ttyS0,115200n8 shoal.url=<guestBaseURL> shoal.token=<gtok_...> shoal.rootfs=<guestBaseURL>/v1/boot/squashfs shoal.net=dhcp [shoal.ca_sha256=<pin>] [shoal.ro=1] [shoal.ip=...]
      initrd <guestBaseURL>/v1/boot/initrd
      boot
      ```
    - Set `Cache-Control: no-store`. Never log the `shoal.token` query/body value.
  - `GET /v1/boot/kernel`, `GET /v1/boot/initrd`, `GET /v1/boot/squashfs`:
    - Serve `vmlinuz`, `initrd.gz`, and `filesystem.squashfs` (or `live/filesystem.squashfs`) from `filepath.EvalSymlinks(SHOAL_LIVE_IMAGE_DIR)` via `http.ServeFile` (matching `ComposeISO`'s symlink-versioned live-image convention and `Range` support). Return `404` cleanly if `SHOAL_LIVE_IMAGE_DIR` is unconfigured or file is missing.
- **Files:** `internal/api/boot.go`, `internal/api/boot_test.go`, `internal/primitives/guest_broker.go`.
- **Done when:** Tests cover MAC match, UUID match, unmatched `exit` fallback, `shoal.ro=1` when `!AllowDestructive`, `shoal.ca_sha256` inclusion when pinned, serving kernel/initrd/squashfs via symlinked `LiveImageDir`, and `404` when unconfigured.

### 5.3 Wire `boot_delivery == "ipxe"` in `Kernel.GuestBootLive` (done)
- **Goal:** In `Kernel.GuestBootLive`:
  - Reject `boot_delivery == "ipxe"` with `guest_transport == "sol"` unless explicitly desired? Default `guest_transport` to `"http"` when `boot_delivery == "ipxe"` and `guest_transport` is empty!
  - Validate that the device has at least one `MAC` or `SMBIOSUUID` (and probe Redfish `GetSystem` + `EthernetInterfaces` if missing; if still empty, return `ErrValidation` telling the operator to register a MAC or SMBIOS UUID on the device).
  - Register the job's pending PXE boot identity (`MACs`, `SMBIOSUUID`, `ReadOnlyDisks`, optional `Net`, bootstrap token) with `GuestBroker` (cleared automatically on `ExchangeReady` or `RevokeJob`).
  - Call `bmc.SetBootOverrideOncePXE(ctx, sys.ID)` and power on / restart (skip `ComposeISO` and `MediaInsert`).
  - Emit a `guest.pxe_boot_armed` event (with MACs/UUID only — **never** the token).
  - Wait on `httpGuestTransport.WaitReady(ctx)`.
  - Return `GuestBootLiveResult` (`Mount` is zero-valued/omitted via `omitempty` when `boot_delivery == "ipxe"`).
- **Files:** `internal/primitives/console_guest.go`, `internal/primitives/ipxe_boot_test.go`.
- **Done when:** End-to-end test runs `GuestBootLive(BootDelivery: "ipxe")` → verifies Redfish `BootSourceOverrideTarget=Pxe` → simulates iPXE `GET /v1/boot/ipxe?mac=...` → parses `shoal.url`/`shoal.token`/`shoal.ca_sha256` → runs real `GuestDaemon.ServeHTTP` → completes `exec` + `verify.inband` + `CompleteJob`.

---

## Phase 6 — CLI, REST API, MCP & Script Runner Surface

### 6.1 REST API, CLI & MCP `guest_boot_live` (done)
- **Goal:**
  - REST `POST /v1/agent/jobs/{id}/guest/boot-live` already decodes `GuestBootLiveRequest` — add tests covering `boot_delivery`, `guest_transport`, and `net` fields.
  - CLI `shoal guest boot-live` (`internal/cli/primitives_cmd.go`): add flags:
    - `-boot-delivery` (`virtual_media` | `ipxe`)
    - `-guest-transport` (`sol` | `http`)
    - `-net-mode` (`dhcp` | `static`), `-net-ip` (CIDR), `-net-gw`, `-net-dns` (comma-separated), `-net-iface`, `-net-mac`, `-net-vlan`
  - Update `primitives/spec.go` entry for `guest.boot-live`.
  - Update MCP `guest_boot_live` tool schema & handler in `internal/api/mcp_tools.go` to accept optional `boot_delivery`, `guest_transport`, and `net` object (keeping `tools/list` at the same 16 curated tools!).
  - Allow setting `smbios_uuid`, `macs`, and `guest_net` via device upsert / CLI `shoal devices` so operators can pre-register static IPs or MACs cleanly.
- **Files:** `internal/cli/primitives_cmd.go`, `internal/primitives/spec.go`, `internal/api/mcp_tools.go`, `internal/api/mcp_tools_test.go`, `internal/cli/primitives_test.go`.
- **Done when:** CLI, REST, and MCP tests pass for both hybrid static-IP and iPXE requests, and invalid enum/CIDR values return `invalid_argument` / `400`.

### 6.2 Operator Script schema & runner support (done)
- **Goal:**
  - Add optional `boot_delivery`, `guest_transport`, and `net` properties to `guest.boot-live` in `prompts/schemas/script.v1.json`, `internal/primitives/script/validate.go`, and `internal/primitives/script/runner.go` (supporting `{{params.*}}` templating in `net.address`, `net.gateway`, `net.mac`, `net.interface` so one reusable script can deploy across static-IP hosts!).
- **Files:** `prompts/schemas/script.v1.json`, `internal/primitives/script/{validate.go,runner.go,http_transport_script_test.go}`.
- **Done when:** Validator accepts valid `boot_delivery`/`guest_transport`/`net`, rejects invalid values, and a runner test executes a templated static-IP `guest.boot-live` → `guest.stream-image` (`blob://...`) script against fakes.

---

## Phase 7 — `shoal-live` Image Updates, Docs & Lab Validation

### 7.1 `live-image/build.sh` updates (done)
- **Goal:**
  - Add `8021q` to `MODULES=(...)` (and initramfs `modprobe` list) for VLAN tagging.
  - Add busybox `ip` and `udhcpc` applets (plus minimal `/usr/share/udhcpc/default.script`) to `$INITRD_ROOT` so initramfs can bring up DHCP/static links before `switch_root`.
  - In initramfs `/init` (`containers` flavor):
    - If `/proc/cmdline` contains `shoal.rootfs=`: bring up networking and run `/bin/shoal-agent -mode fetch-rootfs -out /tmp/filesystem.squashfs`, then mount `/tmp/filesystem.squashfs` on `/mnt/squash` and `switch_root` identically to the CD-ROM path!
    - Otherwise keep the existing `/dev/sr0..sr3` Virtual Media CD-ROM search unchanged.
  - Copy `filesystem.squashfs` into the extracted `shoal-live-image-amd64.tar.gz` layout alongside `vmlinuz` and `initrd.gz` (so `/v1/boot/squashfs` finds it directly inside `SHOAL_LIVE_IMAGE_DIR`).
  - In `shoal-live-init` (and `slim` flavor `/init`): delegate `guestd.json` + `/proc/cmdline` network/transport detection directly to `shoal-agent -mode guestd` instead of shell `grep` hacks (passing `-sol-in` / `-sol-out` as fallback when in SOL mode).
- **Files:** `live-image/build.sh`, `live-image/Dockerfile` (if any extra package is needed; verify `iproute2`, `isc-dhcp-client`, `kmod` are already present).
- **Done when:** `shoal-live` builds cleanly and boots in both Virtual Media + SOL (regression check) and Virtual Media + HTTP modes.

### 7.2 Documentation & KVM Lab Validation (done)
- **Goal:**
  - Mark `docs/design/inband-http-transport.md` as **Implemented** (updating it to document optional native TLS, `GuestNetConfig` static/VLAN support, and `blob://` streaming).
  - Move `inband-http-transport.md` to the **Implemented** list in `AGENTS.md`.
  - Document `SHOAL_TLS_CERT_FILE`, `SHOAL_TLS_KEY_FILE`, `SHOAL_GUEST_URL`, `SHOAL_GUEST_CA_SHA256`, `/v1/guest/*`, `/v1/boot/*`, and `guest.boot-live` transport/network flags in `docs/api.md` and `packaging/systemd/shoal.env.example`.
  - Run the live KVM lab (`rebuild-shoal.yml` + `smoke-test.yml`) and verify:
    1. Existing `virtual_media` + `sol` smoke test still passes (zero regression).
    2. Hybrid `virtual_media` + `http` with **DHCP** and with **static IP** boots `shoal-live`, completes `guest.exec` + `verify.inband` with zero SOL dependency, and revokes the session token on `job.complete`.
    3. `ipxe` + `http` flow (either via a lab iPXE chain target or documented in `lab/README.md` if the KVM lab has no iPXE server configured).
