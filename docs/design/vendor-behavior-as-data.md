# Design: Vendor Behavior as Data (`vendor_profile.v1.json`)

**Status:** Planned (Phase 2 — After Phase 1)  
**Related:** [deterministic-kernel-ai-removal.md](./deterministic-kernel-ai-removal.md), [confidential-computing-and-security.md](./confidential-computing-and-security.md), [primitives-foundation-and-playbooks.md](./primitives-foundation-and-playbooks.md), [../bmc-compatibility.md](../bmc-compatibility.md)  
**Scope:** Replacing hardcoded Go `switch vendor` OEM branches across Redfish boot override, SOL attach/detach, screenshot capture, Secure Boot, BIOS confidential-computing settings, and drive sanitization with declarative JSON vendor profiles resolved through Shoal's existing 3-layer overlay (`Layer 2 local > Layer 1 .tar.gz bundles > Layer 0 embedded builtins`).

---

## 1. Motivation

Today, OEM quirks live in Go switch statements inside `internal/common/redfish/` (`screenshot.go`, `sol.go`, `sol_ssh.go`, and `client.go`). Every new vendor (Lenovo XCC, Cisco UCS/CIMC, Gigabyte, OpenBMC, NVIDIA HGX/GB200) or firmware-specific OEM path requires editing Go code, rebuilding, and redistributing the binary.

Extending Shoal's composability directive to vendor behavior means:
1. **Zero-recompile OEM support:** Operators and agents add or patch vendor quirks by dropping a JSON file into `~/.shoal/vendors/` or installing an immutable `.tar.gz` bundle.
2. **Deterministic, inspectable matching:** `job.start` surfaces the exact `matched_vendor_profile` (`id`, `version`, `layer`, `match_reason`) alongside Turn-0 `matched_guidance`.
3. **Shared foundation for Phase 5:** Declarative `secure_boot`, `bios_profiles`, and `sanitize` blocks let Secure Boot, AMD SEV-SNP, Intel TDX, PCIe TDISP, NVIDIA CC, and NIST SP 800-88 purge primitives stay vendor-agnostic in Go.

---

## 2. Three-Layer Overlay Architecture

Vendor profiles reuse the exact precedence model already established by `script.Store`, `guidance.Store`, and `bundle.Store`:

| Layer | Location | Precedence | Mutability |
|---|---|---|---|
| **Layer 2 (Local Override)** | `$SHOAL_VENDORS_DIR` (default `$SHOAL_DATA_DIR/vendors/<id>.json`) | Highest | Mutable via REST/CLI CRUD and direct file edits |
| **Layer 1 (Bundle Overlay)** | `$SHOAL_DATA_DIR/bundles/*.tar.gz` (`ManifestEntry.Kind = "vendor_profile"`) | Middle | Immutable versioned archives; atomic install & rollback |
| **Layer 0 (Embedded Builtins)** | `//go:embed` in `internal/common/redfish/profiles/` (`dell-idrac`, `hpe-ilo`, `supermicro`, `openbmc`, `generic-redfish`) | Lowest | Shipped with the binary |

### Deterministic Matcher Ranking
Given a probed system (`manufacturer`, `model`, `manager_names[]`, `manager_models[]`, `manager_ids[]`, `oem_keys[]`):
1. Evaluate all loaded profiles whose `match` criteria succeed (after Layer 2 > Layer 1 > Layer 0 deduplication by `id`).
2. Rank matching profiles deterministically by:
   1. **Specificity score** (exact `model_regex` match > `oem_keys_any` > `manager_any` > `manufacturer_any`).
   2. **Declared `priority`** (higher wins, e.g. `100` for vendor profiles, `0` for `generic-redfish`).
   3. **Layer precedence** (Layer 2 > Layer 1 > Layer 0).
   4. **Lexicographic `id`** tie-breaker.
3. If no vendor-specific profile matches, `generic-redfish` (`priority: 0`) always matches so unknown Redfish BMCs still work via standard Redfish boot overrides, Virtual Media, and IPMI 2.0 SOL.

---

## 3. Schema: `prompts/schemas/vendor_profile.v1.json`

