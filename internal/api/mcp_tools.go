// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/mattcburns/shoal/internal/agent"
	"github.com/mattcburns/shoal/internal/common/auth"
	"github.com/mattcburns/shoal/internal/common/directory"
	"github.com/mattcburns/shoal/internal/common/eventlog"
	"github.com/mattcburns/shoal/internal/common/models"
	"github.com/mattcburns/shoal/internal/common/redfish"
	"github.com/mattcburns/shoal/internal/primitives"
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
			}, []string{"script_id", "device_id"}),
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
				"allow_credential_mutation": boolProp("Permit AccountService password updates"),
				"maintenance_override":      boolProp("Override active-host maintenance_mode gate"),
				"idempotency_key":           strProp("Optional idempotency key"),
			}, []string{"device_id", "intent"}),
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
			Name:        "blob_stage",
			Description: "Manage CAS/RAM blobs: fetch, put, pull_oci, expose, list, inspect_iso, or evict.",
			InputSchema: objSchema(map[string]any{
				"action":         strProp("fetch | put | pull_oci | expose | list | inspect_iso | evict"),
				"job_id":         strProp("Optional job ID (required for expose and secret put)"),
				"source":         strProp("Local SHOAL_ISO_DIR filename or http(s):// URL for fetch"),
				"sha256":         strProp("Optional expected SHA-256 hex digest for fetch"),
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
	case "job_status", "redfish_map":
		return auth.PermJobRead
	case "events_wait":
		return auth.PermEventRead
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
		res, err = s.mcpScriptList(rawArgs)
	case "script_run":
		res, err = s.mcpScriptRun(ctx, rawArgs)
	case "job_start":
		res, err = s.mcpJobStart(ctx, rawArgs)
	case "job_status":
		res, err = s.mcpJobStatus(rawArgs)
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
	all, err := s.directory.ListDevices(ctx)
	if err != nil {
		return nil, err
	}
	p, hasPrincipal := auth.PrincipalFromContext(ctx)
	slices.SortFunc(all, func(a, b models.DeviceIdentity) int {
		return cmp.Compare(a.ID, b.ID)
	})
	out := make([]primitives.GuideDeviceSummary, 0, len(all))
	for _, d := range all {
		if hasPrincipal && !p.MatchesDevice(d.Labels) {
			continue
		}
		out = append(out, toGuideDeviceSummary(d))
	}
	return map[string]any{"devices": out}, nil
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

func (s *Server) mcpScriptList(raw json.RawMessage) (any, error) {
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
		AllowCredentialMutation bool   `json:"allow_credential_mutation"`
		MaintenanceOverride     bool   `json:"maintenance_override"`
		IdempotencyKey          string `json:"idempotency_key"`
	}
	if err := decodeToolArgs(raw, &args); err != nil {
		return nil, err
	}
	return s.primitives.StartJob(ctx, primitives.StartJobInput{
		DeviceID:                args.DeviceID,
		BMCEndpoint:             args.BMCEndpoint,
		SystemID:                args.SystemID,
		SerialTarget:            args.SerialTarget,
		Intent:                  args.Intent,
		AllowDisruptive:         args.AllowDisruptive,
		AllowDestructive:        args.AllowDestructive,
		AllowCredentialMutation: args.AllowCredentialMutation,
		MaintenanceOverride:     args.MaintenanceOverride,
		IdempotencyKey:          args.IdempotencyKey,
	})
}

func (s *Server) mcpJobStatus(raw json.RawMessage) (any, error) {
	var args struct {
		JobID string `json:"job_id"`
	}
	if err := decodeToolArgs(raw, &args); err != nil {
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
	if len(args.Until) > 0 {
		waitCtx, cancel := context.WithTimeout(ctx, parseToolDuration(args.Timeout, 60*time.Second))
		defer cancel()
		return s.primitives.Events().Wait(waitCtx, eventlog.WaitFilter{
			JobID:    args.JobID,
			DeviceID: args.DeviceID,
			AfterSeq: args.AfterSeq,
			Types:    args.Types,
			Until:    args.Until,
			Limit:    args.Limit,
		})
	}
	return s.primitives.Events().Since(ctx, eventlog.SinceFilter{
		JobID:    args.JobID,
		DeviceID: args.DeviceID,
		AfterSeq: args.AfterSeq,
		Types:    args.Types,
		Limit:    args.Limit,
	})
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

func (s *Server) mcpBlobStage(ctx context.Context, raw json.RawMessage) (any, error) {
	var args struct {
		Action        string `json:"action"`
		JobID         string `json:"job_id"`
		Source        string `json:"source"`
		SHA256        string `json:"sha256"`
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
		meta, err := s.primitives.BlobFetch(ctx, args.JobID, args.Source, args.SHA256, args.Filename)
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
		u, exp, err := s.primitives.BlobExpose(args.JobID, args.BlobID, args.Filename)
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
