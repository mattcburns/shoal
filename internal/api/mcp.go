// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"

	"github.com/mattcburns/shoal/internal/common/directory"
	"github.com/mattcburns/shoal/internal/primitives"
	"github.com/mattcburns/shoal/internal/primitives/script"
)

const (
	mcpServerVersion = "0.8.0"
	mcpInstructions  = "Shoal bare-metal kernel. Pass device_id only. Do not send BMC passwords. Slice events_wait to 30-60s. Disruptive actions require allow_disruptive on the job. flash_lock blocks power resets during a firmware update."
	mcpMaxBody       = 8 << 20
)

// mcpSupportedVersions is newest first. 2026-07-28 is stateless (server/discover).
// Earlier versions use initialize and an optional Mcp-Session-Id.
var mcpSupportedVersions = []string{"2026-07-28", "2025-11-25", "2025-06-18", "2025-03-26"}

type mcpRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params"`
}

type mcpErrorBody struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Data    any    `json:"data,omitempty"`
}

type mcpResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Result  any             `json:"result,omitempty"`
	Error   *mcpErrorBody   `json:"error,omitempty"`
}

// handleMCP serves Streamable HTTP JSON-RPC. Responses are a single JSON object.
// There is no SSE stream and no server-assigned session.
func (s *Server) handleMCP(w http.ResponseWriter, r *http.Request) {
	if !originAllowed(r) {
		s.writeMCP(w, r, http.StatusForbidden, nil, nil, &mcpErrorBody{Code: -32600, Message: "invalid origin"})
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, mcpMaxBody))
	if err != nil {
		s.writeMCP(w, r, http.StatusBadRequest, nil, nil, &mcpErrorBody{Code: -32700, Message: "parse error"})
		return
	}
	body = bytes.TrimSpace(body)
	if len(body) == 0 || body[0] == '[' {
		s.writeMCP(w, r, http.StatusBadRequest, nil, nil, &mcpErrorBody{Code: -32600, Message: "invalid request"})
		return
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	var req mcpRequest
	if err := dec.Decode(&req); err != nil {
		s.writeMCP(w, r, http.StatusBadRequest, nil, nil, &mcpErrorBody{Code: -32700, Message: "parse error"})
		return
	}
	if req.JSONRPC != "2.0" || strings.TrimSpace(req.Method) == "" || !validRPCID(req.ID) {
		s.writeMCP(w, r, http.StatusBadRequest, mcpID(req.ID), nil, &mcpErrorBody{Code: -32600, Message: "invalid request"})
		return
	}
	ver, verr := s.mcpProtocolVersion(r, req.Params)
	if verr != nil {
		status := http.StatusBadRequest
		s.writeMCP(w, r, status, mcpID(req.ID), nil, verr)
		return
	}
	if headerMethod := strings.TrimSpace(r.Header.Get("Mcp-Method")); headerMethod != "" && headerMethod != req.Method {
		s.writeMCP(w, r, http.StatusBadRequest, mcpID(req.ID), nil, &mcpErrorBody{Code: -32600, Message: "Mcp-Method does not match the JSON-RPC method"})
		return
	}
	if mcpIsNotification(req.ID) {
		if mcpModern(ver) && req.Method == "notifications/initialized" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.WriteHeader(http.StatusAccepted)
		return
	}
	if s.primitives == nil {
		s.writeMCP(w, r, http.StatusServiceUnavailable, mcpID(req.ID), nil, &mcpErrorBody{Code: -32000, Message: "primitives kernel is not enabled"})
		return
	}
	if mcpModern(ver) && (req.Method == "initialize" || req.Method == "ping") {
		s.writeMCP(w, r, http.StatusNotFound, mcpID(req.ID), nil, &mcpErrorBody{Code: -32601, Message: "method not found"})
		return
	}

	var result any
	switch req.Method {
	case "initialize":
		result = s.mcpInitialize(req.Params)
	case "ping":
		result = map[string]any{}
	case "server/discover":
		result = s.mcpDiscover()
	case "tools/list":
		result = mcpListResult("tools", mcpToolDefs(), 3_600_000, "public")
	case "tools/call":
		_, out, rpcErr := s.mcpToolsCall(r, req.Params)
		if rpcErr != nil {
			s.writeMCP(w, r, http.StatusOK, mcpID(req.ID), nil, rpcErr)
			return
		}
		result = out
	case "resources/list":
		result = mcpListResult("resources", s.mcpResources(), 30_000, "private")
	case "resources/templates/list":
		result = mcpListResult("resourceTemplates", mcpResourceTemplates(), 3_600_000, "public")
	case "resources/read":
		out, rpcErr := s.mcpResourcesRead(req.Params)
		if rpcErr != nil {
			s.writeMCP(w, r, http.StatusOK, mcpID(req.ID), nil, rpcErr)
			return
		}
		result = out
	default:
		status := http.StatusOK
		if mcpModern(ver) {
			status = http.StatusNotFound
		}
		s.writeMCP(w, r, status, mcpID(req.ID), nil, &mcpErrorBody{Code: -32601, Message: "method not found"})
		return
	}
	s.writeMCP(w, r, http.StatusOK, mcpID(req.ID), result, nil)
}

