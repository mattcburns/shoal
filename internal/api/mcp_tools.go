// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/mattcburns/shoal/internal/agent"
	"github.com/mattcburns/shoal/internal/common/eventlog"
	"github.com/mattcburns/shoal/internal/common/models"
	"github.com/mattcburns/shoal/internal/common/redfish"
	"github.com/mattcburns/shoal/internal/primitives"
	"github.com/mattcburns/shoal/internal/primitives/guidance"
	"github.com/mattcburns/shoal/internal/primitives/script"
)

// registerMCPTools registers the 17 curated MCP tools.
func (s *Server) registerMCPTools() {
	overlayItemSchema := map[string]any{
		"type": "object",
		"properties": map[string]any{
			"iso_path":    map[string]any{"type": "string"},
			"blob_id":     map[string]any{"type": "string"},
			"inline_text": map[string]any{"type": "string"},
		},
		"required":             []string{"iso_path"},
		"additionalProperties": false,
	}

	// 1. device_list
	s.registerMCPTool(mcpTool{
		Name:        "device_list",
		Description: "List known bare-metal servers from the device directory, optionally filtered by lifecycle_state or vendor.",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"lifecycle_state": map[string]any{"type": "string"},
				"vendor":          map[string]any{"type": "string"},
			},
			"additionalProperties": false,
		},
		handler: s.mcpDeviceList,
	})

	// 2. device_enroll
	s.registerMCPTool(mcpTool{
		Name:        "device_enroll",
		Description: "Enroll (register) a bare-metal server in the device directory with a custom name, serial, BMC IP, and optional hardware identity metadata (never accepts plaintext BMC passwords).",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"name":           map[string]any{"type": "string"},
				"serial":         map[string]any{"type": "string"},
				"vendor":         map[string]any{"type": "string"},
				"model":          map[string]any{"type": "string"},
				"bmc_ip":         map[string]any{"type": "string"},
				"credential_ref": map[string]any{"type": "string"},
				"smbios_uuid":    map[string]any{"type": "string"},
				"macs":           map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
			},
			"additionalProperties": false,
		},
		handler: s.mcpDeviceEnroll,
	})

	// 3. device_set_state
	s.registerMCPTool(mcpTool{
		Name:        "device_set_state",
		Description: "Update a device's resting lifecycle state (enroll|manageable|available|active|rescue) and/or maintenance_mode.",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"device_id":          map[string]any{"type": "string"},
				"state":              map[string]any{"type": "string", "enum": []string{"enroll", "manageable", "available", "active", "rescue"}},
				"maintenance_mode":   map[string]any{"type": "boolean"},
				"maintenance_reason": map[string]any{"type": "string"},
			},
			"required":             []string{"device_id"},
			"additionalProperties": false,
		},
		handler: s.mcpDeviceSetState,
	})

	// 3. script_list
	s.registerMCPTool(mcpTool{
		Name:        "script_list",
		Description: "List available Layer 0/1/2 operator scripts, optionally filtered by tag or matched against an active job's hardware fingerprint and intent.",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"tag":       map[string]any{"type": "string"},
				"match_job": map[string]any{"type": "string"},
			},
			"additionalProperties": false,
		},
		handler: s.mcpScriptList,
	})

	// 4. script_run
	s.registerMCPTool(mcpTool{
		Name:        "script_run",
		Description: "Execute a validated operator script against a target device.",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"script_id":            map[string]any{"type": "string"},
				"device_id":            map[string]any{"type": "string"},
				"params":               map[string]any{"type": "object"},
				"on_error":             map[string]any{"type": "string", "enum": []string{"pause", "cleanup_and_fail"}},
				"dry_run":              map[string]any{"type": "boolean"},
				"maintenance_override": map[string]any{"type": "boolean"},
				"idempotency_key":      map[string]any{"type": "string"},
				"serial_target":        map[string]any{"type": "string"},
			},
			"required":             []string{"script_id", "device_id"},
			"additionalProperties": false,
		},
		handler: s.mcpScriptRun,
	})

	// 5. job_start (deliberately excludes bmc_username and bmc_password)
	s.registerMCPTool(mcpTool{
		Name:        "job_start",
		Description: "Acquire an exclusive device lease, probe Redfish fingerprint, and return Turn-0 matched_guidance.",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"device_id":                 map[string]any{"type": "string"},
				"intent":                    map[string]any{"type": "string"},
				"allow_disruptive":          map[string]any{"type": "boolean"},
				"allow_destructive":         map[string]any{"type": "boolean"},
				"allow_credential_mutation": map[string]any{"type": "boolean"},
				"maintenance_override":      map[string]any{"type": "boolean"},
				"idempotency_key":           map[string]any{"type": "string"},
				"bmc_endpoint":              map[string]any{"type": "string"},
				"system_id":                 map[string]any{"type": "string"},
				"serial_target":             map[string]any{"type": "string"},
				"transport":                 map[string]any{"type": "string"},
			},
			"required":             []string{"device_id", "intent"},
			"additionalProperties": false,
		},
		handler: s.mcpJobStart,
	})

	// 6. job_status
	s.registerMCPTool(mcpTool{
		Name:        "job_status",
		Description: "Inspect an agent job's state, PlanLedger, verification assertions, receipt, and latest_seq.",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"job_id": map[string]any{"type": "string"},
			},
			"required":             []string{"job_id"},
			"additionalProperties": false,
		},
		handler: s.mcpJobStatus,
	})

	// 7. job_complete
	s.registerMCPTool(mcpTool{
		Name:        "job_complete",
		Description: "Enforce oob.bmc_hygiene, emit a VerificationReceipt, tear down ephemeral mounts/secrets, and release the device lease.",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"job_id":      map[string]any{"type": "string"},
				"summary":     map[string]any{"type": "string"},
				"hold_rescue": map[string]any{"type": "boolean"},
			},
			"required":             []string{"job_id"},
			"additionalProperties": false,
		},
		handler: s.mcpJobComplete,
	})

	// 8. job_cancel
	s.registerMCPTool(mcpTool{
		Name:        "job_cancel",
		Description: "Abort an active job, run best-effort BMC cleanup (respecting flash_lock), and release the device lease.",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"job_id": map[string]any{"type": "string"},
				"reason": map[string]any{"type": "string"},
			},
			"required":             []string{"job_id"},
			"additionalProperties": false,
		},
		handler: s.mcpJobCancel,
	})

	// 9. events_wait
	s.registerMCPTool(mcpTool{
		Name:        "events_wait",
		Description: "Block until matching causal events arrive (up to 60s) or return incremental events since after_seq when timeout_s is 0.",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"after_seq": map[string]any{"type": "integer"},
				"job_id":    map[string]any{"type": "string"},
				"device_id": map[string]any{"type": "string"},
				"until":     map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
				"types":     map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
				"limit":     map[string]any{"type": "integer"},
				"timeout_s": map[string]any{"type": "integer"},
			},
			"required":             []string{"after_seq"},
			"additionalProperties": false,
		},
		handler: s.mcpEventsWait,
	})

	// 10. redfish_map
	s.registerMCPTool(mcpTool{
		Name:        "redfish_map",
		Description: "Fast Redfish topology discovery (Systems, Managers, VirtualMedia, AllowableValues) on the leased BMC.",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"job_id": map[string]any{"type": "string"},
			},
			"required":             []string{"job_id"},
			"additionalProperties": false,
		},
		handler: s.mcpRedfishMap,
	})

	// 11. redfish_request
	s.registerMCPTool(mcpTool{
		Name:        "redfish_request",
		Description: "Brokered Redfish operations on the leased BMC: request, wait_task, rotate_password, or push_firmware.",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"job_id":              map[string]any{"type": "string"},
				"action":              map[string]any{"type": "string", "enum": []string{"request", "wait_task", "rotate_password", "push_firmware"}},
				"method":              map[string]any{"type": "string"},
				"path":                map[string]any{"type": "string"},
				"headers":             map[string]any{"type": "object"},
				"body":                map[string]any{"type": "object"},
				"task_uri":            map[string]any{"type": "string"},
				"bmc_reboot_expected": map[string]any{"type": "boolean"},
				"timeout_s":           map[string]any{"type": "integer"},
				"generate":            map[string]any{"type": "boolean"},
				"from_secret":         map[string]any{"type": "string"},
				"length":              map[string]any{"type": "integer"},
				"blob_id":             map[string]any{"type": "string"},
				"targets":             map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
			},
			"required":             []string{"job_id", "action"},
			"additionalProperties": false,
		},
		handler: s.mcpRedfishRequest,
	})

	// 12. blob_stage
	s.registerMCPTool(mcpTool{
		Name:        "blob_stage",
		Description: "Stage artifacts in content-addressed storage: fetch a local/remote artifact, pull_oci container image, or expose a blob over HTTP.",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"action":    map[string]any{"type": "string", "enum": []string{"fetch", "pull_oci", "expose"}},
				"job_id":    map[string]any{"type": "string"},
				"source":    map[string]any{"type": "string"},
				"sha256":    map[string]any{"type": "string"},
				"filename":  map[string]any{"type": "string"},
				"image_ref": map[string]any{"type": "string"},
				"blob_id":   map[string]any{"type": "string"},
			},
			"required":             []string{"action", "job_id"},
			"additionalProperties": false,
		},
		handler: s.mcpBlobStage,
	})

	// 13. media_manage
	s.registerMCPTool(mcpTool{
		Name:        "media_manage",
		Description: "Manage Virtual Media on the leased BMC: compose_iso (zero-copy VirtualISO), insert, or eject.",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"action":       map[string]any{"type": "string", "enum": []string{"compose_iso", "insert", "eject"}},
				"job_id":       map[string]any{"type": "string"},
				"base":         map[string]any{"type": "string"},
				"overlays":     map[string]any{"type": "array", "items": overlayItemSchema},
				"volume_label": map[string]any{"type": "string"},
				"image_url":    map[string]any{"type": "string"},
				"boot_once":    map[string]any{"type": "boolean"},
			},
			"required":             []string{"action", "job_id"},
			"additionalProperties": false,
		},
		handler: s.mcpMediaManage,
	})

	// 14. guest_boot_live
	s.registerMCPTool(mcpTool{
		Name:        "guest_boot_live",
		Description: "Boot shoal-live via Virtual Media or BYO-iPXE and wait for shoal-guestd readiness over SOL or in-band HTTPS.",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"job_id":          map[string]any{"type": "string"},
				"overlays":        map[string]any{"type": "array", "items": overlayItemSchema},
				"serial_target":   map[string]any{"type": "string"},
				"boot_delivery":   map[string]any{"type": "string", "enum": []string{"virtual_media", "ipxe"}},
				"guest_transport": map[string]any{"type": "string", "enum": []string{"sol", "http"}},
				"net": map[string]any{
					"type": "object",
					"properties": map[string]any{
						"mode":      map[string]any{"type": "string", "enum": []string{"dhcp", "static"}},
						"address":   map[string]any{"type": "string"},
						"gateway":   map[string]any{"type": "string"},
						"dns":       map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
						"interface": map[string]any{"type": "string"},
						"mac":       map[string]any{"type": "string"},
						"vlan":      map[string]any{"type": "integer"},
					},
					"additionalProperties": false,
				},
				"timeout": map[string]any{"type": "string"},
			},
			"required":             []string{"job_id"},
			"additionalProperties": false,
		},
		handler: s.mcpGuestBootLive,
	})

	// 15. guest_rpc
	s.registerMCPTool(mcpTool{
		Name:        "guest_rpc",
		Description: "Execute an in-band shoal-guestd RPC over SOL: exec, stream_image, put_file, or get_file.",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"job_id":         map[string]any{"type": "string"},
				"action":         map[string]any{"type": "string", "enum": []string{"exec", "stream_image", "put_file", "get_file"}},
				"serial_target":  map[string]any{"type": "string"},
				"timeout":        map[string]any{"type": "string"},
				"command":        map[string]any{"type": "string"},
				"args":           map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
				"env":            map[string]any{"type": "object"},
				"container_tar":  map[string]any{"type": "string"},
				"firmware_flash": map[string]any{"type": "boolean"},
				"source":         map[string]any{"type": "string"},
				"target":         map[string]any{"type": "string"},
				"path":           map[string]any{"type": "string"},
				"content_base64": map[string]any{"type": "string"},
				"mode":           map[string]any{"type": "integer"},
				"max_bytes":      map[string]any{"type": "integer"},
			},
			"required":             []string{"job_id", "action"},
			"additionalProperties": false,
		},
		handler: s.mcpGuestRPC,
	})

	// 16. verify
	s.registerMCPTool(mcpTool{
		Name:        "verify",
		Description: "Run OOB/in-band verification proofs: bmc_hygiene, redfish, inband, or boot_evidence.",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"job_id":        map[string]any{"type": "string"},
				"action":        map[string]any{"type": "string", "enum": []string{"bmc_hygiene", "redfish", "inband", "boot_evidence"}},
				"path":          map[string]any{"type": "string"},
				"expect":        map[string]any{"type": "object"},
				"checks":        map[string]any{"type": "array"},
				"serial_target": map[string]any{"type": "string"},
				"scheme":        map[string]any{"type": "string"},
				"sol_pattern":   map[string]any{"type": "string"},
				"params":        map[string]any{"type": "object"},
			},
			"required":             []string{"job_id", "action"},
			"additionalProperties": false,
		},
		handler: s.mcpVerify,
	})

	// 17. console_screenshot
	s.registerMCPTool(mcpTool{
		Name:        "console_screenshot",
		Description: "Capture a raw BMC virtual KVM screenshot into blobstore and return both metadata and the raw PNG/JPEG image block.",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"job_id": map[string]any{"type": "string"},
				"kind":   map[string]any{"type": "string", "enum": []string{"current", "last_crash"}},
			},
			"required":             []string{"job_id"},
			"additionalProperties": false,
		},
		handler: s.mcpConsoleScreenshot,
	})

	// 19. console_read
	s.registerMCPTool(mcpTool{
		Name:        "console_read",
		Description: "Read buffered Serial-over-LAN (SOL) output from an active job's console session.",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"job_id":        map[string]any{"type": "string"},
				"since_offset":  map[string]any{"type": "integer"},
				"tail":          map[string]any{"type": "integer"},
				"serial_target": map[string]any{"type": "string"},
			},
			"required":             []string{"job_id"},
			"additionalProperties": false,
		},
		handler: s.mcpConsoleRead,
	})

	// 20. console_send
	s.registerMCPTool(mcpTool{
		Name:        "console_send",
		Description: "Send text or a named key (ENTER, ESC, TAB, F1..F12, UP, DOWN, CTRL_C, CTRL_ALT_DEL) to an active job's SOL console (requires allow_disruptive).",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"job_id":        map[string]any{"type": "string"},
				"text":          map[string]any{"type": "string"},
				"key":           map[string]any{"type": "string"},
				"serial_target": map[string]any{"type": "string"},
			},
			"required":             []string{"job_id"},
			"additionalProperties": false,
		},
		handler: s.mcpConsoleSend,
	})

	// 21. guidance_save
	s.registerMCPTool(mcpTool{
		Name:        "guidance_save",
		Description: "Save a hardware quirk or verified runbook to the Guidance Store so future jobs receive it automatically on Turn 0.",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"id":     map[string]any{"type": "string"},
				"kind":   map[string]any{"type": "string", "enum": []string{"quirk", "runbook"}},
				"title":  map[string]any{"type": "string"},
				"tags":   map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
				"body":   map[string]any{"type": "string"},
				"job_id": map[string]any{"type": "string"},
			},
			"required":             []string{"id", "kind", "title", "body"},
			"additionalProperties": false,
		},
		handler: s.mcpGuidanceSave,
	})

	// 22. device_telemetry
	s.registerMCPTool(mcpTool{
		Name:        "device_telemetry",
		Description: "Query a device's observed status, sensors, firmware inventory, or recent events without opening a job lease.",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"device_id": map[string]any{"type": "string"},
				"kind":      map[string]any{"type": "string", "enum": []string{"status", "sensors", "firmware", "events"}},
				"limit":     map[string]any{"type": "integer"},
			},
			"required":             []string{"device_id", "kind"},
			"additionalProperties": false,
		},
		handler: s.mcpDeviceTelemetry,
	})
}

