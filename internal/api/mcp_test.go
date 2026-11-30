// SPDX-License-Identifier: AGPL-3.0-or-later

package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/mattcburns/shoal/internal/api"
	"github.com/mattcburns/shoal/internal/common/config"
	"github.com/mattcburns/shoal/internal/common/directory"
	"github.com/mattcburns/shoal/internal/common/eventlog"
	"github.com/mattcburns/shoal/internal/common/models"
	"github.com/mattcburns/shoal/internal/common/redfish"
	"github.com/mattcburns/shoal/internal/common/secrets"
	"github.com/mattcburns/shoal/internal/primitives"
	"github.com/mattcburns/shoal/internal/primitives/script"
)

func TestMCPInitializeToolsResourcesAndJobs(t *testing.T) {
	ctx := context.Background()
	k, err := primitives.NewKernel(primitives.KernelOptions{
		JobsDir: t.TempDir(),
		Events:  eventlog.NewMemoryStore(128),
		Secrets: secrets.NewMemory(),
		NewBMC: func(redfish.Config) (redfish.BMC, error) {
			return redfish.NewFake(), nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	dir := directory.NewMemory()
	const credRef = "bmc-secret-ref-7f3a"
	if _, err := dir.UpsertDevice(ctx, models.DeviceIdentity{
		ID:             "node-1",
		Name:           "node-1",
		Serial:         "SN1",
		Vendor:         "Acme",
		Model:          "R1",
		LifecycleState: models.StateAvailable,
		CredentialRef:  credRef,
		BMCIP:          "10.0.0.8",
		SiteID:         "lab",
		TenantID:       "default",
	}); err != nil {
		t.Fatal(err)
	}
	st, err := script.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	runner := &script.Runner{Store: st, Kernel: k, Secrets: secrets.NewMemory()}
	srv := api.New(config.Config{}, nil).WithPrimitives(k).WithDirectory(dir).WithScripts(st, runner)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	var leased string
	defer func() {
		if leased != "" {
			_, _ = k.CancelJob(context.Background(), leased, "test done")
		}
	}()

	init := mcpCall(t, ts.URL, "", `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25","capabilities":{}}}`)
	if init.Result["protocolVersion"] != "2025-11-25" {
		t.Fatalf("protocolVersion=%v", init.Result["protocolVersion"])
	}
	info, _ := init.Result["serverInfo"].(map[string]any)
	if info["name"] != "shoal" {
		t.Fatalf("serverInfo=%v", init.Result["serverInfo"])
	}

	listed := mcpCall(t, ts.URL, "", `{"jsonrpc":"2.0","id":2,"method":"tools/list"}`)
	tools, _ := listed.Result["tools"].([]any)
	if len(tools) != 16 {
		t.Fatalf("tool count=%d", len(tools))
	}
	names := map[string]bool{}
	for _, raw := range tools {
		tool, _ := raw.(map[string]any)
		names[tool["name"].(string)] = true
	}
	for _, want := range []string{"device_list", "device_set_state", "script_list", "script_run", "job_start", "job_status", "job_complete", "job_cancel", "events_wait", "redfish_map", "redfish_request", "blob_stage", "media_manage", "guest_boot_live", "guest_rpc", "verify"} {
		if !names[want] {
			t.Fatalf("missing tool %s", want)
		}
	}

	devs := mcpTool(t, ts.URL, "device_list", `{}`)
	if devs.IsError {
		t.Fatalf("device_list error: %s", devs.Text)
	}
	if strings.Contains(devs.Text, credRef) || strings.Contains(devs.Text, "10.0.0.8") {
		t.Fatal("device_list included credential_ref or bmc address")
	}
	var devicePayload struct {
		Devices []map[string]any `json:"devices"`
	}
	if err := json.Unmarshal(devs.Structured, &devicePayload); err != nil {
		t.Fatal(err)
	}
	if len(devicePayload.Devices) != 1 || devicePayload.Devices[0]["site_id"] != "lab" || devicePayload.Devices[0]["tenant_id"] != "default" || devicePayload.Devices[0]["lifecycle_state"] != "available" {
		t.Fatalf("devices=%s", devs.Text)
	}

	ran := mcpTool(t, ts.URL, "script_run", `{"script_id":"inspect-hardware","device_id":"node-1","bmc_endpoint":"http://fake"}`)
	if ran.IsError {
		t.Fatalf("script_run: %s", ran.Text)
	}
	var runResult struct {
		Status   string `json:"status"`
		StepsRun int    `json:"steps_run"`
		JobID    string `json:"job_id"`
	}
	if err := json.Unmarshal(ran.Structured, &runResult); err != nil {
		t.Fatal(err)
	}
	if runResult.Status != "completed" || runResult.StepsRun != 2 || runResult.JobID == "" {
		t.Fatalf("script_run result=%s", ran.Text)
	}

	started := mcpTool(t, ts.URL, "job_start", `{"device_id":"node-2","intent":"inspect","bmc_endpoint":"http://fake"}`)
	if started.IsError {
		t.Fatalf("job_start: %s", started.Text)
	}
	var startResult struct {
		Job struct {
			ID string `json:"job_id"`
		} `json:"job"`
	}
	if err := json.Unmarshal(started.Structured, &startResult); err != nil {
		t.Fatal(err)
	}
	leased = startResult.Job.ID
	if leased == "" {
		t.Fatal("job_start returned no job id")
	}
	blocked := mcpTool(t, ts.URL, "redfish_request", `{"job_id":"`+leased+`","method":"POST","path":"/redfish/v1/Systems/1/Actions/ComputerSystem.Reset","body":{"ResetType":"ForceRestart"}}`)
	if !blocked.IsError || !strings.Contains(blocked.Text, `"code":"policy_blocked"`) {
		t.Fatalf("expected policy_blocked, got %s", blocked.Text)
	}
	cancelled := mcpTool(t, ts.URL, "job_cancel", `{"job_id":"`+leased+`","reason":"done"}`)
	if cancelled.IsError {
		t.Fatalf("job_cancel: %s", cancelled.Text)
	}
	leased = ""

	scriptRes := mcpCall(t, ts.URL, "", `{"jsonrpc":"2.0","id":9,"method":"resources/read","params":{"uri":"shoal://scripts/inspect-hardware"}}`)
	contents, _ := scriptRes.Result["contents"].([]any)
	if len(contents) != 1 {
		t.Fatalf("script resource=%v", scriptRes.Result)
	}
	text, _ := contents[0].(map[string]any)["text"].(string)
	if !strings.Contains(text, "inspect-hardware") {
		t.Fatal("script resource missing id")
	}
	prim := mcpCall(t, ts.URL, "", `{"jsonrpc":"2.0","id":10,"method":"resources/read","params":{"uri":"shoal://primitives/redfish.map"}}`)
	primContents, _ := prim.Result["contents"].([]any)
	if len(primContents) != 1 {
		t.Fatalf("primitive resource=%v", prim.Result)
	}

	waited := mcpTool(t, ts.URL, "events_wait", `{"timeout":"1ms","after_seq":999999}`)
	if waited.IsError || !strings.Contains(waited.Text, `"timed_out":true`) {
		t.Fatalf("events_wait=%s", waited.Text)
	}

	discReq, err := http.NewRequest(http.MethodPost, ts.URL+"/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":"d1","method":"server/discover","params":{"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28"}}}`))
	if err != nil {
		t.Fatal(err)
	}
	discReq.Header.Set("Content-Type", "application/json")
	discReq.Header.Set("MCP-Protocol-Version", "2026-07-28")
	discResp, err := http.DefaultClient.Do(discReq)
	if err != nil {
		t.Fatal(err)
	}
	defer discResp.Body.Close()
	if discResp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(discResp.Body)
		t.Fatalf("discover status %d %s", discResp.StatusCode, b)
	}
	var disc struct {
		Result struct {
			Supported []string `json:"supportedVersions"`
		} `json:"result"`
	}
	if err := json.NewDecoder(discResp.Body).Decode(&disc); err != nil {
		t.Fatal(err)
	}
	if len(disc.Result.Supported) == 0 || disc.Result.Supported[0] != "2026-07-28" {
		t.Fatalf("supported=%v", disc.Result.Supported)
	}
}

func TestMCPAuthSessionPasswordAndDisabled(t *testing.T) {
	k, err := primitives.NewKernel(primitives.KernelOptions{
		JobsDir: t.TempDir(),
		Events:  eventlog.NewMemoryStore(32),
		NewBMC: func(redfish.Config) (redfish.BMC, error) {
			return redfish.NewFake(), nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	srv := api.New(config.Config{APIToken: "secret-token"}, nil).WithPrimitives(k)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	rr := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"ping"}`))
	srv.Handler().ServeHTTP(rr, req)
	if rr.Code != http.StatusUnauthorized {
		t.Fatalf("missing bearer status %d", rr.Code)
	}

	rr = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"ping"}`))
	req.Header.Set("Authorization", "Bearer secret-token")
	req.Header.Set("Mcp-Session-Id", "sess-1")
	srv.Handler().ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("ping status %d body %s", rr.Code, rr.Body.String())
	}
	if rr.Header().Get("Mcp-Session-Id") != "sess-1" {
		t.Fatalf("session header %q", rr.Header().Get("Mcp-Session-Id"))
	}

	const pw = "pw-mcp-7f3a"
	rr = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"job_start","arguments":{"device_id":"n1","intent":"x","bmc_password":"`+pw+`"}}}`))
	req.Header.Set("Authorization", "Bearer secret-token")
	srv.Handler().ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("password call status %d", rr.Code)
	}
	body := rr.Body.String()
	if strings.Contains(body, pw) {
		t.Fatal("response included the password")
	}
	if !strings.Contains(body, `"code":"policy_blocked"`) || !strings.Contains(body, `"isError":true`) {
		t.Fatalf("password rejection body %s", body)
	}

	rr = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/mcp", nil)
	req.Header.Set("Authorization", "Bearer secret-token")
	srv.Handler().ServeHTTP(rr, req)
	if rr.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET /mcp status %d", rr.Code)
	}

	rr = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":3,"method":"ping"}`))
	req.Header.Set("Authorization", "Bearer secret-token")
	req.Header.Set("Origin", "https://evil.example")
	srv.Handler().ServeHTTP(rr, req)
	if rr.Code != http.StatusForbidden {
		t.Fatalf("origin status %d", rr.Code)
	}

	off := api.New(config.Config{MCPDisabled: true}, nil).WithPrimitives(k)
	rr = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"ping"}`))
	off.Handler().ServeHTTP(rr, req)
	if rr.Code != http.StatusNotFound {
		t.Fatalf("disabled status %d", rr.Code)
	}

	note := mcpCall(t, ts.URL, "secret-token", `{"jsonrpc":"2.0","method":"notifications/initialized"}`)
	if note.Status != http.StatusAccepted {
		t.Fatalf("notification status %d", note.Status)
	}
}

type mcpRPC struct {
	Status int
	Result map[string]any
}

type mcpToolBody struct {
	IsError    bool
	Text       string
	Structured json.RawMessage
}

func mcpCall(t *testing.T, base, token, body string) mcpRPC {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, base+"/mcp", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	out := mcpRPC{Status: resp.StatusCode}
	if resp.StatusCode == http.StatusAccepted {
		return out
	}
	var envelope struct {
		Result map[string]any `json:"result"`
		Error  any            `json:"error"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil {
		t.Fatalf("status %d body %s", resp.StatusCode, raw)
	}
	if envelope.Error != nil {
		t.Fatalf("rpc error status %d body %s", resp.StatusCode, raw)
	}
	out.Result = envelope.Result
	return out
}