func (s *Server) mcpProtocolVersion(r *http.Request, params json.RawMessage) (string, *mcpErrorBody) {
	headerVer := strings.TrimSpace(r.Header.Get("MCP-Protocol-Version"))
	metaVer, err := mcpMetaVersion(params)
	if err != nil {
		return "", &mcpErrorBody{Code: -32602, Message: "invalid params"}
	}
	if headerVer != "" && metaVer != "" && headerVer != metaVer {
		return "", &mcpErrorBody{Code: -32600, Message: "MCP-Protocol-Version does not match _meta"}
	}
	ver := headerVer
	if ver == "" {
		ver = metaVer
	}
	if ver == "" {
		ver = "2025-03-26"
	}
	if !mcpVersionSupported(ver) {
		return "", &mcpErrorBody{
			Code:    -32022,
			Message: "unsupported protocol version",
			Data: map[string]any{
				"supported": mcpSupportedVersions,
				"requested": ver,
			},
		}
	}
	return ver, nil
}

func (s *Server) mcpInitialize(params json.RawMessage) map[string]any {
	var p struct {
		ProtocolVersion string `json:"protocolVersion"`
	}
	_ = json.Unmarshal(params, &p)
	ver := "2025-11-25"
	if mcpVersionSupported(p.ProtocolVersion) && !mcpModern(p.ProtocolVersion) {
		ver = p.ProtocolVersion
	}
	return map[string]any{
		"protocolVersion": ver,
		"capabilities": map[string]any{
			"tools":     map[string]any{"listChanged": false},
			"resources": map[string]any{"subscribe": false, "listChanged": false},
		},
		"serverInfo": map[string]any{
			"name":    "shoal",
			"version": mcpServerVersion,
		},
		"instructions": mcpInstructions,
	}
}

func (s *Server) mcpDiscover() map[string]any {
	return map[string]any{
		"resultType":        "complete",
		"supportedVersions": mcpSupportedVersions,
		"capabilities": map[string]any{
			"tools":     map[string]any{},
			"resources": map[string]any{},
		},
		"instructions": mcpInstructions,
		"ttlMs":        3_600_000,
		"cacheScope":   "public",
		"_meta":        mcpServerMeta(),
	}
}

func (s *Server) writeMCP(w http.ResponseWriter, r *http.Request, status int, id json.RawMessage, result any, rpcErr *mcpErrorBody) {
	echoMCPSession(w, r)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	resp := mcpResponse{JSONRPC: "2.0", Result: result, Error: rpcErr}
	if status == http.StatusForbidden && rpcErr != nil && rpcErr.Message == "invalid origin" {
		id = nil
	} else if len(bytes.TrimSpace(id)) == 0 {
		id = json.RawMessage("null")
	}
	if len(bytes.TrimSpace(id)) > 0 {
		resp.ID = id
	}
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(resp)
}