// --- Tool argument helpers ---

func mcpStr(args map[string]any, key string) string {
	v, _ := args[key].(string)
	return strings.TrimSpace(v)
}

func mcpBool(args map[string]any, key string, def bool) bool {
	if v, ok := args[key].(bool); ok {
		return v
	}
	return def
}

func mcpInt(args map[string]any, key string, def int) int {
	if f, ok := args[key].(float64); ok {
		return int(f)
	}
	return def
}

func mcpStringSlice(args map[string]any, key string) ([]string, error) {
	raw, exists := args[key]
	if !exists || raw == nil {
		return nil, nil
	}
	arr, ok := raw.([]any)
	if !ok {
		return nil, fmt.Errorf("%w: %s must be an array of strings", primitives.ErrValidation, key)
	}
	out := make([]string, 0, len(arr))
	for _, elem := range arr {
		s, ok := elem.(string)
		if !ok {
			return nil, fmt.Errorf("%w: %s elements must be strings", primitives.ErrValidation, key)
		}
		out = append(out, s)
	}
	return out, nil
}

func mcpStringMap(args map[string]any, key string) (map[string]string, error) {
	raw, exists := args[key]
	if !exists || raw == nil {
		return nil, nil
	}
	m, ok := raw.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("%w: %s must be an object of string values", primitives.ErrValidation, key)
	}
	out := make(map[string]string, len(m))
	for k, v := range m {
		s, ok := v.(string)
		if !ok {
			return nil, fmt.Errorf("%w: %s.%s must be a string", primitives.ErrValidation, key, k)
		}
		out[k] = s
	}
	return out, nil
}

