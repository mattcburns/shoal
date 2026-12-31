// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/mattcburns/shoal/internal/common/audit"
	"github.com/mattcburns/shoal/internal/common/auth"
	"github.com/mattcburns/shoal/internal/common/directory"
	"github.com/mattcburns/shoal/internal/common/redfish/profiles"
	"github.com/mattcburns/shoal/internal/common/secrets"
	"github.com/mattcburns/shoal/internal/primitives"
	"github.com/mattcburns/shoal/internal/primitives/guidance"
	"github.com/mattcburns/shoal/internal/primitives/script"
)

const (
	mcpProtocolVersion = "2025-03-26"
	mcpMaxRequestBytes = 4 << 20
)

type mcpRPCRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type mcpRPCError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Data    any    `json:"data,omitempty"`
}

type mcpRPCResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Result  any             `json:"result,omitempty"`
	Error   *mcpRPCError    `json:"error,omitempty"`
}

type mcpToolContent struct {
	Type     string `json:"type"`
	Text     string `json:"text,omitempty"`
	Data     string `json:"data,omitempty"`
	MimeType string `json:"mimeType,omitempty"`
}

type mcpRichResult struct {
	content []mcpToolContent
}

type mcpCallToolResult struct {
	Content []mcpToolContent `json:"content"`
	IsError bool             `json:"isError,omitempty"`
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

func newMCPSessionID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "shoal-session"
	}
	return hex.EncodeToString(b[:])
}

func isMCPNotification(id json.RawMessage) bool {
	trimmed := bytes.TrimSpace(id)
	return len(trimmed) == 0 || string(trimmed) == "null"
}

func writeMCPRPC(w http.ResponseWriter, status int, id json.RawMessage, result any, rpcErr *mcpRPCError) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(mcpRPCResponse{
		JSONRPC: "2.0",
		ID:      id,
		Result:  result,
		Error:   rpcErr,
	})
}

func mcpErrorCode(err error) string {
	switch {
	case errors.Is(err, primitives.ErrValidation), errors.Is(err, script.ErrValidation):
		return "validation_error"
	case errors.Is(err, primitives.ErrPolicyBlocked):
		return "policy_blocked"
	case errors.Is(err, primitives.ErrLeaseConflict):
		return "lease_conflict"
	case errors.Is(err, primitives.ErrNotFound), errors.Is(err, script.ErrNotFound), errors.Is(err, directory.ErrNotFound), errors.Is(err, guidance.ErrNotFound):
		return "not_found"
	case errors.Is(err, primitives.ErrTimeout):
		return "timeout"
	case errors.Is(err, primitives.ErrHardware):
		return "hardware_error"
	case errors.Is(err, primitives.ErrDraining):
		return "draining"
	case errors.Is(err, secrets.ErrReadOnly):
		return "read_only"
	case errors.Is(err, guidance.ErrBundleReadOnly):
		return "conflict"
	default:
		return "internal_error"
	}
}

