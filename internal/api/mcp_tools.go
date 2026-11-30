// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/mattcburns/shoal/internal/agent"
	"github.com/mattcburns/shoal/internal/common/eventlog"
	"github.com/mattcburns/shoal/internal/common/models"
	"github.com/mattcburns/shoal/internal/common/redfish"
	"github.com/mattcburns/shoal/internal/primitives"
	"github.com/mattcburns/shoal/internal/primitives/script"
)

func mcpToolDefs() []any {
	str := func(desc string) map[string]any {
		return map[string]any{"type": "string", "description": desc}
	}
	boolean := func(desc string) map[string]any {
		return map[string]any{"type": "boolean", "description": desc}
	}
	enum := func(desc string, values ...string) map[string]any {
		return map[string]any{"type": "string", "enum": values, "description": desc}
	}
	obj := func(desc string) map[string]any {
		return map[string]any{"type": "object", "description": desc}
	}
	arr := func(desc string) map[string]any {
		return map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": desc}
	}
	tool := func(name, desc string, props map[string]any, required ...string) map[string]any {
		schema := map[string]any{
			"type":                 "object",
			"properties":           props,
			"additionalProperties": false,
		}
		if len(required) > 0 {
			schema["required"] = required
		}
		return map[string]any{
			"name":        name,
			"description": desc,
			"inputSchema": schema,
		}
	}
	return []any{
		tool("device_list", "List known servers. Results include id, vendor, model, lifecycle_state, maintenance_mode, cleanup_pending, site_id, and tenant_id.", map[string]any{}),
		tool("device_set_state", "Update a device resting state (enroll, manageable, available, active, rescue, failed, discovered, ready, provisioned) or maintenance_mode.", map[string]any{
			"device_id":          str("Device id, name, or serial."),
			"state":              str("Resting lifecycle state."),
			"maintenance_mode":   boolean("Orthogonal maintenance flag. Required before disruptive work on an active host."),
			"maintenance_reason": str("Reason recorded while maintenance_mode is true."),
		}, "device_id"),
		tool("script_list", "List Layer 0/1/2 operator scripts. Pass tag or match_job.", map[string]any{
			"tag":       str("Exact tag filter."),
			"match_job": str("Rank scripts against this job's fingerprint and intent."),
		}),
		tool("script_run", "Run a validated operator script on the kernel. Pass device_id. Do not send a BMC password.", map[string]any{
			"script_id":            str("Script id, for example inspect-hardware."),
			"device_id":            str("Target device id."),
			"bmc_endpoint":         str("BMC base URL when the directory has no endpoint."),
			"system_id":            str("Optional Redfish system id."),
			"serial_target":        str("Optional SOL target."),
			"params":               obj("Script parameter values."),
			"on_error":             enum("Override script on_error.", "pause", "cleanup_and_fail"),
			"dry_run":              boolean("Validate and return without leasing the device."),
			"maintenance_override": boolean("Allow a disruptive script on an active host."),
			"idempotency_key":      str("Stable key for a retried run."),
		}, "script_id", "device_id"),
		tool("job_start", "Lease a device, probe the Redfish fingerprint, and return matched guidance. Pass device_id only.", map[string]any{
			"device_id":                 str("Target device id."),
			"intent":                    str("Why this lease exists."),
			"bmc_endpoint":              str("BMC base URL when the directory has no endpoint."),
			"system_id":                 str("Optional Redfish system id."),
			"serial_target":             str("Optional SOL target."),
			"allow_disruptive":          boolean("Permit power, media, and other disruptive calls."),
			"allow_destructive":         boolean("Permit destructive calls such as disk writes."),
			"allow_credential_mutation": boolean("Permit BMC account changes."),
			"maintenance_override":      boolean("Allow disruptive work on an active host."),
			"idempotency_key":           str("Stable key for a retried start."),
		}, "device_id", "intent"),
		tool("job_status", "Inspect job state, plan, assertions, receipt, and latest_seq.", map[string]any{
			"job_id": str("Job id returned by job_start or script_run."),
		}, "job_id"),
		tool("job_complete", "Require oob.bmc_hygiene, emit a receipt, tear down mounts, and release the lease.", map[string]any{
			"job_id":      str("Job id."),
			"summary":     str("Completion summary."),
			"hold_rescue": boolean("Keep the host in rescue instead of releasing to the resting state."),
		}, "job_id"),
		tool("job_cancel", "Abort the job, run best-effort BMC cleanup while honoring flash_lock, and release the lease.", map[string]any{
			"job_id": str("Job id."),
			"reason": str("Why the job is ending."),
		}, "job_id"),
		tool("events_wait", "Block until a matching causal event arrives, or return events since after_seq. Cap is 60s. Poll in 30-60s slices.", map[string]any{
			"job_id":    str("Optional job filter."),
			"device_id": str("Optional device filter."),
			"after_seq": map[string]any{"type": "integer", "description": "Return events with seq greater than this."},
			"types":     arr("Event type filters for the returned batch."),
			"until":     arr("Event types that end the wait, such as guest.ready or media.first_byte_read."),
			"timeout":   str("Go duration. Values above 60s are capped at 60s. Default 60s."),
			"limit":     map[string]any{"type": "integer", "description": "Maximum events to return."},
		}),
		tool("redfish_map", "Discover Systems, Managers, VirtualMedia, and AllowableValues on the leased BMC.", map[string]any{
			"job_id": str("Active job id."),
		}, "job_id"),
		tool("redfish_request", "Brokered GET, POST, PATCH, or DELETE on the leased BMC. Paths start with /redfish/. flash_lock and capability gates apply. Do not send a password.", map[string]any{
			"job_id":  str("Active job id."),
			"method":  enum("HTTP method.", "GET", "POST", "PATCH", "DELETE", "HEAD"),
			"path":    str("Redfish path beginning with /redfish/."),
			"body":    obj("JSON request body for mutations."),
			"headers": obj("Extra request headers."),
		}, "job_id", "path"),
		tool("blob_stage", "Fetch a remote artifact, pull an OCI image, or expose a cached blob to the BMC.", map[string]any{
			"action":          enum("What to do.", "fetch", "pull-oci", "expose"),
			"job_id":          str("Active job id."),
			"source":          str("Remote URL for fetch."),
			"expected_sha256": str("Optional expected digest for fetch."),
			"filename":        str("Filename for fetch or expose."),
			"image_ref":       str("OCI reference for pull-oci."),
			"blob_id":         str("Cached blob id for expose."),
		}, "action", "job_id"),
		tool("media_manage", "Compose a zero-copy VirtualISO, insert virtual media, or eject it.", map[string]any{
			"action":       enum("What to do.", "compose-iso", "insert", "eject"),
			"job_id":       str("Active job id."),
			"base":         str("compose-iso base: shoal-live, empty, or a blob id."),
			"overlays":     map[string]any{"type": "array", "description": "Overlay files for compose-iso."},
			"volume_label": str("ISO volume label."),
			"url":          str("Image URL for insert."),
			"boot_once":    boolean("Boot from the inserted image once."),
		}, "action", "job_id"),
		tool("guest_boot_live", "Boot shoal-live with zero-copy overlays and wait for GUEST_READY over SOL.", map[string]any{
			"job_id":        str("Active job id. The job needs allow_disruptive."),
			"overlays":      map[string]any{"type": "array", "description": "Optional ISO overlays."},
			"serial_target": str("Optional SOL target."),
			"timeout":       str("Go duration for the GUEST_READY wait. Default 5m."),
		}, "job_id"),
		tool("guest_rpc", "Run exec, stream_image, put_file, or get_file inside shoal-guestd. exec with firmware_flash engages flash_lock.", map[string]any{
			"job_id":         str("Active job id."),
			"method":         enum("Guest RPC method.", "exec", "stream_image", "put_file", "get_file"),
			"command":        str("Executable for exec."),
			"args":           arr("Arguments. The executable is not looked up through a shell."),
			"env":            obj("Environment entries for exec."),
			"container_tar":  str("Optional air-gapped container tar blob id for exec."),
			"source":         str("Source path or blob for stream_image or put_file."),
			"target":         str("Guest target path."),
			"path":           str("Guest path for get_file."),
			"content_base64": str("Inline file bytes for put_file."),
			"firmware_flash": boolean("Treat exec as an in-band firmware flash and engage flash_lock."),
			"serial_target":  str("Optional SOL target."),
			"timeout":        str("Go duration. Default 15m."),
		}, "job_id", "method"),
		tool("verify", "Run an out-of-band proof: bmc_hygiene, redfish, inband, or boot_evidence.", map[string]any{
			"kind":          enum("Proof to run.", "bmc_hygiene", "redfish", "inband", "boot_evidence"),
			"job_id":        str("Active job id."),
			"path":          str("Redfish path for kind redfish."),
			"expectations":  obj("Redfish JSON field expectations."),
			"checks":        map[string]any{"type": "array", "description": "In-band checks."},
			"serial_target": str("Optional SOL target for in-band checks."),
			"scheme":        str("boot_evidence scheme."),
			"sol_pattern":   str("SOL pattern for boot_evidence."),
			"params":        obj("Extra boot_evidence parameters."),
		}, "kind", "job_id"),
	}
}