func mcpAllowOnlyFields(args map[string]any, action string, allowed ...string) error {
	set := make(map[string]bool, len(allowed))
	for _, f := range allowed {
		set[f] = true
	}
	for k := range args {
		if !set[k] {
			return fmt.Errorf("%w: field %q is not valid for action %q", primitives.ErrValidation, k, action)
		}
	}
	return nil
}

func mcpDecodeOverlays(args map[string]any) ([]primitives.OverlaySpec, error) {
	raw, exists := args["overlays"]
	if !exists || raw == nil {
		return nil, nil
	}
	b, err := json.Marshal(raw)
	if err != nil {
		return nil, fmt.Errorf("%w: invalid overlays: %v", primitives.ErrValidation, err)
	}
	var out []primitives.OverlaySpec
	if err := json.Unmarshal(b, &out); err != nil {
		return nil, fmt.Errorf("%w: invalid overlays: %v", primitives.ErrValidation, err)
	}
	return out, nil
}

// --- Tool handlers ---

func (s *Server) mcpDeviceList(ctx context.Context, args map[string]any) (any, error) {
	if s.directory == nil {
		return nil, fmt.Errorf("%w: device directory not configured", primitives.ErrHardware)
	}
	devs, err := s.directory.ListDevices(ctx)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", primitives.ErrHardware, err)
	}
	wantState := strings.ToLower(mcpStr(args, "lifecycle_state"))
	wantVendor := strings.ToLower(mcpStr(args, "vendor"))

	type deviceSummary struct {
		ID              string `json:"id"`
		Name            string `json:"name,omitempty"`
		Serial          string `json:"serial,omitempty"`
		Vendor          string `json:"vendor,omitempty"`
		Model           string `json:"model,omitempty"`
		LifecycleState  string `json:"lifecycle_state,omitempty"`
		MaintenanceMode bool   `json:"maintenance_mode"`
		CleanupPending  bool   `json:"cleanup_pending"`
	}
	out := make([]deviceSummary, 0, len(devs))
	for _, d := range devs {
		if wantState != "" && !strings.EqualFold(string(d.LifecycleState), wantState) {
			continue
		}
		if wantVendor != "" && !strings.EqualFold(d.Vendor, wantVendor) {
			continue
		}
		out = append(out, deviceSummary{
			ID:              d.ID,
			Name:            d.Name,
			Serial:          d.Serial,
			Vendor:          d.Vendor,
			Model:           d.Model,
			LifecycleState:  string(d.LifecycleState),
			MaintenanceMode: d.MaintenanceMode,
			CleanupPending:  d.CleanupPending,
		})
	}
	return map[string]any{"devices": out}, nil
}

