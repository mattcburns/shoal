// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"strings"

	"github.com/mattcburns/shoal/internal/common/redact"
	"github.com/mattcburns/shoal/internal/common/secrets"
	"github.com/mattcburns/shoal/internal/primitives"
	"github.com/mattcburns/shoal/internal/primitives/script"
	"github.com/mattcburns/shoal/prompts"
)

const (
	mcpLatestProtocolVersion = "2025-11-25"
	mcpMaxRequestBytes       = 4 << 20
)

var mcpSupportedProtocolVersions = map[string]bool{
	"2025-11-25": true,
	"2025-06-18": true,
	"2025-03-26": true,
}

const (
	jsonrpcParseError       = -32700
	jsonrpcInvalidRequest   = -32600
	jsonrpcMethodNotFound   = -32601
	jsonrpcInvalidParams    = -32602
	jsonrpcResourceNotFound = -32002
)

type jsonrpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type jsonrpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *jsonrpcError   `json:"error,omitempty"`
}

type jsonrpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type mcpTool struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"inputSchema"`
	handler     func(ctx context.Context, args map[string]any) (any, error)
}

type mcpContentBlock struct {
	Type     string `json:"type"`
	Text     string `json:"text,omitempty"`
	Data     string `json:"data,omitempty"`
	MimeType string `json:"mimeType,omitempty"`
}

// mcpImageToolResponse lets an MCP tool handler return both structured JSON
// metadata (text + structuredContent) and a raw MCP image content block.
type mcpImageToolResponse struct {
	Metadata any
	Data     []byte
	MimeType string
}

type mcpCallToolResult struct {
	Content           []mcpContentBlock `json:"content"`
	StructuredContent any               `json:"structuredContent,omitempty"`
	IsError           bool              `json:"isError"`
}

type mcpResource struct {
	URI         string `json:"uri"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	MimeType    string `json:"mimeType,omitempty"`
}