func (s *Server) mcpToolsCall(r *http.Request, params json.RawMessage) (string, any, *mcpErrorBody) {
	var call struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
	}
	if len(bytesTrim(params)) > 0 {
		if err := json.Unmarshal(params, &call); err != nil {
			return "", nil, &mcpErrorBody{Code: -32602, Message: "invalid params"}
		}
	}
	name := strings.TrimSpace(call.Name)
	if name == "" {
		return "", nil, &mcpErrorBody{Code: -32602, Message: "tool name is required"}
	}
	if headerName := strings.TrimSpace(r.Header.Get("Mcp-Name")); headerName != "" && headerName != name {
		return name, nil, &mcpErrorBody{Code: -32600, Message: "Mcp-Name does not match the tool name"}
	}
	args := map[string]any{}
	if len(bytesTrim(call.Arguments)) > 0 && string(bytesTrim(call.Arguments)) != "null" {
		dec := json.NewDecoder(strings.NewReader(string(call.Arguments)))
		dec.UseNumber()
		if err := dec.Decode(&args); err != nil {
			return name, nil, &mcpErrorBody{Code: -32602, Message: "invalid tool arguments"}
		}
	}
	if hasSecretValue(args) {
		return name, mcpToolResult(mcpToolError("policy_blocked", "plaintext secrets are not accepted on /mcp"), true), nil
	}
	out, isErr, unknown := s.dispatchTool(r.Context(), name, args)
	if unknown {
		return name, nil, &mcpErrorBody{Code: -32602, Message: "unknown tool"}
	}
	return name, mcpToolResult(out, isErr), nil
}