func (s *Server) mcpDeviceEnroll(ctx context.Context, args map[string]any) (any, error) {
	if s.directory == nil {
		return nil, fmt.Errorf("%w: device directory not configured", primitives.ErrHardware)
	}
	name := mcpStr(args, "name")
	serial := mcpStr(args, "serial")
	if err := validateCreateDevice(name, serial); err != nil {
		return nil, fmt.Errorf("%w: %v", primitives.ErrValidation, err)
	}
	macs, err := mcpStringSlice(args, "macs")
	if err != nil {
		return nil, fmt.Errorf("%w: macs: %v", primitives.ErrValidation, err)
	}
	d := models.DeviceIdentity{
		Name:           name,
		Serial:         serial,
		Vendor:         mcpStr(args, "vendor"),
		Model:          mcpStr(args, "model"),
		BMCIP:          mcpStr(args, "bmc_ip"),
		CredentialRef:  mcpStr(args, "credential_ref"),
		SMBIOSUUID:     mcpStr(args, "smbios_uuid"),
		MACs:           macs,
		LifecycleState: models.StateDiscovered,
	}
	id, err := s.directory.UpsertDevice(ctx, d)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", primitives.ErrHardware, err)
	}
	if stored, gerr := s.directory.GetDevice(ctx, id); gerr == nil {
		d = stored
	} else {
		d.ID = id
	}
	return map[string]any{"device": d}, nil
}

func (s *Server) mcpDeviceSetState(ctx context.Context, args map[string]any) (any, error) {
	devID := s.resolveDeviceID(ctx, mcpStr(args, "device_id"))
	state := mcpStr(args, "state")
	var maintPtr *bool
	if v, ok := args["maintenance_mode"].(bool); ok {
		maintPtr = &v
	}
	if state == "" && maintPtr == nil {
		return nil, fmt.Errorf("%w: at least one of state or maintenance_mode is required", primitives.ErrValidation)
	}
	return s.patchDeviceState(ctx, devID, patchDeviceStateRequest{
		State:             state,
		MaintenanceMode:   maintPtr,
		MaintenanceReason: mcpStr(args, "maintenance_reason"),
	})
}

func (s *Server) mcpScriptList(_ context.Context, args map[string]any) (any, error) {
	if s.scriptStore == nil {
		return nil, fmt.Errorf("%w: script store not configured", primitives.ErrHardware)
	}
	if matchJob := mcpStr(args, "match_job"); matchJob != "" {
		j, err := s.primitives.GetJob(matchJob)
		if err != nil {
			return nil, err
		}
		return map[string]any{"scripts": s.scriptStore.Match(j.FingerprintTags, j.Intent, 50)}, nil
	}
	return map[string]any{"scripts": s.scriptStore.List(mcpStr(args, "tag"))}, nil
}