type mcpResourceTemplate struct {
	URITemplate string `json:"uriTemplate"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	MimeType    string `json:"mimeType,omitempty"`
}

type mcpResourceContent struct {
	URI      string `json:"uri"`
	MimeType string `json:"mimeType,omitempty"`
	Text     string `json:"text"`
}

func (s *Server) registerMCPTool(t mcpTool) {
	if s.mcpToolsByName == nil {
		s.mcpToolsByName = make(map[string]mcpTool)
	}
	if _, exists := s.mcpToolsByName[t.Name]; exists {
		for i := range s.mcpTools {
			if s.mcpTools[i].Name == t.Name {
				s.mcpTools[i] = t
				break
			}
		}
	} else {
		s.mcpTools = append(s.mcpTools, t)
	}
	s.mcpToolsByName[t.Name] = t
}

func (s *Server) mcpVersion() string {
	if strings.TrimSpace(s.version) != "" {
		return s.version
	}
	return "dev"
}

func (s *Server) handleMCP(w http.ResponseWriter, r *http.Request) {
	if s.cfg.MCPDisabled {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "mcp disabled"})
		return
	}
	if s.primitives == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "primitives kernel not enabled"})
		return
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method not allowed; use POST /mcp"})
		return
	}
	if !s.mcpOriginAllowed(r) {
		writeJSON(w, http.StatusForbidden, map[string]any{"error": "origin not allowed"})
		return
	}
	if protoHdr := strings.TrimSpace(r.Header.Get("MCP-Protocol-Version")); protoHdr != "" {
		if !mcpSupportedProtocolVersions[protoHdr] {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "unsupported MCP-Protocol-Version"})
			return
		}
	}

	rawBody, err := io.ReadAll(io.LimitReader(r.Body, mcpMaxRequestBytes+1))
	if err != nil {
		writeJSONRPCError(w, json.RawMessage("null"), jsonrpcParseError, "failed to read request body")
		return
	}
	if len(rawBody) > mcpMaxRequestBytes {
		writeJSONRPCError(w, json.RawMessage("null"), jsonrpcInvalidRequest, "request body too large")
		return
	}

	trimmed := bytes.TrimSpace(rawBody)
	if len(trimmed) == 0 {
		writeJSONRPCError(w, json.RawMessage("null"), jsonrpcParseError, "empty request body")
		return
	}
	// Reject JSON-RPC batch arrays; single requests only.
	if trimmed[0] == '[' {
		writeJSONRPCError(w, json.RawMessage("null"), jsonrpcInvalidRequest, "batch requests are not supported")
		return
	}

	var req jsonrpcRequest
	if err := json.Unmarshal(trimmed, &req); err != nil {
		writeJSONRPCError(w, json.RawMessage("null"), jsonrpcParseError, "parse error: "+err.Error())
		return
	}

	id := req.ID
	if req.JSONRPC != "2.0" || strings.TrimSpace(req.Method) == "" {
		if len(id) == 0 {
			id = json.RawMessage("null")
		}
		writeJSONRPCError(w, id, jsonrpcInvalidRequest, "invalid JSON-RPC 2.0 request")
		return
	}

	// Notifications have no "id" member and return 202 Accepted with no body.
	if len(req.ID) == 0 {
		w.WriteHeader(http.StatusAccepted)
		return
	}

	switch req.Method {
	case "initialize":
		s.handleMCPInitialize(w, req)
	case "ping":
		writeJSONRPCResult(w, req.ID, map[string]any{})
	case "tools/list":
		tools := s.mcpTools
		if tools == nil {
			tools = []mcpTool{}
		}
		writeJSONRPCResult(w, req.ID, map[string]any{"tools": tools})
	case "tools/call":
		s.handleMCPToolsCall(w, r, req)
	case "resources/list":
		s.handleMCPResourcesList(w, req)
	case "resources/templates/list":
		s.handleMCPResourceTemplatesList(w, req)
	case "resources/read":
		s.handleMCPResourcesRead(w, req)
	default:
		writeJSONRPCError(w, req.ID, jsonrpcMethodNotFound, "method not found: "+req.Method)
	}
}

func (s *Server) mcpOriginAllowed(r *http.Request) bool {
	origin := strings.TrimSpace(r.Header.Get("Origin"))
	if origin == "" {
		return true
	}
	for _, allowed := range s.cfg.MCPAllowedOrigins {
		if allowed == "*" || strings.EqualFold(allowed, origin) {
			return true
		}
	}
	u, err := url.Parse(origin)
	if err != nil || u.Host == "" {
		return false
	}
	return strings.EqualFold(u.Host, r.Host)
}

func (s *Server) handleMCPInitialize(w http.ResponseWriter, req jsonrpcRequest) {
	var params struct {
		ProtocolVersion string `json:"protocolVersion"`
	}
	if len(bytes.TrimSpace(req.Params)) > 0 {
		if err := json.Unmarshal(req.Params, &params); err != nil {
			writeJSONRPCError(w, req.ID, jsonrpcInvalidParams, "invalid initialize params: "+err.Error())
			return
		}
	}
	negotiated := mcpLatestProtocolVersion
	if mcpSupportedProtocolVersions[params.ProtocolVersion] {
		negotiated = params.ProtocolVersion
	}
	writeJSONRPCResult(w, req.ID, map[string]any{
		"protocolVersion": negotiated,
		"capabilities": map[string]any{
			"tools": map[string]any{
				"listChanged": false,
			},
			"resources": map[string]any{
				"subscribe":   false,
				"listChanged": false,
			},
		},
		"serverInfo": map[string]any{
			"name":    "shoal",
			"version": s.mcpVersion(),
		},
	})
}

func (s *Server) handleMCPToolsCall(w http.ResponseWriter, r *http.Request, req jsonrpcRequest) {
	var params struct {
		Name      string         `json:"name"`
		Arguments map[string]any `json:"arguments"`
	}
	if len(bytes.TrimSpace(req.Params)) == 0 {
		writeJSONRPCError(w, req.ID, jsonrpcInvalidParams, "missing params for tools/call")
		return
	}
	if err := json.Unmarshal(req.Params, &params); err != nil {
		writeJSONRPCError(w, req.ID, jsonrpcInvalidParams, "invalid params for tools/call: "+err.Error())
		return
	}
	if strings.TrimSpace(params.Name) == "" {
		writeJSONRPCError(w, req.ID, jsonrpcInvalidParams, "tool name is required")
		return
	}
	tool, ok := s.mcpToolsByName[params.Name]
	if !ok {
		writeJSONRPCError(w, req.ID, jsonrpcInvalidParams, "unknown tool: "+params.Name)
		return
	}
	args := params.Arguments
	if args == nil {
		args = map[string]any{}
	}
	if err := validateMCPArguments(tool.InputSchema, args); err != nil {
		writeJSONRPCResult(w, req.ID, mcpErrorResult("invalid_argument", err.Error()))
		return
	}

	res, err := tool.handler(r.Context(), args)
	if err != nil {
		code := mcpErrorCode(err)
		writeJSONRPCResult(w, req.ID, mcpErrorResult(code, mcpScrubText(err.Error())))
		return
	}

	if imgRes, ok := res.(mcpImageToolResponse); ok {
		redacted := mcpRedactValue(imgRes.Metadata)
		compact, err := json.Marshal(redacted)
		if err != nil {
			writeJSONRPCResult(w, req.ID, mcpErrorResult("internal_error", "encode tool result: "+err.Error()))
			return
		}
		blocks := []mcpContentBlock{{Type: "text", Text: string(compact)}}
		if len(imgRes.Data) > 0 {
			mt := strings.TrimSpace(imgRes.MimeType)
			if mt == "" {
				mt = "image/png"
			}
			blocks = append(blocks, mcpContentBlock{
				Type:     "image",
				Data:     base64.StdEncoding.EncodeToString(imgRes.Data),
				MimeType: mt,
			})
		}
		writeJSONRPCResult(w, req.ID, mcpCallToolResult{
			Content:           blocks,
			StructuredContent: redacted,
			IsError:           false,
		})
		return
	}

	redacted := mcpRedactValue(res)
	compact, err := json.Marshal(redacted)
	if err != nil {
		writeJSONRPCResult(w, req.ID, mcpErrorResult("internal_error", "encode tool result: "+err.Error()))
		return
	}
	writeJSONRPCResult(w, req.ID, mcpCallToolResult{
		Content:           []mcpContentBlock{{Type: "text", Text: string(compact)}},
		StructuredContent: redacted,
		IsError:           false,
	})
}

func mcpErrorResult(code, msg string) mcpCallToolResult {
	obj := map[string]any{
		"code":  code,
		"error": msg,
	}
	compact, _ := json.Marshal(obj)
	return mcpCallToolResult{
		Content:           []mcpContentBlock{{Type: "text", Text: string(compact)}},
		StructuredContent: obj,
		IsError:           true,
	}
}

func mcpErrorCode(err error) string {
	switch {
	case errors.Is(err, primitives.ErrPolicyBlocked), errors.Is(err, script.ErrBuiltinReadOnly):
		return "policy_blocked"
	case errors.Is(err, primitives.ErrLeaseConflict):
		return "lease_conflict"
	case errors.Is(err, primitives.ErrTimeout), errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	case errors.Is(err, primitives.ErrHardware):
		return "hardware_error"
	case errors.Is(err, primitives.ErrDraining):
		return "draining"
	case errors.Is(err, primitives.ErrValidation), errors.Is(err, script.ErrValidation):
		return "invalid_argument"
	case errors.Is(err, primitives.ErrNotFound), errors.Is(err, script.ErrNotFound):
		return "not_found"
	case errors.Is(err, secrets.ErrNotImplemented):
		return "not_implemented"
	default:
		return "internal_error"
	}
}

// validateMCPArguments performs a lightweight check of required fields, basic
// JSON schema types, and enum values against a tool's inputSchema.
func validateMCPArguments(schema map[string]any, args map[string]any) error {
	if schema == nil {
		return nil
	}
	if reqRaw, ok := schema["required"]; ok {
		switch req := reqRaw.(type) {
		case []string:
			for _, field := range req {
				if v, exists := args[field]; !exists || v == nil {
					return fmt.Errorf("missing required argument %q", field)
				}
			}
		case []any:
			for _, item := range req {
				field, _ := item.(string)
				if field == "" {
					continue
				}
				if v, exists := args[field]; !exists || v == nil {
					return fmt.Errorf("missing required argument %q", field)
				}
			}
		}
	}
	props, _ := schema["properties"].(map[string]any)
	if props == nil {
		return nil
	}
	for k, v := range args {
		propSchema, ok := props[k].(map[string]any)
		if !ok {
			if addl, hasAddl := schema["additionalProperties"].(bool); hasAddl && !addl {
				return fmt.Errorf("unknown argument %q", k)
			}
			continue
		}
		if v == nil {
			continue
		}
		if typ, _ := propSchema["type"].(string); typ != "" {
			if err := checkMCPType(k, typ, v); err != nil {
				return err
			}
		}
		if enumRaw, ok := propSchema["enum"]; ok {
			if err := checkMCPEnum(k, enumRaw, v); err != nil {
				return err
			}
		}
	}
	return nil
}

func checkMCPType(name, typ string, v any) error {
	switch typ {
	case "string":
		if _, ok := v.(string); !ok {
			return fmt.Errorf("argument %q must be a string", name)
		}
	case "boolean":
		if _, ok := v.(bool); !ok {
			return fmt.Errorf("argument %q must be a boolean", name)
		}
	case "integer":
		f, ok := v.(float64)
		if !ok || math.Trunc(f) != f {
			return fmt.Errorf("argument %q must be an integer", name)
		}
	case "number":
		if _, ok := v.(float64); !ok {
			return fmt.Errorf("argument %q must be a number", name)
		}
	case "array":
		if _, ok := v.([]any); !ok {
			return fmt.Errorf("argument %q must be an array", name)
		}
	case "object":
		if _, ok := v.(map[string]any); !ok {
			return fmt.Errorf("argument %q must be an object", name)
		}
	}
	return nil
}

func checkMCPEnum(name string, enumRaw any, v any) error {
	switch allowed := enumRaw.(type) {
	case []string:
		s, ok := v.(string)
		if !ok {
			return fmt.Errorf("argument %q must be one of %v", name, allowed)
		}
		for _, a := range allowed {
			if s == a {
				return nil
			}
		}
		return fmt.Errorf("argument %q value %q must be one of %v", name, s, allowed)
	case []any:
		for _, a := range allowed {
			if fmt.Sprint(a) == fmt.Sprint(v) {
				return nil
			}
		}
		return fmt.Errorf("argument %q value %v is not in allowed enum %v", name, v, allowed)
	}
	return nil
}

// mcpRedactValue converts an arbitrary Go value through JSON into a generic
// structure and scrubs sensitive keys/strings via internal/common/redact.
func mcpRedactValue(v any) any {
	if v == nil {
		return map[string]any{}
	}
	b, err := json.Marshal(v)
	if err != nil {
		return map[string]any{"value": mcpScrubText(fmt.Sprint(v))}
	}
	var generic any
	if err := json.Unmarshal(b, &generic); err != nil {
		return map[string]any{"value": mcpScrubText(string(b))}
	}
	return redactGeneric(generic)
}

func redactGeneric(v any) any {
	switch t := v.(type) {
	case map[string]any:
		return redact.Map(t)
	case []any:
		out := make([]any, len(t))
		for i, item := range t {
			out[i] = redactGeneric(item)
		}
		return out
	case string:
		return mcpScrubText(t)
	default:
		return v
	}
}

// mcpScrubText redacts inline Bearer tokens from free-form text outputs.
func mcpScrubText(s string) string {
	lower := strings.ToLower(s)
	const marker = "bearer "
	idx := strings.Index(lower, marker)
	if idx < 0 {
		return s
	}
	var b strings.Builder
	for {
		b.WriteString(s[:idx+len(marker)])
		rest := s[idx+len(marker):]
		end := strings.IndexAny(rest, " \t\r\n\"'`,;)")
		b.WriteString("[REDACTED]")
		if end < 0 {
			break
		}
		s = rest[end:]
		lower = strings.ToLower(s)
		idx = strings.Index(lower, marker)
		if idx < 0 {
			b.WriteString(s)
			break
		}
	}
	return b.String()
}