func echoMCPSession(w http.ResponseWriter, r *http.Request) {
	sid := strings.TrimSpace(r.Header.Get("Mcp-Session-Id"))
	if sid == "" || len(sid) > 128 || strings.ContainsAny(sid, "\r\n") {
		return
	}
	w.Header().Set("Mcp-Session-Id", sid)
}

func mcpID(id json.RawMessage) json.RawMessage {
	if len(bytes.TrimSpace(id)) == 0 {
		return json.RawMessage("null")
	}
	return id
}

func mcpIsNotification(id json.RawMessage) bool {
	trimmed := bytes.TrimSpace(id)
	return len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null"))
}

func validRPCID(id json.RawMessage) bool {
	if mcpIsNotification(id) {
		return true
	}
	switch id[0] {
	case '"', '-', '0', '1', '2', '3', '4', '5', '6', '7', '8', '9':
		return true
	default:
		return false
	}
}

func mcpVersionSupported(v string) bool {
	for _, s := range mcpSupportedVersions {
		if v == s {
			return true
		}
	}
	return false
}

func mcpModern(v string) bool { return v == "2026-07-28" }

func mcpMetaVersion(params json.RawMessage) (string, error) {
	trimmed := bytes.TrimSpace(params)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return "", nil
	}
	var envelope struct {
		Meta map[string]any `json:"_meta"`
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.UseNumber()
	if err := dec.Decode(&envelope); err != nil {
		return "", err
	}
	if envelope.Meta == nil {
		return "", nil
	}
	v, _ := envelope.Meta["io.modelcontextprotocol/protocolVersion"].(string)
	return strings.TrimSpace(v), nil
}

func mcpServerMeta() map[string]any {
	return map[string]any{
		"io.modelcontextprotocol/serverInfo": map[string]any{
			"name":    "shoal",
			"version": mcpServerVersion,
		},
	}
}

func mcpListResult(key string, items any, ttl int, scope string) map[string]any {
	if items == nil {
		items = []any{}
	}
	return map[string]any{
		"resultType": "complete",
		"ttlMs":      ttl,
		"cacheScope": scope,
		key:          items,
		"_meta":      mcpServerMeta(),
	}
}

func originAllowed(r *http.Request) bool {
	origin := strings.TrimSpace(r.Header.Get("Origin"))
	if origin == "" {
		return true
	}
	u, err := url.Parse(origin)
	if err != nil || u.Hostname() == "" {
		return false
	}
	host := u.Hostname()
	switch strings.ToLower(host) {
	case "localhost", "127.0.0.1", "::1":
		return true
	}
	reqHost := r.Host
	if h, _, err := net.SplitHostPort(reqHost); err == nil {
		reqHost = h
	}
	reqHost = strings.Trim(reqHost, "[]")
	return strings.EqualFold(host, reqHost)
}

func mcpCode(err error) string {
	switch {
	case errors.Is(err, primitives.ErrPolicyBlocked):
		return "policy_blocked"
	case errors.Is(err, primitives.ErrLeaseConflict):
		return "lease_conflict"
	case errors.Is(err, primitives.ErrTimeout):
		return "timeout"
	case errors.Is(err, primitives.ErrHardware):
		return "hardware_error"
	case errors.Is(err, primitives.ErrDraining):
		return "draining"
	case errors.Is(err, primitives.ErrValidation), errors.Is(err, script.ErrValidation):
		return "validation_error"
	case errors.Is(err, primitives.ErrNotFound), errors.Is(err, script.ErrNotFound), errors.Is(err, directory.ErrNotFound):
		return "not_found"
	default:
		return "internal_error"
	}
}

func mcpToolError(code, msg string) map[string]any {
	return map[string]any{"code": code, "error": msg}
}

func mcpFail(err error) map[string]any {
	msg := "request failed"
	if err != nil && err.Error() != "" {
		msg = err.Error()
	}
	return mcpToolError(mcpCode(err), msg)
}