func (s *Server) mcpScriptRun(ctx context.Context, args map[string]any) (any, error) {
	if s.scriptRunner == nil {
		return nil, fmt.Errorf("%w: script runner not configured", primitives.ErrHardware)
	}
	params, _ := args["params"].(map[string]any)
	req := script.RunRequest{
		ScriptID:            mcpStr(args, "script_id"),
		DeviceID:            mcpStr(args, "device_id"),
		Params:              params,
		OnError:             mcpStr(args, "on_error"),
		DryRun:              mcpBool(args, "dry_run", false),
		MaintenanceOverride: mcpBool(args, "maintenance_override", false),
		IdempotencyKey:      mcpStr(args, "idempotency_key"),
		SerialTarget:        mcpStr(args, "serial_target"),
	}
	return s.scriptRunner.Run(ctx, req)
}

func (s *Server) mcpJobStart(ctx context.Context, args map[string]any) (any, error) {
	return s.primitives.StartJob(ctx, primitives.StartJobInput{
		DeviceID:                mcpStr(args, "device_id"),
		Intent:                  mcpStr(args, "intent"),
		AllowDisruptive:         mcpBool(args, "allow_disruptive", false),
		AllowDestructive:        mcpBool(args, "allow_destructive", false),
		AllowCredentialMutation: mcpBool(args, "allow_credential_mutation", false),
		MaintenanceOverride:     mcpBool(args, "maintenance_override", false),
		IdempotencyKey:          mcpStr(args, "idempotency_key"),
		BMCEndpoint:             mcpStr(args, "bmc_endpoint"),
		SystemID:                mcpStr(args, "system_id"),
		SerialTarget:            mcpStr(args, "serial_target"),
		Transport:               primitives.ControlTransport(mcpStr(args, "transport")),
	})
}

func (s *Server) mcpJobStatus(_ context.Context, args map[string]any) (any, error) {
	return s.primitives.GetJob(mcpStr(args, "job_id"))
}

func (s *Server) mcpJobComplete(ctx context.Context, args map[string]any) (any, error) {
	return s.primitives.CompleteJob(ctx, mcpStr(args, "job_id"), mcpStr(args, "summary"), mcpBool(args, "hold_rescue", false))
}

func (s *Server) mcpJobCancel(ctx context.Context, args map[string]any) (any, error) {
	return s.primitives.CancelJob(ctx, mcpStr(args, "job_id"), mcpStr(args, "reason"))
}

func (s *Server) mcpEventsWait(ctx context.Context, args map[string]any) (any, error) {
	afterRaw := mcpInt(args, "after_seq", -1)
	if afterRaw < 0 {
		return nil, fmt.Errorf("%w: after_seq must be >= 0", primitives.ErrValidation)
	}
	timeoutS := mcpInt(args, "timeout_s", 30)
	if timeoutS < 0 || timeoutS > 60 {
		return nil, fmt.Errorf("%w: timeout_s must be between 0 and 60", primitives.ErrValidation)
	}
	until, err := mcpStringSlice(args, "until")
	if err != nil {
		return nil, err
	}
	types, err := mcpStringSlice(args, "types")
	if err != nil {
		return nil, err
	}
	limit := mcpInt(args, "limit", 0)
	jobID := mcpStr(args, "job_id")
	deviceID := mcpStr(args, "device_id")

	if timeoutS == 0 {
		return s.primitives.Events().Since(ctx, eventlog.SinceFilter{
			JobID:    jobID,
			DeviceID: deviceID,
			AfterSeq: uint64(afterRaw),
			Types:    types,
			Limit:    limit,
		})
	}
	waitCtx, cancel := context.WithTimeout(ctx, time.Duration(timeoutS)*time.Second)
	defer cancel()
	return s.primitives.Events().Wait(waitCtx, eventlog.WaitFilter{
		JobID:    jobID,
		DeviceID: deviceID,
		AfterSeq: uint64(afterRaw),
		Types:    types,
		Until:    until,
		Limit:    limit,
	})
}

func (s *Server) mcpRedfishMap(ctx context.Context, args map[string]any) (any, error) {
	return s.primitives.RedfishMap(ctx, mcpStr(args, "job_id"))
}

