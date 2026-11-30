// SPDX-License-Identifier: AGPL-3.0-or-later

package hub

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strings"

	"github.com/mattcburns/shoal/internal/federation"
)

const hubMCPInstructions = "Shoal hub. device_list reads the hub inventory. Other tools need device_id or job_id and run on the owning site. Do not send BMC passwords. Do not send Virtual Media or /iso through the hub."

var hubMCPVersions = []string{"2026-07-28", "2025-11-25", "2025-06-18", "2025-03-26"}

func (h *Hub) handleMCP(w http.ResponseWriter, r *http.Request) {
	body, err := readBody(w, r, federation.MaxHTTPBody)
	if err != nil {
		return
	}
	body = bytes.TrimSpace(body)
	if len(body) == 0 || body[0] == '[' {
		h.writeMCP(w, r, http.StatusBadRequest, nil, nil, mcpErr(-32600, "invalid request"))
		return
	}
	var req struct {
		JSONRPC string          `json:"jsonrpc"`
		ID      json.RawMessage `json:"id"`
		Method  string          `json:"method"`
		Params  json.RawMessage `json:"params"`
	}
	if err := json.Unmarshal(body, &req); err != nil {
		h.writeMCP(w, r, http.StatusBadRequest, nil, nil, mcpErr(-32700, "parse error"))
		return
	}
	if req.JSONRPC != "2.0" || strings.TrimSpace(req.Method) == "" {
		h.writeMCP(w, r, http.StatusBadRequest, req.ID, nil, mcpErr(-32600, "invalid request"))
		return
	}
	ver, verr := mcpVersion(r, req.Params)
	if verr != nil {
		h.writeMCP(w, r, http.StatusBadRequest, req.ID, nil, verr)
		return
	}
	if mcpNote(req.ID) {
		if ver == "2026-07-28" && req.Method == "notifications/initialized" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.WriteHeader(http.StatusAccepted)
		return
	}
	if ver == "2026-07-28" && (req.Method == "initialize" || req.Method == "ping") {
		h.writeMCP(w, r, http.StatusNotFound, req.ID, nil, mcpErr(-32601, "method not found"))
		return
	}
	switch req.Method {
	case "initialize":
		h.writeMCP(w, r, http.StatusOK, req.ID, h.mcpInitialize(req.Params), nil)
		return
	case "ping":
		h.writeMCP(w, r, http.StatusOK, req.ID, map[string]any{}, nil)
		return
	case "server/discover":
		h.writeMCP(w, r, http.StatusOK, req.ID, h.mcpDiscover(), nil)
		return
	case "tools/list":
		h.writeMCP(w, r, http.StatusOK, req.ID, h.mcpToolsList(), nil)
		return
	case "tools/call":
		h.mcpToolsCall(w, r, req.ID, req.Params, body)
		return
	default:
		deviceID, jobID := idsFromJSON(req.Params)
		if deviceID == "" && jobID == "" {
			h.writeMCP(w, r, http.StatusNotFound, req.ID, nil, mcpErr(-32601, "method not found"))
			return
		}
		h.proxyToSite(w, r, body, deviceID, jobID)
	}
}

