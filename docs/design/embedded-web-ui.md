# Design: Embedded Zero-Build Web UI (Demo & Diagnostics Console)

**Status:** Implemented  
**Related:** [../api.md](../api.md), [app-observability.md](./app-observability.md), [mcp-interface.md](./mcp-interface.md), [primitives-foundation-and-playbooks.md](./primitives-foundation-and-playbooks.md)  
**Scope:** Embedding a lightweight, zero-build, air-gap-safe web UI directly into `shoal serve` via `//go:embed` for live demos (including watching AI agents drive Shoal over `/mcp`) and quick bare-metal diagnostics, while keeping `go.mod` dependency-free and `CGO_ENABLED=0` cross-platform builds intact.

---

## 1. Goals & Non-Goals

### Goals
- **Compelling Live Demos:** Provide a visual "Mission Control" view of Shoal's core value proposition—fleet health, hardware safety rails (`flash_lock`, `maintenance_mode`, `hold_state=rescue`), live SOL console output, W3C trace waterfalls, and one-click Layer 0/1/2 Operator Script execution.
- **Agent Watch Mode:** Make headless AI agent workflows (`/mcp` or CLI) visually observable in real time as an agent discovers hardware, acquires a lease, updates `PlanLedger` checkpoints, boots `shoal-live`, and collects OOB verification receipts.
- **Quick Operator Diagnostics:** Surface per-device sensors, firmware inventory, causal event timelines, job traces, blobs, bundles, and hardware guidance without switching terminals or manually crafting `curl` commands.
- **Zero-Build, Single-Binary, Air-Gap Safe:** Pure vanilla ES modules + modern CSS embedded via Go `//go:embed`. No Node/npm build pipeline, no third-party CDN assets, no new `go.mod` dependencies.
- **API-First Fidelity:** Consume existing `/v1/*` and `/readyz` endpoints directly—no shadow backend logic or UI-only data models.

### Non-Goals
- **No Node/bundler toolchain** (Vite, Webpack, Tailwind CLI, npm packages) in the repository or CI.
- **No multi-site federation or RBAC/user-management layer:** Shoal remains a single-site capability kernel authenticated via `SHOAL_API_TOKEN`.
- **No new real-time transport protocol (WebSocket/SSE):** Existing `GET /v1/events/wait` long-polling and incremental `GET /v1/agent/jobs/{id}/console/read?since_offset=` already provide responsive updates with standard `Authorization: Bearer` headers.
- **No secret exposure:** BMC credentials and raw secrets remain write-only/opaque; the UI never displays or caches BMC passwords.

---

## 2. Architecture & Serving Model

### Embedded Static Mount (`internal/ui/`)
Static assets live under `internal/ui/assets/` and are embedded into the binary with `//go:embed all:assets`.

`internal/api/server.go` mounts the UI handler when enabled (default: enabled):
- `GET /{$}` — Serves `index.html` (Go 1.22+ exact-root pattern, so unknown paths still return `404` and `/v1/*`, `/mcp`, `/iso/*`, `/metrics`, `/healthz`, `/readyz`, `/debug/pprof/*` are completely unaffected).
- `GET /ui/` — Serves embedded static assets (`app.js`, `styles.css`, `views/*`, `components/*`).
- `GET /ui/config.json` — Returns minimal, non-sensitive UI bootstrap metadata:
  ```json
  {
    "version": "0.x.y",
    "auth_required": true,
    "readonly": false,
    "demo_enabled": false
  }
  ```

Navigation inside the SPA uses **hash routing** (`#/fleet`, `#/jobs/<id>`, `#/devices/<id>`, `#/library`, `#/events`, and optional `#/demo`) so deep links and browser back/forward work without server-side catch-all rewrites.