func (s *Server) dispatchTool(ctx context.Context, name string, args map[string]any) (any, bool, bool) {
	switch name {
	case "device_list":
		return s.toolDeviceList(ctx)
	case "device_set_state":
		return s.toolDeviceSetState(ctx, args)
	case "script_list":
		return s.toolScriptList(args)
	case "script_run":
		return s.toolScriptRun(ctx, args)
	case "job_start":
		return s.toolJobStart(ctx, args)
	case "job_status":
		return s.toolJobStatus(args)
	case "job_complete":
		return s.toolJobComplete(ctx, args)
	case "job_cancel":
		return s.toolJobCancel(ctx, args)
	case "events_wait":
		return s.toolEventsWait(ctx, args)
	case "redfish_map":
		return s.toolRedfishMap(ctx, args)
	case "redfish_request":
		return s.toolRedfishRequest(ctx, args)
	case "blob_stage":
		return s.toolBlobStage(ctx, args)
	case "media_manage":
		return s.toolMediaManage(ctx, args)
	case "guest_boot_live":
		return s.toolGuestBootLive(ctx, args)
	case "guest_rpc":
		return s.toolGuestRPC(ctx, args)
	case "verify":
		return s.toolVerify(ctx, args)
	default:
		return nil, false, true
	}
}

func (s *Server) toolDeviceList(ctx context.Context) (any, bool, bool) {
	if s.directory == nil {
		return mcpToolError("unavailable", "device directory not configured"), true, false
	}
	list, err := s.directory.ListDevices(ctx)
	if err != nil {
		return mcpFail(err), true, false
	}
	if len(list) > maxListLimit {
		list = list[:maxListLimit]
	}
	out := make([]map[string]any, 0, len(list))
	for _, d := range list {
		out = append(out, map[string]any{
			"id":               d.ID,
			"name":             d.Name,
			"serial":           d.Serial,
			"vendor":           d.Vendor,
			"model":            d.Model,
			"lifecycle_state":  d.LifecycleState,
			"maintenance_mode": d.MaintenanceMode,
			"cleanup_pending":  d.CleanupPending,
			"site_id":          d.SiteID,
			"tenant_id":        d.TenantID,
		})
	}
	return map[string]any{"devices": out}, false, false
}

func (s *Server) toolDeviceSetState(ctx context.Context, args map[string]any) (any, bool, bool) {
	if s.directory == nil {
		return mcpToolError("unavailable", "device directory not configured"), true, false
	}
	id := argString(args, "device_id")
	if id == "" {
		return mcpToolError("validation_error", "device_id is required"), true, false
	}
	state := argString(args, "state")
	mode, modeSet, err := argBoolOptional(args, "maintenance_mode")
	if err != nil {
		return mcpToolError("validation_error", err.Error()), true, false
	}
	if state == "" && !modeSet {
		return mcpToolError("validation_error", "state or maintenance_mode is required"), true, false
	}
	resolved, err := s.directory.ResolveDeviceID(ctx, id)
	if err != nil {
		return mcpFail(err), true, false
	}
	dev, err := s.directory.GetDevice(ctx, resolved)
	if err != nil {
		return mcpFail(err), true, false
	}
	if state != "" {
		ls := models.LifecycleState(strings.ToLower(state))
		if !models.IsValidRestingState(ls) {
			return mcpToolError("validation_error", "invalid lifecycle state"), true, false
		}
		dev.LifecycleState = ls
	}
	reason := argString(args, "maintenance_reason")
	if modeSet {
		dev.MaintenanceMode = mode
		if !dev.MaintenanceMode {
			dev.MaintenanceReason = ""
		} else if reason != "" {
			dev.MaintenanceReason = reason
		}
	} else if reason != "" && dev.MaintenanceMode {
		dev.MaintenanceReason = reason
	}
	if _, err := s.directory.UpsertDevice(ctx, dev); err != nil {
		return mcpFail(err), true, false
	}
	return map[string]any{
		"id":                 dev.ID,
		"lifecycle_state":    dev.LifecycleState,
		"maintenance_mode":   dev.MaintenanceMode,
		"maintenance_reason": dev.MaintenanceReason,
		"site_id":            dev.SiteID,
		"tenant_id":          dev.TenantID,
	}, false, false
}