func (s *Server) handleMCP(w http.ResponseWriter, r *http.Request) {
	if !s.mcpEnabled() {
		writeError(w, http.StatusServiceUnavailable, "not_configured", "mcp interface is not enabled on this server")
		return
	}

	raw, err := io.ReadAll(io.LimitReader(r.Body, mcpMaxRequestBytes+1))
	if err != nil {
		writeMCPRPC(w, http.StatusBadRequest, nil, nil, &mcpRPCError{Code: -32700, Message: "read error: " + err.Error()})
		return
	}
	if len(raw) > mcpMaxRequestBytes {
		writeMCPRPC(w, http.StatusRequestEntityTooLarge, nil, nil, &mcpRPCError{Code: -32600, Message: "request exceeds 4 MiB limit"})
		return
	}

	var req mcpRPCRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		writeMCPRPC(w, http.StatusBadRequest, nil, nil, &mcpRPCError{Code: -32700, Message: "parse error: " + err.Error()})
		return
	}
	if req.JSONRPC != "" && req.JSONRPC != "2.0" {
		writeMCPRPC(w, http.StatusBadRequest, req.ID, nil, &mcpRPCError{Code: -32600, Message: "jsonrpc must be 2.0"})
		return
	}

	if sid := strings.TrimSpace(r.Header.Get("Mcp-Session-Id")); sid != "" {
		w.Header().Set("Mcp-Session-Id", sid)
	} else if req.Method == "initialize" {
		w.Header().Set("Mcp-Session-Id", newMCPSessionID())
	}

	if isMCPNotification(req.ID) {
		w.WriteHeader(http.StatusAccepted)
		return
	}

	switch req.Method {
	case "initialize":
		writeMCPRPC(w, http.StatusOK, req.ID, map[string]any{
			"protocolVersion": mcpProtocolVersion,
			"capabilities": map[string]any{
				"tools":     map[string]any{"listChanged": false},
				"resources": map[string]any{"subscribe": false, "listChanged": false},
			},
			"serverInfo": map[string]any{
				"name":    "shoal",
				"version": versionOrDev(s.version),
			},
		}, nil)

	case "ping":
		writeMCPRPC(w, http.StatusOK, req.ID, map[string]any{}, nil)

	case "tools/list":
		writeMCPRPC(w, http.StatusOK, req.ID, map[string]any{
			"tools": mcpToolCatalog(),
		}, nil)

	case "tools/call":
		s.handleMCPToolsCall(w, r, req)

	case "resources/list":
		writeMCPRPC(w, http.StatusOK, req.ID, map[string]any{
			"resources": []mcpResource{
				{
					URI:         "shoal://guide",
					Name:        "Shoal Agent Guide",
					Description: "Consolidated live Shoal agent context (workflow, safety invariants, primitives, scripts, guidance, devices, runtime)",
					MimeType:    "text/markdown",
				},
				{
					URI:         "shoal://openapi.json",
					Name:        "Shoal OpenAPI 3.1 Specification",
					Description: "Complete OpenAPI 3.1.0 specification for all HTTP JSON endpoints and error envelopes",
					MimeType:    "application/openapi+json",
				},
			},
		}, nil)

	case "resources/templates/list":
		writeMCPRPC(w, http.StatusOK, req.ID, map[string]any{
			"resourceTemplates": []mcpResourceTemplate{
				{
					URITemplate: "shoal://scripts/{id}",
					Name:        "Operator Script",
					Description: "Full script.json package and companion files for a Layer 0/1/2 operator script",
					MimeType:    "application/json",
				},
				{
					URITemplate: "shoal://guidance/{id}",
					Name:        "Guidance Entry",
					Description: "Markdown hardware quirk or verified runbook from the guidance store",
					MimeType:    "text/markdown",
				},
				{
					URITemplate: "shoal://jobs/{id}/trace",
					Name:        "Job Trace",
					Description: "W3C distributed trace waterfall from the in-memory job trace ring",
					MimeType:    "application/json",
				},
				{
					URITemplate: "shoal://primitives/{name}",
					Name:        "Primitive Spec",
					Description: "Full primitive catalog specification including CLI flags, examples, and exit codes",
					MimeType:    "application/json",
				},
				{
					URITemplate: "shoal://vendors/{id}",
					Name:        "Vendor Profile",
					Description: "Effective Layer 0/1/2 vendor profile JSON for a BMC platform",
					MimeType:    "application/json",
				},
				{
					URITemplate: "shoal://trust-bundles/{id}",
					Name:        "HW Trust Bundle",
					Description: "Offline hardware trust bundle metadata and manifest JSON",
					MimeType:    "application/json",
				},
				{
					URITemplate: "shoal://sanitization/{id}",
					Name:        "Sanitization Certificate",
					Description: "NIST SP 800-88 Appendix G Certificate of Sanitization JSON",
					MimeType:    "application/json",
				},
				{
					URITemplate: "shoal://attest/receipts/{id}",
					Name:        "Attestation Receipt",
					Description: "TPM 2.0 or Confidential Computing Attestation Receipt JSON",
					MimeType:    "application/json",
				},
				{
					URITemplate: "shoal://devices/{id}/inventory/{kind}",
					Name:        "Cached Device Inventory",
					Description: "Latest polled read-only Redfish inventory snapshot (firmware|bios|storage|network|bmc)",
					MimeType:    "application/json",
				},
				{
					URITemplate: "shoal://security/rotations/{id}",
					Name:        "Bulk Rotation Run",
					Description: "Bulk BMC password/TLS certificate rotation run summary and retired-ref readiness JSON",
					MimeType:    "application/json",
				},
			},
		}, nil)

	case "resources/read":
		s.handleMCPResourcesRead(w, r, req)

	default:
		writeMCPRPC(w, http.StatusOK, req.ID, nil, &mcpRPCError{
			Code:    -32601,
			Message: fmt.Sprintf("method not found: %s", req.Method),
		})
	}
}