### Configuration
Three optional environment variables in `internal/common/config/config.go`:
- `SHOAL_UI_ENABLED` (default `true`): Set to `false` to disable mounting `/` and `/ui/*` entirely (e.g., strict headless deployments).
- `SHOAL_UI_READONLY` (default `false`): Instructs the UI to hide/disable mutating controls (power actions, state changes, script runs, console send, job cancel, demo faults) for safe audience/projector demos. *(Note: UI read-only mode is a UX guardrail; API authorization continues to be enforced server-side by `SHOAL_API_TOKEN` and kernel policies.)*
- `SHOAL_UI_DEMO_ENABLED` (default `false`): Enables the optional **Demo / Faults** pane (`#/demo`) in the UI. Always off in production by default; enabled in the lab's `/etc/shoal/lab.env`.

### Authentication Flow
`internal/api/auth.go` (`withAPIAuth`) already gates only `/v1/*`, `/mcp`, and `/debug/pprof/*`, leaving static UI routes and `/readyz` unauthenticated:
1. Browser loads `/` and fetches `/ui/config.json`.
2. If `auth_required` is `true` and no token is present in `sessionStorage` (or any `/v1/*` call returns `401 Unauthorized`), the UI displays a modal prompting for the `SHOAL_API_TOKEN`.
3. The token is stored **only in `sessionStorage`** (cleared when the tab closes; never written to `localStorage`, cookies, or URL query strings) and attached via `Authorization: Bearer <token>` on all `/v1/*` requests.
4. A **Lock / Clear Token** button in the top bar clears `sessionStorage` immediately.

### Security & Air-Gap Headers
Every response from `internal/ui` sets strict security headers:
- `Content-Security-Policy: default-src 'self'; script-src 'self'; style-src 'self'; img-src 'self' data:; connect-src 'self'; object-src 'none'; base-uri 'none'; frame-ancestors 'none'`
- `X-Content-Type-Options: nosniff`
- `X-Frame-Options: DENY`
- `Referrer-Policy: no-referrer`

All fonts, icons (inline SVG), styles, and scripts are self-hosted—zero external network requests.

---

## 3. Frontend Structure (Zero-Build ES Modules)

```text
internal/ui/
├── ui.go                        # //go:embed assets, Handler(Options), CSP headers, /ui/config.json
├── ui_test.go                   # Route mount, CSP headers, config.json, UIDisabled tests
└── assets/
    ├── index.html               # Single-page shell (top bar, nav, main container, auth modal, toasts)
    ├── styles.css               # Dark-first NOC/datacenter theme, CSS variables, layout utilities
    ├── app.js                   # Hash router, global state, top bar polling, keyboard shortcuts
    ├── api.js                   # fetch() wrapper, Bearer auth, 401 handler, AbortController helpers
    ├── dom.js                   # Safe DOM builder el(tag, attrs, ...children) — zero innerHTML XSS
    ├── events.js                # Long-poll client for GET /v1/events/wait + pub/sub event bus
    ├── components/
    │   ├── plan_ledger.js       # Plan checkpoints & verification receipt badges
    │   ├── console_viewer.js    # Incremental SOL log viewer, SGR color strip/render, screenshot preview
    │   ├── trace_waterfall.js   # W3C span Gantt waterfall renderer (pure HTML/CSS)
    │   └── modal.js             # Confirmation & token modals
    └── views/
        ├── fleet.js             # Fleet overview table/cards + quick safe actions
        ├── job.js               # Live Job Inspector & Agent Watch Mode
        ├── device.js            # Device diagnostics (sensors, firmware, jobs, events)
        ├── library.js           # Scripts (+ Run form), Bundles, Blobs, Guidance
        ├── events.js            # Global filterable live event firehose
        └── demo.js              # Optional Demo & Fault Injection pane (when demo_enabled=true)
```

### Engineering Conventions
- **XSS-safe by construction:** All API, Redfish, SOL, and guidance text is rendered via `textContent` through `dom.js` (`el(...)`). `innerHTML` is never used for dynamic data.
- **Clean lifecycle management:** Each view exposes `mount(container, params, ctx)` and returns a `cleanup()` callback that aborts in-flight `fetch()` calls (`AbortController`), stops timers, and unsubscribes from the event bus on route change.
- **Why `GET /v1/events/wait` over SSE:** Browser `EventSource` cannot attach custom `Authorization: Bearer` headers without workarounds (cookies or query-string tokens, which leak into logs). Standard `fetch()` long-polling against the existing `GET /v1/events/wait?after_seq=<N>&timeout=25s` sends `Authorization: Bearer` cleanly, works through proxies, and requires zero new backend endpoints.