```json
{
  "$schema": "shoal://schemas/vendor_profile.v1.json",
  "schema_version": 1,
  "id": "dell-idrac",
  "version": "1.0.0",
  "priority": 100,
  "description": "Dell PowerEdge iDRAC 8/9/10 Redfish, SOL, screenshot, Secure Boot, CC BIOS, and sanitize profile",
  "match": {
    "manufacturer_any": ["dell", "idrac"],
    "model_regex": "",
    "manager_any": ["idrac"],
    "oem_keys_any": ["Dell"]
  },
  "boot": {
    "one_time_cd": [
      {
        "kind": "manager_patch",
        "paths": [
          "{manager}/Oem/Dell/DellAttributes/{manager_id}",
          "{manager}/Attributes"
        ],
        "body": {
          "Attributes": {
            "ServerBoot.1.BootOnce": "Enabled",
            "ServerBoot.1.FirstBootDevice": "VCD-DVD"
          }
        }
      },
      {
        "kind": "system_boot_override",
        "enabled": "Once",
        "targets": ["UsbCd", "Cd"]
      }
    ],
    "one_time_pxe": [
      {
        "kind": "system_boot_override",
        "enabled": "Once",
        "targets": ["Pxe"]
      }
    ],
    "clear": [
      {
        "kind": "system_boot_override",
        "enabled": "Disabled",
        "targets": ["Hdd", "None"]
      }
    ]
  },
  "sol": {
    "order": ["websocket", "ssh", "ipmi"],
    "websocket": {
      "paths": ["/console", "/wsman/virtualconsole"]
    },
    "ssh": {
      "eligibility_probes": [
        { "kind": "network_protocol_ssh" },
        {
          "kind": "manager_attributes_any",
          "paths": [
            "{manager}/Oem/Dell/DellAttributes/iDRAC.Embedded.1",
            "{manager}/Attributes"
          ],
          "keys": ["serialredirection.1.enable", "ipmisol.1.enable", "ssh.1.enable"],
          "expect_value": "Enabled"
        }
      ],
      "entry_commands": ["console com2", "connect"],
      "shell_fallback_stdin": "console com2\r\nconnect\r\n",
      "detach_sequences_hex": ["0d1c2e", "1d2e"]
    }
  },
  "screenshot": {
    "current": [
      {
        "method": "POST",
        "paths": [
          "{manager}/Actions/Oem/EID_674_Manager.ExportServerScreenShot",
          "{manager}/Actions/Oem/DellManager.ExportServerScreenShot",
          "{manager}/Actions/Oem/OemManager.ExportServerScreenShot"
        ],
        "body": { "FileType": "ServerScreenShot" },
        "response_fields": ["ServerScreenShot", "server_screenshot", "Image", "Data", "Base64Image", "Screenshot"],
        "download_url_fields": []
      }
    ],
    "last_crash": [
      {
        "method": "POST",
        "paths": [
          "{manager}/Actions/Oem/EID_674_Manager.ExportServerScreenShot",
          "{manager}/Actions/Oem/DellManager.ExportServerScreenShot",
          "{manager}/Actions/Oem/OemManager.ExportServerScreenShot"
        ],
        "body": { "FileType": "LastCrashScreenShot" },
        "response_fields": ["ServerScreenShot", "server_screenshot", "Image", "Data", "Base64Image", "Screenshot"]
      }
    ]
  },
  "secure_boot": {
    "resource_paths": ["{system}/SecureBoot"],
    "databases_paths": ["{system}/SecureBoot/SecureBootDatabases"],
    "reset_keys_action": "{system}/SecureBoot/Actions/SecureBoot.ResetKeys"
  },
  "bios_profiles": {
    "sev_snp": { "MemEncrypt": "Enabled", "SevSnpSupport": "Enabled" },
    "tdx": { "TmeMt": "Enabled", "TdxEnable": "Enabled" },
    "pcie_tdisp": { "SriovGlobalEnable": "Enabled", "PcieIde": "Enabled" },
    "nvidia_cc": { "Above4gDecode": "Enabled", "ResizableBar": "Enabled" },
    "tpm_clear": { "TpmCommand": "Clear" }
  },
  "sanitize": {
    "drive_secure_erase_actions": ["{drive}/Actions/Drive.SecureErase"],
    "oem_purge_actions": []
  }
}
```

### Supported Template Variables
All path and body templates are strictly interpolated from probed Redfish identifiers (no arbitrary shell or expression execution):
- `{system}` — System `@odata.id` (e.g., `/redfish/v1/Systems/System.Embedded.1`)
- `{system_id}` — System `Id`
- `{manager}` — Manager `@odata.id` (e.g., `/redfish/v1/Managers/iDRAC.Embedded.1`)
- `{manager_id}` — Manager `Id`
- `{drive}` — Drive `@odata.id`

### Strict Validation Rules
- `id` matches `^[a-z0-9][a-z0-9-]{1,63}$`.
- `version` is valid SemVer.
- `model_regex` compiles with Go's RE2 `regexp.Compile` (linear-time safe, no ReDoS).
- `paths` must be relative Redfish paths beginning with `/` or a supported `{template}` prefix (never full URLs or `..` traversal segments).
- `detach_sequences_hex` must decode as valid hex byte slices (capped length).
- `sol.order` entries must be in `{"websocket", "ssh", "ipmi"}`.

---

## 4. Migration of Existing Hardcoded Logic