func (s *Server) toolScriptList(args map[string]any) (any, bool, bool) {
	if s.scriptStore == nil {
		return mcpToolError("unavailable", "script store is not enabled"), true, false
	}
	if jobID := argString(args, "match_job"); jobID != "" {
		j, err := s.primitives.GetJob(jobID)
		if err != nil {
			return mcpFail(err), true, false
		}
		return map[string]any{
			"job_id":           j.ID,
			"fingerprint_tags": j.FingerprintTags,
			"scripts":          s.scriptStore.Match(j.FingerprintTags, j.Intent, 10),
		}, false, false
	}
	return map[string]any{"scripts": s.scriptStore.List(argString(args, "tag"))}, false, false
}

func (s *Server) toolScriptRun(ctx context.Context, args map[string]any) (any, bool, bool) {
	if s.scriptRunner == nil {
		return mcpToolError("unavailable", "script runner is not enabled"), true, false
	}
	req := script.RunRequest{
		ScriptID:       argString(args, "script_id"),
		DeviceID:       argString(args, "device_id"),
		BMCEndpoint:    argString(args, "bmc_endpoint"),
		SystemID:       argString(args, "system_id"),
		SerialTarget:   argString(args, "serial_target"),
		OnError:        argString(args, "on_error"),
		IdempotencyKey: argString(args, "idempotency_key"),
	}
	if req.ScriptID == "" || req.DeviceID == "" {
		return mcpToolError("validation_error", "script_id and device_id are required"), true, false
	}
	dry, err := argBool(args, "dry_run")
	if err != nil {
		return mcpToolError("validation_error", err.Error()), true, false
	}
	req.DryRun = dry
	override, err := argBool(args, "maintenance_override")
	if err != nil {
		return mcpToolError("validation_error", err.Error()), true, false
	}
	req.MaintenanceOverride = override
	if raw, ok := args["params"]; ok && raw != nil {
		params := map[string]any{}
		if err := redecode(&params, raw); err != nil {
			return mcpToolError("validation_error", "params must be an object"), true, false
		}
		req.Params = params
	}
	res, err := s.scriptRunner.Run(ctx, req)
	if err != nil {
		payload := mcpFail(err)
		if res.JobID != "" {
			payload["result"] = res
		}
		return payload, true, false
	}
	return res, false, false
}

func (s *Server) toolJobStart(ctx context.Context, args map[string]any) (any, bool, bool) {
	in := primitives.StartJobInput{
		DeviceID:       argString(args, "device_id"),
		Intent:         argString(args, "intent"),
		BMCEndpoint:    argString(args, "bmc_endpoint"),
		SystemID:       argString(args, "system_id"),
		SerialTarget:   argString(args, "serial_target"),
		IdempotencyKey: argString(args, "idempotency_key"),
	}
	if in.DeviceID == "" || in.Intent == "" {
		return mcpToolError("validation_error", "device_id and intent are required"), true, false
	}
	var err error
	if in.AllowDisruptive, err = argBool(args, "allow_disruptive"); err != nil {
		return mcpToolError("validation_error", err.Error()), true, false
	}
	if in.AllowDestructive, err = argBool(args, "allow_destructive"); err != nil {
		return mcpToolError("validation_error", err.Error()), true, false
	}
	if in.AllowCredentialMutation, err = argBool(args, "allow_credential_mutation"); err != nil {
		return mcpToolError("validation_error", err.Error()), true, false
	}
	if in.MaintenanceOverride, err = argBool(args, "maintenance_override"); err != nil {
		return mcpToolError("validation_error", err.Error()), true, false
	}
	res, err := s.primitives.StartJob(ctx, in)
	if err != nil {
		return mcpFail(err), true, false
	}
	return res, false, false
}

func (s *Server) toolJobStatus(args map[string]any) (any, bool, bool) {
	id := argString(args, "job_id")
	if id == "" {
		return mcpToolError("validation_error", "job_id is required"), true, false
	}
	j, err := s.primitives.GetJob(id)
	if err != nil {
		return mcpFail(err), true, false
	}
	return j, false, false
}

func (s *Server) toolJobComplete(ctx context.Context, args map[string]any) (any, bool, bool) {
	id := argString(args, "job_id")
	if id == "" {
		return mcpToolError("validation_error", "job_id is required"), true, false
	}
	hold, err := argBool(args, "hold_rescue")
	if err != nil {
		return mcpToolError("validation_error", err.Error()), true, false
	}
	j, err := s.primitives.CompleteJob(ctx, id, argString(args, "summary"), hold)
	if err != nil {
		return mcpFail(err), true, false
	}
	return j, false, false
}

func (s *Server) toolJobCancel(ctx context.Context, args map[string]any) (any, bool, bool) {
	id := argString(args, "job_id")
	if id == "" {
		return mcpToolError("validation_error", "job_id is required"), true, false
	}
	j, err := s.primitives.CancelJob(ctx, id, argString(args, "reason"))
	if err != nil {
		return mcpFail(err), true, false
	}
	return j, false, false
}

