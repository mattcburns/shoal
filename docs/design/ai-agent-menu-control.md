# Design & Implementation Guide: AI Agent-Driven BIOS & RAID Menu Control

**Status:** In Progress (Phases 1–3 Implemented)  
**Related:** [ai-agent-menu-control.md](../napkins/ai-agent-menu-control.md), [deterministic-kernel-ai-removal.md](./deterministic-kernel-ai-removal.md), [vendor-behavior-as-data.md](./vendor-behavior-as-data.md), [access-control-rbac-audit.md](./access-control-rbac-audit.md), [mcp-interface.md](./mcp-interface.md), [testing-strategy-and-e2e.md](./testing-strategy-and-e2e.md), [app-observability.md](./app-observability.md), [scaling-and-sqlite-persistence.md](./scaling-and-sqlite-persistence.md)  
**Scope:** Promote the AI agent-driven BIOS Setup and RAID option-ROM menu control napkin into a deterministic, auditable, secret-safe kernel capability surface. External AI agents perform vision and menu reasoning over REST, CLI, and MCP; Shoal provides the 2D VT100 screen emulator, multi-dialect key injector, secret echo scrubber, Redfish surface capability inspector, vendor-profile menu metadata, and a session debug/replay trace interface.

---

## 1. Design Invariants Checklist

Every phase must uphold Shoal's hard invariants:

- **Single `CGO_ENABLED=0` cross-platform binary** across Linux, macOS, and Windows with **zero new Go third-party dependencies** (stdlib + existing `golang.org/x/crypto`, `golang.org/x/sys`, and pure-Go `modernc.org/sqlite`).
- **Deterministic kernel / external AI reasoning:** No local VLM, OCR, prompt templates, or menu decision engine inside `shoal`. The kernel captures frames, maintains a deterministic 2D VT100 screen grid, scrubs echoed secrets, injects keystrokes, enforces existing lease/RBAC capability gates, and records debug traces.
- **Full-surface parity** across HTTP JSON API (`/v1/*`), OpenAPI 3.1.0 (`openAPIOperations()` + committed `docs/openapi.json`), CLI (`internal/cli/` + `printUsage`), `shoal guide`, MCP (`POST /mcp` + `shoal mcp`), docs (`docs/api.md`, `docs/primitives-kernel.md`, `README.md`, `AGENTS.md`, `packaging/systemd/shoal.env.example`), and `scripts/repoaudit`.
- **Zero secrets at rest or in logs/traces:** BIOS/RAID/BMC passwords and other sensitive inputs are never written to SQLite, events, audit logs, `.sol.raw`, `SHOAL_SOL_DEBUG_DIR`, HTTP responses, or console debug traces. Secret keystrokes come strictly from RAM-only `secret=true` blobs and are scrubbed from incoming SOL bytes via a sliding-window scrubber plus `internal/common/redact`.
- **Consistent capability & hardware safety model:** Reuse Shoal's existing exclusive device leases, `flash_lock`, `maintenance_mode`, `hold_state=rescue`, RBAC roles/scopes, and per-job capability flags (`allow_disruptive`, `allow_destructive`). No separate in-kernel human approval workflow.
- **Switch flash-sparing compatibility:** Under `SHOAL_STORAGE_PROFILE=switch`, console trace records remain strictly in memory (or `$SHOAL_EPHEMERAL_DIR` when configured) with zero persistent flash writes.
- **No prose comments or `//nolint` in `.go` files:** Only `// SPDX-License-Identifier: AGPL-3.0-or-later` and standard Go compiler directives are permitted.
- **Windows CI hygiene:** No `:` or other Windows-illegal characters in test fixture names or paths; close file handles and cancel active jobs/SOL sessions before `httptest.Server.Close()` and `t.TempDir()` cleanup.
- **Test-first discipline:** Write both CI tests and KVM lab test scenarios at the start of every phase, implement the minimal code to pass them, and add hardening/regression tests before closing the phase.

---

## 2. Problem Statement & Locked Design Decisions

### 2.1 Why Redfish & In-Band CLIs Are Insufficient

Redfish `Bios` attributes are a vendor-filtered subset of firmware Setup; license-gated or hidden knobs (for example Supermicro `SFT-OOB-LIC`, older iDRAC/iLO firmware, whitebox AMI menus) frequently exist only on screen. Pre-OS RAID option ROMs (`Ctrl-R`, `Ctrl-A`, `Ctrl-I`, `F10`) often expose read-only storage inventory or empty `Actions` blocks before volumes exist, and in-band CLIs (`perccli`, `storcli`, `ssacli`) cannot run before `shoal-guestd` boots.

### 2.2 Gaps in the Current Codebase

Six concrete gaps prevent safe, reliable menu control today:

1. **Line-oriented SOL breaks 2D firmware TUIs:** `scanLinesWithIdleFlush` (`internal/observe/sol/transport.go`) splits on `\n` / 300ms idle flush and strips `\r`, while `StripANSI` (`internal/primitives/console_guest.go`) discards cursor positioning (`ESC[row;colH`), clears (`ESC[2J`), and reverse-video highlight attributes (`ESC[7m`). An agent cannot read an 80×25 screen or prove which menu item is selected.
2. **Incomplete key table & terminal dialects:** `namedConsoleKeys` lacks `DEL`, `INS`, `HOME`, `END`, `PGUP`, `PGDN`, `SHIFT_TAB`, `PLUS`, `MINUS`, and `CTRL_A`–`CTRL_Z` (`CTRL_R`, `CTRL_I`, `CTRL_H`), has no paced batching or settle wait, and hardcodes a single escape dialect despite firmware varying across `vt100`, `vt100+`, and `vt-utf8`/`xterm`.
3. **Secret echo leakage on SOL:** `ConsoleSend` accepts plaintext `text` and persists raw SOL bytes directly to `.sol.raw` and `SHOAL_SOL_DEBUG_DIR` with no secret-blob injection or echo scrubbing.
4. **No screen-state concurrency guard or graphical-only detection:** Agents cannot atomically verify that the screen has not drifted before pressing `ENTER`, nor distinguish a silent/graphical-only ROM from an active serial text menu.
5. **No structured-surface preflight:** Callers lack a single read-only check determining whether `Bios/Settings` or `Storage/.../Volumes` is actually writable versus missing, read-only, or license-blocked (`HTTP 403`).
6. **No vendor-profile menu metadata or menu debug/replay trace:** `profiles.Profile` (`internal/common/redfish/profiles/types.go`) has no `boot.one_time_bios_setup` override or declarative `firmware_menu` hints (entry keys, terminal mode, serial-vs-graphical capability), and there is no dedicated debug trace recording how a screen was accessed and what sequence of inputs/decisions occurred.