func (h *Hub) mcpToolsCall(w http.ResponseWriter, r *http.Request, id, params, raw []byte) {
	var call struct {
		Name      string         `json:"name"`
		Arguments map[string]any `json:"arguments"`
	}
	if len(bytes.TrimSpace(params)) > 0 {
		if err := json.Unmarshal(params, &call); err != nil {
			h.writeMCP(w, r, http.StatusOK, id, nil, mcpErr(-32602, "invalid params"))
			return
		}
	}
	name := strings.TrimSpace(call.Name)
	if name == "" {
		h.writeMCP(w, r, http.StatusOK, id, nil, mcpErr(-32602, "tool name is required"))
		return
	}
	if headerName := strings.TrimSpace(r.Header.Get("Mcp-Name")); headerName != "" && headerName != name {
		h.writeMCP(w, r, http.StatusOK, id, nil, mcpErr(-32600, "Mcp-Name does not match the tool name"))
		return
	}
	if secretIn(call.Arguments) {
		h.writeMCP(w, r, http.StatusOK, id, mcpToolResult(map[string]any{
			"code":  "policy_blocked",
			"error": "plaintext secrets are not accepted on /mcp",
		}, true), nil)
		return
	}
	if name == "device_list" {
		payload, isErr := h.deviceListPayload(r, call.Arguments)
		h.writeMCP(w, r, http.StatusOK, id, mcpToolResult(payload, isErr), nil)
		return
	}
	deviceID, _ := call.Arguments["device_id"].(string)
	jobID, _ := call.Arguments["job_id"].(string)
	deviceID = strings.TrimSpace(deviceID)
	jobID = strings.TrimSpace(jobID)
	if deviceID == "" && jobID == "" {
		h.writeMCP(w, r, http.StatusBadRequest, id, nil, mcpErr(-32602, "device_id or job_id required"))
		return
	}
	_, _, code, _ := h.authorizeProxy(r, deviceID, jobID)
	if code == http.StatusForbidden {
		h.writeMCP(w, r, http.StatusForbidden, id, nil, mcpErr(-32000, "forbidden"))
		return
	}
	h.proxyToSite(w, r, raw, deviceID, jobID)
}

func (h *Hub) deviceListPayload(r *http.Request, args map[string]any) (map[string]any, bool) {
	f := DeviceFilter{
		SiteID:         argString(args, "site_id"),
		RegionID:       argString(args, "region"),
		TenantID:       argString(args, "tenant_id"),
		LifecycleState: argString(args, "lifecycle_state"),
		Tag:            argString(args, "tag"),
	}
	if f.RegionID == "" {
		f.RegionID = argString(args, "region_id")
	}
	if raw, ok := args["maintenance_mode"]; ok {
		if b, ok := raw.(bool); ok {
			f.MaintenanceMode = &b
		}
	}
	p := principalFrom(r.Context())
	if !p.Admin && f.TenantID != "" && !p.Can(f.TenantID, federation.RoleViewer) {
		return map[string]any{"code": "policy_blocked", "error": "forbidden"}, true
	}
	list, err := h.cfg.Store.ListDevices(r.Context(), f)
	if err != nil {
		return map[string]any{"code": "internal_error", "error": "list failed"}, true
	}
	list = visibleDevices(p, list)
	if len(list) > listCap {
		list = list[:listCap]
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
			"region_id":        d.RegionID,
			"hardware_tags":    d.HardwareTags,
		})
	}
	return map[string]any{"devices": out}, false
}

func (h *Hub) mcpInitialize(params json.RawMessage) map[string]any {
	var p struct {
		ProtocolVersion string `json:"protocolVersion"`
	}
	_ = json.Unmarshal(params, &p)
	ver := "2025-11-25"
	if mcpVersionOK(p.ProtocolVersion) && p.ProtocolVersion != "2026-07-28" {
		ver = p.ProtocolVersion
	}
	return map[string]any{
		"protocolVersion": ver,
		"capabilities": map[string]any{
			"tools":     map[string]any{"listChanged": false},
			"resources": map[string]any{"subscribe": false, "listChanged": false},
		},
		"serverInfo":   map[string]any{"name": "shoal-hub", "version": h.version},
		"instructions": hubMCPInstructions,
	}
}

func (h *Hub) mcpDiscover() map[string]any {
	return map[string]any{
		"resultType":        "complete",
		"supportedVersions": hubMCPVersions,
		"capabilities":      map[string]any{"tools": map[string]any{}, "resources": map[string]any{}},
		"instructions":      hubMCPInstructions,
		"ttlMs":             3_600_000,
		"cacheScope":        "public",
		"_meta":             h.mcpMeta(),
	}
}