func mcpTool(t *testing.T, base, name, args string) mcpToolBody {
	t.Helper()
	payload := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"` + name + `","arguments":` + args + `}}`
	req, err := http.NewRequest(http.MethodPost, base+"/mcp", strings.NewReader(payload))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("tools/call %s status %d body %s", name, resp.StatusCode, raw)
	}
	var envelope struct {
		Result struct {
			IsError           bool            `json:"isError"`
			StructuredContent json.RawMessage `json:"structuredContent"`
			Content           []struct {
				Text string `json:"text"`
			} `json:"content"`
		} `json:"result"`
		Error any `json:"error"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil {
		t.Fatalf("decode %s: %v body %s", name, err, raw)
	}
	if envelope.Error != nil {
		t.Fatalf("rpc error for %s: %s", name, raw)
	}
	text := ""
	if len(envelope.Result.Content) > 0 {
		text = envelope.Result.Content[0].Text
	}
	return mcpToolBody{IsError: envelope.Result.IsError, Text: text, Structured: envelope.Result.StructuredContent}
}

func TestMCPBridgeUsesToken(t *testing.T) {
	// The bridge lives in the cli package. This request only checks that a
	// bearer on POST /mcp is accepted by the server the bridge targets.
	body := bytes.NewReader([]byte(`{"jsonrpc":"2.0","id":1,"method":"ping"}`))
	req := httptest.NewRequest(http.MethodPost, "/mcp", body)
	req.Header.Set("Authorization", "Bearer secret-token")
	k, err := primitives.NewKernel(primitives.KernelOptions{
		Events: eventlog.NewMemoryStore(8),
		NewBMC: func(redfish.Config) (redfish.BMC, error) { return redfish.NewFake(), nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	rr := httptest.NewRecorder()
	api.New(config.Config{APIToken: "secret-token"}, nil).WithPrimitives(k).Handler().ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("status %d", rr.Code)
	}
}