### 2.3 Locked Design Decisions

| Napkin Open Question / Design Choice | Locked Decision |
|---|---|
| **1. Destructive confirmation gate** | **No in-kernel approval gate.** Shoal already enforces RBAC (roles, device-label scopes, capability ceilings) and per-job capability flags (`allow_disruptive`, `allow_destructive`, `allow_sanitize`, `allow_credential_mutation`) uniformly across every destructive primitive (including disk wipes, sanitization, volume deletes, and firmware flashes). Menu control uses the exact same model: `console.send` requires `allow_disruptive`, and `console.send` with `destructive: true` requires `allow_destructive` (plus optional `expect_screen_hash` to prevent screen-drift keystrokes). Any human confirmation workflow stays outside Shoal in the calling agent or orchestrator. |
| **2. Serial TUI vs. graphical-only ROMs** | **Deterministic capability & activity reporting.** `console.screen` exposes `sol_connected`, `last_activity_age_s`, `non_empty`, `screen_hash`, `generation`, `cursor`, `highlighted`, and `screenshot_supported`, paired with `console.send`'s `changed` delta and vendor-profile `firmware_menu.*.supports_serial`. If SOL stays empty/unchanged while `console.screenshot` captures live graphical frames, the agent deterministically stops and hands off. (KVM keyboard injection remains out of scope for v1.) |
| **3. Structured-path-first guardrail** | **Capability inspector + configurable policy (`SHOAL_MENU_FALLBACK_POLICY`).** Never blindly refuse whenever `/Bios` or `/Storage` exists because many BMCs expose read-only or license-blocked subsets. `redfish.capabilities` reports exact writability, and `SHOAL_MENU_FALLBACK_POLICY` supports `advisory` (default), `require_reason`, and `strict_redfish_first`. |
| **4. Lab & CI fixtures without real RAID hardware** | **Two-tier deterministic fixtures:** (a) pure-Go interactive VT100 BIOS + MegaRAID Option-ROM simulator (including password echo and graphical-only PNG mode) for Tier 0/1 CI tests; (b) live KVM lab playbook `lab/ansible/playbooks/menu-control-test.yml` exercising real **OVMF EDK2 UEFI Setup over COM1 `tcp_sol`** on `shoal-uefi-1` plus a minimal interactive VT100 RAID-menu fixture ISO booted on KVM. |
| **5. Menu debug & replay recording** | **First-class `console.trace` interface** (`GET /v1/jobs/{id}/console/trace`, `shoal console trace`, MCP `console(action="trace")` + resource `shoal://jobs/{id}/console/trace`) recording every screen access, probe, keystroke batch, before/after `screen_hash`, highlight delta, fallback decision, and outcome with secret scrubbing and bounded retention (`SHOAL_CONSOLE_TRACE_MAX_STEPS=256`). |

---

## 3. Detailed Architecture & Component Specifications

### 3.1 Raw SOL Byte Tap & Pure-Go VT100/ANSI Screen Emulator (`internal/observe/sol/screen.go`)

#### Raw Byte Tap (Non-Breaking)
Add an optional `RawObserver` hook (`SetRawObserver(func([]byte))`) on `TCPTransport`, `RedfishTransport`, and `ReaderTransport` inside `activityReader` (`internal/observe/sol/transport.go`, `tcp_transport.go`, `redfish_transport.go`). Raw bytes flow into the session's `Scrubber` and `Screen` **before** `scanLinesWithIdleFlush` splits lines or strips `\r`, preserving `shoal-guestd` marker framing untouched.

#### Emulator Behavior
- **Grid dimensions:** Default `80×25`, configurable per vendor profile or request query parameter, clamped to `40×12`..`160×60`. Fixed-size cell slice per session (~32 KiB RAM at `80×25`).
- **Supported characters & sequences:**
  - Printable UTF-8 runes, including CP437/Unicode box-drawing glyphs used by OVMF, AMI, Dell, and Supermicro TUIs.
  - Control bytes: `\r`, `\n`, `\b`, `\t`, `\x07`.
  - CSI sequences: `CUU` (`A`), `CUD` (`B`), `CUF` (`C`), `CUB` (`D`), `CUP`/`HVP` (`H`/`f`), `ED` (`J`: full screen / to end / from start), `EL` (`K`: full line / to end / from start), `SGR` (`m`: reset, bold `1`, reverse/standout `7`/`27`, standard/bright fg/bg colors `30–37`/`40–47`/`90–97`/`100–107`), `DECSTBM` scroll regions (`r`), `DECTCEM` cursor visibility, save/restore cursor (`s`/`u` and `ESC 7`/`ESC 8`).
- **Highlight extraction:** Contiguous spans rendered with reverse video (`SGR 7`) or contrasting background attribute are emitted in `highlighted`, giving the agent deterministic proof of the active menu selection without guessing from plain text.
- **Deterministic hash:** `screen_hash` is the lowercase hex SHA-256 of the normalized grid dimensions, trimmed row contents, and highlight span mask (excluding volatile clock-only fields only if explicitly masked in a future profile option; raw grid hash in v1). `generation` increments monotonically on every visible cell/attribute mutation.

#### Go Types (`internal/primitives/console_guest.go`)