---

## 4. Views & API Mapping

### Global Top Bar (Persistent)
*APIs: `GET /readyz`, `GET /ui/config.json`, `events.js` connection state*
- Shoal title + version badge + `READ-ONLY` pill (when `SHOAL_UI_READONLY=true`).
- Primary navigation: **Fleet**, **Jobs**, **Library**, **Events**.
- Kernel health indicator (`OK` / `Draining` + active job count from `/readyz`).
- Live stream pulse indicator (green when `/v1/events/wait` is connected, amber when reconnecting) + **Lock** button when auth is enabled.

---

### View 1: Fleet Overview (`#/fleet`)
*APIs: `GET /v1/devices`, `GET /v1/devices/{id}/status`, `GET /v1/agent/jobs`, `POST /v1/devices/{id}/poll`, `POST /v1/devices/{id}/power`, `PATCH /v1/devices/{id}/state`*

The landing page for both demos and day-to-day triage:
- **Summary strip:** Total devices, powered-on count, active jobs, devices in `maintenance_mode` / `rescue` / `cleanup_pending`.
- **Device cards / table:**
  - Device ID, vendor/model, BMC address, hardware tags (e.g., PCI tags discovered via `shoal-guestd`).
  - Live power state (`On` / `Off`), lifecycle resting state (`enroll` | `manageable` | `available` | `active` | `rescue`), and prominent safety-rail badges:
    - `FLASH LOCK` (red/amber) — explains that power-cycling and media ejection are blocked mid-firmware-flash.
    - `MAINTENANCE` — active-host mutation gate indicator.
    - `CLEANUP PENDING` — orphan sweeper status.
  - Active job pill (clicking jumps straight into `#/jobs/<id>`).
- **Quick actions (hidden in read-only mode):**
  - `Poll Now` (`POST /v1/devices/{id}/poll`).
  - `State / Maintenance` toggle (`PATCH /v1/devices/{id}/state`).
  - `Power` menu (`POST /v1/devices/{id}/power`) with confirmation modal; visually disabled with explanatory tooltip when `flash_lock` or `maintenance_mode` guards apply.

---

### View 2: Live Job Inspector & "Agent Watch Mode" (`#/jobs` and `#/jobs/:id`)
*APIs: `GET /v1/agent/jobs`, `GET /v1/agent/jobs/{id}`, `GET /v1/agent/jobs/{id}/trace`, `GET /v1/agent/jobs/{id}/console/read`, `POST /v1/agent/jobs/{id}/console/screenshot`, `POST /v1/agent/jobs/{id}/console/send`, `POST /v1/agent/jobs/{id}/cancel`, `GET /v1/events/wait?job_id=...`*

The centerpiece demo and debugging screen. When an AI agent starts a job over `/mcp` or CLI, clicking the active job opens a live-updating split-pane view:

1. **Job Header:** Job ID, target device link, status (`running` / `paused` / `completed` / `failed` / `cancelled`), lease status, elapsed duration, and `Cancel Job` button (disabled when `flash_lock` is active or in read-only mode).
2. **Plan & Verification Panel (`components/plan_ledger.js`):**
   - Renders `PlanLedger` steps with live status icons (`pending`, `in_progress`, `done`, `failed`, `paused`).
   - Renders verification receipts (`oob.bmc_hygiene`, `verify/redfish`, `verify/inband`, `boot-evidence`) with expandable JSON detail.
3. **Live Console / SOL Viewer (`components/console_viewer.js`):**
   - Polls `GET /v1/agent/jobs/{id}/console/read?since_offset=<off>&tail=200` incrementally while the job is active, auto-scrolling when pinned to bottom (pauses auto-scroll if the user scrolls up).
   - Strips or minimally colorizes ANSI SGR escape sequences into clean monospace output.
   - **Screenshot button:** Calls `POST /v1/agent/jobs/{id}/console/screenshot` and renders the returned BMC screen image inline.
   - **Interactive Send bar (optional, hidden in read-only mode):** Sends text or special keys (`enter`, `ctrl-c`, `esc`, `f2`, `f12`, etc.) via `POST /v1/agent/jobs/{id}/console/send`—particularly useful when inspecting a host held in `rescue`.