func (s *Server) mcpRedfishRequest(ctx context.Context, args map[string]any) (any, error) {
	jobID := mcpStr(args, "job_id")
	action := mcpStr(args, "action")

	switch action {
	case "request":
		if err := mcpAllowOnlyFields(args, action, "job_id", "action", "method", "path", "headers", "body"); err != nil {
			return nil, err
		}
		method := mcpStr(args, "method")
		path := mcpStr(args, "path")
		if method == "" || path == "" {
			return nil, fmt.Errorf("%w: method and path are required for action %q", primitives.ErrValidation, action)
		}
		hdrs, err := mcpStringMap(args, "headers")
		if err != nil {
			return nil, err
		}
		var bodyRaw json.RawMessage
		if rawBody, ok := args["body"]; ok && rawBody != nil {
			b, err := json.Marshal(rawBody)
			if err != nil {
				return nil, fmt.Errorf("%w: invalid body: %v", primitives.ErrValidation, err)
			}
			bodyRaw = b
		}
		resp, seq, err := s.primitives.RedfishRequest(ctx, jobID, redfish.RawHTTPRequest{
			Method:  method,
			Path:    path,
			Headers: hdrs,
			Body:    bodyRaw,
		})
		if err != nil {
			return nil, err
		}
		return map[string]any{"response": resp, "latest_seq": seq}, nil

	case "wait_task":
		if err := mcpAllowOnlyFields(args, action, "job_id", "action", "task_uri", "bmc_reboot_expected", "timeout_s"); err != nil {
			return nil, err
		}
		taskURI := mcpStr(args, "task_uri")
		if taskURI == "" {
			return nil, fmt.Errorf("%w: task_uri is required for action %q", primitives.ErrValidation, action)
		}
		waitCtx := ctx
		if ts := mcpInt(args, "timeout_s", 0); ts > 0 {
			var cancel context.CancelFunc
			waitCtx, cancel = context.WithTimeout(ctx, time.Duration(ts)*time.Second)
			defer cancel()
		}
		task, err := s.primitives.RedfishWaitTask(waitCtx, jobID, taskURI, mcpBool(args, "bmc_reboot_expected", false), 2*time.Second)
		if err != nil {
			return nil, err
		}
		return map[string]any{"task": task, "latest_seq": s.primitives.Events().LatestSeq()}, nil

	case "rotate_password":
		if err := mcpAllowOnlyFields(args, action, "job_id", "action", "generate", "from_secret", "length"); err != nil {
			return nil, err
		}
		fromSecret := mcpStr(args, "from_secret")
		generate := mcpBool(args, "generate", fromSecret == "")
		return s.primitives.RotatePassword(ctx, jobID, primitives.RotatePasswordOptions{
			Generate:   generate,
			FromSecret: fromSecret,
			Length:     mcpInt(args, "length", 0),
		})

	case "push_firmware":
		if err := mcpAllowOnlyFields(args, action, "job_id", "action", "blob_id", "targets"); err != nil {
			return nil, err
		}
		blobID := mcpStr(args, "blob_id")
		if blobID == "" {
			return nil, fmt.Errorf("%w: blob_id is required for action %q", primitives.ErrValidation, action)
		}
		targets, err := mcpStringSlice(args, "targets")
		if err != nil {
			return nil, err
		}
		return s.primitives.PushFirmware(ctx, jobID, blobID, targets)

	default:
		return nil, fmt.Errorf("%w: unknown redfish_request action %q", primitives.ErrValidation, action)
	}
}

func (s *Server) mcpBlobStage(ctx context.Context, args map[string]any) (any, error) {
	jobID := mcpStr(args, "job_id")
	action := mcpStr(args, "action")

	switch action {
	case "fetch":
		if err := mcpAllowOnlyFields(args, action, "action", "job_id", "source", "sha256", "filename"); err != nil {
			return nil, err
		}
		source := mcpStr(args, "source")
		if source == "" {
			return nil, fmt.Errorf("%w: source is required for action %q", primitives.ErrValidation, action)
		}
		return s.primitives.BlobFetch(ctx, jobID, source, mcpStr(args, "sha256"), mcpStr(args, "filename"))

	case "pull_oci":
		if err := mcpAllowOnlyFields(args, action, "action", "job_id", "image_ref"); err != nil {
			return nil, err
		}
		imageRef := mcpStr(args, "image_ref")
		if imageRef == "" {
			return nil, fmt.Errorf("%w: image_ref is required for action %q", primitives.ErrValidation, action)
		}
		return s.primitives.BlobPullOCI(ctx, jobID, imageRef)

	case "expose":
		if err := mcpAllowOnlyFields(args, action, "action", "job_id", "blob_id", "filename"); err != nil {
			return nil, err
		}
		blobID := mcpStr(args, "blob_id")
		if blobID == "" {
			return nil, fmt.Errorf("%w: blob_id is required for action %q", primitives.ErrValidation, action)
		}
		u, exp, err := s.primitives.BlobExpose(jobID, blobID, mcpStr(args, "filename"))
		if err != nil {
			return nil, err
		}
		return map[string]any{"url": u, "exposure": exp}, nil

	default:
		return nil, fmt.Errorf("%w: unknown blob_stage action %q", primitives.ErrValidation, action)
	}
}

func (s *Server) mcpMediaManage(ctx context.Context, args map[string]any) (any, error) {
	jobID := mcpStr(args, "job_id")
	action := mcpStr(args, "action")

	switch action {
	case "compose_iso":
		if err := mcpAllowOnlyFields(args, action, "action", "job_id", "base", "overlays", "volume_label"); err != nil {
			return nil, err
		}
		base := mcpStr(args, "base")
		if base == "" {
			return nil, fmt.Errorf("%w: base is required for action %q", primitives.ErrValidation, action)
		}
		overlays, err := mcpDecodeOverlays(args)
		if err != nil {
			return nil, err
		}
		return s.primitives.ComposeISO(ctx, primitives.ComposeISORequest{
			JobID:       jobID,
			Base:        base,
			Overlays:    overlays,
			VolumeLabel: mcpStr(args, "volume_label"),
		})

	case "insert":
		if err := mcpAllowOnlyFields(args, action, "action", "job_id", "image_url", "boot_once"); err != nil {
			return nil, err
		}
		imageURL := mcpStr(args, "image_url")
		if imageURL == "" {
			return nil, fmt.Errorf("%w: image_url is required for action %q", primitives.ErrValidation, action)
		}
		seq, err := s.primitives.MediaInsert(ctx, jobID, imageURL, mcpBool(args, "boot_once", true))
		if err != nil {
			return nil, err
		}
		return map[string]any{"inserted": true, "latest_seq": seq}, nil

	case "eject":
		if err := mcpAllowOnlyFields(args, action, "action", "job_id"); err != nil {
			return nil, err
		}
		seq, err := s.primitives.MediaEject(ctx, jobID)
		if err != nil {
			return nil, err
		}
		return map[string]any{"ejected": true, "latest_seq": seq}, nil

	default:
		return nil, fmt.Errorf("%w: unknown media_manage action %q", primitives.ErrValidation, action)
	}
}