func (s *Server) toolEventsWait(ctx context.Context, args map[string]any) (any, bool, bool) {
	timeout := 60 * time.Second
	if raw := argString(args, "timeout"); raw != "" {
		d, err := time.ParseDuration(raw)
		if err != nil || d <= 0 {
			return mcpToolError("validation_error", "timeout must be a positive duration"), true, false
		}
		if d > 60*time.Second {
			d = 60 * time.Second
		}
		timeout = d
	}
	waitCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	res, err := s.primitives.Events().Wait(waitCtx, eventlog.WaitFilter{
		JobID:    argString(args, "job_id"),
		DeviceID: argString(args, "device_id"),
		AfterSeq: argUint(args, "after_seq"),
		Types:    argStrings(args, "types"),
		Until:    argStrings(args, "until"),
		Limit:    int(argUint(args, "limit")),
	})
	if err != nil {
		return mcpFail(err), true, false
	}
	return res, false, false
}

func (s *Server) toolRedfishMap(ctx context.Context, args map[string]any) (any, bool, bool) {
	id := argString(args, "job_id")
	if id == "" {
		return mcpToolError("validation_error", "job_id is required"), true, false
	}
	m, err := s.primitives.RedfishMap(ctx, id)
	if err != nil {
		return mcpFail(err), true, false
	}
	return m, false, false
}

func (s *Server) toolRedfishRequest(ctx context.Context, args map[string]any) (any, bool, bool) {
	id := argString(args, "job_id")
	path := argString(args, "path")
	if id == "" || path == "" {
		return mcpToolError("validation_error", "job_id and path are required"), true, false
	}
	method := strings.ToUpper(argString(args, "method"))
	if method == "" {
		method = http.MethodGet
	}
	body, err := argRawJSON(args["body"])
	if err != nil {
		return mcpToolError("validation_error", "body must be json"), true, false
	}
	headers, err := stringMap(args["headers"])
	if err != nil {
		return mcpToolError("validation_error", "headers must be an object of strings"), true, false
	}
	resp, seq, err := s.primitives.RedfishRequest(ctx, id, redfish.RawHTTPRequest{
		Method:  method,
		Path:    path,
		Headers: headers,
		Body:    body,
	})
	if err != nil {
		return mcpFail(err), true, false
	}
	return map[string]any{"response": resp, "latest_seq": seq}, false, false
}

func (s *Server) toolBlobStage(ctx context.Context, args map[string]any) (any, bool, bool) {
	action := argString(args, "action")
	jobID := argString(args, "job_id")
	if jobID == "" {
		return mcpToolError("validation_error", "job_id is required"), true, false
	}
	switch action {
	case "fetch":
		meta, err := s.primitives.BlobFetch(ctx, jobID, argString(args, "source"), argString(args, "expected_sha256"), argString(args, "filename"))
		if err != nil {
			return mcpFail(err), true, false
		}
		return meta, false, false
	case "pull-oci":
		meta, err := s.primitives.BlobPullOCI(ctx, jobID, argString(args, "image_ref"))
		if err != nil {
			return mcpFail(err), true, false
		}
		return meta, false, false
	case "expose":
		bmcURL, exp, err := s.primitives.BlobExpose(jobID, argString(args, "blob_id"), argString(args, "filename"))
		if err != nil {
			return mcpFail(err), true, false
		}
		return map[string]any{"bmc_url": bmcURL, "exposure": exp, "latest_seq": s.primitives.Events().LatestSeq()}, false, false
	default:
		return mcpToolError("validation_error", "action must be fetch, pull-oci, or expose"), true, false
	}
}

func (s *Server) toolMediaManage(ctx context.Context, args map[string]any) (any, bool, bool) {
	jobID := argString(args, "job_id")
	if jobID == "" {
		return mcpToolError("validation_error", "job_id is required"), true, false
	}
	switch argString(args, "action") {
	case "compose-iso":
		req := primitives.ComposeISORequest{
			JobID:       jobID,
			Base:        argString(args, "base"),
			VolumeLabel: argString(args, "volume_label"),
		}
		if raw, ok := args["overlays"]; ok && raw != nil {
			if err := redecode(&req.Overlays, raw); err != nil {
				return mcpToolError("validation_error", "overlays must be an array"), true, false
			}
		}
		res, err := s.primitives.ComposeISO(ctx, req)
		if err != nil {
			return mcpFail(err), true, false
		}
		return res, false, false
	case "insert":
		boot, err := argBool(args, "boot_once")
		if err != nil {
			return mcpToolError("validation_error", err.Error()), true, false
		}
		seq, err := s.primitives.MediaInsert(ctx, jobID, argString(args, "url"), boot)
		if err != nil {
			return mcpFail(err), true, false
		}
		return map[string]any{"ok": true, "latest_seq": seq}, false, false
	case "eject":
		seq, err := s.primitives.MediaEject(ctx, jobID)
		if err != nil {
			return mcpFail(err), true, false
		}
		return map[string]any{"ok": true, "latest_seq": seq}, false, false
	default:
		return mcpToolError("validation_error", "action must be compose-iso, insert, or eject"), true, false
	}
}