4. **Trace Waterfall (`components/trace_waterfall.js`):**
   - Fetches `GET /v1/agent/jobs/{id}/trace` and renders W3C spans as a compact Gantt chart (span name, duration bar aligned to job start, status color, and expandable attributes like HTTP status, Redfish path, or RPC method).
   - Auto-refreshes on job events or manual refresh—instantly shows where time was spent across Redfish, Virtual Media, SOL, and `shoal-guestd`.
5. **Job Event Timeline:** Live causal events filtered to `job_id`, synchronized via `events.js`.

---

### View 3: Device Diagnostics (`#/devices/:id`)
*APIs: `GET /v1/devices/{id}/status`, `GET /v1/devices/{id}/sensors`, `GET /v1/devices/{id}/firmware`, `GET /v1/devices/{id}/jobs`, `GET /v1/devices/{id}/events`, `GET /v1/events/history?device_id=...`*

Tabbed deep-dive for a single server:
- **Overview:** Identity, BMC endpoint, lifecycle/resting state, hardware tags, credential ref metadata (never plaintext secrets).
- **Sensors & Thermals:** Table of temperature, fan RPM, and power readings with warning/critical highlighting.
- **Firmware Inventory:** Component name, version, updateable flag across BMC/BIOS/NICs.
- **Jobs & Events:** Historical jobs on this device (linking to `#/jobs/:id`) and combined Redfish/kernel events.

---

### View 4: "0 → 1 → 1,000" Library (`#/library`)
*APIs: `GET /v1/agent/scripts`, `GET /v1/agent/scripts/{id}`, `POST /v1/agent/scripts/{id}/run`, `GET /v1/agent/bundles`, `GET /v1/agent/blobs`, `GET /v1/agent/guidance`, `GET /v1/agent/guidance/{id}`*

Showcases Shoal's knowledge and deterministic automation layers across four sub-tabs:
- **Scripts (with One-Click Runner):**
  - Lists scripts grouped/badged by layer: `Layer 0 (Builtin)`, `Layer 1 (Bundle)`, `Layer 2 (Local)`.
  - Clicking a script shows its description, tags, parameters, and step preview.
  - **Run Script Drawer** (hidden in read-only mode): Pick target device from `/v1/devices`, fill in declared params, toggle `dry_run` / `on_error` (`pause` | `cleanup_and_fail`), and submit `POST /v1/agent/scripts/{id}/run`, automatically navigating to `#/jobs/<job_id>` on launch.
- **Bundles:** Lists loaded unextracted `.tar.gz` bundles, version, and contributed scripts/guidance.
- **Blobs:** Lists CAS blobs (`id`, size, content type, source/OCI ref) for quick cache diagnostics.
- **Guidance:** Searchable hardware quirk notes and runbooks (`vendor`/`model`/tags) with markdown-as-clean-text preview and feedback scores.

---

### View 5: Live Event Firehose (`#/events`)
*APIs: `GET /v1/events/history`, `GET /v1/events/wait`*

- Loads recent history (`GET /v1/events/history?limit=100`), then streams live events from `after_seq`.
- Client-side and query filters by `device_id`, `job_id`, and event `type` prefix (e.g., `guest.`, `media.`, `bmc.`, `job.`).
- Pause/resume stream toggle and expandable JSON payload inspector.

---

### View 6 (Opt-In): Demo & Fault Injection Pane (`#/demo`)
*Enabled only when `SHOAL_UI_DEMO_ENABLED=true` (and hidden/disabled when `SHOAL_UI_READONLY=true`).*  
*APIs: `GET /v1/agent/scripts?tag=fault-injection`, `GET /v1/agent/scripts?tag=demo`, `POST /v1/agent/scripts/{id}/run`, `GET /v1/devices`*

