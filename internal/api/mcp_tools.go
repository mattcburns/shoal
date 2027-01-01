// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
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
	"github.com/mattcburns/shoal/internal/common/sqlite"
	"github.com/mattcburns/shoal/internal/primitives"
	"github.com/mattcburns/shoal/internal/primitives/attest"
	"github.com/mattcburns/shoal/internal/primitives/cc"
	"github.com/mattcburns/shoal/internal/primitives/sanitize"
	"github.com/mattcburns/shoal/internal/primitives/script"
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
			Name:        "device_list",
			Description: "List known bare-metal servers (id, vendor, model, lifecycle_state, maintenance_mode, cleanup_pending) without exposing credentials.",
			InputSchema: objSchema(map[string]any{
				"device_id": strProp("Optional device ID, serial, or name filter"),
				"limit":     intProp("Optional page size"),
				"cursor":    strProp("Optional opaque pagination cursor"),
			}, nil),
		},
		{
			Name:        "device_set_state",
			Description: "Update a device resting lifecycle state (enroll|manageable|available|active|rescue|failed) or toggle maintenance_mode.",
			InputSchema: objSchema(map[string]any{
				"device_id":          strProp("Device ID, serial, or name"),
				"state":              strProp("Optional lifecycle state"),
				"maintenance_mode":   boolProp("Optional maintenance_mode flag"),
				"maintenance_reason": strProp("Optional maintenance reason"),
			}, []string{"device_id"}),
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
			Name:        "script_list",
			Description: "List available Layer 0/1/2 operator scripts (supports tag filter or match_job ranking).",
			InputSchema: objSchema(map[string]any{
				"tag":       strProp("Optional tag filter"),
				"match_job": strProp("Optional job ID to rank matching scripts"),
			}, nil),
		},
		{
			Name:        "script_run",
			Description: "Execute a validated operator script on the Primitives Kernel with params, on_error, and optional dry_run.",
			InputSchema: objSchema(map[string]any{
				"script_id":            strProp("Operator script ID"),
				"device_id":            strProp("Target device ID"),
				"bmc_endpoint":         strProp("Optional BMC endpoint URL override"),
				"system_id":            strProp("Optional Redfish ComputerSystem ID or Name"),
				"serial_target":        strProp("Optional host:port for tcp_sol"),
				"params":               objProp("Optional script parameter key/value map"),
				"on_error":             strProp("cleanup_and_fail or pause"),
				"maintenance_override": boolProp("Bypass active-host maintenance_mode gate"),
				"idempotency_key":      strProp("Optional idempotency key"),
				"dry_run":              boolProp("Validate script and params without acquiring a lease"),
				"async":                boolProp("Return immediately with job_id while the script continues in the background"),
			}, []string{"script_id", "device_id"}),
		},
		{
			Name:        "job_list",
			Description: "List agent jobs with optional device filter and keyset cursor pagination.",
			InputSchema: objSchema(map[string]any{
				"device_id": strProp("Optional device ID filter"),
				"limit":     intProp("Optional page size"),
				"cursor":    strProp("Optional opaque pagination cursor"),
			}, nil),
		},
		{
			Name:        "job_start",
			Description: "Acquire an exclusive device lease, probe Redfish hardware fingerprint, and return Turn-0 matched_guidance.",
			InputSchema: objSchema(map[string]any{
				"device_id":                 strProp("Device ID, serial, or hostname"),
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
			}, []string{"device_id"}),
		},
		{
			Name:        "job_status",
			Description: "Inspect job state, PlanLedger, assertions, receipt, mounts, and latest_seq.",
			InputSchema: objSchema(map[string]any{
				"job_id": strProp("Job ID"),
			}, []string{"job_id"}),
		},
		{
			Name:        "job_complete",
			Description: "Enforce oob.bmc_hygiene, emit VerificationReceipt, tear down ephemeral mounts/secrets, and release the lease.",
			InputSchema: objSchema(map[string]any{
				"job_id":      strProp("Job ID"),
				"summary":     strProp("Completion summary"),
				"hold_rescue": boolProp("Keep VirtualISO mounted in rescue state"),
			}, []string{"job_id"}),
		},
		{
			Name:        "job_cancel",
			Description: "Abort a job, run best-effort BMC cleanup (respecting flash_lock), and release the lease.",
			InputSchema: objSchema(map[string]any{
				"job_id": strProp("Job ID"),
				"reason": strProp("Optional cancellation reason"),
			}, []string{"job_id"}),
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
			Name:        "redfish_map",
			Description: "Discover Redfish topology (Systems, Managers, VirtualMedia, UpdateService, AllowableValues) on the leased BMC.",
			InputSchema: objSchema(map[string]any{
				"job_id": strProp("Job ID"),
			}, []string{"job_id"}),
		},
		{
			Name:        "redfish_request",
			Description: "Execute a brokered Redfish request (GET/POST/PATCH/DELETE) or wait on task_uri on the leased BMC with auto-ETag, flash_lock, and secret redaction.",
			InputSchema: objSchema(map[string]any{
				"job_id":              strProp("Job ID"),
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
			Description: "Manage CAS/RAM blobs: fetch, put, pull_oci, expose, list, inspect_iso, or evict.",
			InputSchema: objSchema(map[string]any{
				"action":         strProp("fetch | put | pull_oci | expose | list | inspect_iso | evict"),
				"job_id":         strProp("Optional job ID (required for expose and secret put)"),
				"source":         strProp("Local SHOAL_ISO_DIR filename or http(s):// URL for fetch"),
				"sha256":         strProp("Optional expected SHA-256 hex digest for fetch"),
				"passthrough":    boolProp("Stream HTTP(S) source on demand via Range pass-through with zero flash caching"),
				"filename":       strProp("Optional filename"),
				"content":        strProp("Inline UTF-8 content for put"),
				"content_base64": strProp("Base64 content for put"),
				"secret":         boolProp("Store strictly in daemon RAM for put"),
				"image_ref":      strProp("OCI image reference for pull_oci"),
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
			Name:        "console_screenshot",
			Description: "Capture a BMC virtual KVM/POST screenshot into blobstore and return structured metadata plus a native image content block for multimodal inspection.",
			InputSchema: objSchema(map[string]any{
				"job_id": strProp("Job ID"),
				"kind":   strProp("Optional screenshot kind: current (default) | last_crash"),
			}, []string{"job_id"}),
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
			Description: "Run TPM 2.0 or composite confidential-computing attestation and manage attestation policies and receipts.",
			InputSchema: objSchema(map[string]any{
				"action":              strProp("attest_tpm | verify_cc | list_policies | get_policy | put_policy | delete_policy | list_receipts | get_receipt"),
				"job_id":              strProp("Active job ID (for attest_tpm / verify_cc)"),
				"policy_id":           strProp("Attestation policy ID"),
				"receipt_id":          strProp("Attestation receipt ID"),
				"trust_bundle_id":     strProp("Optional HW trust bundle ID"),
				"pcr_bank":            strProp("sha256 | sha384"),
				"device_id":           strProp("Optional device filter for list_receipts"),
				"limit":               intProp("Optional page size for list_receipts"),
				"cursor":              strProp("Optional pagination cursor for list_receipts"),
				"require_secure_boot": boolProp("Require Secure Boot for verify_cc"),
				"policy":              objProp("Policy JSON object for put_policy"),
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
			Description: "Configure BIOS for confidential computing, probe SEV-SNP/TDX/TDISP/NVIDIA CC readiness, attest CC evidence, and inspect HW trust bundles.",
			InputSchema: objSchema(map[string]any{
				"action":          strProp("configure | probe | attest | trust_bundle_list | trust_bundle_get | trust_bundle_verify"),
				"job_id":          strProp("Active job ID (for configure / probe / attest)"),
				"technology":      strProp("amd-sev-snp | intel-tdx | pcie-tdisp | nvidia-cc"),
				"attributes":      objProp("Optional BIOS attribute overrides for configure"),
				"reboot":          boolProp("Reboot host after configure"),
				"trust_bundle_id": strProp("HW trust bundle ID"),
				"evidence":        objProp("Optional CC evidence bundle for attest"),
			}, []string{"action"}),
		},
		{
			Name:        "db_backup",
			Description: "Create an online VACUUM INTO backup of shoal.db and durable telemetry.db into dest_dir. dest_dir must resolve inside SHOAL_BACKUP_DIR.",
			InputSchema: objSchema(map[string]any{
				"dest_dir": strProp("Destination directory for the backup files; must resolve inside SHOAL_BACKUP_DIR"),
			}, []string{"dest_dir"}),
		},
		{
			Name:        "doctor_check",
			Description: "Run operational preflight and live diagnostics (config, storage, security, media, runtime, network) without exposing secrets.",
			InputSchema: objSchema(map[string]any{
				"categories": strArrayProp("Optional category filter (config, storage, security, media, runtime, network)"),
				"probe_bmcs": boolProp("When true (requires observe:poll), probe live BMC reachability and TLS cert expiry"),
			}, nil),
		},
		{
			Name:        "bmc_rotate",
			Description: "Inspect/generate/install BMC TLS certificates on a leased job or create, inspect, retry, and cancel bulk password/TLS rotation runs (including emergency breach mode).",
			InputSchema: objSchema(map[string]any{
				"action":            strProp("cert_inspect | cert_csr | cert_install | run_create | run_get | run_retry | run_cancel"),
				"job_id":            strProp("Active job ID (for cert_* actions)"),
				"run_id":            strProp("Rotation run ID (for run_get | run_retry | run_cancel)"),
				"kind":              strProp("password | cert | both (for run_create)"),
				"mode":              strProp("canary | emergency (for run_create)"),
				"device_ids":        strArrayProp("Optional explicit device IDs (for run_create | run_retry)"),
				"selector":          objProp("Optional device label selector map (for run_create)"),
				"split_shared_refs": boolProp("Split shared credential_ref entries into per-device unique refs"),
				"dry_run":           boolProp("Preview shared-ref split plan without mutating BMCs"),
				"reason":            strProp("Audit reason for the rotation run"),
				"common_name":       strProp("Certificate CN (for cert_csr)"),
				"cert_pem":          strProp("Signed PEM certificate (for cert_install)"),
				"cert_blob_id":      strProp("Blob ID containing signed PEM cert (for cert_install)"),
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
	case "device_list":
		return auth.PermDeviceRead
	case "device_set_state":
		return auth.PermDeviceWrite
	case "script_list":
		return auth.PermScriptRead
	case "script_run":
		return auth.PermScriptRun
	case "job_start":
		return auth.PermJobStart
	case "job_list", "job_status", "redfish_map":
		return auth.PermJobRead
	case "events_wait":
		return auth.PermEventRead
	case "attest_verify":
		return ""
	case "sanitize":
		return ""
	case "cc_manage":
		return auth.PermSecurityAttest
	case "db_backup":
		return auth.PermAdminDrain
	case "doctor_check":
		return auth.PermObserveRead
	case "bmc_rotate":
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
	case "device_list":
		res, err = s.mcpDeviceList(ctx, rawArgs)
	case "device_set_state":
		res, err = s.mcpDeviceSetState(ctx, rawArgs)
	case "script_list":
		res, err = s.mcpScriptList(ctx, rawArgs)
	case "script_run":
		res, err = s.mcpScriptRun(ctx, rawArgs)
	case "job_start":
		res, err = s.mcpJobStart(ctx, rawArgs)
	case "job_list":
		res, err = s.mcpJobList(ctx, rawArgs)
	case "job_status":
		res, err = s.mcpJobStatus(ctx, rawArgs)
	case "job_complete":
		res, err = s.mcpJobComplete(ctx, rawArgs)
	case "job_cancel":
		res, err = s.mcpJobCancel(ctx, rawArgs)
	case "events_wait":
		res, err = s.mcpEventsWait(ctx, rawArgs)
	case "redfish_map":
		res, err = s.mcpRedfishMap(ctx, rawArgs)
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
	case "console_screenshot":
		res, err = s.mcpConsoleScreenshot(ctx, rawArgs)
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
	case "db_backup":
		res, err = s.mcpDBBackup(ctx, rawArgs)
	case "doctor_check":
		res, err = s.mcpDoctorCheck(ctx, rawArgs)
	case "bmc_rotate":
		res, err = s.mcpBMCRotate(ctx, rawArgs)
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

func (s *Server) mcpScriptList(ctx context.Context, raw json.RawMessage) (any, error) {
	st := s.scriptStore
	if st == nil {
		builtin, err := script.NewStore("")
		if err != nil {
			return nil, err
		}
		st = builtin
	}
	var args struct {
		Tag      string `json:"tag"`
		MatchJob string `json:"match_job"`
	}
	if err := decodeToolArgs(raw, &args); err != nil {
		return nil, err
	}
	if jobID := strings.TrimSpace(args.MatchJob); jobID != "" {
		if err := s.primitives.AuthorizeJob(ctx, jobID); err != nil {
			return nil, err
		}
		j, err := s.primitives.GetJob(jobID)
		if err != nil {
			return nil, err
		}
		return map[string]any{
			"job_id":           j.ID,
			"fingerprint_tags": j.FingerprintTags,
			"scripts":          st.Match(j.FingerprintTags, j.Intent, 10),
		}, nil
	}
	return map[string]any{"scripts": st.List(args.Tag)}, nil
}

func (s *Server) mcpScriptRun(ctx context.Context, raw json.RawMessage) (any, error) {
	if s.scriptRunner == nil {
		return nil, fmt.Errorf("%w: script runner is not configured", primitives.ErrDraining)
	}
	var req script.RunRequest
	if err := decodeToolArgs(raw, &req); err != nil {
		return nil, err
	}
	if strings.TrimSpace(req.ScriptID) == "" || strings.TrimSpace(req.DeviceID) == "" {
		return nil, fmt.Errorf("%w: script_id and device_id are required", primitives.ErrValidation)
	}
	return s.scriptRunner.Run(ctx, req)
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

func (s *Server) mcpRedfishMap(ctx context.Context, raw json.RawMessage) (any, error) {
	var args struct {
		JobID string `json:"job_id"`
	}
	if err := decodeToolArgs(raw, &args); err != nil {
		return nil, err
	}
	return s.primitives.RedfishMap(ctx, args.JobID)
}

func (s *Server) mcpRedfishRequest(ctx context.Context, raw json.RawMessage) (any, error) {
	var args struct {
		JobID             string          `json:"job_id"`
		Method            string          `json:"method"`
		Path              string          `json:"path"`
		Body              json.RawMessage `json:"body"`
		TaskURI           string          `json:"task_uri"`
		BMCRebootExpected bool            `json:"bmc_reboot_expected"`
		Timeout           string          `json:"timeout"`
	}
	if err := decodeToolArgs(raw, &args); err != nil {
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
	case "pull_oci":
		meta, err := s.primitives.BlobPullOCI(ctx, args.JobID, args.ImageRef)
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
		return nil, fmt.Errorf("%w: invalid blob_stage action %q (want fetch|put|pull_oci|expose|list|inspect_iso|evict)", primitives.ErrValidation, args.Action)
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
		JobID string `json:"job_id"`
		Kind  string `json:"kind"`
	}
	if err := decodeToolArgs(raw, &args); err != nil {
		return nil, err
	}
	res, err := s.primitives.ConsoleScreenshot(ctx, args.JobID, redfish.ScreenshotKind(args.Kind), true)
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
		TrustBundleID     string          `json:"trust_bundle_id"`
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
		rec, seq, err := s.primitives.AttestTPM(ctx, args.JobID, primitives.AttestTPMRequest{
			PolicyID:      args.PolicyID,
			TrustBundleID: args.TrustBundleID,
			PCRBank:       args.PCRBank,
		})
		if err != nil {
			return nil, err
		}
		return map[string]any{"receipt": rec, "latest_seq": seq}, nil
	case "verify_cc":
		if err := requireMCPPermission(ctx, auth.PermSecurityAttest); err != nil {
			return nil, err
		}
		return s.primitives.VerifyConfidentialCompute(ctx, args.JobID, primitives.VerifyConfidentialComputeRequest{
			PolicyID:          args.PolicyID,
			TrustBundleID:     args.TrustBundleID,
			RequireSecureBoot: args.RequireSecureBoot,
		})
	case "list_policies":
		if err := requireMCPPermission(ctx, auth.PermSecurityAttestRead); err != nil {
			return nil, err
		}
		return map[string]any{"policies": s.primitives.AttestStore().ListPolicies()}, nil
	case "get_policy":
		if err := requireMCPPermission(ctx, auth.PermSecurityAttestRead); err != nil {
			return nil, err
		}
		return s.primitives.AttestStore().GetPolicy(args.PolicyID)
	case "put_policy":
		if p, ok := auth.PrincipalFromContext(ctx); ok && !p.HasPermission(auth.PermSecurityTrustWrite) {
			return nil, fmt.Errorf("%w: missing permission %s", primitives.ErrPolicyBlocked, auth.PermSecurityTrustWrite)
		}
		var pol struct {
			ID                 string            `json:"id"`
			Description        string            `json:"description"`
			PCRBank            string            `json:"pcr_bank"`
			ExpectedPCRs       map[string]string `json:"expected_pcrs"`
			RequireSecureBoot  bool              `json:"require_secure_boot"`
			RequireEKCert      bool              `json:"require_ek_cert"`
			MinFirmwareVersion string            `json:"min_firmware_version"`
			AllowedEKVendors   []string          `json:"allowed_ek_vendors"`
			TrustBundleID      string            `json:"trust_bundle_id"`
		}
		if err := json.Unmarshal(args.Policy, &pol); err != nil {
			return nil, fmt.Errorf("%w: invalid policy: %w", primitives.ErrValidation, err)
		}
		if pol.ID == "" {
			pol.ID = args.PolicyID
		}
		return s.primitives.AttestStore().PutPolicy(ctx, attest.Policy{
			ID:                 pol.ID,
			Description:        pol.Description,
			PCRBank:            pol.PCRBank,
			ExpectedPCRs:       pol.ExpectedPCRs,
			RequireSecureBoot:  pol.RequireSecureBoot,
			RequireEKCert:      pol.RequireEKCert,
			MinFirmwareVersion: pol.MinFirmwareVersion,
			AllowedEKVendors:   pol.AllowedEKVendors,
			TrustBundleID:      pol.TrustBundleID,
		})
	case "delete_policy":
		if p, ok := auth.PrincipalFromContext(ctx); ok && !p.HasPermission(auth.PermSecurityTrustWrite) {
			return nil, fmt.Errorf("%w: missing permission %s", primitives.ErrPolicyBlocked, auth.PermSecurityTrustWrite)
		}
		if err := s.primitives.AttestStore().DeletePolicy(ctx, args.PolicyID); err != nil {
			return nil, err
		}
		return map[string]any{"deleted": args.PolicyID}, nil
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
		TrustBundleID  string             `json:"trust_bundle_id"`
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
			TrustBundleID: args.TrustBundleID,
			Evidence:      args.Evidence,
		})
		if err != nil {
			return nil, err
		}
		return map[string]any{"receipt": rec, "latest_seq": seq}, nil
	case "trust_bundle_list":
		return map[string]any{"trust_bundles": s.primitives.TrustBundles().List()}, nil
	case "trust_bundle_get":
		return s.primitives.TrustBundles().Get(args.TrustBundleID)
	case "trust_bundle_verify":
		return s.primitives.TrustBundles().VerifyID(args.TrustBundleID)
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

func (s *Server) mcpBMCRotate(ctx context.Context, raw json.RawMessage) (any, error) {
	if s.primitives == nil {
		return nil, fmt.Errorf("%w: primitives kernel not configured", primitives.ErrDraining)
	}
	var args struct {
		Action          string            `json:"action"`
		JobID           string            `json:"job_id"`
		RunID           string            `json:"run_id"`
		Kind            string            `json:"kind"`
		Mode            string            `json:"mode"`
		DeviceIDs       []string          `json:"device_ids"`
		Selector        map[string]string `json:"selector"`
		SplitSharedRefs *bool             `json:"split_shared_refs"`
		DryRun          bool              `json:"dry_run"`
		Reason          string            `json:"reason"`
		CommonName      string            `json:"common_name"`
		CertPEM         string            `json:"cert_pem"`
		CertBlobID      string            `json:"cert_blob_id"`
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
	case "run_create":
		if err := requireMCPPermission(ctx, auth.PermDeviceAuthWrite); err != nil {
			return nil, err
		}
		req := primitives.CreateRotationRequest{
			Kind:            args.Kind,
			Mode:            args.Mode,
			DeviceIDs:       args.DeviceIDs,
			Selector:        args.Selector,
			SplitSharedRefs: args.SplitSharedRefs,
			DryRun:          args.DryRun,
			Reason:          args.Reason,
		}
		targets, err := s.primitives.ResolveRotationTargets(ctx, req)
		if err != nil {
			return nil, err
		}
		if p, ok := auth.PrincipalFromContext(ctx); ok {
			for _, dev := range targets {
				if !p.MatchesDevice(dev.Labels) {
					return nil, fmt.Errorf("%w: principal scope excludes one or more target devices", primitives.ErrPolicyBlocked)
				}
				if ok, reason := p.AllowsCapabilities(dev.Labels, []string{auth.CapBMCAuthMutation}); !ok {
					return nil, fmt.Errorf("%w: %s", primitives.ErrPolicyBlocked, reason)
				}
			}
		}
		return s.primitives.CreateRotationRun(ctx, req)
	case "run_get":
		if p, ok := auth.PrincipalFromContext(ctx); ok && !p.HasPermission(auth.PermDeviceAuthRead) && !p.HasPermission(auth.PermAuditRead) {
			return nil, fmt.Errorf("%w: missing permission device:credentials:read or audit:read", primitives.ErrPolicyBlocked)
		}
		return s.primitives.GetRotationRun(ctx, strings.TrimSpace(args.RunID))
	case "run_retry":
		if err := requireMCPPermission(ctx, auth.PermDeviceAuthWrite); err != nil {
			return nil, err
		}
		if err := s.authorizeMCPRotationRun(ctx, strings.TrimSpace(args.RunID)); err != nil {
			return nil, err
		}
		return s.primitives.RetryRotationRun(ctx, strings.TrimSpace(args.RunID), args.DeviceIDs)
	case "run_cancel":
		if err := requireMCPPermission(ctx, auth.PermDeviceAuthWrite); err != nil {
			return nil, err
		}
		if err := s.authorizeMCPRotationRun(ctx, strings.TrimSpace(args.RunID)); err != nil {
			return nil, err
		}
		return s.primitives.CancelRotationRun(ctx, strings.TrimSpace(args.RunID))
	default:
		return nil, fmt.Errorf("%w: unknown bmc_rotate action %q", primitives.ErrValidation, args.Action)
	}
}

func (s *Server) authorizeMCPRotationRun(ctx context.Context, runID string) error {
	p, ok := auth.PrincipalFromContext(ctx)
	if !ok {
		return nil
	}
	sum, err := s.primitives.GetRotationRun(ctx, runID)
	if err != nil {
		return err
	}
	if s.directory != nil {
		for _, id := range sum.Run.DeviceIDs {
			dev, derr := s.directory.GetDevice(ctx, id)
			if derr != nil || !p.MatchesDevice(dev.Labels) {
				return fmt.Errorf("%w: principal scope excludes one or more target devices", primitives.ErrPolicyBlocked)
			}
			if ok, reason := p.AllowsCapabilities(dev.Labels, []string{auth.CapBMCAuthMutation}); !ok {
				return fmt.Errorf("%w: %s", primitives.ErrPolicyBlocked, reason)
			}
		}
	}
	return nil
}