```go
type ScreenCursor struct {
	Row int `json:"row"`
	Col int `json:"col"`
}

type HighlightedRegion struct {
	Row      int    `json:"row"`
	ColStart int    `json:"col_start"`
	ColEnd   int    `json:"col_end"`
	Text     string `json:"text"`
	Attr     string `json:"attr"`
}

type ConsoleScreenResult struct {
	Cols                int                 `json:"cols"`
	Rows                int                 `json:"rows"`
	Cursor              ScreenCursor        `json:"cursor"`
	Generation          uint64              `json:"generation"`
	ScreenHash          string              `json:"screen_hash"`
	Lines               []string            `json:"lines"`
	Text                string              `json:"text"`
	Highlighted         []HighlightedRegion `json:"highlighted,omitempty"`
	NonEmpty            bool                `json:"non_empty"`
	SOLConnected        bool                `json:"sol_connected"`
	LastActivityAgeS    float64             `json:"last_activity_age_s,omitempty"`
	ScreenshotSupported bool                `json:"screenshot_supported"`
	TerminalMode        string              `json:"terminal_mode"`
	LatestSeq           uint64              `json:"latest_seq"`
}
```

---

### 3.2 Key Dialect Table, Paced Key Sequences & Secret-Safe Console I/O

#### Key Table & Terminal Dialects (`internal/observe/sol/keys.go`)
Support case-insensitive named keys across all firmware menus:
- **Navigation & editing:** `ENTER`/`RETURN`, `ESC`/`ESCAPE`, `TAB`, `SHIFT_TAB`, `SPACE`, `BACKSPACE`, `DEL`/`DELETE`, `INS`/`INSERT`, `HOME`, `END`, `PGUP`/`PAGE_UP`, `PGDN`/`PAGE_DOWN`, `UP`, `DOWN`, `LEFT`, `RIGHT`, `PLUS`, `MINUS`.
- **Function keys:** `F1`–`F12`.
- **Control chords:** `CTRL_A`–`CTRL_Z` (including `CTRL_R` for PERC/MegaRAID, `CTRL_I` for Intel VROC, `CTRL_H` for legacy menus, `CTRL_C`, `CTRL_D`), and `CTRL_ALT_DEL`.
- **Terminal modes (`terminal_mode`):**
  - `vt100` (default): standard SS3 `ESC O P..S` for `F1`–`F4`, CSI `15~`..`24~` for `F5`–`F12`.
  - `vt100+`: Dell/AMI serial redirection `ESC 1`..`ESC 0` for `F1`–`F10`, `ESC !` for `F11`, `ESC @` for `F12`.
  - `vt-utf8` / `xterm`: xterm-compatible sequences (`ESC[1;2Z` / `ESC[Z` for `SHIFT_TAB`, `ESC[H`/`ESC[F` for `HOME`/`END`, `ESC[3~` for `DEL`).
- **Vendor-profile overrides:** Optional `firmware_menu.key_overrides` (`map[string]string`, hex-encoded byte sequences) take highest precedence after validating hex length (`1..32` bytes).

#### Request & Response Structs (`internal/primitives/console_guest.go`)

```go
type ConsoleSendRequest struct {
	Text             string   `json:"text,omitempty"`
	Key              string   `json:"key,omitempty"`
	Keys             []string `json:"keys,omitempty"`
	DelayMS          int      `json:"delay_ms,omitempty"`
	TerminalMode     string   `json:"terminal_mode,omitempty"`
	SecretBlobID     string   `json:"secret_blob_id,omitempty"`
	AppendEnter      bool     `json:"append_enter,omitempty"`
	ExpectScreenHash string   `json:"expect_screen_hash,omitempty"`
	WaitSettleMS     int      `json:"wait_settle_ms,omitempty"`
	Destructive      bool     `json:"destructive,omitempty"`
	FallbackReason   string   `json:"fallback_reason,omitempty"`
	ForceMenu        bool     `json:"force_menu,omitempty"`
	SerialTarget     string   `json:"serial_target,omitempty"`
}

type ConsoleSendResult struct {
	BytesWritten     int                  `json:"bytes_written"`
	KeysSent         []string             `json:"keys_sent,omitempty"`
	TerminalMode     string               `json:"terminal_mode,omitempty"`
	BeforeScreenHash string               `json:"before_screen_hash,omitempty"`
	AfterScreenHash  string               `json:"after_screen_hash,omitempty"`
	Changed          bool                 `json:"changed,omitempty"`
	Screen           *ConsoleScreenResult `json:"screen,omitempty"`
	LatestSeq        uint64               `json:"latest_seq"`
}
```

Validation and runtime invariants:
- `text`, `key`, `keys`, and `secret_blob_id` are mutually exclusive (except `append_enter` with `secret_blob_id`).
- `keys` is capped at `32` keys per call; `delay_ms` defaults to `100` and is clamped to `0..2000`.
- `secret_blob_id` must resolve to an in-RAM `secret=true` blob owned by the same `job_id` (or unassigned ephemeral secret blob). Rejected with `ErrValidation` if stored on disk.
- `expect_screen_hash`: checked atomically against the live `sol.Screen` hash before writing any byte. On mismatch, returns exported sentinel **`ErrScreenChanged`** (mapped in `internal/api/errors.go` to HTTP `409 Conflict`, code `"screen_changed"`, with current `screen_hash` in `ErrorEnvelope.Details`).
- `wait_settle_ms`: clamped to `0..10000`; waits until the screen stops changing for a short quiet window (or timeout expires) and returns the fresh `Screen` snapshot plus `Changed`.
- `destructive: true`: requires `j.AllowDestructive == true` (otherwise returns `ErrPolicyBlocked`, HTTP `403`), matching the same lease-capability model used by `guest.stream-image`, destructive `guest.exec`, and Redfish volume deletion.

#### Sliding-Window Secret Echo Scrubber (`internal/observe/sol/scrub.go`)
- When `secret_blob_id` is sent, its raw bytes (minimum length `4`; shorter secrets are rejected with `ErrValidation`, preventing false-positive scrubbing of normal output) are registered in the session's in-memory `Scrubber`.
- All incoming SOL bytes pass through the `Scrubber` **before** reaching:
  1. `SHOAL_SOL_DEBUG_DIR` tee file,
  2. `<job_id>.sol.raw`,
  3. `cleanBytes` / `lines` ring,
  4. `sol.Screen` cell buffer, and
  5. `console.trace` snapshots.