func (s *Server) toolGuestBootLive(ctx context.Context, args map[string]any) (any, bool, bool) {
	req := primitives.GuestBootLiveRequest{
		JobID:        argString(args, "job_id"),
		SerialTarget: argString(args, "serial_target"),
		TimeoutStr:   argString(args, "timeout"),
	}
	if req.JobID == "" {
		return mcpToolError("validation_error", "job_id is required"), true, false
	}
	if raw, ok := args["overlays"]; ok && raw != nil {
		if err := redecode(&req.Overlays, raw); err != nil {
			return mcpToolError("validation_error", "overlays must be an array"), true, false
		}
	}
	timeout := 5 * time.Minute
	if req.TimeoutStr != "" {
		d, err := time.ParseDuration(req.TimeoutStr)
		if err != nil || d <= 0 {
			return mcpToolError("validation_error", "timeout must be a positive duration"), true, false
		}
		timeout = d
	}
	bootCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	res, err := s.primitives.GuestBootLive(bootCtx, req)
	if err != nil {
		return mcpFail(err), true, false
	}
	return res, false, false
}

func (s *Server) toolGuestRPC(ctx context.Context, args map[string]any) (any, bool, bool) {
	jobID := argString(args, "job_id")
	method := argString(args, "method")
	if jobID == "" || method == "" {
		return mcpToolError("validation_error", "job_id and method are required"), true, false
	}
	switch method {
	case "exec", "stream_image", "put_file", "get_file":
	default:
		return mcpToolError("validation_error", "method must be exec, stream_image, put_file, or get_file"), true, false
	}
	flash, err := argBool(args, "firmware_flash")
	if err != nil {
		return mcpToolError("validation_error", err.Error()), true, false
	}
	req := agent.GuestRPCRequest{
		ID:            argString(args, "id"),
		Method:        method,
		Command:       argString(args, "command"),
		Args:          argStrings(args, "args"),
		ContainerTar:  argString(args, "container_tar"),
		Source:        argString(args, "source"),
		Target:        argString(args, "target"),
		Path:          argString(args, "path"),
		ContentBase64: argString(args, "content_base64"),
		Timeout:       argString(args, "timeout"),
	}
	if req.ID == "" {
		req.ID = "rpc_" + randomHex(4)
	}
	if raw, ok := args["env"]; ok && raw != nil {
		env := map[string]string{}
		if err := redecode(&env, raw); err != nil {
			return mcpToolError("validation_error", "env must be an object of strings"), true, false
		}
		req.Env = env
	}
	timeout := 15 * time.Minute
	if req.Timeout != "" {
		d, err := time.ParseDuration(req.Timeout)
		if err != nil || d <= 0 {
			return mcpToolError("validation_error", "timeout must be a positive duration"), true, false
		}
		timeout = d
	}
	rpcCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	resp, seq, err := s.primitives.CallGuestRPC(rpcCtx, jobID, req, flash, argString(args, "serial_target"))
	if err != nil {
		return mcpFail(err), true, false
	}
	return map[string]any{"response": resp, "latest_seq": seq}, false, false
}

func (s *Server) toolVerify(ctx context.Context, args map[string]any) (any, bool, bool) {
	jobID := argString(args, "job_id")
	if jobID == "" {
		return mcpToolError("validation_error", "job_id is required"), true, false
	}
	var assertion any
	var err error
	switch argString(args, "kind") {
	case "bmc_hygiene":
		assertion, err = s.primitives.VerifyBMCHygiene(ctx, jobID)
	case "redfish":
		expect, convErr := stringMap(args["expectations"])
		if convErr != nil {
			return mcpToolError("validation_error", "expectations must be an object"), true, false
		}
		assertion, err = s.primitives.VerifyRedfish(ctx, jobID, argString(args, "path"), expect)
	case "inband":
		var checks []agent.InbandCheckSpec
		if raw, ok := args["checks"]; ok && raw != nil {
			if err := redecode(&checks, raw); err != nil {
				return mcpToolError("validation_error", "checks must be an array"), true, false
			}
		}
		assertion, err = s.primitives.VerifyInband(ctx, jobID, checks, argString(args, "serial_target"))
	case "boot_evidence":
		params := map[string]any{}
		if raw, ok := args["params"]; ok && raw != nil {
			if err := redecode(&params, raw); err != nil {
				return mcpToolError("validation_error", "params must be an object"), true, false
			}
		}
		assertion, err = s.primitives.VerifyBootEvidence(ctx, jobID, argString(args, "scheme"), argString(args, "sol_pattern"), params)
	default:
		return mcpToolError("validation_error", "kind must be bmc_hygiene, redfish, inband, or boot_evidence"), true, false
	}
	if err != nil {
		return mcpFail(err), true, false
	}
	return map[string]any{"assertion": assertion, "latest_seq": s.primitives.Events().LatestSeq()}, false, false
}