func (s *Server) mcpGuestBootLive(ctx context.Context, args map[string]any) (any, error) {
	overlays, err := mcpDecodeOverlays(args)
	if err != nil {
		return nil, err
	}
	var timeout time.Duration
	timeoutStr := mcpStr(args, "timeout")
	if timeoutStr != "" {
		d, err := time.ParseDuration(timeoutStr)
		if err != nil || d <= 0 {
			return nil, fmt.Errorf("%w: invalid timeout %q", primitives.ErrValidation, timeoutStr)
		}
		timeout = d
	}
	var netCfg *agent.GuestNetConfig
	if rawNet, ok := args["net"]; ok && rawNet != nil {
		b, merr := json.Marshal(rawNet)
		if merr != nil {
			return nil, fmt.Errorf("%w: invalid net object: %v", primitives.ErrValidation, merr)
		}
		var nc agent.GuestNetConfig
		if uerr := json.Unmarshal(b, &nc); uerr != nil {
			return nil, fmt.Errorf("%w: invalid net object: %v", primitives.ErrValidation, uerr)
		}
		if verr := agent.ValidateGuestNetConfig(&nc); verr != nil {
			return nil, fmt.Errorf("%w: %v", primitives.ErrValidation, verr)
		}
		netCfg = &nc
	}
	return s.primitives.GuestBootLive(ctx, primitives.GuestBootLiveRequest{
		JobID:          mcpStr(args, "job_id"),
		Overlays:       overlays,
		SerialTarget:   mcpStr(args, "serial_target"),
		BootDelivery:   mcpStr(args, "boot_delivery"),
		GuestTransport: mcpStr(args, "guest_transport"),
		Net:            netCfg,
		Timeout:        timeout,
		TimeoutStr:     timeoutStr,
	})
}

func (s *Server) mcpGuestRPC(ctx context.Context, args map[string]any) (any, error) {
	jobID := mcpStr(args, "job_id")
	action := mcpStr(args, "action")
	serialTarget := mcpStr(args, "serial_target")
	timeoutStr := mcpStr(args, "timeout")

	rpcReq := agent.GuestRPCRequest{
		ID:      fmt.Sprintf("mcp-%d", time.Now().UnixNano()),
		Method:  action,
		Timeout: timeoutStr,
	}
	firmwareFlash := false

	switch action {
	case "exec":
		if err := mcpAllowOnlyFields(args, action, "job_id", "action", "serial_target", "timeout", "command", "args", "env", "container_tar", "firmware_flash"); err != nil {
			return nil, err
		}
		cmd := mcpStr(args, "command")
		if cmd == "" {
			return nil, fmt.Errorf("%w: command is required for action %q", primitives.ErrValidation, action)
		}
		cmdArgs, err := mcpStringSlice(args, "args")
		if err != nil {
			return nil, err
		}
		envMap, err := mcpStringMap(args, "env")
		if err != nil {
			return nil, err
		}
		rpcReq.Command = cmd
		rpcReq.Args = cmdArgs
		rpcReq.Env = envMap
		rpcReq.ContainerTar = mcpStr(args, "container_tar")
		firmwareFlash = mcpBool(args, "firmware_flash", false)

	case "stream_image":
		if err := mcpAllowOnlyFields(args, action, "job_id", "action", "serial_target", "timeout", "source", "target"); err != nil {
			return nil, err
		}
		src := mcpStr(args, "source")
		tgt := mcpStr(args, "target")
		if src == "" || tgt == "" {
			return nil, fmt.Errorf("%w: source and target are required for action %q", primitives.ErrValidation, action)
		}
		rpcReq.Source = src
		rpcReq.Target = tgt

	case "put_file":
		if err := mcpAllowOnlyFields(args, action, "job_id", "action", "serial_target", "timeout", "path", "content_base64", "mode"); err != nil {
			return nil, err
		}
		p := mcpStr(args, "path")
		content := mcpStr(args, "content_base64")
		if p == "" || content == "" {
			return nil, fmt.Errorf("%w: path and content_base64 are required for action %q", primitives.ErrValidation, action)
		}
		rpcReq.Path = p
		rpcReq.ContentBase64 = content
		if mode := mcpInt(args, "mode", 0); mode > 0 {
			rpcReq.Mode = uint32(mode)
		}

	case "get_file":
		if err := mcpAllowOnlyFields(args, action, "job_id", "action", "serial_target", "timeout", "path", "max_bytes"); err != nil {
			return nil, err
		}
		p := mcpStr(args, "path")
		if p == "" {
			return nil, fmt.Errorf("%w: path is required for action %q", primitives.ErrValidation, action)
		}
		rpcReq.Path = p
		if maxB := mcpInt(args, "max_bytes", 0); maxB > 0 {
			rpcReq.MaxBytes = int64(maxB)
		}

	default:
		return nil, fmt.Errorf("%w: unknown guest_rpc action %q", primitives.ErrValidation, action)
	}

	resp, seq, err := s.primitives.CallGuestRPC(ctx, jobID, rpcReq, firmwareFlash, serialTarget)
	if err != nil {
		return nil, err
	}
	return map[string]any{"response": resp, "latest_seq": seq}, nil
}