- Exact byte matches spanning read chunk boundaries are replaced with `[REDACTED]`.
- Registered secrets are zeroed and cleared on `jobSOLSession.close()`.
- Events, audit logs, and trace entries record only `{"secret_blob_id": "...", "bytes": N}` — never the secret text.

#### Ephemeral Screenshots
Add optional `ephemeral: bool` on `POST /v1/jobs/{id}/console/screenshot` (CLI `-ephemeral`, MCP `ephemeral`). When `true`, Shoal returns the captured frame inline (`image_base64` / MCP `image` block) without persisting the image to `blobstore` (useful when capturing sensitive BIOS password or TPM recovery screens).

---

### 3.3 Redfish Surface Capability Inspector & Fallback Policy (`internal/primitives/redfish.go`)

Read-only primitive: `GET /v1/jobs/{id}/redfish/capabilities[?bios_attributes=attr1,attr2]` (`redfish.capabilities`).

Probes the leased BMC with zero mutations using `RawClient` + the matched vendor profile:

```go
type BIOSAttributeSurface struct {
	Present      bool `json:"present"`
	CurrentValue any  `json:"current_value,omitempty"`
	Writable     bool `json:"writable"`
}

type BIOSSurfaceStatus struct {
	Present             bool                            `json:"present"`
	URI                 string                          `json:"uri,omitempty"`
	SettingsURI         string                          `json:"settings_uri,omitempty"`
	Writable            bool                            `json:"writable"`
	LicenseBlocked      bool                            `json:"license_blocked,omitempty"`
	Notes               string                          `json:"notes,omitempty"`
	RequestedAttributes map[string]BIOSAttributeSurface `json:"requested_attributes,omitempty"`
}

type StorageControllerSurface struct {
	ID               string   `json:"id"`
	Name             string   `json:"name,omitempty"`
	VolumesURI       string   `json:"volumes_uri,omitempty"`
	CanCreateVolume  bool     `json:"can_create_volume"`
	CanDeleteVolume  bool     `json:"can_delete_volume"`
	SupportedActions []string `json:"supported_actions,omitempty"`
}

type StorageSurfaceStatus struct {
	Present     bool                       `json:"present"`
	Controllers []StorageControllerSurface `json:"controllers,omitempty"`
}

type BootSurfaceStatus struct {
	BIOSSetupSupported bool     `json:"bios_setup_supported"`
	AllowedTargets     []string `json:"allowed_targets,omitempty"`
}

type ConsoleSurfaceStatus struct {
	VendorProfileID     string                      `json:"vendor_profile_id"`
	SOLOrder            []string                    `json:"sol_order,omitempty"`
	ScreenshotSupported bool                        `json:"screenshot_supported"`
	FirmwareMenu        profiles.FirmwareMenuConfig `json:"firmware_menu,omitzero"`
}

type RedfishCapabilitiesResult struct {
	SystemID  string               `json:"system_id"`
	BIOS      BIOSSurfaceStatus    `json:"bios"`
	Storage   StorageSurfaceStatus `json:"storage"`
	Boot      BootSurfaceStatus    `json:"boot"`
	Console   ConsoleSurfaceStatus `json:"console"`
	LatestSeq uint64               `json:"latest_seq"`
}
```

#### Fallback Policy (`SHOAL_MENU_FALLBACK_POLICY`)
- **`advisory`** *(default)*: Records Redfish surface availability in `console.trace` and events; never blocks menu control.
- **`require_reason`**: Requires a non-empty `fallback_reason` on `console.send` (when used after a `bios-setup` boot or against a host whose `redfish.capabilities` reported writable surfaces); logs `fallback_reason` in the audit trail and `console.trace`.
- **`strict_redfish_first`**: Rejects menu entry/control (`ErrPolicyBlocked`, HTTP `403`) when caller-declared `target_bios_attributes` are writable via Redfish `Bios/Settings`, unless `force_menu: true` is explicitly passed alongside `fallback_reason` (audited).

---

### 3.4 Declarative Vendor Profile Menu Extensions (`vendor_profile.v1.json`)

Backward-compatible optional fields (stays `schema_version: 1`) added to `internal/common/redfish/profiles/types.go`, `validate.go`, and `prompts/schemas/vendor_profile.v1.json`:

- `boot.one_time_bios_setup []BootAction` — allows OEM-specific overrides for `redfish.boot-override -target bios-setup` (fallback: standard `PATCH BootSourceOverrideEnabled=Once, BootSourceOverrideTarget=BiosSetup`).
- `firmware_menu`:

```go
type FirmwareMenuConfig struct {
	TerminalMode string              `json:"terminal_mode,omitempty"`
	ScreenCols   int                 `json:"screen_cols,omitempty"`
	ScreenRows   int                 `json:"screen_rows,omitempty"`
	BIOSSetup    BIOSSetupMenuConfig `json:"bios_setup,omitzero"`
	RAIDMenus    []RAIDMenuConfig    `json:"raid_menus,omitempty"`
	KeyOverrides map[string]string   `json:"key_overrides,omitempty"`
}

type BIOSSetupMenuConfig struct {
	RedfishBootOverride bool     `json:"redfish_boot_override,omitempty"`
	EntryKeys           []string `json:"entry_keys,omitempty"`
	PostPromptPatterns  []string `json:"post_prompt_patterns,omitempty"`
	ReadyPatterns       []string `json:"ready_patterns,omitempty"`
	SaveExitKeys        []string `json:"save_exit_keys,omitempty"`
	SupportsSerial      bool     `json:"supports_serial"`
}

type RAIDMenuConfig struct {
	ID                 string   `json:"id"`
	Name               string   `json:"name"`
	EntryKeys          []string `json:"entry_keys,omitempty"`
	PostPromptPatterns []string `json:"post_prompt_patterns,omitempty"`
	SupportsSerial     bool     `json:"supports_serial"`
}
```

Example snippet for `dell-idrac.json`:

```json
"firmware_menu": {
  "terminal_mode": "vt100+",
  "screen_cols": 80,
  "screen_rows": 25,
  "bios_setup": {
    "redfish_boot_override": true,
    "entry_keys": ["F2"],
    "post_prompt_patterns": ["F2\\s*=\\s*System Setup"],
    "ready_patterns": ["System Setup Main Menu", "System BIOS"],
    "save_exit_keys": ["ESC"],
    "supports_serial": true
  },
  "raid_menus": [
    {
      "id": "perc-ctrl-r",
      "name": "PERC Configuration Utility",
      "entry_keys": ["CTRL_R"],
      "post_prompt_patterns": ["Press <Ctrl><R> to Run Configuration Utility"],
      "supports_serial": true
    },
    {
      "id": "lifecycle-controller",
      "name": "Dell Lifecycle Controller",
      "entry_keys": ["F10"],
      "post_prompt_patterns": ["F10\\s*=\\s*Lifecycle Controller"],
      "supports_serial": false
    }
  ]
}
```

Built-in profile defaults:

| Profile | `terminal_mode` | `bios_setup.entry_keys` | Notable `raid_menus` |
|---|---|---|---|
| `dell-idrac.json` | `vt100+` | `["F2"]` | `perc-ctrl-r` (`CTRL_R`, serial), `lifecycle-controller` (`F10`, graphical-only) |
| `supermicro.json` | `vt100` | `["DEL"]` | `generic-hba-ctrl-r` (`CTRL_R`, serial), `intel-vroc` (`CTRL_I`, serial) |
| `hpe-ilo.json` | `vt100+` | `["F9"]` | `intelligent-provisioning` (`F10`, graphical-only) |
| `openbmc.json` | `vt100` | `["DEL", "F2"]` | — |
| `generic-redfish.json` | `vt100` | `["DEL", "F2"]` | — |

---

### 3.5 Menu Session Debug & Replay Recording Interface (`internal/primitives/console_trace.go`)

Operators and developers debugging a failed BIOS or RAID menu session need an exact, secret-free record of **how the screen was accessed** (serial TUI vs. graphical screenshot vs. Redfish capability probe) and **every option, keystroke, highlight change, and fallback decision taken**.

#### Database Schema (`internal/common/sqlite/schema.go` — Migration v5)

```sql
CREATE TABLE job_console_traces (
    job_id TEXT NOT NULL,
    step_seq INTEGER NOT NULL,
    ts TEXT NOT NULL,
    data_json TEXT NOT NULL,
    PRIMARY KEY (job_id, step_seq)
);
CREATE INDEX job_console_traces_ts ON job_console_traces(ts);
```

*(On `SHOAL_STORAGE_PROFILE=switch`, `job_console_traces` is never written to persistent flash; traces stay strictly in RAM or `$SHOAL_EPHEMERAL_DIR`.)*

#### Surfaces
- **HTTP:** `GET /v1/jobs/{id}/console/trace?format=json|markdown&include_screens=true|false&after_step=N&limit=N` (requires `job:read` + `AuthorizeJob`).
- **CLI:** `shoal console trace -job <id> [-format json|markdown] [-include-screens] [-after-step N] [-limit N] [-out <path>] [-json]`
- **MCP:** `console` tool with `action="trace"` (`format`, `include_screens`, `after_step`, `limit`) and on-demand MCP resource `shoal://jobs/{id}/console/trace`.

#### Go Types (`internal/primitives/console_trace.go`)

```go
type ConsoleTraceInput struct {
	Keys         []string `json:"keys,omitempty"`
	TextPreview  string   `json:"text_preview,omitempty"`
	SecretBlobID string   `json:"secret_blob_id,omitempty"`
	SecretBytes  int      `json:"secret_bytes,omitempty"`
	AppendEnter  bool     `json:"append_enter,omitempty"`
	DelayMS      int      `json:"delay_ms,omitempty"`
	Pattern      string   `json:"pattern,omitempty"`
	Target       string   `json:"target,omitempty"`
	Destructive  bool     `json:"destructive,omitempty"`
	Fallback     string   `json:"fallback_reason,omitempty"`
}

type ConsoleTraceDecision struct {
	FallbackPolicy string `json:"fallback_policy,omitempty"`
	RedfishStatus  string `json:"redfish_status,omitempty"`
	Reason         string `json:"reason,omitempty"`
}

type ConsoleTraceStep struct {
	StepSeq             uint64                `json:"step_seq"`
	TS                  time.Time             `json:"ts"`
	EventSeq            uint64                `json:"event_seq,omitempty"`
	Op                  string                `json:"op"`
	Transport           string                `json:"transport,omitempty"`
	AccessMode          string                `json:"access_mode"`
	TerminalMode        string                `json:"terminal_mode,omitempty"`
	Input               *ConsoleTraceInput    `json:"input,omitempty"`
	BeforeScreenHash    string                `json:"before_screen_hash,omitempty"`
	AfterScreenHash     string                `json:"after_screen_hash,omitempty"`
	Changed             bool                  `json:"changed,omitempty"`
	BeforeHighlight     []string              `json:"before_highlight,omitempty"`
	AfterHighlight      []string              `json:"after_highlight,omitempty"`
	Cursor              *ScreenCursor         `json:"cursor,omitempty"`
	ScreenshotBlobID    string                `json:"screenshot_blob_id,omitempty"`
	EphemeralScreenshot bool                  `json:"ephemeral_screenshot,omitempty"`
	BeforeScreenText    string                `json:"before_screen_text,omitempty"`
	AfterScreenText     string                `json:"after_screen_text,omitempty"`
	Decision            *ConsoleTraceDecision `json:"decision,omitempty"`
	Outcome             string                `json:"outcome"`
	ErrorCode           string                `json:"error_code,omitempty"`
	DurationMS          int64                 `json:"duration_ms"`
}

type ConsoleTraceDocument struct {
	JobID          string             `json:"job_id"`
	DeviceID       string             `json:"device_id"`
	VendorProfile  string             `json:"vendor_profile,omitempty"`
	Truncated      bool               `json:"truncated,omitempty"`
	DroppedSteps   uint64             `json:"dropped_steps,omitempty"`
	MaxSteps       int                `json:"max_steps"`
	TotalSteps     uint64             `json:"total_steps"`
	Steps          []ConsoleTraceStep `json:"steps"`
	LatestEventSeq uint64             `json:"latest_event_seq"`
}
```

