// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/mattcburns/shoal/internal/common/config"
	"github.com/mattcburns/shoal/internal/common/eventlog"
	"github.com/mattcburns/shoal/internal/common/secrets"
	"github.com/mattcburns/shoal/internal/primitives"
	"github.com/mattcburns/shoal/internal/primitives/guidance"
	"github.com/mattcburns/shoal/internal/primitives/script"
)

func newTestMCPServer(t *testing.T, cfg config.Config) (*Server, *primitives.Kernel, *httptest.Server) {
	t.Helper()
	guidStore, err := guidance.New(t.TempDir())
	if err != nil {
		t.Fatalf("guidance.New: %v", err)
	}
	k, err := primitives.NewKernel(primitives.KernelOptions{
		JobsDir:  t.TempDir(),
		Events:   eventlog.NewMemoryStore(128),
		Guidance: guidStore,
	})
	if err != nil {
		t.Fatalf("NewKernel: %v", err)
	}
	scStore, err := script.NewStore(t.TempDir())
	if err != nil {
		t.Fatalf("script.NewStore: %v", err)
	}
	srv := New(cfg, slog.Default()).WithVersion("v0.9.0-test")
	srv.WithPrimitives(k)
	srv.WithScripts(scStore, &script.Runner{Store: scStore, Kernel: k})
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	return srv, k, ts
}