func (s *Server) handleMCPToolsCall(w http.ResponseWriter, r *http.Request, req mcpRPCRequest) {
	var params struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
	}
	if err := json.Unmarshal(req.Params, &params); err != nil {
		writeMCPRPC(w, http.StatusOK, req.ID, nil, &mcpRPCError{Code: -32602, Message: "invalid params: " + err.Error()})
		return
	}
	if strings.TrimSpace(params.Name) == "" {
		writeMCPRPC(w, http.StatusOK, req.ID, nil, &mcpRPCError{Code: -32602, Message: "tool name is required"})
		return
	}
	res, found, err := s.callMCPTool(r.Context(), params.Name, params.Arguments)
	if !found {
		writeMCPRPC(w, http.StatusOK, req.ID, nil, &mcpRPCError{Code: -32602, Message: "unknown tool: " + params.Name})
		return
	}
	if p, ok := auth.PrincipalFromContext(r.Context()); ok {
		decision := audit.DecisionAllow
		reason := ""
		status := http.StatusOK
		if err != nil {
			mappedStatus, env := mapErrorToHTTP(err)
			status = mappedStatus
			reason = env.Error
			if errors.Is(err, primitives.ErrPolicyBlocked) ||
				errors.Is(err, primitives.ErrUnauthorized) ||
				errors.Is(err, auth.ErrForbidden) ||
				errors.Is(err, auth.ErrUnauthorized) {
				decision = audit.DecisionDeny
			}
		}
		if err != nil || params.Name != "whoami" {
			var scopeArgs struct {
				DeviceID string `json:"device_id"`
				JobID    string `json:"job_id"`
			}
			_ = json.Unmarshal(params.Arguments, &scopeArgs)
			s.recordAudit(r.Context(), p, sourceIP(r), "mcp", "mcp:"+params.Name, "/mcp", strings.TrimSpace(scopeArgs.DeviceID), strings.TrimSpace(scopeArgs.JobID), decision, status, reason)
		}
	}
	if err != nil {
		_, env := mapErrorToHTTP(err)
		env.Code = mcpErrorCode(err)
		env.TraceID = requestTraceID(r)
		payload, _ := json.Marshal(env)
		writeMCPRPC(w, http.StatusOK, req.ID, mcpCallToolResult{
			Content: []mcpToolContent{{Type: "text", Text: string(payload)}},
			IsError: true,
		}, nil)
		return
	}
	if rich, ok := res.(mcpRichResult); ok {
		writeMCPRPC(w, http.StatusOK, req.ID, mcpCallToolResult{
			Content: rich.content,
		}, nil)
		return
	}
	payload, err := json.Marshal(res)
	if err != nil {
		writeMCPRPC(w, http.StatusOK, req.ID, mcpCallToolResult{
			Content: []mcpToolContent{{Type: "text", Text: fmt.Sprintf(`{"code":"internal_error","error":%q}`, err.Error())}},
			IsError: true,
		}, nil)
		return
	}
	writeMCPRPC(w, http.StatusOK, req.ID, mcpCallToolResult{
		Content: []mcpToolContent{{Type: "text", Text: string(payload)}},
	}, nil)
}