func (s *Server) handleMCPResourceTemplatesList(w http.ResponseWriter, req jsonrpcRequest) {
	templates := []mcpResourceTemplate{
		{
			URITemplate: "shoal://scripts/{id}",
			Name:        "Operator Script",
			Description: "Full script.json package and companion templates for an operator script.",
			MimeType:    "application/json",
		},
		{
			URITemplate: "shoal://guidance/{id}",
			Name:        "Hardware Guidance",
			Description: "Markdown hardware quirk or verified runbook from the Guidance Store.",
			MimeType:    "text/markdown",
		},
		{
			URITemplate: "shoal://jobs/{id}/trace",
			Name:        "Job Trace Waterfall",
			Description: "W3C distributed trace spans for an agent job from the in-memory trace ring.",
			MimeType:    "application/json",
		},
		{
			URITemplate: "shoal://primitives/{name}",
			Name:        "Primitive Specification",
			Description: "Self-describing specification for a Shoal Primitives Kernel operation.",
			MimeType:    "application/json",
		},
	}
	writeJSONRPCResult(w, req.ID, map[string]any{"resourceTemplates": templates})
}

func (s *Server) handleMCPResourcesList(w http.ResponseWriter, req jsonrpcRequest) {
	resources := make([]mcpResource, 0, 33)
	resources = append(resources, mcpResource{
		URI:         "shoal://guide",
		Name:        "Shoal Operator & AI Agent Guide",
		Description: "Concise operational mental model, safety rules, CLI/workflow patterns, and error exit codes for operating Shoal.",
		MimeType:    "text/markdown",
	})
	if s.scriptStore != nil {
		for _, sc := range s.scriptStore.List("") {
			resources = append(resources, mcpResource{
				URI:         "shoal://scripts/" + sc.ID,
				Name:        sc.Title,
				Description: sc.Description,
				MimeType:    "application/json",
			})
		}
	}
	if s.primitives != nil && s.primitives.Guidance() != nil {
		for _, g := range s.primitives.Guidance().Search("", nil, false, 200) {
			resources = append(resources, mcpResource{
				URI:         "shoal://guidance/" + g.ID,
				Name:        g.Title,
				Description: g.Kind,
				MimeType:    "text/markdown",
			})
		}
	}
	for _, sp := range primitives.Catalog() {
		resources = append(resources, mcpResource{
			URI:         "shoal://primitives/" + sp.Name,
			Name:        sp.Name,
			Description: sp.Summary,
			MimeType:    "application/json",
		})
	}
	writeJSONRPCResult(w, req.ID, map[string]any{"resources": resources})
}