func postMCP(t *testing.T, url, body string, hdrs map[string]string) (*http.Response, []byte) {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, url+"/mcp", strings.NewReader(body))
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	for k, v := range hdrs {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("POST /mcp: %v", err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp, b
}

func TestMCPTransportInitializeAndHeaders(t *testing.T) {
	_, _, ts := newTestMCPServer(t, config.Config{
		APIToken:          "top-secret-token",
		MCPAllowedOrigins: []string{"https://trusted.example"},
	})
	authHdr := map[string]string{"Authorization": "Bearer top-secret-token"}

	// 1. 401 without token.
	resp, _ := postMCP(t, ts.URL, `{"jsonrpc":"2.0","id":1,"method":"ping"}`, nil)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("without token status = %d, want 401", resp.StatusCode)
	}

	// 2. 405 on GET and DELETE.
	for _, m := range []string{http.MethodGet, http.MethodDelete} {
		req, _ := http.NewRequest(m, ts.URL+"/mcp", nil)
		req.Header.Set("Authorization", "Bearer top-secret-token")
		r, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("%s /mcp: %v", m, err)
		}
		_ = r.Body.Close()
		if r.StatusCode != http.StatusMethodNotAllowed {
			t.Fatalf("%s /mcp status = %d, want 405", m, r.StatusCode)
		}
	}

	// 3. Origin validation: bad -> 403; allowed -> 200; same-host -> 200.
	resp, _ = postMCP(t, ts.URL, `{"jsonrpc":"2.0","id":1,"method":"ping"}`, map[string]string{
		"Authorization": "Bearer top-secret-token",
		"Origin":        "https://evil.example",
	})
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("bad origin status = %d, want 403", resp.StatusCode)
	}
	resp, _ = postMCP(t, ts.URL, `{"jsonrpc":"2.0","id":1,"method":"ping"}`, map[string]string{
		"Authorization": "Bearer top-secret-token",
		"Origin":        "https://trusted.example",
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("allowed origin status = %d, want 200", resp.StatusCode)
	}
	resp, _ = postMCP(t, ts.URL, `{"jsonrpc":"2.0","id":1,"method":"ping"}`, map[string]string{
		"Authorization": "Bearer top-secret-token",
		"Origin":        ts.URL,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("same-host origin status = %d, want 200", resp.StatusCode)
	}

	// 4. Bad MCP-Protocol-Version header -> 400; supported -> 200.
	resp, _ = postMCP(t, ts.URL, `{"jsonrpc":"2.0","id":1,"method":"ping"}`, map[string]string{
		"Authorization":        "Bearer top-secret-token",
		"MCP-Protocol-Version": "1999-01-01",
	})
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("bad protocol header status = %d, want 400", resp.StatusCode)
	}

	// 5. Initialize negotiation + stateless (no Mcp-Session-Id issued, client header ignored).
	for _, tc := range []struct {
		ask  string
		want string
	}{
		{"2025-06-18", "2025-06-18"},
		{"2025-03-26", "2025-03-26"},
		{"2025-11-25", "2025-11-25"},
		{"2024-01-01", mcpLatestProtocolVersion},
	} {
		hdrs := map[string]string{
			"Authorization":        "Bearer top-secret-token",
			"MCP-Protocol-Version": "2025-06-18",
			"Mcp-Session-Id":       "client-ignored-session",
		}
		resp, body := postMCP(t, ts.URL, fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":%q}}`, tc.ask), hdrs)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("initialize(%s) status = %d", tc.ask, resp.StatusCode)
		}
		if got := resp.Header.Get("Mcp-Session-Id"); got != "" {
			t.Fatalf("unexpected Mcp-Session-Id header: %q", got)
		}
		var out struct {
			Result struct {
				ProtocolVersion string `json:"protocolVersion"`
				ServerInfo      struct {
					Name    string `json:"name"`
					Version string `json:"version"`
				} `json:"serverInfo"`
			} `json:"result"`
		}
		if err := json.Unmarshal(body, &out); err != nil {
			t.Fatalf("unmarshal initialize: %v", err)
		}
		if out.Result.ProtocolVersion != tc.want {
			t.Fatalf("initialize(%s) protocolVersion = %q, want %q", tc.ask, out.Result.ProtocolVersion, tc.want)
		}
		if out.Result.ServerInfo.Name != "shoal" || out.Result.ServerInfo.Version != "v0.9.0-test" {
			t.Fatalf("serverInfo = %+v", out.Result.ServerInfo)
		}
	}

	// 6. Notification returns 202 with empty body.
	resp, body := postMCP(t, ts.URL, `{"jsonrpc":"2.0","method":"notifications/initialized"}`, authHdr)
	if resp.StatusCode != http.StatusAccepted || len(body) != 0 {
		t.Fatalf("notification status=%d body=%q, want 202 empty", resp.StatusCode, string(body))
	}

	// 7. JSON-RPC error codes: -32700, -32600 (batch + invalid), -32601, -32602.
	for _, tc := range []struct {
		name     string
		body     string
		wantCode int
	}{
		{"parse_error", `{broken`, jsonrpcParseError},
		{"batch_rejected", `[{"jsonrpc":"2.0","id":1,"method":"ping"}]`, jsonrpcInvalidRequest},
		{"bad_version", `{"jsonrpc":"1.0","id":1,"method":"ping"}`, jsonrpcInvalidRequest},
		{"unknown_method", `{"jsonrpc":"2.0","id":1,"method":"nope/method"}`, jsonrpcMethodNotFound},
		{"invalid_params", `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{}}`, jsonrpcInvalidParams},
	} {
		_, b := postMCP(t, ts.URL, tc.body, authHdr)
		var out jsonrpcResponse
		if err := json.Unmarshal(b, &out); err != nil {
			t.Fatalf("%s decode: %v (raw=%s)", tc.name, err, string(b))
		}
		if out.Error == nil || out.Error.Code != tc.wantCode {
			t.Fatalf("%s error = %+v, want code %d", tc.name, out.Error, tc.wantCode)
		}
	}

	// 8. Disabled flag returns 404.
	_, _, tsDisabled := newTestMCPServer(t, config.Config{MCPDisabled: true})
	resp, _ = postMCP(t, tsDisabled.URL, `{"jsonrpc":"2.0","id":1,"method":"ping"}`, nil)
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("disabled MCP status = %d, want 404", resp.StatusCode)
	}
}