Enumerated field values:
- `op`: `screen` | `screenshot` | `send` | `expect` | `capabilities` | `boot_override`
- `access_mode`: `serial_tui` | `screenshot_only` | `redfish_probe`
- `outcome`: `ok` | `error` | `blocked` | `screen_changed` | `stalled` | `timed_out`

#### Retention, Storage & Secret Safety
- **Bounded ring:** `SHOAL_CONSOLE_TRACE_MAX_STEPS` (default `256`). Oldest steps drop first with `truncated: true` and `dropped_steps` incremented so long-running jobs never grow memory unbounded.
- **Storage profile awareness:** Persisted as scrubbed JSON rows in `job_console_traces` (`shoal.db`) under `SHOAL_STORAGE_PROFILE=standard`. Kept strictly in RAM (or `$SHOAL_EPHEMERAL_DIR` if explicitly configured) under `SHOAL_STORAGE_PROFILE=switch` (zero flash writes).
- **Zero-secret guarantee:** `BeforeScreenText`/`AfterScreenText` come exclusively from the scrubbed `sol.Screen`; `TextPreview` passes through `redact.Text`; secret-blob sends record only `secret_blob_id` and `secret_bytes`.
- **Markdown rendering (`format=markdown`):** Produces a concise, operator-readable timeline suitable for PRs, incident tickets, or audit attachments:

```markdown
# Console Menu Trace — agjob_01a2b3c4 (shoal-uefi-1)
- **Vendor Profile:** `dell-idrac` · **Steps:** 6 (truncated: false)

| # | Op | Access | Mode | Input | Hash (before -> after) | Highlight | Outcome | ms |
|---|---|---|---|---|---|---|---|---|
| 1 | capabilities | redfish_probe | - | bios_attributes=SriovGlobalEnable | - | - | ok (license_blocked) | 184 |
| 2 | boot_override | redfish_probe | - | target=bios-setup | - | - | ok | 92 |
| 3 | screen | serial_tui | vt100+ | - | `a1b2` | `System BIOS` | ok | 4 |
| 4 | send | serial_tui | vt100+ | keys=[DOWN,ENTER] | `a1b2 -> c3d4` (changed) | `Boot Settings` | ok | 340 |
| 5 | send | serial_tui | vt100+ | secret_blob_id=blob_s1 (12B) | `c3d4 -> e5f6` (changed) | `Enter Password` | ok | 180 |
| 6 | send | serial_tui | vt100+ | keys=[ENTER] destructive=true | `e5f6 -> 789a` (changed) | `Main Menu` | ok | 210 |
```

- **Replay-to-regression workflow:** Exporting `shoal console trace -job <id> -include-screens -format json -out fixture.json` captures an exact, secret-free sequence of screen states, highlights, and key inputs that can be dropped directly into `internal/observe/sol/menufixture_test.go` as a deterministic regression test.

---

## 4. Full-Surface Parity & Configuration Matrix

### 4.1 Surface Parity

| Surface | Additions / Updates |
|---|---|
| **HTTP API (`internal/api/`)** | `GET /v1/jobs/{id}/console/screen`; `GET /v1/jobs/{id}/console/trace`; extend `POST /v1/jobs/{id}/console/send` (`keys`, `delay_ms`, `terminal_mode`, `secret_blob_id`, `append_enter`, `expect_screen_hash`, `wait_settle_ms`, `destructive`, `fallback_reason`, `force_menu`); extend `POST /v1/jobs/{id}/console/screenshot` (`ephemeral`); `GET /v1/jobs/{id}/redfish/capabilities`. Register all in `openAPIOperations()` and regenerate `docs/openapi.json`. |
| **CLI (`internal/cli/`)** | `shoal console screen -job <id> [-cols 80] [-rows 25] [-json]`; `shoal console trace -job <id> [-format json\|markdown] [-include-screens] [-after-step N] [-limit N] [-out <path>] [-json]`; extend `shoal console send` (`-keys`, `-delay-ms`, `-terminal-mode`, `-secret-blob`, `-append-enter`, `-expect-screen-hash`, `-wait-settle-ms`, `-destructive`, `-fallback-reason`, `-force-menu`); extend `shoal console screenshot` (`-ephemeral`); `shoal redfish capabilities -job <id> [-bios-attributes <csv>] [-json]`. Update `printUsage` in `internal/cli/cli.go`. |
| **MCP (`internal/api/mcp_tools.go`)** | Extend **`console`** (`action=screen\|trace` plus new `send`/`screenshot` args); extend **`redfish_request`** (`action=capabilities`, `bios_attributes`) — keeps catalog at 23 tools; add on-demand MCP resource **`shoal://jobs/{id}/console/trace`**. |
| **RBAC (`internal/common/auth/`)** | **Zero new permissions or capabilities.** Reuses existing `job:read` (`console/screen`, `console/trace`, `redfish/capabilities`), `job:manage` (`console/send`, `console/screenshot`), `allow_disruptive` (`console.send`), and `allow_destructive` (`console.send` with `destructive: true`). |
| **Error Codes (`internal/api/errors.go`)** | Export `primitives.ErrScreenChanged` mapped to HTTP `409 Conflict` (`code: "screen_changed"`). |
| **Guide & Docs** | Update `internal/primitives/guide.go` (workflow, safety rules, 2 new `SHOAL_*` env vars), `docs/openapi.json`, `docs/api.md`, `docs/primitives-kernel.md`, `README.md`, `AGENTS.md`, `docs/napkins/README.md`, and `packaging/systemd/shoal.env.example`. |

### 4.2 New `SHOAL_*` Environment Variables

| Variable | Default | Purpose |
|---|---|---|
| `SHOAL_MENU_FALLBACK_POLICY` | `advisory` | Menu fallback policy relative to Redfish writability: `advisory`, `require_reason`, or `strict_redfish_first`. |
| `SHOAL_CONSOLE_TRACE_MAX_STEPS` | `256` | Maximum bounded step entries retained per job in the menu session debug trace (`console.trace`). |