func mcpToolResult(payload any, isError bool) map[string]any {
	text, err := json.Marshal(payload)
	if err != nil {
		payload = mcpToolError("internal_error", "result encoding failed")
		text = []byte(`{"code":"internal_error","error":"result encoding failed"}`)
		isError = true
	}
	return map[string]any{
		"resultType": "complete",
		"content": []map[string]any{{
			"type": "text",
			"text": string(text),
		}},
		"structuredContent": payload,
		"isError":           isError,
		"_meta":             mcpServerMeta(),
	}
}

func (s *Server) mcpResources() []any {
	var out []any
	if s.scriptStore != nil {
		for _, sum := range s.scriptStore.List("") {
			out = append(out, map[string]any{
				"uri":         "shoal://scripts/" + sum.ID,
				"name":        sum.ID,
				"title":       sum.Title,
				"description": sum.Description,
				"mimeType":    "application/json",
			})
		}
	}
	if s.primitives != nil && s.primitives.Guidance() != nil {
		for _, e := range s.primitives.Guidance().ListAll() {
			out = append(out, map[string]any{
				"uri":      "shoal://guidance/" + e.ID,
				"name":     e.ID,
				"title":    e.Title,
				"mimeType": "application/json",
			})
		}
	}
	for _, sp := range primitives.Catalog() {
		out = append(out, map[string]any{
			"uri":         "shoal://primitives/" + sp.Name,
			"name":        sp.Name,
			"description": sp.Summary,
			"mimeType":    "application/json",
		})
	}
	return out
}

func mcpResourceTemplates() []any {
	return []any{
		map[string]any{
			"uriTemplate": "shoal://scripts/{id}",
			"name":        "script",
			"description": "Operator script package, including companion files.",
			"mimeType":    "application/json",
		},
		map[string]any{
			"uriTemplate": "shoal://guidance/{id}",
			"name":        "guidance",
			"description": "Markdown hardware quirk or verified runbook.",
			"mimeType":    "application/json",
		},
		map[string]any{
			"uriTemplate": "shoal://jobs/{id}/trace",
			"name":        "job-trace",
			"description": "W3C trace waterfall for one job from the in-memory ring.",
			"mimeType":    "application/json",
		},
		map[string]any{
			"uriTemplate": "shoal://primitives/{name}",
			"name":        "primitive",
			"description": "One primitive catalog spec.",
			"mimeType":    "application/json",
		},
	}
}

func (s *Server) mcpResourcesRead(params json.RawMessage) (any, *mcpErrorBody) {
	var p struct {
		URI string `json:"uri"`
	}
	if err := json.Unmarshal(params, &p); err != nil || strings.TrimSpace(p.URI) == "" {
		return nil, &mcpErrorBody{Code: -32602, Message: "uri is required"}
	}
	kind, id, err := parseShoalURI(p.URI)
	if err != nil {
		return nil, &mcpErrorBody{Code: -32002, Message: "resource not found"}
	}
	var payload any
	switch kind {
	case "scripts":
		if s.scriptStore == nil {
			return nil, &mcpErrorBody{Code: -32002, Message: "resource not found"}
		}
		pkg, err := s.scriptStore.Get(id)
		if err != nil {
			return nil, &mcpErrorBody{Code: -32002, Message: "resource not found"}
		}
		payload = pkg
	case "guidance":
		if s.primitives == nil || s.primitives.Guidance() == nil {
			return nil, &mcpErrorBody{Code: -32002, Message: "resource not found"}
		}
		entry, ok := s.primitives.Guidance().Get(id)
		if !ok {
			return nil, &mcpErrorBody{Code: -32002, Message: "resource not found"}
		}
		payload = entry
	case "trace":
		traceID, spans, err := s.primitives.JobTrace(id)
		if err != nil {
			return nil, &mcpErrorBody{Code: -32002, Message: "resource not found"}
		}
		payload = map[string]any{"job_id": id, "trace_id": traceID, "spans": spans}
	case "primitives":
		sp, ok := primitives.Describe(id)
		if !ok {
			return nil, &mcpErrorBody{Code: -32002, Message: "resource not found"}
		}
		payload = sp
	default:
		return nil, &mcpErrorBody{Code: -32002, Message: "resource not found"}
	}
	text, err := json.Marshal(payload)
	if err != nil {
		return nil, &mcpErrorBody{Code: -32603, Message: "resource encoding failed"}
	}
	return map[string]any{
		"resultType": "complete",
		"ttlMs":      30_000,
		"cacheScope": "private",
		"contents": []map[string]any{{
			"uri":      p.URI,
			"mimeType": "application/json",
			"text":     string(text),
		}},
		"_meta": mcpServerMeta(),
	}, nil
}

