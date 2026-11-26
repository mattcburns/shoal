# Serial-over-LAN (SOL) Marker Protocol & Parser Specification

Shoal coordinates bare-metal provisioning, multi-boot workflows, and completion detection over **Serial-over-LAN (SOL)** without requiring any guest data network, DHCP, or HTTP callbacks.

This document specifies the exact wire syntax parsed by [`internal/observe/sol/parse.go`](../internal/observe/sol/parse.go) (plus the planned extensions in [`docs/design/lifecycle-workflows.md`](./design/lifecycle-workflows.md)).

---

## 1. Wire Line Syntax (`Host → Shoal`)

Every marker is a single UTF-8 / ASCII newline-terminated (`\n` or `\r\n`) line with **8 logical fields** (split as `strings.SplitN(line, "|", 7)` plus `<state>|<detail>`):

```text
SHOAL|<schema_ver>|<seq>|<timestamp_utc>|<phase>|<percent>|<state>|<detail>
```

### Field-by-Field Parser Rules (`sol.ParseLine`)

> **Important:** Any line that violates the rules below returns `(SOLMarker{}, false)` and is **silently ignored** as ordinary serial console output (kernel `printk`, BIOS banners, installer text, etc.).

| # | Field | Required Format | Examples | Failure Behavior |
|---|---|---|---|---|
| — | **Prefix** | Literal `SHOAL\|`. Any leading console noise on the same line (e.g. prompt text or ANSI escape sequences *before* `SHOAL\|`) is stripped automatically (`strings.Index(line, "SHOAL|")`). | `SHOAL\|...` or `root@host:~# SHOAL\|...` | Ignored if `SHOAL\|` not present |
| 1 | `<schema_ver>` | Integer equal to `1` (`sol.SchemaVersion`). | `1` | Ignored if non-integer or `!= 1` |
| 2 | `<seq>` | Base-10 integer sequence number (`strconv.Atoi`). Monotonically increasing within a boot (`1, 2, 3, ...`). | `1`, `42` | Ignored if non-integer |
| 3 | `<timestamp_utc>` | ISO-8601 / RFC3339 UTC timestamp (`2006-01-02T15:04:05Z` or RFC3339 with fractional seconds/offset; normalized to UTC). | `2026-11-25T22:30:00Z` | Ignored if invalid timestamp |
| 4 | `<phase>` | Non-empty phase identifier (conventionally `UPPER_SNAKE_CASE`, no `\|`). | `BOOT`, `DISK_PREP`, `IMAGE_WRITE`, `DONE`, `ERROR` | Parsed as string |
| 5 | `<percent>` | Base-10 integer (`0`–`100`, or `-1` on error) **OR** `-` (or empty) when percentage is not applicable. **Never** put non-numeric text here. | `0`, `65`, `100`, `-` | **Ignored if non-integer and not `-`/empty** |
| 6 | `<state>` | Must be **exact uppercase** one of: `OK`, `WARN`, `ERROR`, `HEARTBEAT`. | `OK`, `HEARTBEAT`, `ERROR` | **Ignored if any other value** |
| 7 | `<detail>` | Optional freeform UTF-8 text to end of line. **May contain additional `\|` characters** (used by structured sub-protocols like `DATA` and `REBOOT_REQUIRED`). | `writing rootfs` or `xfer1\|0/12\|a1b2c3d4\|H4sI...` | Empty string if omitted after `state` |

*(Note: `<state>` with no trailing pipe — e.g. `SHOAL|1|5|2026-11-25T22:30:00Z|IMAGE_WRITE|-|HEARTBEAT` — is also valid and parses with `Detail: ""`.)*

---

## 2. Reserved Control Phases & Terminal Semantics