---

## 5. End-to-End Agent Workflow Walkthrough

1. **Lease job:** `job_manage(action="start", device_id="srv-01", intent="Enable SR-IOV & configure RAID-1", allow_disruptive=true, allow_destructive=true)`
2. **Probe Redfish first:** `redfish_request(action="capabilities", job_id=..., bios_attributes=["SriovGlobalEnable"])` → confirms BIOS is license-blocked (`403`) and RAID controller exposes zero volume actions; records step 1 (`redfish_probe`) in `console.trace`.
3. **Enter BIOS Setup / POST:** `redfish_boot_override(job_id=..., target="bios-setup")` followed by `redfish_power(job_id=..., reset_type="ForceRestart")`.
4. **Observe screen:** `console(action="screen", job_id=...)` returns the 80×25 grid, `screen_hash`, and `highlighted` row (`"System BIOS"`). If `non_empty=false`, fall back to `console(action="screenshot", job_id=...)` to inspect whether the host is displaying a graphical-only menu and stop/hand off if unsupported over serial.
5. **Navigate safely:** `console(action="send", job_id=..., keys=["DOWN","ENTER"], delay_ms=100, expect_screen_hash="<hash>", wait_settle_ms=400)`. Returns `changed=true` and the fresh screen.
6. **Enter password without leakage:** Store password in a RAM-only secret blob (`blob_stage(action="put", secret=true, ...)`) and send via `console(action="send", job_id=..., secret_blob_id=..., append_enter=true)`. Echo scrubber masks any echoed bytes across `.sol.raw`, `cleanBytes`, `lines`, `screen`, and `trace`.
7. **External confirmation (optional in caller UX):** If the calling agent/orchestrator wants human confirmation before confirming a destructive menu item (for example `"Delete Virtual Disk"`), it requests it in its own UI/workflow using the captured `screen` / `screenshot`.
8. **Execute destructive keystroke:** `console(action="send", job_id=..., keys=["ENTER"], destructive=true, expect_screen_hash="<hash>", wait_settle_ms=400)`. Kernel enforces `allow_destructive=true` and verifies the live `screen_hash` matches before injecting `ENTER`.
9. **Verify, debug & close:** Inspect `console(action="trace", job_id=..., format="markdown")` for audit/debug evidence; reboot and verify via `/v1/devices/{id}/inventory/bios|storage` and a fresh screenshot; run `verify(kind="bmc_hygiene")`; call `job_manage(action="complete")`.

---

## 6. Phased Test-First Implementation Plan

Every phase follows a strict three-stage discipline: **Stage A (write CI + lab tests first)** → **Stage B (implement)** → **Stage C (add hardening & regression tests)**.

### Phase 1 — Raw SOL Byte Tap, VT100 Screen Emulator, Key Dialect Table, Secret Scrubber & Debug Trace Core
- **Stage A — Phase-Start Tests First (CI + Lab):**
  - Create `internal/observe/sol/menufixture_test.go`: pure-Go interactive VT100 BIOS Setup + MegaRAID Option-ROM simulator (80×25 ANSI cursor addressing, reverse-video focus bar, password echo field, destructive `Confirm Delete [Y/N]` prompt, and graphical-only PNG mode).
  - Create `internal/observe/sol/screen_test.go`, `keys_test.go`, `scrub_test.go` covering CSI redraws, highlight spans, `vt100`/`vt100+`/`xterm` F-keys, hex overrides, and chunk-boundary secret redaction.
  - Create `internal/primitives/console_menu_test.go` covering `ConsoleScreen`, `ConsoleSend` (`keys`, `delay_ms`, `secret_blob_id`, `expect_screen_hash` → `ErrScreenChanged`, `wait_settle_ms`, `destructive: true` gated by `allow_destructive`), `ephemeral` screenshots, and `ConsoleTrace` ring bounds + SQLite persistence + secret-free recording.
  - Stub initial `lab/ansible/playbooks/menu-control-test.yml` asserting `console.screen` and `console.trace` against `shoal-uefi-1` OVMF Setup.
- **Stage B — Implementation:**
  - Create `internal/observe/sol/screen.go`, `internal/observe/sol/keys.go`, `internal/observe/sol/scrub.go`.
  - Edit `internal/observe/sol/transport.go`, `tcp_transport.go`, `redfish_transport.go` to add `SetRawObserver`.
  - Edit `internal/common/sqlite/schema.go` (migration v5: `job_console_traces`).
  - Create `internal/primitives/console_trace.go` (in-memory bounded ring + SQLite/ephemeral hooks + JSON/Markdown formatter).
  - Edit `internal/primitives/console_guest.go` and `internal/primitives/types.go` (`ErrScreenChanged`).
- **Stage C — Hardening & Regression Tests:**
  - Race tests (`-race`) for concurrent `Read`/`Screen`/`Send`/`Trace` and session close.
  - Verify zero secret bytes appear in `.sol.raw`, `SHOAL_SOL_DEBUG_DIR`, `cleanBytes`, `lines`, `ConsoleScreen`, events, SQLite `job_console_traces`, or `ConsoleTraceDocument`.
  - Verify `SHOAL_STORAGE_PROFILE=switch` keeps `job_console_traces` strictly off persistent flash.
  - Verify `shoal-guestd` marker framing is unaffected by the raw byte tap.
  - Verify Windows CI hygiene (no `:` in fixtures, close handles/cancel jobs before `t.TempDir()` cleanup).

### Phase 2 — Vendor Profile Menu Hints & `redfish.capabilities` Inspector
- **Stage A — Phase-Start Tests First (CI + Lab):**
  - Extend `internal/common/redfish/profiles/profiles_test.go` validating `boot.one_time_bios_setup` and `firmware_menu` (including invalid hex `key_overrides` and out-of-range dimensions).
  - Add contract mock tests in `internal/primitives/redfish_capabilities_test.go` covering writable `Bios/Settings`, read-only `Bios`, Supermicro `403` license-blocked responses, storage controllers with empty `Actions`, `one_time_bios_setup` override, and all three `SHOAL_MENU_FALLBACK_POLICY` modes (`advisory`, `require_reason`, `strict_redfish_first`).
  - Add `redfish.capabilities` assertions to `lab/ansible/playbooks/menu-control-test.yml` and `smoke-test.yml`.
