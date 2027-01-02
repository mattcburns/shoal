// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"strings"
	"time"

	"github.com/mattcburns/shoal/internal/agent"
	"github.com/mattcburns/shoal/internal/common/audit"
	"github.com/mattcburns/shoal/internal/common/auth"
	"github.com/mattcburns/shoal/internal/common/blobstore"
	"github.com/mattcburns/shoal/internal/common/directory"
	"github.com/mattcburns/shoal/internal/common/eventlog"
	"github.com/mattcburns/shoal/internal/common/models"
	"github.com/mattcburns/shoal/internal/common/observability"
	"github.com/mattcburns/shoal/internal/common/redfish"
	"github.com/mattcburns/shoal/internal/common/redfish/profiles"
	"github.com/mattcburns/shoal/internal/common/sqlite"
	"github.com/mattcburns/shoal/internal/primitives"
	"github.com/mattcburns/shoal/internal/primitives/attest"
	"github.com/mattcburns/shoal/internal/primitives/cc"
	"github.com/mattcburns/shoal/internal/primitives/sanitize"
)

type mcpToolSpec struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"inputSchema"`
}

func mcpToolCatalog() []mcpToolSpec {
	return []mcpToolSpec{
		{
			Name:        "whoami",
			Description: "Return the authenticated principal identity, roles, device-label scopes, permissions, and capability ceilings.",
			InputSchema: objSchema(map[string]any{}, nil),
		},
		{
			Name:        "device_manage",
			Description: "List, inspect, upsert, delete, set resting state, manage credentials metadata, poll, or read cached inventory for bare-metal servers without returning plaintext passwords.",
			InputSchema: objSchema(map[string]any{
				"action":             strProp("list | get | upsert | delete | set_state | inventory | credentials_get | credentials_put | poll"),
				"device_id":          strProp("Device ID, serial, or name"),
				"name":               strProp("Device name for upsert"),
				"serial":             strProp("Device serial for upsert"),
				"vendor":             strProp("Optional hardware vendor for upsert"),
				"model":              strProp("Optional hardware model for upsert"),
				"bmc_ip":             strProp("Optional BMC IP or host for upsert / credentials_put"),
				"credential_ref":     strProp("Optional opaque credential_ref handle for upsert / credentials_get / credentials_put"),
				"labels":             objProp("Optional string label map for upsert"),
				"username":           strProp("BMC username for credentials_put"),
				"password":           strProp("BMC password for credentials_put (never returned)"),
				"bmc_endpoint":       strProp("Optional Redfish endpoint override for poll"),
				"bmc_username":       strProp("Optional BMC username override for poll"),
				"bmc_password":       strProp("Optional BMC password override for poll"),
				"system_id":          strProp("Optional Redfish ComputerSystem ID for poll"),
				"kind":               strProp("Inventory kind for action=inventory: firmware|bios|storage|network|bmc"),
				"state":              strProp("Optional lifecycle state for set_state"),
				"maintenance_mode":   boolProp("Optional maintenance_mode flag for set_state"),
				"maintenance_reason": strProp("Optional maintenance reason for set_state"),
				"limit":              intProp("Optional page size for list"),
				"cursor":             strProp("Optional opaque pagination cursor for list"),
			}, []string{"action"}),
		},
		{
			Name:        "audit_query",
			Description: "Query the append-only security audit log with filters and keyset cursor pagination.",
			InputSchema: objSchema(map[string]any{
				"principal": strProp("Optional principal_id filter"),
				"device":    strProp("Optional device_id filter"),
				"job":       strProp("Optional job_id filter"),
				"action":    strProp("Optional action substring filter"),
				"decision":  strProp("Optional allow or deny filter"),
				"limit":     intProp("Optional page size"),
				"cursor":    strProp("Optional opaque pagination cursor"),
			}, nil),
		},
		{
			Name:        "job_manage",
			Description: "Start, inspect, list, complete, or cancel exclusive device leases.",
			InputSchema: objSchema(map[string]any{
				"action":                    strProp("list | start | status | complete | cancel"),
				"job_id":                    strProp("Job ID for status, complete, or cancel"),
				"device_id":                 strProp("Device ID for list or start"),
				"intent":                    strProp("Provisioning or inspection goal"),
				"bmc_endpoint":              strProp("Optional BMC URL override"),
				"system_id":                 strProp("Optional Redfish ComputerSystem ID or Name"),
				"serial_target":             strProp("Optional host:port for tcp_sol"),
				"allow_disruptive":          boolProp("Permit power/boot/BIOS/storage/VirtualMedia mutations"),
				"allow_destructive":         boolProp("Permit disk wipes, volume deletes, and stream_image"),
				"allow_sanitize":            boolProp("Permit NIST SP 800-88 sanitization primitives"),
				"allow_credential_mutation": boolProp("Permit AccountService password updates"),
				"maintenance_override":      boolProp("Override active-host maintenance_mode gate"),
				"idempotency_key":           strProp("Optional idempotency key"),
				"summary":                   strProp("Completion summary"),
				"hold_rescue":               boolProp("Keep VirtualISO mounted in rescue state"),
				"reason":                    strProp("Optional cancellation reason"),
				"limit":                     intProp("Optional page size for list"),
				"cursor":                    strProp("Optional opaque pagination cursor for list"),
			}, []string{"action"}),
		},
		{
			Name:        "events_wait",
			Description: "Block until matching causal events arrive (when until is set) or return incremental events since after_seq.",
			InputSchema: objSchema(map[string]any{
				"job_id":    strProp("Optional job ID filter"),
				"device_id": strProp("Optional device ID filter"),
				"after_seq": map[string]any{"type": "integer", "description": "Return events strictly after this seq"},
				"types":     strArrayProp("Optional event type filter"),
				"until":     strArrayProp("Event types to wait for (blocks until matched or timeout)"),
				"timeout":   strProp("Wait timeout duration (e.g. 30s, 2m)"),
				"limit":     map[string]any{"type": "integer", "description": "Max events to return"},
			}, nil),
		},
		{
			Name:        "redfish_request",
			Description: "Map Redfish topology, inspect read-only BIOS/storage/menu capabilities, execute a brokered Redfish request, or wait on task_uri on the leased BMC with auto-ETag, flash_lock, and secret redaction.",
			InputSchema: objSchema(map[string]any{
				"action":              strProp("Optional map | capabilities | request | wait_task (defaults from method/path/task_uri)"),
				"job_id":              strProp("Job ID"),
				"bios_attributes":     strArrayProp("Optional BIOS attribute names for action=capabilities"),
				"method":              strProp("HTTP method (GET, POST, PATCH, DELETE)"),
				"path":                strProp("Redfish path starting with /redfish/"),
				"body":                map[string]any{"description": "Optional JSON request body"},
				"task_uri":            strProp("Optional Redfish Task URI to poll to completion instead of sending a request"),
				"bmc_reboot_expected": boolProp("Tolerate transient BMC drops while waiting for task_uri"),
				"timeout":             strProp("Optional task wait timeout duration (default 10m)"),
			}, []string{"job_id"}),
		},
		{
			Name:        "redfish_power",
			Description: "Execute a leased Redfish host power action enforcing flash_lock, maintenance_mode, and allow_disruptive.",
			InputSchema: objSchema(map[string]any{
				"job_id":     strProp("Job ID"),
				"reset_type": strProp("On | ForceOff | GracefulShutdown | GracefulRestart | ForceRestart | Nmi | ForceOn | PushPowerButton | PowerCycle"),
			}, []string{"job_id", "reset_type"}),
		},
		{
			Name:        "redfish_boot_override",
			Description: "Set or clear the leased Redfish BootSourceOverride target enforcing flash_lock, maintenance_mode, and allow_disruptive.",
			InputSchema: objSchema(map[string]any{
				"job_id":  strProp("Job ID"),
				"target":  strProp("cd | pxe | hdd | bios-setup | none"),
				"enabled": strProp("Once | Continuous | Disabled (optional)"),
			}, []string{"job_id", "target"}),
		},
		{
			Name:        "redfish_push_firmware",
			Description: "Stream a cached firmware blob directly to the BMC UpdateService MultipartHttpPushUri or HttpPushUri, engaging flash_lock and returning the Task URI.",
			InputSchema: objSchema(map[string]any{
				"job_id":     strProp("Job ID"),
				"blob_id":    strProp("Cached firmware blob ID"),
				"push_uri":   strProp("Optional explicit Redfish push URI"),
				"targets":    strArrayProp("Optional Redfish target URIs"),
				"apply_time": strProp("Optional @Redfish.OperationApplyTime (Immediate | OnReset)"),
				"force_raw":  boolProp("Force raw application/octet-stream HttpPushUri upload"),
				"timeout":    strProp("Optional upload timeout duration (default 15m)"),
			}, []string{"job_id", "blob_id"}),
		},
		{
			Name:        "blob_stage",
			Description: "Manage CAS/RAM blobs: fetch, put, expose, list, inspect_iso, or evict.",
			InputSchema: objSchema(map[string]any{
				"action":         strProp("fetch | put | expose | list | inspect_iso | evict"),
				"job_id":         strProp("Optional job ID (required for expose and secret put)"),
				"source":         strProp("Local SHOAL_ISO_DIR filename or http(s):// URL for fetch"),
				"sha256":         strProp("Optional expected SHA-256 hex digest for fetch"),
				"passthrough":    boolProp("Stream HTTP(S) source on demand via Range pass-through with zero flash caching"),
				"filename":       strProp("Optional filename"),
				"content":        strProp("Inline UTF-8 content for put"),
				"content_base64": strProp("Base64 content for put"),
				"secret":         boolProp("Store strictly in daemon RAM for put"),
				"blob_id":        strProp("Blob ID for expose, inspect_iso, or evict"),
				"read_path":      strProp("Optional file path inside ISO for inspect_iso"),
			}, []string{"action"}),
		},
		{
			Name:        "media_manage",
			Description: "Compose a zero-copy VirtualISO (compose_iso), insert VirtualMedia (insert), or eject VirtualMedia (eject).",
			InputSchema: objSchema(map[string]any{
				"job_id":    strProp("Job ID"),
				"action":    strProp("compose_iso | insert | eject"),
				"base":      strProp("shoal-live | empty | <blob_id> for compose_iso"),
				"overlays":  arrayObjProp("Optional overlay specs ({iso_path, blob_id, inline_text})"),
				"label":     strProp("Optional ISO9660 volume label for compose_iso"),
				"image_url": strProp("BMC-reachable ISO URL for insert"),
				"boot_once": boolProp("Set one-time CD boot override on insert"),
			}, []string{"job_id", "action"}),
		},
		{
			Name:        "console",
			Description: "Read, expect, send paced keys or RAM-only secret blobs, inspect the deterministic 2D VT100 screen, capture KVM/POST screenshots, or read the scrubbed menu debug trace.",
			InputSchema: objSchema(map[string]any{
				"action":                 strProp("screenshot | read | expect | send | screen | trace"),
				"job_id":                 strProp("Job ID"),
				"kind":                   strProp("Optional screenshot kind: current (default) | last_crash"),
				"ephemeral":              boolProp("Return screenshot inline without persisting to blobstore"),
				"since_offset":           intProp("Byte offset for console read"),
				"tail":                   intProp("Optional tail line count for console read"),
				"cols":                   intProp("Screen columns for action=screen (40-160, default 80)"),
				"rows":                   intProp("Screen rows for action=screen (12-60, default 25)"),
				"pattern":                strProp("Regex pattern for console expect"),
				"error_pattern":          strProp("Optional error regex for console expect"),
				"text":                   strProp("Text to send over SOL"),
				"key":                    strProp("Named key to send over SOL"),
				"keys":                   strArrayProp("Ordered batch of named keys (max 32) for action=send"),
				"delay_ms":               intProp("Inter-key delay in milliseconds for action=send (0-2000, default 100)"),
				"terminal_mode":          strProp("Terminal dialect: vt100 | vt100+ | vt-utf8 | xterm"),
				"secret_blob_id":         strProp("RAM-only secret blob ID to type with echo scrubbing"),
				"append_enter":           boolProp("Append ENTER after typing secret_blob_id"),
				"expect_screen_hash":     strProp("Require live screen_hash match before sending keystrokes"),
				"wait_settle_ms":         intProp("Optional screen settle wait in milliseconds after sending"),
				"destructive":            boolProp("Mark send as destructive (requires allow_destructive on job)"),
				"fallback_reason":        strProp("Optional audited reason for using menu control instead of Redfish"),
				"force_menu":             boolProp("Override strict_redfish_first policy when paired with fallback_reason"),
				"target_bios_attributes": strArrayProp("Optional BIOS attributes targeted by menu control"),
				"format":                 strProp("Output format for action=trace: json | markdown"),
				"include_screens":        boolProp("Include scrubbed screen text snapshots for action=trace"),
				"after_step":             intProp("Filter action=trace steps strictly after this step_seq"),
				"limit":                  intProp("Max steps to return for action=trace"),
				"serial_target":          strProp("Optional host:port for tcp_sol"),
				"timeout":                strProp("Optional expect timeout duration"),
			}, []string{"action", "job_id"}),
		},
		{
			Name:        "guest_boot_live",
			Description: "Boot shoal-live via Virtual Media or BYO-iPXE with sol (primary default), dual (SOL + HTTPS side-channel), or https transport and wait for shoal-guestd readiness.",
			InputSchema: objSchema(map[string]any{
				"job_id":        strProp("Job ID"),
				"base":          strProp("Optional base ISO: shoal-live (default) or pass-through/local blob ID"),
				"overlays":      arrayObjProp("Optional overlay specs ({iso_path, blob_id, inline_text})"),
				"serial_target": strProp("Optional host:port for tcp_sol"),
				"transport":     strProp("Optional guest transport: sol | dual | https"),
				"boot_delivery": strProp("Optional boot delivery: virtual-media | ipxe"),
				"network":       objProp("Optional guest transit NIC config ({mode, interface, address, gateway, vlan})"),
				"timeout":       strProp("Optional boot wait timeout (default 5m)"),
			}, []string{"job_id"}),
		},
		{
			Name:        "guest_rpc",
			Description: "Execute ping, exec (with optional container_tar and firmware_flash), stream_image, put_file, or get_file inside shoal-guestd.",
			InputSchema: objSchema(map[string]any{
				"job_id":         strProp("Job ID"),
				"method":         strProp("ping | exec | stream_image | put_file | get_file"),
				"command":        strProp("Executable for exec"),
				"args":           strArrayProp("Command args for exec"),
				"env":            objProp("Environment variables for exec"),
				"container_tar":  strProp("Optional air-gapped OCI tar path for exec"),
				"source":         strProp("Source image path for stream_image"),
				"target":         strProp("Target block device for stream_image"),
				"path":           strProp("Guest file path for put_file or get_file"),
				"content":        strProp("Inline UTF-8 content for put_file"),
				"content_base64": strProp("Base64 content for put_file"),
				"max_bytes":      map[string]any{"type": "integer", "description": "Max bytes for get_file"},
				"firmware_flash": boolProp("Engage anti-bricking flash_lock during exec"),
				"serial_target":  strProp("Optional host:port for tcp_sol"),
				"timeout":        strProp("Optional RPC timeout (default 15m)"),
			}, []string{"job_id", "method"}),
		},
		{
			Name:        "verify",
			Description: "Run OOB verification proofs: bmc_hygiene, redfish, inband, or boot_evidence.",
			InputSchema: objSchema(map[string]any{
				"job_id":        strProp("Job ID"),
				"kind":          strProp("bmc_hygiene | redfish | inband | boot_evidence"),
				"path":          strProp("Redfish path for kind=redfish"),
				"expectations":  objProp("Expected dot.path -> value map for kind=redfish"),
				"checks":        arrayObjProp("In-band check specs for kind=inband"),
				"serial_target": strProp("Optional host:port for tcp_sol"),
				"scheme":        strProp("Verification scheme for kind=boot_evidence (oob.sol)"),
				"sol_pattern":   strProp("Regex pattern for kind=boot_evidence"),
				"params":        objProp("Additional verifier params for kind=boot_evidence"),
			}, []string{"job_id", "kind"}),
		},
		{
			Name:        "secure_boot",
			Description: "Manage UEFI Secure Boot over Redfish (status|enable|disable|reset-keys|enroll-key|delete-key).",
			InputSchema: objSchema(map[string]any{
				"job_id":          strProp("Active job ID"),
				"action":          strProp("status | enable | disable | reset-keys | enroll-key | delete-key"),
				"reset_keys_type": strProp("ResetKeysType for reset-keys"),
				"database":        strProp("PK | KEK | db | dbx"),
				"cert_pem":        strProp("PEM certificate for enroll-key"),
				"cert_id":         strProp("Certificate ID for delete-key"),
			}, []string{"job_id", "action"}),
		},
		{
			Name:        "attest_verify",
			Description: "Run TPM 2.0 or composite confidential-computing attestation and query attestation receipts.",
			InputSchema: objSchema(map[string]any{
				"action":              strProp("attest_tpm | verify_cc | list_receipts | get_receipt"),
				"job_id":              strProp("Active job ID (for attest_tpm / verify_cc)"),
				"policy_id":           strProp("Attestation policy ID from SHOAL_TRUST_DIR/policies"),
				"receipt_id":          strProp("Attestation receipt ID"),
				"pcr_bank":            strProp("sha256 | sha384"),
				"device_id":           strProp("Optional device filter for list_receipts"),
				"limit":               intProp("Optional page size for list_receipts"),
				"cursor":              strProp("Optional pagination cursor for list_receipts"),
				"require_secure_boot": boolProp("Require Secure Boot for verify_cc"),
				"policy":              objProp("Optional inline attestation policy JSON"),
			}, []string{"action"}),
		},
		{
			Name:        "sanitize",
			Description: "Run NIST SP 800-88 Clear/Purge sanitization (in-band or Redfish) and query Certificates of Sanitization.",
			InputSchema: objSchema(map[string]any{
				"action":           strProp("guest | redfish | list_certs | get_cert"),
				"job_id":           strProp("Active job ID (for guest / redfish)"),
				"cert_id":          strProp("Certificate ID (for get_cert)"),
				"device_id":        strProp("Optional device filter for list_certs"),
				"limit":            intProp("Optional page size for list_certs"),
				"cursor":           strProp("Optional pagination cursor for list_certs"),
				"level":            strProp("clear | purge"),
				"method":           strProp("Optional explicit purge method"),
				"include_platform": boolProp("Also clear TPM 2.0 and platform state"),
				"format":           strProp("json | markdown (for get_cert)"),
			}, []string{"action"}),
		},
		{
			Name:        "cc_manage",
			Description: "Configure BIOS for confidential computing, probe SEV-SNP/TDX/TDISP/NVIDIA CC readiness, and attest CC evidence.",
			InputSchema: objSchema(map[string]any{
				"action":     strProp("configure | probe | attest"),
				"job_id":     strProp("Active job ID (for configure / probe / attest)"),
				"technology": strProp("amd-sev-snp | intel-tdx | pcie-tdisp | nvidia-cc"),
				"attributes": objProp("Optional BIOS attribute overrides for configure"),
				"reboot":     boolProp("Reboot host after configure"),
				"policy_id":  strProp("Optional attestation policy ID from SHOAL_TRUST_DIR/policies"),
				"policy":     objProp("Optional inline attestation policy JSON"),
				"evidence":   objProp("Optional CC evidence bundle for attest"),
			}, []string{"action"}),
		},
		{
			Name:        "doctor_check",
			Description: "Run operational preflight and live diagnostics, or create an online SQLite backup inside SHOAL_BACKUP_DIR.",
			InputSchema: objSchema(map[string]any{
				"action":     strProp("Optional check (default) | backup"),
				"categories": strArrayProp("Optional category filter (config, storage, security, media, runtime, network)"),
				"probe_bmcs": boolProp("When true (requires observe:poll), probe live BMC reachability and TLS cert expiry"),
				"dest_dir":   strProp("Destination directory for action=backup; must resolve inside SHOAL_BACKUP_DIR"),
			}, nil),
		},
		{
			Name:        "redfish_rotate_password",
			Description: "Rotate a leased BMC account password, allocating a new credential_ref and preserving previous_credentials without returning plaintext secrets.",
			InputSchema: objSchema(map[string]any{
				"job_id":              strProp("Active job ID"),
				"username":            strProp("Optional BMC account username"),
				"generate":            boolProp("Generate a new password in the secrets backend"),
				"from_secret_blob":    strProp("Optional RAM-only secret blob ID containing the new password"),
				"from_credential_ref": strProp("Optional previous credential_ref for BMC-side rollback"),
				"new_credential_ref":  strProp("Optional explicit new credential_ref"),
				"verify_login":        boolProp("Verify BMC login after rotation (default true)"),
			}, []string{"job_id"}),
		},
		{
			Name:        "redfish_cert",
			Description: "Inspect, generate a CSR for, or install a BMC TLS certificate on a leased job.",
			InputSchema: objSchema(map[string]any{
				"action":       strProp("cert_inspect | cert_csr | cert_install"),
				"job_id":       strProp("Active job ID"),
				"common_name":  strProp("Certificate CN (for cert_csr)"),
				"cert_pem":     strProp("Signed PEM certificate (for cert_install)"),
				"cert_blob_id": strProp("Blob ID containing signed PEM cert (for cert_install)"),
			}, []string{"action", "job_id"}),
		},
		{
			Name:        "vendor_manage",
			Description: "List, inspect, read schema, validate, match, upsert, or delete vendor behavior profiles across Layer 0 builtin and Layer 2 local overlays.",
			InputSchema: objSchema(map[string]any{
				"action":      strProp("list | get | schema | validate | match | put | delete"),
				"id":          strProp("Vendor profile ID (for get, put, delete)"),
				"layer":       strProp("Optional layer filter for list (builtin | local)"),
				"profile":     objProp("Vendor profile JSON object for validate or put"),
				"fingerprint": objProp("Redfish fingerprint JSON object for match"),
			}, []string{"action"}),
		},
	}
}

func objSchema(props map[string]any, required []string) map[string]any {
	s := map[string]any{
		"type":       "object",
		"properties": props,
	}
	if len(required) > 0 {
		s["required"] = required
	}
	return s
}

func strProp(desc string) map[string]any {
	return map[string]any{"type": "string", "description": desc}
}

func boolProp(desc string) map[string]any {
	return map[string]any{"type": "boolean", "description": desc}
}

func objProp(desc string) map[string]any {
	return map[string]any{"type": "object", "description": desc}
}

func strArrayProp(desc string) map[string]any {
	return map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": desc}
}

func intProp(desc string) map[string]any {
	return map[string]any{"type": "integer", "description": desc}
}

func arrayObjProp(desc string) map[string]any {
	return map[string]any{"type": "array", "items": map[string]any{"type": "object"}, "description": desc}
}

func decodeToolArgs(raw json.RawMessage, dst any) error {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return nil
	}
	if err := json.Unmarshal(raw, dst); err != nil {
		return fmt.Errorf("%w: invalid arguments: %w", primitives.ErrValidation, err)
	}
	return nil
}

func parseToolDuration(raw string, def time.Duration) time.Duration {
	if s := strings.TrimSpace(raw); s != "" {
		if d, err := time.ParseDuration(s); err == nil && d > 0 {
			return d
		}
	}
	return def
}

func mcpToolPermission(name string) string {
	switch name {
	case "whoami":
		return ""
	case "device_manage":
		return ""
	case "job_manage":
		return ""
	case "redfish_request", "console":
		return ""
	case "events_wait":
		return auth.PermEventRead
	case "attest_verify":
		return ""
	case "sanitize":
		return ""
	case "cc_manage":
		return auth.PermSecurityAttest
	case "doctor_check":
		return ""
	case "redfish_cert", "redfish_rotate_password":
		return ""
	case "vendor_manage":
		return ""
	case "audit_query":
		return auth.PermAuditRead
	default:
		return auth.PermJobManage
	}
}

func (s *Server) callMCPTool(ctx context.Context, name string, rawArgs json.RawMessage) (res any, found bool, err error) {
	if perm := mcpToolPermission(name); perm != "" {
		if p, ok := auth.PrincipalFromContext(ctx); ok && !p.HasPermission(perm) {
			return nil, true, fmt.Errorf("%w: missing permission %s", primitives.ErrPolicyBlocked, perm)
		}
	}
	switch name {
	case "whoami":
		p, ok := auth.PrincipalFromContext(ctx)
		if !ok {
			return nil, true, fmt.Errorf("%w: unauthorized", primitives.ErrPolicyBlocked)
		}
		return p, true, nil
	case "device_manage":
		res, err = s.mcpDeviceManage(ctx, rawArgs)
	case "job_manage":
		res, err = s.mcpJobManage(ctx, rawArgs)
	case "events_wait":
		res, err = s.mcpEventsWait(ctx, rawArgs)
	case "redfish_request":
		res, err = s.mcpRedfishRequest(ctx, rawArgs)
	case "redfish_power":
		res, err = s.mcpRedfishPower(ctx, rawArgs)
	case "redfish_boot_override":
		res, err = s.mcpRedfishBootOverride(ctx, rawArgs)
	case "redfish_push_firmware":
		res, err = s.mcpRedfishPushFirmware(ctx, rawArgs)
	case "blob_stage":
		res, err = s.mcpBlobStage(ctx, rawArgs)
	case "media_manage":
		res, err = s.mcpMediaManage(ctx, rawArgs)
	case "console":
		res, err = s.mcpConsole(ctx, rawArgs)
	case "guest_boot_live":
		res, err = s.mcpGuestBootLive(ctx, rawArgs)
	case "guest_rpc":
		res, err = s.mcpGuestRPC(ctx, rawArgs)
	case "verify":
		res, err = s.mcpVerify(ctx, rawArgs)
	case "secure_boot":
		res, err = s.mcpSecureBoot(ctx, rawArgs)
	case "attest_verify":
		res, err = s.mcpAttestVerify(ctx, rawArgs)
	case "sanitize":
		res, err = s.mcpSanitize(ctx, rawArgs)
	case "cc_manage":
		res, err = s.mcpCCManage(ctx, rawArgs)
	case "doctor_check":
		res, err = s.mcpDoctorOrBackup(ctx, rawArgs)
	case "redfish_cert":
		res, err = s.mcpRedfishCert(ctx, rawArgs)
	case "redfish_rotate_password":
		res, err = s.mcpRedfishRotatePassword(ctx, rawArgs)
	case "vendor_manage":
		res, err = s.mcpVendorManage(ctx, rawArgs)
	case "audit_query":
		res, err = s.mcpAuditQuery(ctx, rawArgs)
	default:
		return nil, false, nil
	}
	return res, true, err
}

func (s *Server) mcpDeviceList(ctx context.Context, raw json.RawMessage) (any, error) {
	if s.directory == nil {
		return nil, fmt.Errorf("%w: device directory is not configured", primitives.ErrDraining)
	}
	var args struct {
		DeviceID string `json:"device_id"`
		Limit    int    `json:"limit"`
		Cursor   string `json:"cursor"`
	}
	if err := decodeToolArgs(raw, &args); err != nil {
		return nil, err
	}
	if id := strings.TrimSpace(args.DeviceID); id != "" {
		resolved, err := s.directory.ResolveDeviceID(ctx, id)
		if err != nil {
			return nil, err
		}
		d, err := s.directory.GetDevice(ctx, resolved)
		if err != nil {
			return nil, err
		}
		if p, ok := auth.PrincipalFromContext(ctx); ok && !p.MatchesDevice(d.Labels) {
			return nil, fmt.Errorf("%w: device %q is outside principal scope", primitives.ErrPolicyBlocked, d.ID)
		}
		return map[string]any{"devices": []primitives.GuideDeviceSummary{toGuideDeviceSummary(d)}}, nil
	}
	limit := sqlite.ClampPageLimit(args.Limit, sqlite.DefaultPageLimit)
	p, hasPrincipal := auth.PrincipalFromContext(ctx)
	out := make([]primitives.GuideDeviceSummary, 0, limit)
	cursor := strings.TrimSpace(args.Cursor)
	next := ""
	for len(out) < limit {
		page, err := s.directory.ListDevicesPage(ctx, directory.ListPageQuery{Limit: limit, Cursor: cursor})
		if err != nil {
			return nil, err
		}
		hasMoreOnPage := false
		for i, d := range page.Devices {
			if hasPrincipal && !p.MatchesDevice(d.Labels) {
				continue
			}
			out = append(out, toGuideDeviceSummary(d))
			if len(out) >= limit {
				for _, rem := range page.Devices[i+1:] {
					if !hasPrincipal || p.MatchesDevice(rem.Labels) {
						hasMoreOnPage = true
						break
					}
				}
				break
			}
		}
		if len(out) >= limit {
			if hasMoreOnPage || page.NextCursor != "" {
				tok, encErr := sqlite.EncodeCursor(out[len(out)-1].ID)
				if encErr != nil {
					return nil, encErr
				}
				next = tok
			} else {
				next = ""
			}
			break
		}
		if page.NextCursor == "" {
			next = ""
			break
		}
		cursor = page.NextCursor
	}
	return map[string]any{"devices": out, "next_cursor": next}, nil
}

func (s *Server) mcpJobList(ctx context.Context, raw json.RawMessage) (any, error) {
	if s.primitives == nil {
		return nil, fmt.Errorf("%w: primitives kernel is not configured", primitives.ErrDraining)
	}
	var args struct {
		DeviceID string `json:"device_id"`
		Limit    int    `json:"limit"`
		Cursor   string `json:"cursor"`
	}
	if err := decodeToolArgs(raw, &args); err != nil {
		return nil, err
	}
	limit := sqlite.ClampPageLimit(args.Limit, sqlite.DefaultPageLimit)
	out := make([]primitives.AgentJob, 0, limit)
	cursor := strings.TrimSpace(args.Cursor)
	next := ""
	for len(out) < limit {
		page, err := s.primitives.ListJobsPage(primitives.JobListQuery{
			DeviceID: strings.TrimSpace(args.DeviceID),
			Limit:    limit,
			Cursor:   cursor,
		})
		if err != nil {
			return nil, err
		}
		hasMoreOnPage := false
		for i, j := range page.Jobs {
			if s.primitives.AuthorizeDevice(ctx, j.DeviceID) != nil {
				continue
			}
			out = append(out, j)
			if len(out) >= limit {
				for _, rem := range page.Jobs[i+1:] {
					if s.primitives.AuthorizeDevice(ctx, rem.DeviceID) == nil {
						hasMoreOnPage = true
						break
					}
				}
				break
			}
		}
		if len(out) >= limit {
			if hasMoreOnPage || page.NextCursor != "" {
				last := out[len(out)-1]
				tok, encErr := sqlite.EncodeCursor(sqlite.FormatTimestamp(last.CreatedAt), last.ID)
				if encErr != nil {
					return nil, encErr
				}
				next = tok
			} else {
				next = ""
			}
			break
		}
		if page.NextCursor == "" {
			next = ""
			break
		}
		cursor = page.NextCursor
	}
	return map[string]any{"jobs": out, "next_cursor": next, "latest_seq": s.primitives.Events().LatestSeq()}, nil
}

func (s *Server) mcpDeviceSetState(ctx context.Context, raw json.RawMessage) (any, error) {
	if s.directory == nil {
		return nil, fmt.Errorf("%w: device directory is not configured", primitives.ErrDraining)
	}
	var args struct {
		DeviceID          string `json:"device_id"`
		State             string `json:"state"`
		MaintenanceMode   *bool  `json:"maintenance_mode"`
		MaintenanceReason string `json:"maintenance_reason"`
	}
	if err := decodeToolArgs(raw, &args); err != nil {
		return nil, err
	}
	id := strings.TrimSpace(args.DeviceID)
	if id == "" {
		return nil, fmt.Errorf("%w: device_id is required", primitives.ErrValidation)
	}
	resolved, err := s.directory.ResolveDeviceID(ctx, id)
	if err != nil {
		if errors.Is(err, directory.ErrNotFound) {
			return nil, fmt.Errorf("%w: device not found: %s", primitives.ErrNotFound, id)
		}
		return nil, err
	}
	dev, err := s.directory.GetDevice(ctx, resolved)
	if err != nil {
		return nil, err
	}
	if p, ok := auth.PrincipalFromContext(ctx); ok && !p.MatchesDevice(dev.Labels) {
		return nil, fmt.Errorf("%w: device %q is outside principal scope", primitives.ErrPolicyBlocked, dev.ID)
	}
	if st := strings.TrimSpace(args.State); st != "" {
		ls := models.LifecycleState(strings.ToLower(st))
		if !models.IsValidRestingState(ls) {
			return nil, fmt.Errorf("%w: invalid lifecycle state: %s", primitives.ErrValidation, st)
		}
		dev.LifecycleState = ls
	}
	if args.MaintenanceMode != nil {
		dev.MaintenanceMode = *args.MaintenanceMode
		if !dev.MaintenanceMode {
			dev.MaintenanceReason = ""
		} else if reason := strings.TrimSpace(args.MaintenanceReason); reason != "" {
			dev.MaintenanceReason = reason
		}
	} else if reason := strings.TrimSpace(args.MaintenanceReason); reason != "" && dev.MaintenanceMode {
		dev.MaintenanceReason = reason
	}
	if _, err := s.directory.UpsertDevice(ctx, dev); err != nil {
		return nil, err
	}
	return toGuideDeviceSummary(dev), nil
}

func (s *Server) mcpJobStart(ctx context.Context, raw json.RawMessage) (any, error) {
	var args struct {
		DeviceID                string `json:"device_id"`
		BMCEndpoint             string `json:"bmc_endpoint"`
		SystemID                string `json:"system_id"`
		SerialTarget            string `json:"serial_target"`
		Intent                  string `json:"intent"`
		AllowDisruptive         bool   `json:"allow_disruptive"`
		AllowDestructive        bool   `json:"allow_destructive"`
		AllowSanitize           bool   `json:"allow_sanitize"`
		AllowCredentialMutation bool   `json:"allow_credential_mutation"`
		MaintenanceOverride     bool   `json:"maintenance_override"`
		IdempotencyKey          string `json:"idempotency_key"`
	}
	if err := decodeToolArgs(raw, &args); err != nil {
		return nil, err
	}
	var traceID, parentSpanID string
	if lf := observability.LogFieldsFromContext(ctx); lf.TraceID != "" {
		traceID = lf.TraceID
		parentSpanID = lf.SpanID
	}
	return s.primitives.StartJob(ctx, primitives.StartJobInput{
		DeviceID:                args.DeviceID,
		BMCEndpoint:             args.BMCEndpoint,
		SystemID:                args.SystemID,
		SerialTarget:            args.SerialTarget,
		Intent:                  args.Intent,
		AllowDisruptive:         args.AllowDisruptive,
		AllowDestructive:        args.AllowDestructive,
		AllowSanitize:           args.AllowSanitize,
		AllowCredentialMutation: args.AllowCredentialMutation,
		MaintenanceOverride:     args.MaintenanceOverride,
		IdempotencyKey:          args.IdempotencyKey,
		TraceID:                 traceID,
		ParentSpanID:            parentSpanID,
	})
}

func (s *Server) mcpJobStatus(ctx context.Context, raw json.RawMessage) (any, error) {
	var args struct {
		JobID string `json:"job_id"`
	}
	if err := decodeToolArgs(raw, &args); err != nil {
		return nil, err
	}
	if err := s.primitives.AuthorizeJob(ctx, args.JobID); err != nil {
		return nil, err
	}
	return s.primitives.GetJob(args.JobID)
}

func (s *Server) mcpJobComplete(ctx context.Context, raw json.RawMessage) (any, error) {
	var args struct {
		JobID      string `json:"job_id"`
		Summary    string `json:"summary"`
		HoldRescue bool   `json:"hold_rescue"`
	}
	if err := decodeToolArgs(raw, &args); err != nil {
		return nil, err
	}
	return s.primitives.CompleteJob(ctx, args.JobID, args.Summary, args.HoldRescue)
}

func (s *Server) mcpJobCancel(ctx context.Context, raw json.RawMessage) (any, error) {
	var args struct {
		JobID  string `json:"job_id"`
		Reason string `json:"reason"`
	}
	if err := decodeToolArgs(raw, &args); err != nil {
		return nil, err
	}
	return s.primitives.CancelJob(ctx, args.JobID, args.Reason)
}

func (s *Server) mcpEventsWait(ctx context.Context, raw json.RawMessage) (any, error) {
	var args struct {
		JobID    string   `json:"job_id"`
		DeviceID string   `json:"device_id"`
		AfterSeq uint64   `json:"after_seq"`
		Types    []string `json:"types"`
		Until    []string `json:"until"`
		Timeout  string   `json:"timeout"`
		Limit    int      `json:"limit"`
	}
	if err := decodeToolArgs(raw, &args); err != nil {
		return nil, err
	}
	jobID := strings.TrimSpace(args.JobID)
	devID := strings.TrimSpace(args.DeviceID)
	if err := authorizeEventQuery(ctx, s.primitives, jobID, devID); err != nil {
		return nil, err
	}
	if len(args.Until) > 0 {
		waitCtx, cancel := context.WithTimeout(ctx, parseToolDuration(args.Timeout, 60*time.Second))
		defer cancel()
		res, err := s.primitives.Events().Wait(waitCtx, eventlog.WaitFilter{
			JobID:    jobID,
			DeviceID: devID,
			AfterSeq: args.AfterSeq,
			Types:    args.Types,
			Until:    args.Until,
			Limit:    args.Limit,
		})
		if err != nil {
			return nil, err
		}
		res.Events = filterAuthorizedEvents(ctx, s.primitives, res.Events)
		return res, nil
	}
	res, err := s.primitives.Events().Since(ctx, eventlog.SinceFilter{
		JobID:    jobID,
		DeviceID: devID,
		AfterSeq: args.AfterSeq,
		Types:    args.Types,
		Limit:    args.Limit,
	})
	if err != nil {
		return nil, err
	}
	res.Events = filterAuthorizedEvents(ctx, s.primitives, res.Events)
	return res, nil
}

func (s *Server) mcpRedfishRequest(ctx context.Context, raw json.RawMessage) (any, error) {
	var args struct {
		Action            string          `json:"action"`
		JobID             string          `json:"job_id"`
		Method            string          `json:"method"`
		Path              string          `json:"path"`
		Body              json.RawMessage `json:"body"`
		TaskURI           string          `json:"task_uri"`
		BMCRebootExpected bool            `json:"bmc_reboot_expected"`
		Timeout           string          `json:"timeout"`
		BIOSAttributes    []string        `json:"bios_attributes"`
	}
	if err := decodeToolArgs(raw, &args); err != nil {
		return nil, err
	}
	switch strings.ToLower(strings.TrimSpace(args.Action)) {
	case "map":
		if err := requireMCPPermission(ctx, auth.PermJobRead); err != nil {
			return nil, err
		}
		return s.primitives.RedfishMap(ctx, args.JobID)
	case "capabilities":
		if err := requireMCPPermission(ctx, auth.PermJobRead); err != nil {
			return nil, err
		}
		return s.primitives.RedfishCapabilities(ctx, args.JobID, args.BIOSAttributes)
	}
	if err := requireMCPPermission(ctx, auth.PermJobManage); err != nil {
		return nil, err
	}
	if taskURI := strings.TrimSpace(args.TaskURI); taskURI != "" {
		waitCtx, cancel := context.WithTimeout(ctx, parseToolDuration(args.Timeout, 10*time.Minute))
		defer cancel()
		task, err := s.primitives.RedfishWaitTask(waitCtx, args.JobID, taskURI, args.BMCRebootExpected, 2*time.Second)
		if err != nil {
			return nil, err
		}
		return map[string]any{"task": task, "latest_seq": s.primitives.Events().LatestSeq()}, nil
	}
	resp, seq, err := s.primitives.RedfishRequest(ctx, args.JobID, redfish.RawHTTPRequest{
		Method: args.Method,
		Path:   args.Path,
		Body:   args.Body,
	})
	if err != nil {
		return nil, err
	}
	return map[string]any{"response": resp, "latest_seq": seq}, nil
}

func (s *Server) mcpRedfishPower(ctx context.Context, raw json.RawMessage) (any, error) {
	var args struct {
		JobID     string `json:"job_id"`
		ResetType string `json:"reset_type"`
	}
	if err := decodeToolArgs(raw, &args); err != nil {
		return nil, err
	}
	return s.primitives.RedfishPower(ctx, args.JobID, primitives.RedfishPowerRequest{
		ResetType: args.ResetType,
	})
}

func (s *Server) mcpRedfishBootOverride(ctx context.Context, raw json.RawMessage) (any, error) {
	var args struct {
		JobID   string `json:"job_id"`
		Target  string `json:"target"`
		Enabled string `json:"enabled"`
	}
	if err := decodeToolArgs(raw, &args); err != nil {
		return nil, err
	}
	return s.primitives.RedfishBootOverride(ctx, args.JobID, primitives.RedfishBootOverrideRequest{
		Target:  args.Target,
		Enabled: args.Enabled,
	})
}

func (s *Server) mcpRedfishPushFirmware(ctx context.Context, raw json.RawMessage) (any, error) {
	var args struct {
		JobID     string   `json:"job_id"`
		BlobID    string   `json:"blob_id"`
		PushURI   string   `json:"push_uri"`
		Targets   []string `json:"targets"`
		ApplyTime string   `json:"apply_time"`
		ForceRaw  bool     `json:"force_raw"`
		Timeout   string   `json:"timeout"`
	}
	if err := decodeToolArgs(raw, &args); err != nil {
		return nil, err
	}
	pushCtx, cancel := context.WithTimeout(ctx, parseToolDuration(args.Timeout, 15*time.Minute))
	defer cancel()
	return s.primitives.RedfishPushFirmware(pushCtx, args.JobID, primitives.RedfishPushFirmwareRequest{
		BlobID:    args.BlobID,
		PushURI:   args.PushURI,
		Targets:   args.Targets,
		ApplyTime: args.ApplyTime,
		ForceRaw:  args.ForceRaw,
	})
}

func (s *Server) mcpBlobStage(ctx context.Context, raw json.RawMessage) (any, error) {
	var args struct {
		Action        string `json:"action"`
		JobID         string `json:"job_id"`
		Source        string `json:"source"`
		SHA256        string `json:"sha256"`
		Passthrough   bool   `json:"passthrough"`
		Filename      string `json:"filename"`
		Content       string `json:"content"`
		ContentBase64 string `json:"content_base64"`
		Secret        bool   `json:"secret"`
		ImageRef      string `json:"image_ref"`
		BlobID        string `json:"blob_id"`
		ReadPath      string `json:"read_path"`
	}
	if err := decodeToolArgs(raw, &args); err != nil {
		return nil, err
	}
	switch strings.ToLower(strings.TrimSpace(args.Action)) {
	case "list":
		return map[string]any{"blobs": s.primitives.Blobs().List()}, nil
	case "put":
		var data []byte
		if args.ContentBase64 != "" {
			b, err := base64.StdEncoding.DecodeString(args.ContentBase64)
			if err != nil {
				return nil, fmt.Errorf("%w: invalid content_base64: %w", primitives.ErrValidation, err)
			}
			data = b
		} else {
			data = []byte(args.Content)
		}
		meta, err := s.primitives.BlobPut(ctx, args.JobID, args.Filename, data, args.Secret)
		if err != nil {
			return nil, err
		}
		return map[string]any{"blob": meta, "latest_seq": s.primitives.Events().LatestSeq()}, nil
	case "fetch":
		meta, err := s.primitives.BlobFetchWithOptions(ctx, blobstore.FetchRequest{
			JobID:          args.JobID,
			Source:         args.Source,
			ExpectedSHA256: args.SHA256,
			Filename:       args.Filename,
			Passthrough:    args.Passthrough,
		})
		if err != nil {
			return nil, err
		}
		return map[string]any{"blob": meta, "latest_seq": s.primitives.Events().LatestSeq()}, nil
	case "expose":
		if err := s.primitives.AuthorizeJob(ctx, args.JobID); err != nil {
			return nil, err
		}
		u, exp, err := s.primitives.BlobExpose(ctx, args.JobID, args.BlobID, args.Filename)
		if err != nil {
			return nil, err
		}
		return map[string]any{"url": u, "exposure": exp}, nil
	case "inspect_iso":
		idx, fileText, err := s.primitives.BlobInspectISO(args.BlobID, args.ReadPath)
		if err != nil {
			return nil, err
		}
		out := map[string]any{"index": idx}
		if args.ReadPath != "" {
			out["read_path"] = args.ReadPath
			out["content"] = fileText
		}
		return out, nil
	case "evict":
		if err := s.primitives.BlobEvict(args.BlobID); err != nil {
			return nil, err
		}
		return map[string]any{"evicted": true, "blob_id": args.BlobID}, nil
	default:
		return nil, fmt.Errorf("%w: invalid blob_stage action %q (want fetch|put|expose|list|inspect_iso|evict)", primitives.ErrValidation, args.Action)
	}
}

func (s *Server) mcpMediaManage(ctx context.Context, raw json.RawMessage) (any, error) {
	var args struct {
		JobID    string                   `json:"job_id"`
		Action   string                   `json:"action"`
		Base     string                   `json:"base"`
		Overlays []primitives.OverlaySpec `json:"overlays"`
		Label    string                   `json:"label"`
		ImageURL string                   `json:"image_url"`
		BootOnce bool                     `json:"boot_once"`
	}
	if err := decodeToolArgs(raw, &args); err != nil {
		return nil, err
	}
	switch strings.ToLower(strings.TrimSpace(args.Action)) {
	case "compose_iso":
		return s.primitives.ComposeISO(ctx, primitives.ComposeISORequest{
			JobID:       args.JobID,
			Base:        args.Base,
			Overlays:    args.Overlays,
			VolumeLabel: args.Label,
		})
	case "insert":
		seq, err := s.primitives.MediaInsert(ctx, args.JobID, args.ImageURL, args.BootOnce)
		if err != nil {
			return nil, err
		}
		return map[string]any{"inserted": true, "latest_seq": seq}, nil
	case "eject":
		seq, err := s.primitives.MediaEject(ctx, args.JobID)
		if err != nil {
			return nil, err
		}
		return map[string]any{"ejected": true, "latest_seq": seq}, nil
	default:
		return nil, fmt.Errorf("%w: invalid media_manage action %q (want compose_iso|insert|eject)", primitives.ErrValidation, args.Action)
	}
}

func (s *Server) mcpGuestBootLive(ctx context.Context, raw json.RawMessage) (any, error) {
	var args struct {
		JobID        string                    `json:"job_id"`
		Base         string                    `json:"base"`
		Overlays     []primitives.OverlaySpec  `json:"overlays"`
		SerialTarget string                    `json:"serial_target"`
		Transport    string                    `json:"transport"`
		BootDelivery string                    `json:"boot_delivery"`
		Network      *agent.GuestNetworkConfig `json:"network"`
		Timeout      string                    `json:"timeout"`
	}
	if err := decodeToolArgs(raw, &args); err != nil {
		return nil, err
	}
	bootCtx, cancel := context.WithTimeout(ctx, parseToolDuration(args.Timeout, 5*time.Minute))
	defer cancel()
	return s.primitives.GuestBootLive(bootCtx, primitives.GuestBootLiveRequest{
		JobID:        args.JobID,
		Base:         args.Base,
		Overlays:     args.Overlays,
		SerialTarget: args.SerialTarget,
		Transport:    args.Transport,
		BootDelivery: args.BootDelivery,
		Network:      args.Network,
		TimeoutStr:   args.Timeout,
	})
}

func (s *Server) mcpGuestRPC(ctx context.Context, raw json.RawMessage) (any, error) {
	var args struct {
		JobID         string            `json:"job_id"`
		Method        string            `json:"method"`
		Command       string            `json:"command"`
		Args          []string          `json:"args"`
		Env           map[string]string `json:"env"`
		ContainerTar  string            `json:"container_tar"`
		Source        string            `json:"source"`
		Target        string            `json:"target"`
		Path          string            `json:"path"`
		Content       string            `json:"content"`
		ContentBase64 string            `json:"content_base64"`
		MaxBytes      int64             `json:"max_bytes"`
		FirmwareFlash bool              `json:"firmware_flash"`
		SerialTarget  string            `json:"serial_target"`
		Timeout       string            `json:"timeout"`
	}
	if err := decodeToolArgs(raw, &args); err != nil {
		return nil, err
	}
	b64 := args.ContentBase64
	if b64 == "" && args.Content != "" {
		b64 = base64.StdEncoding.EncodeToString([]byte(args.Content))
	}
	rpcCtx, cancel := context.WithTimeout(ctx, parseToolDuration(args.Timeout, 15*time.Minute))
	defer cancel()
	resp, seq, err := s.primitives.CallGuestRPC(rpcCtx, args.JobID, agent.GuestRPCRequest{
		Method:        args.Method,
		Command:       args.Command,
		Args:          args.Args,
		Env:           args.Env,
		ContainerTar:  args.ContainerTar,
		Source:        args.Source,
		Target:        args.Target,
		Path:          args.Path,
		ContentBase64: b64,
		MaxBytes:      args.MaxBytes,
		Timeout:       args.Timeout,
	}, args.FirmwareFlash, args.SerialTarget)
	if err != nil {
		return nil, err
	}
	return map[string]any{"response": resp, "latest_seq": seq}, nil
}

func (s *Server) mcpConsoleScreenshot(ctx context.Context, raw json.RawMessage) (any, error) {
	var args struct {
		JobID     string `json:"job_id"`
		Kind      string `json:"kind"`
		Ephemeral bool   `json:"ephemeral"`
	}
	if err := decodeToolArgs(raw, &args); err != nil {
		return nil, err
	}
	res, err := s.primitives.ConsoleScreenshotWithOptions(ctx, args.JobID, redfish.ScreenshotKind(args.Kind), true, args.Ephemeral)
	if err != nil {
		return nil, err
	}
	meta := map[string]any{
		"blob":       res.Blob,
		"vendor":     res.Vendor,
		"kind":       res.Kind,
		"source":     res.Source,
		"media_type": res.MediaType,
		"latest_seq": res.LatestSeq,
	}
	metaJSON, err := json.Marshal(meta)
	if err != nil {
		return nil, err
	}
	mime := res.MediaType
	if mime == "" {
		mime = "image/png"
	}
	return mcpRichResult{
		content: []mcpToolContent{
			{Type: "text", Text: string(metaJSON)},
			{Type: "image", Data: res.ImageBase64, MimeType: mime},
		},
	}, nil
}

func (s *Server) mcpVerify(ctx context.Context, raw json.RawMessage) (any, error) {
	var args struct {
		JobID        string                  `json:"job_id"`
		Kind         string                  `json:"kind"`
		Path         string                  `json:"path"`
		Expectations map[string]string       `json:"expectations"`
		Checks       []agent.InbandCheckSpec `json:"checks"`
		SerialTarget string                  `json:"serial_target"`
		Scheme       string                  `json:"scheme"`
		SOLPattern   string                  `json:"sol_pattern"`
		Params       map[string]any          `json:"params"`
	}
	if err := decodeToolArgs(raw, &args); err != nil {
		return nil, err
	}
	var (
		a   primitives.VerificationAssertion
		err error
	)
	switch strings.ToLower(strings.TrimSpace(args.Kind)) {
	case "bmc_hygiene":
		a, err = s.primitives.VerifyBMCHygiene(ctx, args.JobID)
	case "redfish":
		a, err = s.primitives.VerifyRedfish(ctx, args.JobID, args.Path, args.Expectations)
	case "inband":
		a, err = s.primitives.VerifyInband(ctx, args.JobID, args.Checks, args.SerialTarget)
	case "boot_evidence":
		a, err = s.primitives.VerifyBootEvidence(ctx, args.JobID, args.Scheme, args.SOLPattern, args.Params)
	default:
		return nil, fmt.Errorf("%w: invalid verify kind %q (want bmc_hygiene|redfish|inband|boot_evidence)", primitives.ErrValidation, args.Kind)
	}
	if err != nil {
		return nil, err
	}
	return map[string]any{"assertion": a, "latest_seq": s.primitives.Events().LatestSeq()}, nil
}

func (s *Server) mcpSecureBoot(ctx context.Context, raw json.RawMessage) (any, error) {
	var args struct {
		JobID         string `json:"job_id"`
		Action        string `json:"action"`
		ResetKeysType string `json:"reset_keys_type"`
		Database      string `json:"database"`
		CertPEM       string `json:"cert_pem"`
		CertID        string `json:"cert_id"`
	}
	if err := decodeToolArgs(raw, &args); err != nil {
		return nil, err
	}
	return s.primitives.RedfishSecureBoot(ctx, args.JobID, primitives.RedfishSecureBootRequest{
		Action:        args.Action,
		ResetKeysType: args.ResetKeysType,
		Database:      args.Database,
		CertPEM:       args.CertPEM,
		CertID:        args.CertID,
	})
}

func (s *Server) mcpAttestVerify(ctx context.Context, raw json.RawMessage) (any, error) {
	var args struct {
		Action            string          `json:"action"`
		JobID             string          `json:"job_id"`
		PolicyID          string          `json:"policy_id"`
		ReceiptID         string          `json:"receipt_id"`
		PCRBank           string          `json:"pcr_bank"`
		DeviceID          string          `json:"device_id"`
		Limit             int             `json:"limit"`
		Cursor            string          `json:"cursor"`
		RequireSecureBoot bool            `json:"require_secure_boot"`
		Policy            json.RawMessage `json:"policy"`
	}
	if err := decodeToolArgs(raw, &args); err != nil {
		return nil, err
	}
	switch strings.ToLower(strings.TrimSpace(args.Action)) {
	case "attest_tpm":
		if err := requireMCPPermission(ctx, auth.PermSecurityAttest); err != nil {
			return nil, err
		}
		var inline *attest.Policy
		if len(args.Policy) > 0 {
			var pol attest.Policy
			if err := json.Unmarshal(args.Policy, &pol); err != nil {
				return nil, fmt.Errorf("%w: invalid policy: %w", primitives.ErrValidation, err)
			}
			inline = &pol
		}
		rec, seq, err := s.primitives.AttestTPM(ctx, args.JobID, primitives.AttestTPMRequest{
			PolicyID: args.PolicyID,
			Policy:   inline,
			PCRBank:  args.PCRBank,
		})
		if err != nil {
			return nil, err
		}
		return map[string]any{"receipt": rec, "latest_seq": seq}, nil
	case "verify_cc":
		if err := requireMCPPermission(ctx, auth.PermSecurityAttest); err != nil {
			return nil, err
		}
		var inline *attest.Policy
		if len(args.Policy) > 0 {
			var pol attest.Policy
			if err := json.Unmarshal(args.Policy, &pol); err != nil {
				return nil, fmt.Errorf("%w: invalid policy: %w", primitives.ErrValidation, err)
			}
			inline = &pol
		}
		return s.primitives.VerifyConfidentialCompute(ctx, args.JobID, primitives.VerifyConfidentialComputeRequest{
			PolicyID:          args.PolicyID,
			Policy:            inline,
			RequireSecureBoot: args.RequireSecureBoot,
		})
	case "list_receipts":
		if err := requireMCPPermission(ctx, auth.PermSecurityAttestRead); err != nil {
			return nil, err
		}
		page, err := s.listAuthorizedAttestReceipts(ctx, args.DeviceID, args.JobID, args.Limit, args.Cursor)
		if err != nil {
			return nil, err
		}
		return map[string]any{"receipts": page.Receipts, "next_cursor": page.NextCursor}, nil
	case "get_receipt":
		if err := requireMCPPermission(ctx, auth.PermSecurityAttestRead); err != nil {
			return nil, err
		}
		rec, err := s.primitives.AttestStore().GetReceipt(ctx, args.ReceiptID)
		if err != nil {
			return nil, err
		}
		if rec.DeviceID != "" {
			if err := s.primitives.AuthorizeDevice(ctx, rec.DeviceID); err != nil {
				return nil, err
			}
		}
		return rec, nil
	default:
		return nil, fmt.Errorf("%w: unknown attest_verify action %q", primitives.ErrValidation, args.Action)
	}
}

func (s *Server) mcpSanitize(ctx context.Context, raw json.RawMessage) (any, error) {
	var args struct {
		Action          string `json:"action"`
		JobID           string `json:"job_id"`
		CertID          string `json:"cert_id"`
		DeviceID        string `json:"device_id"`
		Limit           int    `json:"limit"`
		Cursor          string `json:"cursor"`
		Level           string `json:"level"`
		Method          string `json:"method"`
		IncludePlatform bool   `json:"include_platform"`
		Format          string `json:"format"`
	}
	if err := decodeToolArgs(raw, &args); err != nil {
		return nil, err
	}
	switch strings.ToLower(strings.TrimSpace(args.Action)) {
	case "guest":
		if err := requireMCPPermission(ctx, auth.PermSecuritySanitize); err != nil {
			return nil, err
		}
		return s.primitives.GuestSanitize(ctx, args.JobID, primitives.GuestSanitizeRequest{
			Level:           args.Level,
			Method:          args.Method,
			IncludePlatform: args.IncludePlatform,
		})
	case "redfish":
		if err := requireMCPPermission(ctx, auth.PermSecuritySanitize); err != nil {
			return nil, err
		}
		return s.primitives.RedfishSanitize(ctx, args.JobID, primitives.RedfishSanitizeRequest{
			Level:           args.Level,
			IncludePlatform: args.IncludePlatform,
		})
	case "list_certs":
		if err := requireMCPPermission(ctx, auth.PermSecuritySanitizeRead); err != nil {
			return nil, err
		}
		page, err := s.listAuthorizedSanitizeCerts(ctx, args.DeviceID, args.JobID, args.Limit, args.Cursor)
		if err != nil {
			return nil, err
		}
		return map[string]any{"certificates": page.Certificates, "next_cursor": page.NextCursor}, nil
	case "get_cert":
		if err := requireMCPPermission(ctx, auth.PermSecuritySanitizeRead); err != nil {
			return nil, err
		}
		cert, err := s.primitives.SanitizeStore().Get(ctx, args.CertID)
		if err != nil {
			return nil, err
		}
		if cert.Device.DeviceID != "" {
			if err := s.primitives.AuthorizeDevice(ctx, cert.Device.DeviceID); err != nil {
				return nil, err
			}
		}
		if strings.EqualFold(args.Format, "markdown") {
			return map[string]any{"cert_id": cert.CertID, "markdown": sanitize.RenderMarkdown(cert)}, nil
		}
		return cert, nil
	default:
		return nil, fmt.Errorf("%w: unknown sanitize action %q", primitives.ErrValidation, args.Action)
	}
}

func (s *Server) mcpCCManage(ctx context.Context, raw json.RawMessage) (any, error) {
	var args struct {
		Action         string             `json:"action"`
		JobID          string             `json:"job_id"`
		Technology     string             `json:"technology"`
		Attributes     map[string]any     `json:"attributes"`
		Reboot         bool               `json:"reboot"`
		WaitForConfirm bool               `json:"wait_for_confirm"`
		PolicyID       string             `json:"policy_id"`
		Policy         *attest.Policy     `json:"policy"`
		Evidence       *cc.EvidenceBundle `json:"evidence"`
	}
	if err := decodeToolArgs(raw, &args); err != nil {
		return nil, err
	}
	switch strings.ToLower(strings.TrimSpace(args.Action)) {
	case "configure":
		return s.primitives.CCConfigure(ctx, args.JobID, primitives.CCConfigureRequest{
			Technology:     args.Technology,
			Attributes:     args.Attributes,
			Reboot:         args.Reboot,
			WaitForConfirm: args.WaitForConfirm,
		})
	case "probe":
		rep, seq, err := s.primitives.CCProbe(ctx, args.JobID, "")
		if err != nil {
			return nil, err
		}
		return map[string]any{"report": rep, "latest_seq": seq}, nil
	case "attest":
		rec, seq, err := s.primitives.CCAttest(ctx, args.JobID, primitives.CCAttestRequest{
			PolicyID: args.PolicyID,
			Policy:   args.Policy,
			Evidence: args.Evidence,
		})
		if err != nil {
			return nil, err
		}
		return map[string]any{"receipt": rec, "latest_seq": seq}, nil
	default:
		return nil, fmt.Errorf("%w: unknown cc_manage action %q", primitives.ErrValidation, args.Action)
	}
}

func (s *Server) mcpAuditQuery(ctx context.Context, raw json.RawMessage) (any, error) {
	if s.auditStore == nil {
		return nil, fmt.Errorf("%w: audit store is not enabled on this server", primitives.ErrDraining)
	}
	var args struct {
		Principal string `json:"principal"`
		Device    string `json:"device"`
		Job       string `json:"job"`
		Action    string `json:"action"`
		Decision  string `json:"decision"`
		Limit     int    `json:"limit"`
		Cursor    string `json:"cursor"`
	}
	if err := decodeToolArgs(raw, &args); err != nil {
		return nil, err
	}
	page, err := s.auditStore.QueryPage(ctx, audit.QueryFilter{
		Principal: strings.TrimSpace(args.Principal),
		DeviceID:  strings.TrimSpace(args.Device),
		JobID:     strings.TrimSpace(args.Job),
		Action:    strings.TrimSpace(args.Action),
		Decision:  strings.TrimSpace(args.Decision),
		Limit:     args.Limit,
		Cursor:    strings.TrimSpace(args.Cursor),
	})
	if err != nil {
		return nil, err
	}
	return map[string]any{"events": page.Records, "next_cursor": page.NextCursor}, nil
}

func (s *Server) mcpRedfishCert(ctx context.Context, raw json.RawMessage) (any, error) {
	if s.primitives == nil {
		return nil, fmt.Errorf("%w: primitives kernel not configured", primitives.ErrDraining)
	}
	var args struct {
		Action     string `json:"action"`
		JobID      string `json:"job_id"`
		CommonName string `json:"common_name"`
		CertPEM    string `json:"cert_pem"`
		CertBlobID string `json:"cert_blob_id"`
	}
	if err := decodeToolArgs(raw, &args); err != nil {
		return nil, err
	}
	switch strings.ToLower(strings.TrimSpace(args.Action)) {
	case "cert_inspect":
		if err := requireMCPPermission(ctx, auth.PermJobRead); err != nil {
			return nil, err
		}
		return s.primitives.RedfishCertInspect(ctx, strings.TrimSpace(args.JobID))
	case "cert_csr":
		if err := requireMCPPermission(ctx, auth.PermDeviceAuthWrite); err != nil {
			return nil, err
		}
		return s.primitives.RedfishCertCSR(ctx, strings.TrimSpace(args.JobID), primitives.RedfishCertCSRRequest{
			CommonName: args.CommonName,
		})
	case "cert_install":
		if err := requireMCPPermission(ctx, auth.PermDeviceAuthWrite); err != nil {
			return nil, err
		}
		return s.primitives.RedfishCertInstall(ctx, strings.TrimSpace(args.JobID), primitives.RedfishCertInstallRequest{
			CertPEM:    args.CertPEM,
			CertBlobID: args.CertBlobID,
		})
	default:
		return nil, fmt.Errorf("%w: unknown redfish_cert action %q", primitives.ErrValidation, args.Action)
	}
}

func (s *Server) mcpDeviceManage(ctx context.Context, raw json.RawMessage) (any, error) {
	var args struct {
		Action string `json:"action"`
	}
	if err := decodeToolArgs(raw, &args); err != nil {
		return nil, err
	}
	switch strings.ToLower(strings.TrimSpace(args.Action)) {
	case "list", "get":
		if err := requireMCPPermission(ctx, auth.PermDeviceRead); err != nil {
			return nil, err
		}
		return s.mcpDeviceList(ctx, raw)
	case "upsert":
		if err := requireMCPPermission(ctx, auth.PermDeviceWrite); err != nil {
			return nil, err
		}
		return s.mcpDeviceUpsert(ctx, raw)
	case "delete":
		if err := requireMCPPermission(ctx, auth.PermDeviceDelete); err != nil {
			return nil, err
		}
		return s.mcpDeviceDelete(ctx, raw)
	case "set_state":
		if err := requireMCPPermission(ctx, auth.PermDeviceWrite); err != nil {
			return nil, err
		}
		return s.mcpDeviceSetState(ctx, raw)
	case "inventory":
		if err := requireMCPPermission(ctx, auth.PermObserveRead); err != nil {
			return nil, err
		}
		return s.mcpDeviceInventory(ctx, raw)
	case "credentials_get":
		if err := requireMCPPermission(ctx, auth.PermDeviceAuthRead); err != nil {
			return nil, err
		}
		return s.mcpDeviceCredentialsGet(ctx, raw)
	case "credentials_put":
		if err := requireMCPPermission(ctx, auth.PermDeviceAuthWrite); err != nil {
			return nil, err
		}
		return s.mcpDeviceCredentialsPut(ctx, raw)
	case "poll":
		if err := requireMCPPermission(ctx, auth.PermObservePoll); err != nil {
			return nil, err
		}
		return s.mcpDevicePoll(ctx, raw)
	default:
		return nil, fmt.Errorf("%w: unknown device_manage action %q", primitives.ErrValidation, args.Action)
	}
}

func (s *Server) mcpDeviceUpsert(ctx context.Context, raw json.RawMessage) (any, error) {
	if s.directory == nil {
		return nil, fmt.Errorf("%w: device directory is not configured", ErrNotConfigured)
	}
	var args createDeviceRequest
	if err := decodeToolArgs(raw, &args); err != nil {
		return nil, err
	}
	if err := validateCreateDevice(args.Name, args.Serial); err != nil {
		return nil, fmt.Errorf("%w: %s", primitives.ErrValidation, err.Error())
	}
	if err := validateLabels(args.Labels); err != nil {
		return nil, fmt.Errorf("%w: %s", primitives.ErrValidation, err.Error())
	}
	if p, ok := auth.PrincipalFromContext(ctx); ok {
		if !p.MatchesDevice(args.Labels) {
			return nil, fmt.Errorf("%w: device labels outside principal scope", primitives.ErrPolicyBlocked)
		}
		for _, candidate := range []string{strings.TrimSpace(args.Serial), strings.TrimSpace(args.Name)} {
			if candidate == "" {
				continue
			}
			existingID, rerr := s.directory.ResolveDeviceID(ctx, candidate)
			if rerr != nil {
				continue
			}
			existing, gerr := s.directory.GetDevice(ctx, existingID)
			if gerr == nil && !p.MatchesDevice(existing.Labels) {
				return nil, fmt.Errorf("%w: existing device outside principal scope", primitives.ErrPolicyBlocked)
			}
		}
	}
	d := models.DeviceIdentity{
		Name:           args.Name,
		Serial:         args.Serial,
		Vendor:         args.Vendor,
		Model:          args.Model,
		BMCIP:          args.BMCIP,
		CredentialRef:  args.CredentialRef,
		Labels:         maps.Clone(args.Labels),
		LifecycleState: models.StateDiscovered,
	}
	id, err := s.directory.UpsertDevice(ctx, d)
	if err != nil {
		return nil, err
	}
	d.ID = id
	return toGuideDeviceSummary(d), nil
}

func (s *Server) mcpDeviceDelete(ctx context.Context, raw json.RawMessage) (any, error) {
	if s.directory == nil {
		return nil, fmt.Errorf("%w: device directory is not configured", ErrNotConfigured)
	}
	var args struct {
		DeviceID string `json:"device_id"`
	}
	if err := decodeToolArgs(raw, &args); err != nil {
		return nil, err
	}
	id := strings.TrimSpace(args.DeviceID)
	if id == "" {
		return nil, fmt.Errorf("%w: device_id is required", primitives.ErrValidation)
	}
	resolved, err := s.directory.ResolveDeviceID(ctx, id)
	if err != nil {
		return nil, err
	}
	dev, err := s.directory.GetDevice(ctx, resolved)
	if err != nil {
		return nil, err
	}
	if p, ok := auth.PrincipalFromContext(ctx); ok && !p.MatchesDevice(dev.Labels) {
		return nil, fmt.Errorf("%w: device %q is outside principal scope", primitives.ErrPolicyBlocked, dev.ID)
	}
	if err := s.directory.DeleteDevice(ctx, resolved); err != nil {
		return nil, err
	}
	return map[string]any{"deleted": true, "device_id": resolved}, nil
}

func (s *Server) mcpDeviceCredentialsGet(ctx context.Context, raw json.RawMessage) (any, error) {
	if s.creds == nil {
		return nil, fmt.Errorf("%w: credentials store not configured", ErrNotConfigured)
	}
	var args struct {
		DeviceID      string `json:"device_id"`
		CredentialRef string `json:"credential_ref"`
	}
	if err := decodeToolArgs(raw, &args); err != nil {
		return nil, err
	}
	id := strings.TrimSpace(args.DeviceID)
	if id == "" {
		return nil, fmt.Errorf("%w: device_id is required", primitives.ErrValidation)
	}
	if err := s.authorizeMCPDevice(ctx, id); err != nil {
		return nil, err
	}
	return s.creds.Get(ctx, id, strings.TrimSpace(args.CredentialRef))
}

func (s *Server) mcpDeviceCredentialsPut(ctx context.Context, raw json.RawMessage) (any, error) {
	if s.creds == nil {
		return nil, fmt.Errorf("%w: credentials store not configured", ErrNotConfigured)
	}
	var args struct {
		DeviceID      string `json:"device_id"`
		Username      string `json:"username"`
		Password      string `json:"password"`
		BMCIP         string `json:"bmc_ip"`
		CredentialRef string `json:"credential_ref"`
	}
	if err := decodeToolArgs(raw, &args); err != nil {
		return nil, err
	}
	id := strings.TrimSpace(args.DeviceID)
	if id == "" {
		return nil, fmt.Errorf("%w: device_id is required", primitives.ErrValidation)
	}
	if err := s.authorizeMCPDevice(ctx, id); err != nil {
		return nil, err
	}
	req := DeviceCredentialsPut{
		Username:      args.Username,
		Password:      args.Password,
		BMCIP:         args.BMCIP,
		CredentialRef: args.CredentialRef,
	}
	if err := validateDeviceCredentialsPut(req); err != nil {
		return nil, fmt.Errorf("%w: %s", primitives.ErrValidation, err.Error())
	}
	return s.creds.Put(ctx, id, req)
}

func (s *Server) mcpDevicePoll(ctx context.Context, raw json.RawMessage) (any, error) {
	if s.poll == nil {
		return nil, fmt.Errorf("%w: device poll not configured", ErrNotConfigured)
	}
	var args struct {
		DeviceID    string `json:"device_id"`
		BMCEndpoint string `json:"bmc_endpoint"`
		BMCUsername string `json:"bmc_username"`
		BMCPassword string `json:"bmc_password"`
		SystemID    string `json:"system_id"`
	}
	if err := decodeToolArgs(raw, &args); err != nil {
		return nil, err
	}
	id := strings.TrimSpace(args.DeviceID)
	if id == "" {
		return nil, fmt.Errorf("%w: device_id is required", primitives.ErrValidation)
	}
	if err := s.authorizeMCPDevice(ctx, id); err != nil {
		return nil, err
	}
	req := DevicePollRequest{
		BMCEndpoint: args.BMCEndpoint,
		BMCUsername: args.BMCUsername,
		BMCPassword: args.BMCPassword,
		SystemID:    args.SystemID,
	}
	if (strings.TrimSpace(req.BMCUsername) == "" || req.BMCPassword == "") && s.creds != nil {
		if u, p, err := s.creds.Resolve(ctx, id); err == nil {
			if strings.TrimSpace(req.BMCUsername) == "" {
				req.BMCUsername = u
			}
			if req.BMCPassword == "" {
				req.BMCPassword = p
			}
		}
	}
	if strings.TrimSpace(req.BMCUsername) == "" {
		req.BMCUsername = s.cfg.BMCUsername
	}
	if req.BMCPassword == "" {
		req.BMCPassword = s.cfg.BMCPassword
	}
	if strings.TrimSpace(req.BMCEndpoint) == "" && s.creds != nil {
		if view, err := s.creds.Get(ctx, id, ""); err == nil {
			req.BMCEndpoint = endpointFromBMCIP(view.BMCIP)
		}
	}
	if err := validateDevicePoll(req.BMCEndpoint); err != nil {
		return nil, fmt.Errorf("%w: %s", primitives.ErrValidation, err.Error())
	}
	return s.poll.Poll(ctx, id, req)
}

func (s *Server) authorizeMCPDevice(ctx context.Context, id string) error {
	if s.primitives != nil {
		return s.primitives.AuthorizeDevice(ctx, id)
	}
	if s.directory == nil {
		return nil
	}
	p, ok := auth.PrincipalFromContext(ctx)
	if !ok {
		return nil
	}
	resolved, err := s.directory.ResolveDeviceID(ctx, id)
	if err != nil {
		return err
	}
	dev, err := s.directory.GetDevice(ctx, resolved)
	if err != nil {
		return err
	}
	if !p.MatchesDevice(dev.Labels) {
		return fmt.Errorf("%w: device %q is outside principal scope", primitives.ErrPolicyBlocked, dev.ID)
	}
	return nil
}

func (s *Server) mcpVendorManage(ctx context.Context, raw json.RawMessage) (any, error) {
	var args struct {
		Action      string          `json:"action"`
		ID          string          `json:"id"`
		Layer       string          `json:"layer"`
		Profile     json.RawMessage `json:"profile"`
		Fingerprint json.RawMessage `json:"fingerprint"`
	}
	if err := decodeToolArgs(raw, &args); err != nil {
		return nil, err
	}
	action := strings.ToLower(strings.TrimSpace(args.Action))
	switch action {
	case "validate":
		if err := requireMCPPermission(ctx, auth.PermVendorRead); err != nil {
			return nil, err
		}
		if len(args.Profile) == 0 {
			return nil, fmt.Errorf("%w: profile is required for validate", primitives.ErrValidation)
		}
		return validateVendorProfileRaw(args.Profile), nil
	case "list", "get", "schema", "match":
		if err := requireMCPPermission(ctx, auth.PermVendorRead); err != nil {
			return nil, err
		}
		if s.vendorProfiles == nil {
			return nil, fmt.Errorf("%w: vendor profiles registry is not enabled on this server", ErrNotConfigured)
		}
		switch action {
		case "schema":
			rawSchema := s.vendorProfiles.Schema()
			var schema any
			if json.Unmarshal([]byte(rawSchema), &schema) == nil {
				return schema, nil
			}
			return map[string]any{"schema": rawSchema}, nil
		case "list":
			items, err := s.vendorProfiles.List(args.Layer)
			if err != nil {
				return nil, err
			}
			return map[string]any{"vendors": items}, nil
		case "get":
			id := strings.TrimSpace(args.ID)
			if id == "" {
				return nil, fmt.Errorf("%w: id is required for get", primitives.ErrValidation)
			}
			return s.vendorProfiles.Get(id)
		case "match":
			var fp profiles.Fingerprint
			if len(args.Fingerprint) > 0 {
				if err := json.Unmarshal(args.Fingerprint, &fp); err != nil {
					return nil, fmt.Errorf("%w: invalid fingerprint: %w", primitives.ErrValidation, err)
				}
			}
			return s.vendorProfiles.Match(fp), nil
		}
	case "put":
		if err := requireMCPPermission(ctx, auth.PermVendorWrite); err != nil {
			return nil, err
		}
		if s.vendorProfiles == nil {
			return nil, fmt.Errorf("%w: vendor profiles registry is not enabled on this server", ErrNotConfigured)
		}
		if len(args.Profile) == 0 {
			return nil, fmt.Errorf("%w: profile is required for put", primitives.ErrValidation)
		}
		p, err := profiles.ParseStrict(args.Profile)
		if err != nil {
			return nil, err
		}
		if id := strings.TrimSpace(args.ID); id != "" {
			if p.ID == "" {
				p.ID = id
			} else if p.ID != id {
				return nil, fmt.Errorf("%w: profile id does not match id argument", primitives.ErrValidation)
			}
		}
		return s.vendorProfiles.Save(p)
	case "delete":
		if err := requireMCPPermission(ctx, auth.PermVendorWrite); err != nil {
			return nil, err
		}
		if s.vendorProfiles == nil {
			return nil, fmt.Errorf("%w: vendor profiles registry is not enabled on this server", ErrNotConfigured)
		}
		id := strings.TrimSpace(args.ID)
		if id == "" {
			return nil, fmt.Errorf("%w: id is required for delete", primitives.ErrValidation)
		}
		return s.vendorProfiles.Delete(id)
	}
	return nil, fmt.Errorf("%w: unknown vendor_manage action %q", primitives.ErrValidation, args.Action)
}

func validateVendorProfileRaw(raw json.RawMessage) map[string]any {
	p, err := profiles.ParseStrict(raw)
	if err != nil {
		return map[string]any{"valid": false, "errors": []string{err.Error()}}
	}
	if errs := profiles.Validate(p); len(errs) > 0 {
		return map[string]any{"valid": false, "errors": errs}
	}
	return map[string]any{"valid": true, "errors": []string{}}
}

func (s *Server) mcpDeviceInventory(ctx context.Context, raw json.RawMessage) (any, error) {
	if s.observe == nil {
		return nil, fmt.Errorf("%w: observe not configured", primitives.ErrDraining)
	}
	var args struct {
		DeviceID string `json:"device_id"`
		Kind     string `json:"kind"`
	}
	if err := decodeToolArgs(raw, &args); err != nil {
		return nil, err
	}
	id := strings.TrimSpace(args.DeviceID)
	if id == "" {
		return nil, fmt.Errorf("%w: device_id is required", primitives.ErrValidation)
	}
	if s.primitives != nil {
		if err := s.primitives.AuthorizeDevice(ctx, id); err != nil {
			return nil, err
		}
	}
	kind := strings.ToLower(strings.TrimSpace(args.Kind))
	if kind == "" {
		out := map[string]any{"device_id": id, "kinds": deviceInventoryKinds}
		for _, k := range deviceInventoryKinds {
			payload, err := s.mcpInventoryKind(ctx, id, k)
			if err != nil {
				return nil, err
			}
			out[k] = payload
		}
		return out, nil
	}
	if !validDeviceInventoryKind(kind) {
		return nil, fmt.Errorf("%w: kind must be firmware, bios, storage, network, or bmc", primitives.ErrValidation)
	}
	return s.mcpInventoryKind(ctx, id, kind)
}

func (s *Server) mcpInventoryKind(ctx context.Context, id, kind string) (map[string]any, error) {
	if kind == "firmware" {
		comps, err := s.observe.ListFirmware(ctx, id, maxListLimit)
		if err != nil {
			return nil, err
		}
		var ts any
		if len(comps) > 0 {
			ts = comps[0].TS
		}
		return map[string]any{"device_id": id, "kind": kind, "ts": ts, "firmware": comps}, nil
	}
	snap, err := s.observe.GetInventory(ctx, id, kind)
	if err != nil {
		return nil, err
	}
	return map[string]any{"device_id": id, "kind": kind, "ts": snap.TS, kind: snap.Data}, nil
}

func (s *Server) mcpJobManage(ctx context.Context, raw json.RawMessage) (any, error) {
	var args struct {
		Action string `json:"action"`
	}
	if err := decodeToolArgs(raw, &args); err != nil {
		return nil, err
	}
	switch strings.ToLower(strings.TrimSpace(args.Action)) {
	case "start":
		if err := requireMCPPermission(ctx, auth.PermJobStart); err != nil {
			return nil, err
		}
		return s.mcpJobStart(ctx, raw)
	case "list", "status":
		if err := requireMCPPermission(ctx, auth.PermJobRead); err != nil {
			return nil, err
		}
		if strings.EqualFold(args.Action, "list") {
			return s.mcpJobList(ctx, raw)
		}
		return s.mcpJobStatus(ctx, raw)
	case "complete", "cancel":
		if err := requireMCPPermission(ctx, auth.PermJobManage); err != nil {
			return nil, err
		}
		if strings.EqualFold(args.Action, "complete") {
			return s.mcpJobComplete(ctx, raw)
		}
		return s.mcpJobCancel(ctx, raw)
	default:
		return nil, fmt.Errorf("%w: unknown job_manage action %q", primitives.ErrValidation, args.Action)
	}
}

func (s *Server) mcpConsole(ctx context.Context, raw json.RawMessage) (any, error) {
	var args struct {
		Action               string   `json:"action"`
		JobID                string   `json:"job_id"`
		Kind                 string   `json:"kind"`
		Ephemeral            bool     `json:"ephemeral"`
		SinceOffset          int      `json:"since_offset"`
		Tail                 int      `json:"tail"`
		Cols                 int      `json:"cols"`
		Rows                 int      `json:"rows"`
		Pattern              string   `json:"pattern"`
		ErrorPattern         string   `json:"error_pattern"`
		Text                 string   `json:"text"`
		Key                  string   `json:"key"`
		Keys                 []string `json:"keys"`
		DelayMS              *int     `json:"delay_ms"`
		TerminalMode         string   `json:"terminal_mode"`
		SecretBlobID         string   `json:"secret_blob_id"`
		AppendEnter          bool     `json:"append_enter"`
		ExpectScreenHash     string   `json:"expect_screen_hash"`
		WaitSettleMS         int      `json:"wait_settle_ms"`
		Destructive          bool     `json:"destructive"`
		FallbackReason       string   `json:"fallback_reason"`
		ForceMenu            bool     `json:"force_menu"`
		TargetBIOSAttributes []string `json:"target_bios_attributes"`
		Format               string   `json:"format"`
		IncludeScreens       bool     `json:"include_screens"`
		AfterStep            uint64   `json:"after_step"`
		Limit                int      `json:"limit"`
		SerialTarget         string   `json:"serial_target"`
		Timeout              string   `json:"timeout"`
	}
	if err := decodeToolArgs(raw, &args); err != nil {
		return nil, err
	}
	if s.primitives == nil {
		return nil, fmt.Errorf("%w: primitives kernel not configured", primitives.ErrDraining)
	}
	switch strings.ToLower(strings.TrimSpace(args.Action)) {
	case "screenshot":
		if err := requireMCPPermission(ctx, auth.PermJobManage); err != nil {
			return nil, err
		}
		return s.mcpConsoleScreenshot(ctx, raw)
	case "read":
		if err := requireMCPPermission(ctx, auth.PermJobRead); err != nil {
			return nil, err
		}
		return s.primitives.ConsoleRead(ctx, args.JobID, args.SinceOffset, args.Tail, args.SerialTarget)
	case "screen":
		if err := requireMCPPermission(ctx, auth.PermJobRead); err != nil {
			return nil, err
		}
		return s.primitives.ConsoleScreen(ctx, args.JobID, args.Cols, args.Rows, args.SerialTarget)
	case "trace":
		if err := requireMCPPermission(ctx, auth.PermJobRead); err != nil {
			return nil, err
		}
		doc, err := s.primitives.ConsoleTrace(ctx, args.JobID, primitives.ConsoleTraceQuery{
			IncludeScreens: args.IncludeScreens,
			AfterStep:      args.AfterStep,
			Limit:          args.Limit,
		})
		if err != nil {
			return nil, err
		}
		if strings.EqualFold(strings.TrimSpace(args.Format), "markdown") {
			return mcpRichResult{
				content: []mcpToolContent{{Type: "text", Text: primitives.RenderConsoleTraceMarkdown(doc)}},
			}, nil
		}
		return doc, nil
	case "expect":
		if err := requireMCPPermission(ctx, auth.PermJobManage); err != nil {
			return nil, err
		}
		var patterns, errs []string
		if p := strings.TrimSpace(args.Pattern); p != "" {
			patterns = []string{p}
		}
		if p := strings.TrimSpace(args.ErrorPattern); p != "" {
			errs = []string{p}
		}
		return s.primitives.ConsoleExpect(ctx, args.JobID, patterns, errs, parseToolDuration(args.Timeout, 30*time.Second), args.SerialTarget)
	case "send":
		if err := requireMCPPermission(ctx, auth.PermJobManage); err != nil {
			return nil, err
		}
		delayMS := 0
		if args.DelayMS != nil {
			delayMS = *args.DelayMS
		} else if len(args.Keys) > 1 {
			delayMS = 100
		}
		res, err := s.primitives.ConsoleSendWithOptions(ctx, args.JobID, primitives.ConsoleSendRequest{
			Text:                 args.Text,
			Key:                  args.Key,
			Keys:                 args.Keys,
			DelayMS:              delayMS,
			TerminalMode:         args.TerminalMode,
			SecretBlobID:         args.SecretBlobID,
			AppendEnter:          args.AppendEnter,
			ExpectScreenHash:     args.ExpectScreenHash,
			WaitSettleMS:         args.WaitSettleMS,
			Destructive:          args.Destructive,
			FallbackReason:       args.FallbackReason,
			ForceMenu:            args.ForceMenu,
			TargetBIOSAttributes: args.TargetBIOSAttributes,
			SerialTarget:         args.SerialTarget,
		})
		if err != nil {
			return nil, err
		}
		out := map[string]any{
			"bytes_sent":         res.BytesWritten,
			"bytes_written":      res.BytesWritten,
			"terminal_mode":      res.TerminalMode,
			"before_screen_hash": res.BeforeScreenHash,
			"after_screen_hash":  res.AfterScreenHash,
			"changed":            res.Changed,
			"latest_seq":         res.LatestSeq,
		}
		if len(res.KeysSent) > 0 {
			out["keys_sent"] = res.KeysSent
		}
		if res.Screen != nil {
			out["screen"] = res.Screen
		}
		return out, nil
	default:
		return nil, fmt.Errorf("%w: unknown console action %q", primitives.ErrValidation, args.Action)
	}
}

func (s *Server) mcpDoctorOrBackup(ctx context.Context, raw json.RawMessage) (any, error) {
	var args struct {
		Action string `json:"action"`
	}
	if err := decodeToolArgs(raw, &args); err != nil {
		return nil, err
	}
	if strings.EqualFold(strings.TrimSpace(args.Action), "backup") {
		if err := requireMCPPermission(ctx, auth.PermAdminDrain); err != nil {
			return nil, err
		}
		return s.mcpDBBackup(ctx, raw)
	}
	if err := requireMCPPermission(ctx, auth.PermObserveRead); err != nil {
		return nil, err
	}
	return s.mcpDoctorCheck(ctx, raw)
}

func (s *Server) mcpRedfishRotatePassword(ctx context.Context, raw json.RawMessage) (any, error) {
	if s.primitives == nil {
		return nil, fmt.Errorf("%w: primitives kernel not configured", primitives.ErrDraining)
	}
	if err := requireMCPPermission(ctx, auth.PermDeviceAuthWrite); err != nil {
		return nil, err
	}
	var args struct {
		JobID             string `json:"job_id"`
		Username          string `json:"username"`
		Generate          bool   `json:"generate"`
		FromSecretBlob    string `json:"from_secret_blob"`
		FromCredentialRef string `json:"from_credential_ref"`
		NewCredentialRef  string `json:"new_credential_ref"`
		VerifyLogin       *bool  `json:"verify_login"`
	}
	if err := decodeToolArgs(raw, &args); err != nil {
		return nil, err
	}
	return s.primitives.RedfishRotatePassword(ctx, strings.TrimSpace(args.JobID), primitives.RedfishRotatePasswordRequest{
		Username:          args.Username,
		Generate:          args.Generate,
		FromSecretBlob:    args.FromSecretBlob,
		FromCredentialRef: args.FromCredentialRef,
		NewCredentialRef:  args.NewCredentialRef,
		VerifyLogin:       args.VerifyLogin,
	})
}