Instead of maintaining a separate Python sidecar (`lab/demo-ui/shoal-demo-ui.py`) or hardcoding lab-specific fault logic into `shoal serve`, **fault injection scenarios are modeled as standard Layer 1 (bundle) or Layer 2 (local) Operator Scripts tagged `fault-injection` / `demo`** (for example, `fault-broken-fstab`, which uses the exact same Primitives Kernel steps as `lab/ansible/playbooks/inject-fault.yml`: `blob.fetch` → `guest.boot_live` → `guest.stream_image` / `guest.exec` to append a bad UUID to `/etc/fstab` → `media.eject` + reboot into systemd emergency mode).

- **Zero production footprint:** Fault scripts are **not** bundled in Layer 0 builtin seeds; they are installed only in lab/demo environments (e.g., seeded by `shoal_seed` into `SHOAL_DATA_DIR/scripts/` or a lab demo bundle), and the `Demo` nav tab is completely hidden unless `SHOAL_UI_DEMO_ENABLED=true`.
- **Full kernel safety & observability:** Every fault injection runs through `POST /v1/agent/scripts/{id}/run`, so it acquires a real device lease, honors `maintenance_mode` / `flash_lock`, emits causal events, streams live SOL output, and generates a W3C trace waterfall.
- **UI experience:**
  - Target device selector + scenario cards auto-discovered from scripts tagged `fault-injection` and `demo` (with destructive confirmation modal).
  - Clicking **Run Scenario** starts the script and jumps straight to `#/jobs/<job_id>` so the audience can watch the server drop into emergency mode on SOL—ready to hand off to an AI agent over `/mcp` for live diagnosis and repair.

---

## 5. Minimal Backend & Lab Touchpoints

| File | Change |
|---|---|
| `internal/ui/ui.go` | New package (~80–100 LOC): `//go:embed all:assets`, `Options{Version, AuthRequired, ReadOnly, DemoEnabled}`, `Handler(opts)` serving `index.html`, `/ui/*`, `/ui/config.json`, and security headers. |
| `internal/ui/assets/*` | Vanilla HTML/CSS/ES modules (zero build). |
| `internal/common/config/config.go` | Add `UIDisabled bool` (`SHOAL_UI_ENABLED`, default `true`), `UIReadOnly bool` (`SHOAL_UI_READONLY`, default `false`), and `UIDemoEnabled bool` (`SHOAL_UI_DEMO_ENABLED`, default `false`). |
| `internal/api/server.go` | Mount UI handler on `GET /{$}` and `GET /ui/` when `!s.cfg.UIDisabled`. |
| `internal/ui/ui_test.go` | Unit tests verifying `/` and `/ui/config.json`, CSP/security headers, `UIDisabled`, `UIReadOnly`, `UIDemoEnabled`, and non-interference with `/v1/*` auth. |
| `lab/ansible/roles/shoal_seed/` & `lab/ansible/site.yml` | Set `SHOAL_UI_DEMO_ENABLED=true` in `/etc/shoal/lab.env`, seed the `fault-broken-fstab` Operator Script into the lab's Layer 2 script store, verify embedded UI readiness on `shoal-lab.service` during bring-up and `rebuild-shoal.yml`, and display the Shoal Web UI URL (`http://{{ lab_shoal_http_addr }}/`) in the convergence summary (reusing the existing `-L 8088` SSH port-forward). |
| `lab/ansible/playbooks/smoke-test.yml` | Add automated UI validation checks (shell, `/ui/config.json`, static assets, CSP/security headers, and post-E2E job/trace/events API payload checks). |
| `lab/demo-ui/` & `lab/ansible/playbooks/demo-ui.yml` | Retire cleanly once Phase 2 ships the embedded Demo & Fault Injection pane (clean cutover, eliminating the Python sidecar). |

No changes to `go.mod`, `internal/api/auth.go`, `internal/primitives/`, or any existing `/v1/*` contract.

---

## 6. Phased Implementation Plan