| Existing Code | Replaced By |
|---|---|
| `detectVendor(...)` in `internal/common/redfish/screenshot.go` | `profiles.Registry.Match(fingerprint)` |
| `captureDell` / `captureSupermicro` in `internal/common/redfish/screenshot.go` | Generic declarative 1-step POST / 2-step create→download screenshot runner reading `profile.Screenshot` |
| `solWSCandidates` in `internal/common/redfish/sol.go` | `profile.SOL.WebSocket.Paths` + `profile.SOL.Order` |
| `sshEligible`, `trySSHSOL` switch, `Close()` detach bytes in `internal/common/redfish/sol_ssh.go` | Generic SSH probe/entry/shell-fallback/detach interpreter reading `profile.SOL.SSH` |
| `SetBootOverrideOnceCD` / `dellOneTimeVirtualCD` in `internal/common/redfish/client.go` | Generic boot action runner reading `profile.Boot.OneTimeCD`, `OneTimePXE`, `Clear` |

### Layer 0 Builtin Profiles
1. `dell-idrac` (`priority: 100`) — exact parity with current Dell iDRAC behavior.
2. `hpe-ilo` (`priority: 100`) — exact parity with current HPE iLO (`vsp`, `oemhp_vsp1`, `\x1b(` detach).
3. `supermicro` (`priority: 100`) — exact parity with current Supermicro WebSocket SOL and 2-step screenshot capture/download.
4. `openbmc` (`priority: 50`) — standard Redfish + OpenBMC conventions (`Bios/Settings`, `SecureBoot`).
5. `generic-redfish` (`priority: 0`) — fallback using standard Redfish boot overrides, Virtual Media, and IPMI 2.0 SOL.

Existing `internal/common/redfish/vendor_contract_test.go` and `internal/primitives/vendor_contract_test.go` must pass unchanged against the Layer 0 JSON profiles.

---

## 5. Bundle Integration

Extend `internal/primitives/bundle/store.go`:
- Accept `ManifestEntry.Kind = "vendor_profile"` pointing to `vendors/<id>.json` inside `.tar.gz` bundles.
- Validate every bundled vendor profile against `vendor_profile.v1.json` rules before installing.
- Wire `bundle.Store.VendorProfilesOverlay()` into the `profiles.Registry` with the exact same hot-reload lifecycle as scripts and guidance.

---

## 6. Full-Surface Parity & Configuration

### Configuration (`SHOAL_*`)
| Variable | Default | Description |
|---|---|---|
| `SHOAL_VENDORS_DIR` | `$SHOAL_DATA_DIR/vendors` | Directory for Layer 2 local vendor profile JSON overrides |

### REST API (`/v1/*`) — Full CRUD + Validate/Match
| Method | Path | Action |
|---|---|---|
| `GET` | `/v1/agent/vendors` | List effective vendor profiles across Layers 0/1/2 (optional `?layer=0\|1\|2`) |
| `POST` | `/v1/agent/vendors` | Create a Layer 2 vendor profile |
| `GET` | `/v1/agent/vendors/{id}` | Retrieve effective vendor profile JSON and layer metadata |
| `PUT` | `/v1/agent/vendors/{id}` | Create or replace a Layer 2 vendor profile |
| `DELETE` | `/v1/agent/vendors/{id}` | Delete a Layer 2 vendor profile (falls back to Layer 1/0 if present) |
| `POST` | `/v1/agent/vendors/validate` | Validate a vendor profile document without saving |
| `POST` | `/v1/agent/vendors/match` | Run deterministic matching against a supplied hardware fingerprint |

### CLI (`shoal vendor ...`)
- `shoal vendor list [-layer 0|1|2] [-json]`
- `shoal vendor get <id> [-json]`
- `shoal vendor put -file <path> [-json]`
- `shoal vendor delete <id> [-json]`
- `shoal vendor validate -file <path> [-json]`
- `shoal vendor match -manufacturer <m> [-model <mdl>] [-manager <mgr>...] [-oem <key>...] [-json]`

### MCP & `shoal guide`
- MCP resource `shoal://vendors/{id}` returns the effective profile JSON.
- `job_start` response includes `matched_vendor_profile: {id, version, layer, match_reason}`.
- Register all `vendor.*` specs in `primitives.Catalog()` (`internal/primitives/spec.go`) and document in `shoal guide` (`internal/primitives/guide.go`), `docs/api.md`, `docs/primitives-kernel.md`, and `README.md`.

---

## 7. Implementation Milestones & Verification

1. Add `prompts/schemas/vendor_profile.v1.json` and `internal/common/redfish/profiles/` (validator, 3-layer registry, deterministic matcher).
2. Author the 5 Layer 0 builtin profiles (`dell-idrac`, `hpe-ilo`, `supermicro`, `openbmc`, `generic-redfish`).
3. Refactor `screenshot.go`, `sol.go`, `sol_ssh.go`, and `client.go` to execute profiles; verify all existing contract tests pass.
4. Wire `bundle.Store` (`Kind = "vendor_profile"`), REST endpoints, CLI `shoal vendor`, MCP resource, `guide.go`, `spec.go`, and docs.
5. Pass `go run ./scripts/repoaudit`, `golangci-lint run ./...`, `go test -shuffle=on -count=1 ./...`, and `CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build ./...`.