### Implemented Today (`internal/observe/sol/parse.go`)
| Phase | State | Percent | Meaning |
|---|---|---|---|
| `DONE` | `OK` | `100` | Stage / job succeeded (`done_ok`). On final stage, `Orchestrator` ejects Virtual Media, clears boot override, and marks the host complete. |
| `PREP_DONE` | `OK` | `100` | Current multi-stage prep step succeeded; `Orchestrator` swaps media and advances to next stage *(unified onto `DONE` in the workflow architecture; see below)*. |
| `ERROR` *(or any phase)* | `ERROR` | `-` or `-1` | Immediate terminal failure (`marker_error`); `<detail>` is recorded as the job failure reason and BMC cleanup runs immediately. |
| *(current phase)* | `HEARTBEAT` | `-` | Periodic liveness ping emitted every 15s by `shoal-agent` during silent steps. |

### Planned Workflow & Inspection Extensions ([`docs/design/lifecycle-workflows.md`](./design/lifecycle-workflows.md))
All planned extensions preserve `<percent> = -` (or `100`) and `<state> = OK` so `sol.ParseLine` parses them without grammar changes:

```text
# Unified stage/workflow completion (Orchestrator checks stageIdx < len(stages)-1):
SHOAL|1|<seq>|<ts>|DONE|100|OK|<detail>

# Intra-stage multi-boot request (step with "reboot_after": true):
SHOAL|1|<seq>|<ts>|REBOOT_REQUIRED|-|OK|<next_step_idx>|<reset_type>

# Interactive rescue shell ready on /dev/ttyS0:
SHOAL|1|<seq>|<ts>|RESCUE_READY|100|OK|rescue shell ready

# Reliable gzip+base64 chunked uplink (<=64-char base64, ~15ms pacing, CRC32 + SHA-256):
SHOAL|1|<seq>|<ts>|DATA|-|OK|<xfer_id>|<idx>/<total>|<crc32hex>|<base64-chunk>
SHOAL|1|<seq>|<ts>|DATA_END|-|OK|<xfer_id>|<total>|<sha256hex>
```

### Planned Downlink Control Frames (`Shoal → Host` over Full-Duplex SOL)
Used only during `DATA` transfers when `sol.Transport` supports `Write`:
```text
SHOAL_ACK|<xfer_id>|OK
SHOAL_NACK|<xfer_id>|<comma_separated_missing_indices>
```

---

## 3. Copy-Pasteable Snippets for OS Installers

When using Engine 1 (`iso_overlay`) or custom scripts outside `shoal-agent`, emit a single `DONE` line at the end of unattended installation:

### VMware ESXi 8 / ESX 9 (`KS.CFG` `%post`)
```sh
%post --interpreter=busybox
echo "SHOAL|1|1|$(date -u +%Y-%m-%dT%H:%M:%SZ)|DONE|100|OK|esx kickstart complete" > /dev/char/serial/uart0
```

### Linux — Ubuntu Subiquity (`late-commands`) / RHEL Kickstart (`%post`)
```sh
echo "SHOAL|1|1|$(date -u +%Y-%m-%dT%H:%M:%SZ)|DONE|100|OK|linux install complete" > /dev/ttyS0
```

### Windows PowerShell (`COM1`, optional post-boot hook)
```powershell
$port = New-Object System.IO.Ports.SerialPort COM1,115200,None,8,one
$port.Open()
$ts = (Get-Date).ToUniversalTime().ToString("yyyy-MM-ddTHH:mm:ssZ")
$port.WriteLine("SHOAL|1|1|$ts|DONE|100|OK|windows setup complete")
$port.Close()
```

---

## 4. Activity Stall Watcher & Raw SOL Debugging

- **Raw byte activity (`ActivityReporter`):** Shoal's SOL stall timer resets on **any raw byte** read from the serial stream — not just `SHOAL|1|...` lines. Enabling serial console output on installers (e.g. `logPort=com1` on ESXi/ESX 9 or `console=ttyS0,115200n8` on Linux) keeps the stall watcher healthy during long package copies even before the final `DONE` marker is emitted.
- **Raw SOL capture (off by default):** Set `SHOAL_SOL_DEBUG_DIR=./sol-debug` on `shoal serve` to capture unfiltered raw serial bytes (`sol-<kind>-<target>-<timestamp>.raw`) for diagnosing boot hangs or malformed custom markers.