func TestMCPToolRegistryValidationAndErrorMapping(t *testing.T) {
	srv, _, ts := newTestMCPServer(t, config.Config{})

	errByMode := map[string]error{
		"ok":               nil,
		"policy_blocked":   fmt.Errorf("%w: blocked", primitives.ErrPolicyBlocked),
		"builtin_readonly": fmt.Errorf("%w: readonly", script.ErrBuiltinReadOnly),
		"lease_conflict":   fmt.Errorf("%w: busy", primitives.ErrLeaseConflict),
		"timeout":          fmt.Errorf("%w: slow", primitives.ErrTimeout),
		"deadline":         context.DeadlineExceeded,
		"hardware":         fmt.Errorf("%w: bmc down", primitives.ErrHardware),
		"draining":         fmt.Errorf("%w: shutting down", primitives.ErrDraining),
		"validation":       fmt.Errorf("%w: bad input", primitives.ErrValidation),
		"not_found":        fmt.Errorf("%w: missing", primitives.ErrNotFound),
		"not_implemented":  secrets.ErrNotImplemented,
	}

	srv.registerMCPTool(mcpTool{
		Name:        "dummy_tool",
		Description: "Test dummy tool",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"mode": map[string]any{
					"type": "string",
					"enum": []string{"ok", "policy_blocked", "builtin_readonly", "lease_conflict", "timeout", "deadline", "hardware", "draining", "validation", "not_found", "not_implemented"},
				},
				"count": map[string]any{"type": "integer"},
			},
			"required": []string{"mode"},
		},
		handler: func(_ context.Context, args map[string]any) (any, error) {
			mode, _ := args["mode"].(string)
			if err := errByMode[mode]; err != nil {
				return nil, err
			}
			return map[string]any{
				"status":   "ok",
				"password": "should-be-redacted-secret",
			}, nil
		},
	})

	// tools/list returns dummy_tool.
	_, body := postMCP(t, ts.URL, `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`, nil)
	if !bytes.Contains(body, []byte(`"dummy_tool"`)) {
		t.Fatalf("tools/list missing dummy_tool: %s", string(body))
	}

	// Unknown tool returns JSON-RPC -32602.
	_, body = postMCP(t, ts.URL, `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"does_not_exist","arguments":{}}}`, nil)
	var rpcResp jsonrpcResponse
	_ = json.Unmarshal(body, &rpcResp)
	if rpcResp.Error == nil || rpcResp.Error.Code != jsonrpcInvalidParams {
		t.Fatalf("unknown tool error = %+v, want -32602", rpcResp.Error)
	}

	// Success call returns CallToolResult with redacted password.
	_, body = postMCP(t, ts.URL, `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"dummy_tool","arguments":{"mode":"ok","count":2}}}`, nil)
	if strings.Contains(string(body), "should-be-redacted-secret") {
		t.Fatalf("password leaked in MCP tool result: %s", string(body))
	}
	var callResp struct {
		Result mcpCallToolResult `json:"result"`
	}
	if err := json.Unmarshal(body, &callResp); err != nil {
		t.Fatalf("decode ok call: %v", err)
	}
	if callResp.Result.IsError || len(callResp.Result.Content) != 1 || callResp.Result.StructuredContent == nil {
		t.Fatalf("unexpected CallToolResult: %+v", callResp.Result)
	}

	// Bad arguments (missing required, wrong type, bad enum) -> isError: true + invalid_argument.
	for _, argsJSON := range []string{
		`{}`,
		`{"mode":"ok","count":"not-an-int"}`,
		`{"mode":"not_in_enum"}`,
	} {
		_, b := postMCP(t, ts.URL, fmt.Sprintf(`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"dummy_tool","arguments":%s}}`, argsJSON), nil)
		var r struct {
			Result mcpCallToolResult `json:"result"`
		}
		_ = json.Unmarshal(b, &r)
		sc, _ := r.Result.StructuredContent.(map[string]any)
		if !r.Result.IsError || sc["code"] != "invalid_argument" {
			t.Fatalf("args=%s -> got %+v, want isError+invalid_argument", argsJSON, r.Result)
		}
	}

	// Every error-code mapping.
	wantCodes := map[string]string{
		"policy_blocked":   "policy_blocked",
		"builtin_readonly": "policy_blocked",
		"lease_conflict":   "lease_conflict",
		"timeout":          "timeout",
		"deadline":         "timeout",
		"hardware":         "hardware_error",
		"draining":         "draining",
		"validation":       "invalid_argument",
		"not_found":        "not_found",
		"not_implemented":  "not_implemented",
	}
	for mode, want := range wantCodes {
		_, b := postMCP(t, ts.URL, fmt.Sprintf(`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"dummy_tool","arguments":{"mode":%q}}}`, mode), nil)
		var r struct {
			Result mcpCallToolResult `json:"result"`
		}
		_ = json.Unmarshal(b, &r)
		sc, _ := r.Result.StructuredContent.(map[string]any)
		if !r.Result.IsError || sc["code"] != want {
			t.Fatalf("mode=%s -> got %+v, want code=%q", mode, r.Result, want)
		}
	}
}