func parseShoalURI(raw string) (kind, id string, err error) {
	const prefix = "shoal://"
	if !strings.HasPrefix(raw, prefix) {
		return "", "", fmt.Errorf("mcp: bad uri")
	}
	rest := strings.TrimPrefix(raw, prefix)
	rest = strings.Trim(rest, "/")
	parts := strings.Split(rest, "/")
	if len(parts) < 2 || parts[0] == "" {
		return "", "", fmt.Errorf("mcp: bad uri")
	}
	switch parts[0] {
	case "scripts", "guidance", "primitives":
		if len(parts) != 2 || parts[1] == "" {
			return "", "", fmt.Errorf("mcp: bad uri")
		}
		return parts[0], parts[1], nil
	case "jobs":
		if len(parts) != 3 || parts[1] == "" || parts[2] != "trace" {
			return "", "", fmt.Errorf("mcp: bad uri")
		}
		return "trace", parts[1], nil
	default:
		return "", "", fmt.Errorf("mcp: bad uri")
	}
}

func bytesTrim(b []byte) []byte { return bytes.TrimSpace(b) }

func argString(m map[string]any, key string) string {
	switch v := m[key].(type) {
	case string:
		return strings.TrimSpace(v)
	case json.Number:
		return v.String()
	default:
		return ""
	}
}

func argBool(m map[string]any, key string) (bool, error) {
	v, ok := m[key]
	if !ok || v == nil {
		return false, nil
	}
	b, ok := v.(bool)
	if !ok {
		return false, fmt.Errorf("%s must be a boolean", key)
	}
	return b, nil
}

func argBoolOptional(m map[string]any, key string) (bool, bool, error) {
	v, ok := m[key]
	if !ok || v == nil {
		return false, false, nil
	}
	b, ok := v.(bool)
	if !ok {
		return false, false, fmt.Errorf("%s must be a boolean", key)
	}
	return b, true, nil
}

func argUint(m map[string]any, key string) uint64 {
	switch v := m[key].(type) {
	case json.Number:
		n, err := v.Int64()
		if err != nil || n < 0 {
			return 0
		}
		return uint64(n)
	case float64:
		if v < 0 {
			return 0
		}
		return uint64(v)
	case string:
		var n uint64
		fmt.Sscanf(v, "%d", &n)
		return n
	default:
		return 0
	}
}

func argStrings(m map[string]any, key string) []string {
	raw, ok := m[key]
	if !ok || raw == nil {
		return nil
	}
	switch v := raw.(type) {
	case []any:
		var out []string
		for _, item := range v {
			if s, ok := item.(string); ok {
				if t := strings.TrimSpace(s); t != "" {
					out = append(out, t)
				}
			}
		}
		return out
	case string:
		if strings.TrimSpace(v) == "" {
			return nil
		}
		var out []string
		for _, p := range strings.Split(v, ",") {
			if t := strings.TrimSpace(p); t != "" {
				out = append(out, t)
			}
		}
		return out
	default:
		return nil
	}
}

func argRawJSON(v any) (json.RawMessage, error) {
	if v == nil {
		return nil, nil
	}
	switch t := v.(type) {
	case string:
		if strings.TrimSpace(t) == "" {
			return nil, nil
		}
		if !json.Valid([]byte(t)) {
			return nil, fmt.Errorf("invalid json")
		}
		return json.RawMessage(t), nil
	default:
		b, err := json.Marshal(t)
		if err != nil {
			return nil, err
		}
		return b, nil
	}
}

func stringMap(v any) (map[string]string, error) {
	if v == nil {
		return nil, nil
	}
	raw, ok := v.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("expected object")
	}
	out := make(map[string]string, len(raw))
	for k, val := range raw {
		switch t := val.(type) {
		case string:
			out[k] = t
		case json.Number:
			out[k] = t.String()
		case bool:
			if t {
				out[k] = "true"
			} else {
				out[k] = "false"
			}
		default:
			b, err := json.Marshal(t)
			if err != nil {
				return nil, err
			}
			out[k] = string(b)
		}
	}
	return out, nil
}

func redecode(dst, src any) error {
	b, err := json.Marshal(src)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, dst)
}

func hasSecretValue(v any) bool {
	switch t := v.(type) {
	case map[string]any:
		for k, val := range t {
			if secretArgKey(k) && !emptyArg(val) {
				return true
			}
			if hasSecretValue(val) {
				return true
			}
		}
	case []any:
		for _, val := range t {
			if hasSecretValue(val) {
				return true
			}
		}
	}
	return false
}

func secretArgKey(k string) bool {
	k = strings.ToLower(strings.TrimSpace(k))
	switch k {
	case "password", "bmc_password", "passwd", "bmc_pass", "pass":
		return true
	default:
		return strings.Contains(k, "password")
	}
}

func emptyArg(v any) bool {
	if v == nil {
		return true
	}
	s, ok := v.(string)
	return ok && strings.TrimSpace(s) == ""
}

func randomHex(n int) string {
	buf := make([]byte, n)
	if _, err := rand.Read(buf); err != nil {
		return "mcp"
	}
	return hex.EncodeToString(buf)
}