### Phase 1 — MVP (Demo + Core Live Diagnostics)
- `internal/ui/` Go embed package + config flags + route mount in `internal/api/server.go`.
- App shell, dark NOC CSS theme, `api.js` (Bearer auth + token modal), `dom.js`, `events.js` (long-poll `/v1/events/wait`).
- **Fleet Overview (`#/fleet`)**: Device table/cards, power & safety-rail badges, active job links, `Poll Now`.
- **Live Job Inspector (`#/jobs` & `#/jobs/:id`)**: `PlanLedger`, live SOL Console Viewer (incremental `since_offset` + screenshot), W3C Trace Waterfall, and job-scoped event feed.
- **Live Event Firehose (`#/events`)**.

### Phase 2 — Diagnostics, One-Click Actions & Opt-In Demo/Faults Pane
- **Device Diagnostics (`#/devices/:id`)**: Sensors, Firmware inventory, device job history, power/state actions with safety-rail confirmation modals.
- **Library (`#/library`)**: Scripts list + One-Click Script Runner form (`POST /v1/agent/scripts/{id}/run`), Bundles, Blobs, and Guidance browser.
- **Opt-In Demo & Fault Injection (`#/demo`)**: `SHOAL_UI_DEMO_ENABLED=true` pane discovering `fault-injection`/`demo`-tagged Operator Scripts, seeding `fault-broken-fstab` in `shoal_seed`, and retiring `lab/demo-ui/shoal-demo-ui.py` & `playbooks/demo-ui.yml`.
- `SHOAL_UI_READONLY=true` enforcement across all views.

### Phase 3 — Polish
- Interactive SOL send bar (`POST .../console/send`) with quick special-key buttons (`Enter`, `Ctrl+C`, `Esc`, `F2`, `F12`) for `rescue` sessions.
- ANSI SGR color rendering in `console_viewer.js`.
- Light/dark theme toggle and keyboard shortcuts (`g f` Fleet, `g j` Jobs, `g l` Library, `g e` Events).

---

## 7. Verification Strategy

- **Go unit & HTTP tests:** `go test -count=1 ./internal/ui/... ./internal/api/...` covering static serving, `/ui/config.json`, CSP headers, `SHOAL_UI_ENABLED=false`, and verifying `/v1/*` remains protected by `APIToken` while `/` loads cleanly.
- **Cross-platform build hygiene:**
  ```bash
  go vet ./...
  go test -count=1 ./...
  CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build ./...
  ```
- **Lab bring-up (`lab/ansible/site.yml` & `lab/ansible/playbooks/rebuild-shoal.yml`):**
  - After `shoal-lab.service` starts/restarts in `shoal_seed`, assert `GET http://{{ lab_shoal_http_addr }}/` returns `200` (`text/html`) and `GET /ui/config.json` returns `200` with valid JSON so broken asset embeds or route regressions fail bring-up immediately.
  - Print the Shoal Web UI URL in the `site.yml` convergence summary alongside the existing `-L 8088` SSH tunnel tip.
- **Lab smoke-test validation (`lab/ansible/playbooks/smoke-test.yml`):**
  - **Embedded UI HTTP & security check:** Alongside the `healthz` check, verify `GET /` (`200`, `text/html`, `Content-Security-Policy` + `X-Content-Type-Options: nosniff`), `GET /ui/config.json` (`200`, valid JSON with `version`, `auth_required`, `readonly`), and core static ES module/CSS assets (`GET /ui/app.js`, `GET /ui/styles.css` return `200`).
  - **Post-E2E UI data contract check:** After the Layer 3 live KVM E2E job completes, assert the UI-backed diagnostic endpoints for that job (`GET /v1/agent/jobs/{id}`, `GET /v1/agent/jobs/{id}/trace`, `GET /v1/events/history?job_id={id}`) return non-empty, well-formed JSON.
  - **Interactive browser spot-check:** Open `http://127.0.0.1:8088/` over the SSH tunnel during an `inspect-hardware` or `/mcp`-driven job and confirm live SOL output, trace waterfall rendering, sensor/firmware views, and zero console/CSP errors.