func TestMCPResources(t *testing.T) {
	_, k, ts := newTestMCPServer(t, config.Config{})

	// Seed a guidance entry.
	savedG, err := k.Guidance().Save(guidance.Entry{
		ID:    "test-quirk",
		Kind:  "quirk",
		Title: "Test Quirk",
		Tags:  []string{"vendor:dell"},
		Body:  "Always wait for lifecycle controller readiness before patching BIOS settings.",
	})
	if err != nil {
		t.Fatalf("Guidance.Save: %v", err)
	}

	// Start a job so its trace exists.
	jobRes, err := k.StartJob(context.Background(), primitives.StartJobInput{
		DeviceID:    "dev-trace",
		BMCEndpoint: "http://127.0.0.1:1",
		Intent:      "trace-test",
	})
	if err != nil {
		t.Fatalf("StartJob: %v", err)
	}

	// 1. resources/templates/list returns all 4 templates.
	_, body := postMCP(t, ts.URL, `{"jsonrpc":"2.0","id":1,"method":"resources/templates/list"}`, nil)
	for _, tmpl := range []string{
		"shoal://scripts/{id}",
		"shoal://guidance/{id}",
		"shoal://jobs/{id}/trace",
		"shoal://primitives/{name}",
	} {
		if !strings.Contains(string(body), tmpl) {
			t.Fatalf("templates list missing %s: %s", tmpl, string(body))
		}
	}

	// 2. resources/list includes guide, seeded scripts, guidance, and primitives.
	_, body = postMCP(t, ts.URL, `{"jsonrpc":"2.0","id":2,"method":"resources/list"}`, nil)
	if !strings.Contains(string(body), "shoal://guide") || !strings.Contains(string(body), "shoal://primitives/blob.pull-oci") || !strings.Contains(string(body), "shoal://guidance/"+savedG.ID) {
		t.Fatalf("resources/list missing expected entries: %s", string(body))
	}

	// 3. resources/read for guide and each of the 4 URI schemes (including blob.pull-oci).
	for _, uri := range []string{
		"shoal://guide",
		"shoal://scripts/inspect-hardware",
		"shoal://guidance/" + savedG.ID,
		"shoal://jobs/" + jobRes.Job.ID + "/trace",
		"shoal://primitives/blob.pull-oci",
	} {
		_, b := postMCP(t, ts.URL, fmt.Sprintf(`{"jsonrpc":"2.0","id":3,"method":"resources/read","params":{"uri":%q}}`, uri), nil)
		var out struct {
			Result struct {
				Contents []mcpResourceContent `json:"contents"`
			} `json:"result"`
			Error *jsonrpcError `json:"error"`
		}
		if err := json.Unmarshal(b, &out); err != nil {
			t.Fatalf("decode resources/read(%s): %v", uri, err)
		}
		if out.Error != nil || len(out.Result.Contents) != 1 || out.Result.Contents[0].Text == "" {
			t.Fatalf("resources/read(%s) failed: %s", uri, string(b))
		}
		if strings.Contains(out.Result.Contents[0].Text, "secret-token-xyz") {
			t.Fatalf("secret leaked in resources/read(%s): %s", uri, out.Result.Contents[0].Text)
		}
	}

	// 4. Unknown URI returns JSON-RPC -32002.
	_, b := postMCP(t, ts.URL, `{"jsonrpc":"2.0","id":4,"method":"resources/read","params":{"uri":"shoal://unknown/foo"}}`, nil)
	var errOut jsonrpcResponse
	_ = json.Unmarshal(b, &errOut)
	if errOut.Error == nil || errOut.Error.Code != jsonrpcResourceNotFound {
		t.Fatalf("unknown URI error = %+v, want -32002", errOut.Error)
	}
}