func (s *Server) handleMCPResourcesRead(w http.ResponseWriter, r *http.Request, req mcpRPCRequest) {
	var params struct {
		URI string `json:"uri"`
	}
	if err := json.Unmarshal(req.Params, &params); err != nil {
		writeMCPRPC(w, http.StatusOK, req.ID, nil, &mcpRPCError{Code: -32602, Message: "invalid params: " + err.Error()})
		return
	}
	content, err := s.readMCPResource(r.Context(), strings.TrimSpace(params.URI))
	if err != nil {
		if errors.Is(err, primitives.ErrPolicyBlocked) || errors.Is(err, auth.ErrForbidden) {
			if p, ok := auth.PrincipalFromContext(r.Context()); ok {
				s.recordAudit(r.Context(), p, sourceIP(r), "mcp", "mcp:resource_read", strings.TrimSpace(params.URI), "", "", audit.DecisionDeny, http.StatusForbidden, err.Error())
			}
		}
		writeMCPRPC(w, http.StatusOK, req.ID, nil, &mcpRPCError{Code: -32002, Message: err.Error()})
		return
	}
	writeMCPRPC(w, http.StatusOK, req.ID, map[string]any{
		"contents": []mcpResourceContent{content},
	}, nil)
}

func requireMCPPermission(ctx context.Context, perm string) error {
	if p, ok := auth.PrincipalFromContext(ctx); ok && !p.HasPermission(perm) {
		return fmt.Errorf("%w: missing permission %s", primitives.ErrPolicyBlocked, perm)
	}
	return nil
}