func (h *Hub) mcpToolsList() map[string]any {
	tool := map[string]any{
		"name":        "device_list",
		"description": "List servers from the hub read model. Results omit credential_ref and bmc_ip.",
		"inputSchema": map[string]any{
			"type": "object",
			"properties": map[string]any{
				"site_id":          map[string]any{"type": "string"},
				"region":           map[string]any{"type": "string"},
				"tenant_id":        map[string]any{"type": "string"},
				"lifecycle_state":  map[string]any{"type": "string"},
				"maintenance_mode": map[string]any{"type": "boolean"},
				"tag":              map[string]any{"type": "string", "description": "Substring of a hardware tag, for example pci:10de."},
			},
			"additionalProperties": false,
		},
	}
	return map[string]any{
		"resultType": "complete",
		"ttlMs":      3_600_000,
		"cacheScope": "public",
		"tools":      []any{tool},
		"_meta":      h.mcpMeta(),
	}
}

func (h *Hub) mcpMeta() map[string]any {
	return map[string]any{
		"io.modelcontextprotocol/serverInfo": map[string]any{
			"name":    "shoal-hub",
			"version": h.version,
		},
	}
}

func mcpToolResult(payload any, isError bool) map[string]any {
	text, err := json.Marshal(payload)
	if err != nil {
		payload = map[string]any{"code": "internal_error", "error": "result encoding failed"}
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
	}
}

type mcpError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Data    any    `json:"data,omitempty"`
}

func mcpErr(code int, msg string) *mcpError { return &mcpError{Code: code, Message: msg} }

type mcpResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *mcpError       `json:"error,omitempty"`
}

func (h *Hub) writeMCP(w http.ResponseWriter, r *http.Request, status int, id json.RawMessage, result any, rpcErr *mcpError) {
	if sid := strings.TrimSpace(r.Header.Get("Mcp-Session-Id")); sid != "" && len(sid) <= 128 && !strings.ContainsAny(sid, "\r\n") {
		w.Header().Set("Mcp-Session-Id", sid)
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if len(bytes.TrimSpace(id)) == 0 {
		id = json.RawMessage("null")
	}
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(mcpResponse{JSONRPC: "2.0", ID: id, Result: result, Error: rpcErr})
}

func mcpNote(id json.RawMessage) bool {
	trimmed := bytes.TrimSpace(id)
	return len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null"))
}

func mcpVersion(r *http.Request, params json.RawMessage) (string, *mcpError) {
	header := strings.TrimSpace(r.Header.Get("MCP-Protocol-Version"))
	meta := ""
	var envelope struct {
		Meta map[string]any `json:"_meta"`
	}
	if len(bytes.TrimSpace(params)) > 0 {
		if err := json.Unmarshal(params, &envelope); err != nil {
			return "", mcpErr(-32602, "invalid params")
		}
		if envelope.Meta != nil {
			meta, _ = envelope.Meta["io.modelcontextprotocol/protocolVersion"].(string)
			meta = strings.TrimSpace(meta)
		}
	}
	if header != "" && meta != "" && header != meta {
		return "", mcpErr(-32600, "MCP-Protocol-Version does not match _meta")
	}
	ver := header
	if ver == "" {
		ver = meta
	}
	if ver == "" {
		ver = "2025-03-26"
	}
	if !mcpVersionOK(ver) {
		return "", &mcpError{
			Code:    -32022,
			Message: "unsupported protocol version",
			Data:    map[string]any{"supported": hubMCPVersions, "requested": ver},
		}
	}
	return ver, nil
}

func mcpVersionOK(v string) bool {
	for _, s := range hubMCPVersions {
		if v == s {
			return true
		}
	}
	return false
}

func argString(args map[string]any, key string) string {
	if args == nil {
		return ""
	}
	s, _ := args[key].(string)
	return strings.TrimSpace(s)
}

func secretIn(v any) bool {
	switch t := v.(type) {
	case map[string]any:
		for k, child := range t {
			if secretKey(k) {
				if s, ok := child.(string); ok && strings.TrimSpace(s) != "" {
					return true
				}
			}
			if secretIn(child) {
				return true
			}
		}
	case []any:
		for _, child := range t {
			if secretIn(child) {
				return true
			}
		}
	}
	return false
}

func secretKey(k string) bool {
	lk := strings.ToLower(strings.TrimSpace(k))
	switch lk {
	case "password", "bmc_password", "passwd", "bmc_pass", "pass":
		return true
	}
	return strings.Contains(lk, "password")
}