func (s *Server) handleMCPResourcesRead(w http.ResponseWriter, req jsonrpcRequest) {
	var params struct {
		URI string `json:"uri"`
	}
	if len(bytes.TrimSpace(req.Params)) == 0 || json.Unmarshal(req.Params, &params) != nil || strings.TrimSpace(params.URI) == "" {
		writeJSONRPCError(w, req.ID, jsonrpcInvalidParams, "resources/read requires uri")
		return
	}
	uri := strings.TrimSpace(params.URI)

	switch {
	case uri == "shoal://guide":
		writeJSONRPCResult(w, req.ID, map[string]any{
			"contents": []mcpResourceContent{{URI: uri, MimeType: "text/markdown", Text: prompts.AgentGuide()}},
		})

	case strings.HasPrefix(uri, "shoal://scripts/"):
		id := strings.TrimPrefix(uri, "shoal://scripts/")
		if id == "" || s.scriptStore == nil {
			writeJSONRPCError(w, req.ID, jsonrpcResourceNotFound, "script resource not found: "+uri)
			return
		}
		pkg, err := s.scriptStore.Get(id)
		if err != nil {
			writeJSONRPCError(w, req.ID, jsonrpcResourceNotFound, "script resource not found: "+uri)
			return
		}
		b, _ := json.Marshal(mcpRedactValue(pkg))
		writeJSONRPCResult(w, req.ID, map[string]any{
			"contents": []mcpResourceContent{{URI: uri, MimeType: "application/json", Text: string(b)}},
		})

	case strings.HasPrefix(uri, "shoal://guidance/"):
		id := strings.TrimPrefix(uri, "shoal://guidance/")
		if id == "" || s.primitives == nil || s.primitives.Guidance() == nil {
			writeJSONRPCError(w, req.ID, jsonrpcResourceNotFound, "guidance resource not found: "+uri)
			return
		}
		entry, ok := s.primitives.Guidance().Get(id)
		if !ok {
			writeJSONRPCError(w, req.ID, jsonrpcResourceNotFound, "guidance resource not found: "+uri)
			return
		}
		text := mcpScrubText(entry.Body)
		if entry.Title != "" && !strings.HasPrefix(strings.TrimSpace(text), "#") {
			text = "# " + mcpScrubText(entry.Title) + "\n\n" + text
		}
		writeJSONRPCResult(w, req.ID, map[string]any{
			"contents": []mcpResourceContent{{URI: uri, MimeType: "text/markdown", Text: text}},
		})

	case strings.HasPrefix(uri, "shoal://jobs/") && strings.HasSuffix(uri, "/trace"):
		jobID := strings.TrimSuffix(strings.TrimPrefix(uri, "shoal://jobs/"), "/trace")
		if jobID == "" || strings.Contains(jobID, "/") || s.primitives == nil {
			writeJSONRPCError(w, req.ID, jsonrpcResourceNotFound, "job trace resource not found: "+uri)
			return
		}
		traceID, spans, err := s.primitives.JobTrace(jobID)
		if err != nil {
			writeJSONRPCError(w, req.ID, jsonrpcResourceNotFound, "job trace resource not found: "+uri)
			return
		}
		b, _ := json.Marshal(mcpRedactValue(map[string]any{
			"job_id":   jobID,
			"trace_id": traceID,
			"spans":    spans,
		}))
		writeJSONRPCResult(w, req.ID, map[string]any{
			"contents": []mcpResourceContent{{URI: uri, MimeType: "application/json", Text: string(b)}},
		})

	case strings.HasPrefix(uri, "shoal://primitives/"):
		name := strings.TrimPrefix(uri, "shoal://primitives/")
		sp, ok := primitives.Describe(name)
		if !ok {
			writeJSONRPCError(w, req.ID, jsonrpcResourceNotFound, "primitive resource not found: "+uri)
			return
		}
		b, _ := json.Marshal(mcpRedactValue(sp))
		writeJSONRPCResult(w, req.ID, map[string]any{
			"contents": []mcpResourceContent{{URI: uri, MimeType: "application/json", Text: string(b)}},
		})

	default:
		writeJSONRPCError(w, req.ID, jsonrpcResourceNotFound, "resource not found: "+uri)
	}
}

func writeJSONRPCResult(w http.ResponseWriter, id json.RawMessage, result any) {
	writeJSON(w, http.StatusOK, jsonrpcResponse{
		JSONRPC: "2.0",
		ID:      id,
		Result:  result,
	})
}

func writeJSONRPCError(w http.ResponseWriter, id json.RawMessage, code int, msg string) {
	writeJSON(w, http.StatusOK, jsonrpcResponse{
		JSONRPC: "2.0",
		ID:      id,
		Error:   &jsonrpcError{Code: code, Message: msg},
	})
}