func (s *Server) readMCPResource(ctx context.Context, uri string) (mcpResourceContent, error) {
	switch {
	case uri == "shoal://guide":
		if err := requireMCPPermission(ctx, auth.PermDeviceRead); err != nil {
			return mcpResourceContent{}, err
		}
		doc, err := s.buildGuideDocument(ctx, nil, "", "", "", false)
		if err != nil {
			return mcpResourceContent{}, err
		}
		return mcpResourceContent{
			URI:      uri,
			MimeType: "text/markdown",
			Text:     primitives.RenderGuideMarkdown(doc),
		}, nil

	case uri == "shoal://openapi.json":
		if err := requireMCPPermission(ctx, auth.PermDeviceRead); err != nil {
			return mcpResourceContent{}, err
		}
		raw, err := BuildOpenAPISpec()
		if err != nil {
			return mcpResourceContent{}, err
		}
		return mcpResourceContent{
			URI:      uri,
			MimeType: "application/openapi+json",
			Text:     string(raw),
		}, nil

	case strings.HasPrefix(uri, "shoal://scripts/"):
		if err := requireMCPPermission(ctx, auth.PermScriptRead); err != nil {
			return mcpResourceContent{}, err
		}
		id := strings.TrimPrefix(uri, "shoal://scripts/")
		st := s.scriptStore
		if st == nil {
			builtin, err := script.NewStore("")
			if err != nil {
				return mcpResourceContent{}, err
			}
			st = builtin
		}
		pkg, err := st.Get(id)
		if err != nil {
			return mcpResourceContent{}, fmt.Errorf("resource not found: %s: %w", uri, err)
		}
		raw, err := json.MarshalIndent(pkg, "", "  ")
		if err != nil {
			return mcpResourceContent{}, err
		}
		return mcpResourceContent{URI: uri, MimeType: "application/json", Text: string(raw)}, nil

	case strings.HasPrefix(uri, "shoal://guidance/"):
		if err := requireMCPPermission(ctx, auth.PermGuidanceRead); err != nil {
			return mcpResourceContent{}, err
		}
		id := strings.TrimPrefix(uri, "shoal://guidance/")
		if s.primitives == nil || s.primitives.Guidance() == nil {
			return mcpResourceContent{}, fmt.Errorf("resource not found: %s", uri)
		}
		entry, ok := s.primitives.Guidance().Get(id)
		if !ok {
			return mcpResourceContent{}, fmt.Errorf("resource not found: %s", uri)
		}
		return mcpResourceContent{URI: uri, MimeType: "text/markdown", Text: guidance.FormatMarkdown(entry)}, nil

	case strings.HasPrefix(uri, "shoal://jobs/") && strings.HasSuffix(uri, "/trace"):
		if err := requireMCPPermission(ctx, auth.PermJobRead); err != nil {
			return mcpResourceContent{}, err
		}
		id := strings.TrimSuffix(strings.TrimPrefix(uri, "shoal://jobs/"), "/trace")
		if s.primitives == nil || id == "" {
			return mcpResourceContent{}, fmt.Errorf("resource not found: %s", uri)
		}
		if err := s.primitives.AuthorizeJob(ctx, id); err != nil {
			return mcpResourceContent{}, err
		}
		traceID, spans, err := s.primitives.JobTrace(id)
		if err != nil {
			return mcpResourceContent{}, fmt.Errorf("resource not found: %s: %w", uri, err)
		}
		raw, err := json.MarshalIndent(map[string]any{
			"job_id":   id,
			"trace_id": traceID,
			"spans":    spans,
		}, "", "  ")
		if err != nil {
			return mcpResourceContent{}, err
		}
		return mcpResourceContent{URI: uri, MimeType: "application/json", Text: string(raw)}, nil

	case strings.HasPrefix(uri, "shoal://primitives/"):
		if err := requireMCPPermission(ctx, auth.PermDeviceRead); err != nil {
			return mcpResourceContent{}, err
		}
		name := strings.TrimPrefix(uri, "shoal://primitives/")
		sp, ok := primitives.Describe(name)
		if !ok {
			return mcpResourceContent{}, fmt.Errorf("resource not found: %s", uri)
		}
		raw, err := json.MarshalIndent(sp, "", "  ")
		if err != nil {
			return mcpResourceContent{}, err
		}
		return mcpResourceContent{URI: uri, MimeType: "application/json", Text: string(raw)}, nil

	case strings.HasPrefix(uri, "shoal://vendors/"):
		if err := requireMCPPermission(ctx, auth.PermVendorRead); err != nil {
			return mcpResourceContent{}, err
		}
		id := strings.TrimPrefix(uri, "shoal://vendors/")
		reg := s.vendorProfiles
		if reg == nil {
			reg = profiles.DefaultRegistry()
		}
		rec, err := reg.Get(id)
		if err != nil {
			return mcpResourceContent{}, fmt.Errorf("resource not found: %s: %w", uri, err)
		}
		raw, err := json.MarshalIndent(rec, "", "  ")
		if err != nil {
			return mcpResourceContent{}, err
		}
		return mcpResourceContent{URI: uri, MimeType: "application/json", Text: string(raw)}, nil

	case strings.HasPrefix(uri, "shoal://trust-bundles/"):
		if err := requireMCPPermission(ctx, auth.PermSecurityAttestRead); err != nil {
			return mcpResourceContent{}, err
		}
		id := strings.TrimPrefix(uri, "shoal://trust-bundles/")
		if s.primitives == nil {
			return mcpResourceContent{}, fmt.Errorf("resource not found: %s", uri)
		}
		rec, err := s.primitives.TrustBundles().Get(id)
		if err != nil {
			return mcpResourceContent{}, fmt.Errorf("resource not found: %s: %w", uri, err)
		}
		raw, err := json.MarshalIndent(rec, "", "  ")
		if err != nil {
			return mcpResourceContent{}, err
		}
		return mcpResourceContent{URI: uri, MimeType: "application/json", Text: string(raw)}, nil

	case strings.HasPrefix(uri, "shoal://sanitization/"):
		if err := requireMCPPermission(ctx, auth.PermSecuritySanitizeRead); err != nil {
			return mcpResourceContent{}, err
		}
		id := strings.TrimPrefix(uri, "shoal://sanitization/")
		if s.primitives == nil {
			return mcpResourceContent{}, fmt.Errorf("resource not found: %s", uri)
		}
		cert, err := s.primitives.SanitizeStore().Get(ctx, id)
		if err != nil {
			return mcpResourceContent{}, fmt.Errorf("resource not found: %s: %w", uri, err)
		}
		if cert.Device.DeviceID != "" {
			if err := s.primitives.AuthorizeDevice(ctx, cert.Device.DeviceID); err != nil {
				return mcpResourceContent{}, err
			}
		}
		raw, err := json.MarshalIndent(cert, "", "  ")
		if err != nil {
			return mcpResourceContent{}, err
		}
		return mcpResourceContent{URI: uri, MimeType: "application/json", Text: string(raw)}, nil

	case strings.HasPrefix(uri, "shoal://attest/receipts/"):
		if err := requireMCPPermission(ctx, auth.PermSecurityAttestRead); err != nil {
			return mcpResourceContent{}, err
		}
		id := strings.TrimPrefix(uri, "shoal://attest/receipts/")
		if s.primitives == nil {
			return mcpResourceContent{}, fmt.Errorf("resource not found: %s", uri)
		}
		rec, err := s.primitives.AttestStore().GetReceipt(ctx, id)
		if err != nil {
			return mcpResourceContent{}, fmt.Errorf("resource not found: %s: %w", uri, err)
		}
		if rec.DeviceID != "" {
			if err := s.primitives.AuthorizeDevice(ctx, rec.DeviceID); err != nil {
				return mcpResourceContent{}, err
			}
		}
		raw, err := json.MarshalIndent(rec, "", "  ")
		if err != nil {
			return mcpResourceContent{}, err
		}
		return mcpResourceContent{URI: uri, MimeType: "application/json", Text: string(raw)}, nil

	case strings.HasPrefix(uri, "shoal://security/rotations/"):
		if p, ok := auth.PrincipalFromContext(ctx); ok && !p.HasPermission(auth.PermDeviceAuthRead) && !p.HasPermission(auth.PermAuditRead) {
			return mcpResourceContent{}, fmt.Errorf("%w: missing permission device:credentials:read or audit:read", auth.ErrForbidden)
		}
		id := strings.TrimPrefix(uri, "shoal://security/rotations/")
		if s.primitives == nil {
			return mcpResourceContent{}, fmt.Errorf("resource not found: %s", uri)
		}
		sum, err := s.primitives.GetRotationRun(ctx, id)
		if err != nil {
			return mcpResourceContent{}, fmt.Errorf("resource not found: %s: %w", uri, err)
		}
		raw, err := json.MarshalIndent(sum, "", "  ")
		if err != nil {
			return mcpResourceContent{}, err
		}
		return mcpResourceContent{URI: uri, MimeType: "application/json", Text: string(raw)}, nil

	case strings.HasPrefix(uri, "shoal://devices/") && strings.Contains(uri, "/inventory/"):
		if err := requireMCPPermission(ctx, auth.PermObserveRead); err != nil {
			return mcpResourceContent{}, err
		}
		rest := strings.TrimPrefix(uri, "shoal://devices/")
		id, kind, ok := strings.Cut(rest, "/inventory/")
		if !ok || id == "" || kind == "" {
			return mcpResourceContent{}, fmt.Errorf("resource not found: %s", uri)
		}
		if s.observe == nil {
			return mcpResourceContent{}, fmt.Errorf("observe not configured")
		}
		if s.primitives != nil {
			if err := s.primitives.AuthorizeDevice(ctx, id); err != nil {
				return mcpResourceContent{}, err
			}
		}
		var payload any
		if kind == "firmware" {
			comps, err := s.observe.ListFirmware(ctx, id, maxListLimit)
			if err != nil {
				return mcpResourceContent{}, err
			}
			payload = map[string]any{"device_id": id, "kind": kind, "firmware": comps}
		} else {
			snap, err := s.observe.GetInventory(ctx, id, kind)
			if err != nil {
				return mcpResourceContent{}, fmt.Errorf("resource not found: %s: %w", uri, err)
			}
			payload = map[string]any{"device_id": id, "kind": kind, "ts": snap.TS, kind: snap.Data}
		}
		raw, err := json.MarshalIndent(payload, "", "  ")
		if err != nil {
			return mcpResourceContent{}, err
		}
		return mcpResourceContent{URI: uri, MimeType: "application/json", Text: string(raw)}, nil

	default:
		return mcpResourceContent{}, fmt.Errorf("resource not found: %s", uri)
	}
}