func (s *Server) mcpVerify(ctx context.Context, args map[string]any) (any, error) {
	jobID := mcpStr(args, "job_id")
	action := mcpStr(args, "action")

	switch action {
	case "bmc_hygiene":
		if err := mcpAllowOnlyFields(args, action, "job_id", "action"); err != nil {
			return nil, err
		}
		return s.primitives.VerifyBMCHygiene(ctx, jobID)

	case "redfish":
		if err := mcpAllowOnlyFields(args, action, "job_id", "action", "path", "expect"); err != nil {
			return nil, err
		}
		p := mcpStr(args, "path")
		expect, err := mcpStringMap(args, "expect")
		if err != nil {
			return nil, err
		}
		if p == "" || len(expect) == 0 {
			return nil, fmt.Errorf("%w: path and expect are required for action %q", primitives.ErrValidation, action)
		}
		return s.primitives.VerifyRedfish(ctx, jobID, p, expect)

	case "inband":
		if err := mcpAllowOnlyFields(args, action, "job_id", "action", "checks", "serial_target"); err != nil {
			return nil, err
		}
		rawChecks, ok := args["checks"]
		if !ok || rawChecks == nil {
			return nil, fmt.Errorf("%w: checks is required for action %q", primitives.ErrValidation, action)
		}
		b, err := json.Marshal(rawChecks)
		if err != nil {
			return nil, fmt.Errorf("%w: invalid checks: %v", primitives.ErrValidation, err)
		}
		var checks []agent.InbandCheckSpec
		if err := json.Unmarshal(b, &checks); err != nil || len(checks) == 0 {
			return nil, fmt.Errorf("%w: checks must be a non-empty array", primitives.ErrValidation)
		}
		return s.primitives.VerifyInband(ctx, jobID, checks, mcpStr(args, "serial_target"))

	case "boot_evidence":
		if err := mcpAllowOnlyFields(args, action, "job_id", "action", "scheme", "sol_pattern", "params"); err != nil {
			return nil, err
		}
		params, _ := args["params"].(map[string]any)
		return s.primitives.VerifyBootEvidence(ctx, jobID, mcpStr(args, "scheme"), mcpStr(args, "sol_pattern"), params)

	default:
		return nil, fmt.Errorf("%w: unknown verify action %q", primitives.ErrValidation, action)
	}
}

func (s *Server) mcpConsoleScreenshot(ctx context.Context, args map[string]any) (any, error) {
	if s.primitives == nil {
		return nil, fmt.Errorf("primitives kernel not configured")
	}
	jobID := mcpStr(args, "job_id")
	kind := redfish.ScreenshotKind(mcpStr(args, "kind"))
	res, err := s.primitives.ConsoleScreenshot(ctx, jobID, kind)
	if err != nil {
		return nil, err
	}
	var imgBytes []byte
	if res.Blob.ID != "" {
		src, rerr := s.primitives.Blobs().Resolve(res.Blob.ID)
		if rerr != nil {
			return nil, fmt.Errorf("resolve screenshot blob: %w", rerr)
		}
		if len(src.RAMData) > 0 {
			imgBytes = src.RAMData
		} else if src.DiskPath != "" {
			b, rerr := os.ReadFile(src.DiskPath)
			if rerr != nil {
				return nil, fmt.Errorf("read screenshot blob: %w", rerr)
			}
			imgBytes = b
		}
	}
	return mcpImageToolResponse{
		Metadata: res,
		Data:     imgBytes,
		MimeType: res.MediaType,
	}, nil
}

func (s *Server) mcpConsoleRead(ctx context.Context, args map[string]any) (any, error) {
	if s.primitives == nil {
		return nil, fmt.Errorf("primitives kernel not configured")
	}
	return s.primitives.ConsoleRead(
		ctx,
		mcpStr(args, "job_id"),
		mcpInt(args, "since_offset", 0),
		mcpInt(args, "tail", 200),
		mcpStr(args, "serial_target"),
	)
}

func (s *Server) mcpConsoleSend(ctx context.Context, args map[string]any) (any, error) {
	if s.primitives == nil {
		return nil, fmt.Errorf("primitives kernel not configured")
	}
	rawText, _ := args["text"].(string)
	n, seq, err := s.primitives.ConsoleSend(
		ctx,
		mcpStr(args, "job_id"),
		rawText,
		mcpStr(args, "key"),
		mcpStr(args, "serial_target"),
	)
	if err != nil {
		return nil, err
	}
	return map[string]any{"bytes_written": n, "latest_seq": seq}, nil
}

func (s *Server) mcpGuidanceSave(ctx context.Context, args map[string]any) (any, error) {
	if s.primitives == nil {
		return nil, fmt.Errorf("primitives kernel not configured")
	}
	tags, err := mcpStringSlice(args, "tags")
	if err != nil {
		return nil, fmt.Errorf("%w: tags: %v", primitives.ErrValidation, err)
	}
	saved, err := s.primitives.SaveGuidance(ctx, mcpStr(args, "job_id"), guidance.Entry{
		ID:    mcpStr(args, "id"),
		Kind:  mcpStr(args, "kind"),
		Title: mcpStr(args, "title"),
		Tags:  tags,
		Body:  mcpStr(args, "body"),
	})
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"guidance":   saved,
		"latest_seq": s.primitives.Events().LatestSeq(),
	}, nil
}

func (s *Server) mcpDeviceTelemetry(ctx context.Context, args map[string]any) (any, error) {
	if s.observe == nil {
		return nil, fmt.Errorf("%w: observe service not configured", primitives.ErrHardware)
	}
	devID := s.resolveDeviceID(ctx, mcpStr(args, "device_id"))
	kind := strings.ToLower(mcpStr(args, "kind"))
	limit := mcpInt(args, "limit", 50)
	if limit <= 0 || limit > maxListLimit {
		limit = maxListLimit
	}
	switch kind {
	case "status":
		return s.observe.Status(ctx, devID)
	case "sensors":
		rows, err := s.observe.ListSensors(ctx, devID, time.Time{}, limit)
		if err != nil {
			return nil, fmt.Errorf("%w: %v", primitives.ErrHardware, err)
		}
		return map[string]any{"device_id": devID, "sensors": rows}, nil
	case "firmware":
		rows, err := s.observe.ListFirmware(ctx, devID, limit)
		if err != nil {
			return nil, fmt.Errorf("%w: %v", primitives.ErrHardware, err)
		}
		return map[string]any{"device_id": devID, "firmware": rows}, nil
	case "events":
		rows, err := s.observe.ListEvents(ctx, devID, time.Time{}, limit)
		if err != nil {
			return nil, fmt.Errorf("%w: %v", primitives.ErrHardware, err)
		}
		return map[string]any{"device_id": devID, "events": rows}, nil
	default:
		return nil, fmt.Errorf("%w: unknown device_telemetry kind %q", primitives.ErrValidation, kind)
	}
}