- **Stage B — Implementation:**
  - Edit `prompts/schemas/vendor_profile.v1.json`, `internal/common/redfish/profiles/types.go`, `validate.go`, and all 5 builtin JSON files (`dell-idrac.json`, `supermicro.json`, `hpe-ilo.json`, `openbmc.json`, `generic-redfish.json`).
  - Edit `internal/common/redfish/client.go` (support `one_time_bios_setup` profile action) and `internal/primitives/redfish.go` (`Kernel.RedfishCapabilities` + fallback policy check + `console.trace` probe recording).
  - Edit `internal/common/config/config.go` (`SHOAL_MENU_FALLBACK_POLICY`, `SHOAL_CONSOLE_TRACE_MAX_STEPS`).
- **Stage C — Hardening & Regression Tests:**
  - Ensure `redfish.capabilities` performs zero mutating HTTP requests (`GET`/`HEAD`/`OPTIONS` only).
  - Ensure `strict_redfish_first` allows `force_menu: true` only with audited `fallback_reason` and records the decision in `console.trace`.
  - Verify Layer 2 `$SHOAL_VENDORS_DIR` override cleanly replaces `firmware_menu` fields without affecting unrelated profile sections.

### Phase 3 — Full-Surface Parity (API, OpenAPI, CLI, MCP, `shoal guide`, Docs & `repoaudit`)
- **Stage A — Phase-Start Tests First (CI):**
  - Extend HTTP API tests (`internal/api/menu_control_api_test.go`), CLI tests (`internal/cli/`), and MCP tests (`internal/api/mcp_test.go`) covering every new route, flag, `console` `screen`/`trace`/`send`/`screenshot` arg, `redfish_request` `capabilities` action, `shoal://jobs/{id}/console/trace` resource, existing RBAC scope/capability enforcement (`allow_disruptive` / `allow_destructive`), and `ErrorEnvelope` mapping for `ErrScreenChanged` (HTTP `409`).
- **Stage B — Implementation:**
  - Edit `internal/api/errors.go`, `internal/api/primitives.go`, `internal/api/server.go`, `internal/api/auth.go`, `internal/api/openapi_spec.go`, `internal/api/mcp_tools.go`, and `internal/api/mcp.go` (resource `shoal://jobs/{id}/console/trace`).
  - Edit `internal/cli/primitives_cmd.go` and `internal/cli/cli.go` (`printUsage`).
  - Edit `internal/primitives/guide.go`.
  - Regenerate `docs/openapi.json`; update `docs/api.md`, `docs/primitives-kernel.md`, `README.md`, `AGENTS.md`, `docs/napkins/README.md`, and `packaging/systemd/shoal.env.example`.
- **Stage C — Hardening & Regression Tests:**
  - Replay-fixture regression test verifying a `shoal console trace -include-screens -format json` artifact reloads cleanly into Go tests.
  - Verify `go run ./scripts/repoaudit` passes all parity, CRUD, SPDX, crypto, dependency, Windows-filename, and no-comment gates.

### Phase 4 — Live KVM Lab Verification & Regression Suite
- **Scenario A — Real OVMF EDK2 UEFI Setup (`shoal-uefi-1`):**
  1. `job start -allow-disruptive` → `redfish capabilities` → `redfish boot-override -target bios-setup` → `redfish power -reset ForceRestart`.
  2. `console expect` / `console screen` proving live 80×25 EDK2 Setup UI rendered with highlighted selection row.
  3. Navigate to `Boot Maintenance Manager` using paced `console send -keys ... -expect-screen-hash ... -wait-settle-ms ...`.
  4. Capture `console screenshot` (both persisted blob and `-ephemeral`).
  5. Export and verify `console trace -format markdown` and `-format json` show exact access modes, screen hashes, highlights, and zero secrets.
  6. Exit Setup, run `verify bmc-hygiene`, and `job complete`.
- **Scenario B — Interactive VT100 RAID Option-ROM Fixture ISO on KVM:**
  1. Boot a minimal interactive VT100 RAID-menu fixture via `media compose-iso`.
  2. Catch `Ctrl-R` (`console send -key CTRL_R`), verify highlight tracking across menu rows.
  3. Send a RAM-only `secret_blob_id` into a simulated RAID password prompt; assert zero plaintext secret bytes in `.sol.raw`, `console read`, `console screen`, and `console trace`.
  4. Verify `console send -destructive` is blocked on a job without `allow_destructive` and rejected with `409 screen_changed` when `expect_screen_hash` drifts, then succeeds on a job with `allow_destructive` and matching `screen_hash`.
  5. Verify `audit query` and `console trace` capture the full lifecycle cleanly.

---

## 7. Verification Commands

### CI Gates
```bash
go run ./scripts/repoaudit
golangci-lint fmt --diff
golangci-lint run ./...
go run golang.org/x/tools/cmd/deadcode@latest -test ./...
govulncheck ./...
go mod tidy -diff
go vet ./...
go test -shuffle=on -count=1 ./...
CGO_ENABLED=1 go test -race -shuffle=on -count=1 ./...
CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build ./...
```

### Live KVM Lab
```bash
ANSIBLE_CONFIG=lab/ansible/ansible.cfg ansible-playbook -i lab/ansible/inventory/local.yml lab/ansible/playbooks/rebuild-shoal.yml
ANSIBLE_CONFIG=lab/ansible/ansible.cfg ansible-playbook -i lab/ansible/inventory/local.yml lab/ansible/playbooks/reset-nodes.yml -e target_nodes=shoal-uefi-1
ANSIBLE_CONFIG=lab/ansible/ansible.cfg ansible-playbook -i lab/ansible/inventory/local.yml lab/ansible/playbooks/smoke-test.yml
ANSIBLE_CONFIG=lab/ansible/ansible.cfg ansible-playbook -i lab/ansible/inventory/local.yml lab/ansible/playbooks/menu-control-test.yml
```
