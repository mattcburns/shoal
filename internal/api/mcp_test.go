// SPDX-License-Identifier: AGPL-3.0-or-later

package api_test

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/mattcburns/shoal/internal/api"
	"github.com/mattcburns/shoal/internal/common/blobstore"
	"github.com/mattcburns/shoal/internal/common/config"
	"github.com/mattcburns/shoal/internal/common/directory"
	"github.com/mattcburns/shoal/internal/common/eventlog"
	"github.com/mattcburns/shoal/internal/common/models"
	"github.com/mattcburns/shoal/internal/common/redfish"
	"github.com/mattcburns/shoal/internal/primitives"
)

type mcpTestEnv struct {
	ts    *httptest.Server
	kern  *primitives.Kernel
	devID string
}

func newMCPTestEnv(t *testing.T, apiToken string, mcpDisabled bool) mcpTestEnv {
	t.Helper()
	fakeBMC := redfish.NewFake()
	fakeBMC.Systems[0].Manufacturer = "Dell Inc."
	fakeBMC.Systems[0].Model = "PowerEdge R750"
	fakeBMC.Screenshot = &redfish.Screenshot{
		Vendor:    redfish.VendorDell,
		MediaType: "image/png",
		Source:    "dell_export_server_screenshot",
		Image:     []byte{0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a},
	}

	dir := directory.NewMemory()
	devID, err := dir.UpsertDevice(t.Context(), models.DeviceIdentity{
		Name:           "r750-mcp",
		Serial:         "SN-MCP-1",
		Vendor:         "Dell Inc.",
		Model:          "PowerEdge R750",
		LifecycleState: models.StateAvailable,
		BMCIP:          "192.0.2.20",
		CredentialRef:  "mcp-secret-cred-ref",
	})
	if err != nil {
		t.Fatal(err)
	}
	evStore := eventlog.NewMemoryStore(128)
	t.Cleanup(func() { _ = evStore.Close() })

	blobs, err := blobstore.New(blobstore.Options{Dir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	virtISOs := api.NewVirtualISORegistry()
	virtISOs.SetBlobStore(blobs)
	kern, err := primitives.NewKernel(primitives.KernelOptions{
		JobsDir:     t.TempDir(),
		Events:      evStore,
		Blobs:       blobs,
		Directory:   dir,
		VirtualISOs: virtISOs,
		ISOBaseURL:  "http://192.0.2.1:8088/iso",
		NewBMC: func(_ redfish.Config) (redfish.BMC, error) {
			return fakeBMC, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.Config{
		APIToken:       apiToken,
		MCPDisabled:    mcpDisabled,
		TLSPQCMode:     "hybrid",
		SecretsBackend: "encrypted_file",
	}
	srv := api.New(cfg, nil).
		WithVersion("1.2.3").
		WithDirectory(dir).
		WithPrimitives(kern)
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	return mcpTestEnv{ts: ts, kern: kern, devID: devID}
}

func postMCP(t *testing.T, url, bearer, sessionID, body string) (status int, respSession, respBody string) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, url+"/mcp", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	if sessionID != "" {
		req.Header.Set("Mcp-Session-Id", sessionID)
	}
	resp, err := (&http.Client{}).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	return resp.StatusCode, resp.Header.Get("Mcp-Session-Id"), string(raw)
}

func callMCPToolReq(t *testing.T, env mcpTestEnv, bearer, name string, args map[string]any) (text string, isErr bool) {
	t.Helper()
	reqBytes, err := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "tools/call",
		"params": map[string]any{
			"name":      name,
			"arguments": args,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	status, _, body := postMCP(t, env.ts.URL, bearer, "", string(reqBytes))
	if status != http.StatusOK {
		t.Fatalf("tools/call %s status=%d body=%s", name, status, body)
	}
	var rpc struct {
		Result struct {
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
			IsError bool `json:"isError"`
		} `json:"result"`
		Error *struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal([]byte(body), &rpc); err != nil {
		t.Fatalf("decode %s: %v\n%s", name, err, body)
	}
	if rpc.Error != nil {
		t.Fatalf("unexpected rpc error for %s: %+v", name, rpc.Error)
	}
	if len(rpc.Result.Content) == 0 {
		t.Fatalf("empty content for %s", name)
	}
	return rpc.Result.Content[0].Text, rpc.Result.IsError
}

func TestMCPProtocolAuthAndDisabled(t *testing.T) {
	disabledEnv := newMCPTestEnv(t, "", true)
	if st, _, _ := postMCP(t, disabledEnv.ts.URL, "", "", `{"jsonrpc":"2.0","id":1,"method":"ping"}`); st != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 when disabled, got %d", st)
	}

	env := newMCPTestEnv(t, "mcp-tok", false)
	if st, _, _ := postMCP(t, env.ts.URL, "", "", `{"jsonrpc":"2.0","id":1,"method":"ping"}`); st != http.StatusUnauthorized {
		t.Fatalf("expected 401 without bearer token, got %d", st)
	}

	st, sid, body := postMCP(t, env.ts.URL, "mcp-tok", "", `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`)
	if st != http.StatusOK || sid == "" || !strings.Contains(body, `"name":"shoal"`) {
		t.Fatalf("initialize failed st=%d sid=%q body=%s", st, sid, body)
	}

	st, echoed, _ := postMCP(t, env.ts.URL, "mcp-tok", sid, `{"jsonrpc":"2.0","method":"notifications/initialized"}`)
	if st != http.StatusAccepted || echoed != sid {
		t.Fatalf("notification failed st=%d echoed=%q", st, echoed)
	}

	if st, _, body := postMCP(t, env.ts.URL, "mcp-tok", sid, `{bad`); st != http.StatusBadRequest || !strings.Contains(body, "-32700") {
		t.Fatalf("bad json failed st=%d body=%s", st, body)
	}
	if st, _, body := postMCP(t, env.ts.URL, "mcp-tok", sid, `{"jsonrpc":"2.0","id":2,"method":"no/such"}`); st != http.StatusOK || !strings.Contains(body, "-32601") {
		t.Fatalf("unknown method failed st=%d body=%s", st, body)
	}
	if st, _, body := postMCP(t, env.ts.URL, "mcp-tok", sid, `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"nope"}}`); st != http.StatusOK || !strings.Contains(body, "-32602") {
		t.Fatalf("unknown tool failed st=%d body=%s", st, body)
	}

	st, _, body = postMCP(t, env.ts.URL, "mcp-tok", sid, `{"jsonrpc":"2.0","id":4,"method":"tools/list"}`)
	if st != http.StatusOK {
		t.Fatalf("tools/list failed st=%d body=%s", st, body)
	}
	var listResp struct {
		Result struct {
			Tools []struct {
				Name string `json:"name"`
			} `json:"tools"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(body), &listResp); err != nil {
		t.Fatal(err)
	}
	if n := len(listResp.Result.Tools); n < 18 || n > 22 {
		t.Fatalf("expected 18-22 domain-grouped tools, got %d", n)
	}
	want := []string{
		"whoami", "doctor_check", "device_manage", "audit_query", "job_manage",
		"events_wait", "redfish_request", "redfish_power", "redfish_boot_override",
		"redfish_push_firmware", "redfish_rotate_password", "redfish_cert",
		"blob_stage", "media_manage", "console", "guest_boot_live", "guest_rpc",
		"verify", "secure_boot", "attest_verify", "sanitize", "cc_manage",
	}
	got := make(map[string]bool, len(listResp.Result.Tools))
	for _, tool := range listResp.Result.Tools {
		got[tool.Name] = true
	}
	for _, name := range want {
		if !got[name] {
			t.Errorf("missing MCP tool %q", name)
		}
	}
	for _, banned := range []string{"device_list", "job_start", "job_list", "redfish_map", "console_screenshot", "db_backup", "script_run", "bmc_rotate"} {
		if got[banned] {
			t.Errorf("deleted or ungrouped MCP tool %q still listed", banned)
		}
	}
	covered := map[string]string{
		"job.start": "job_manage", "job.list": "job_manage", "job.status": "job_manage", "job.complete": "job_manage", "job.cancel": "job_manage",
		"device.list": "device_manage", "device.get": "device_manage", "device.set-state": "device_manage", "device.inventory": "device_manage",
		"redfish.map": "redfish_request", "redfish.request": "redfish_request", "redfish.wait-task": "redfish_request",
		"redfish.power": "redfish_power", "redfish.boot-override": "redfish_boot_override", "redfish.push-firmware": "redfish_push_firmware",
		"redfish.rotate-password": "redfish_rotate_password", "redfish.cert.inspect": "redfish_cert", "redfish.cert.csr": "redfish_cert", "redfish.cert.install": "redfish_cert",
		"blob.list": "blob_stage", "blob.put": "blob_stage", "blob.fetch": "blob_stage", "blob.inspect-iso": "blob_stage", "blob.evict": "blob_stage", "blob.expose": "blob_stage",
		"media.compose-iso": "media_manage", "media.insert": "media_manage", "media.eject": "media_manage",
		"console.read": "console", "console.expect": "console", "console.send": "console", "console.screenshot": "console",
		"guest.boot-live": "guest_boot_live", "guest.rpc": "guest_rpc", "guest.exec": "guest_rpc",
		"verify.bmc-hygiene": "verify", "verify.redfish": "verify", "verify.inband": "verify", "verify.boot-evidence": "verify",
		"redfish.secure-boot": "secure_boot", "attest.tpm": "attest_verify", "verify.confidential-compute": "attest_verify",
		"guest.sanitize": "sanitize", "redfish.sanitize": "sanitize", "cc.configure": "cc_manage", "cc.probe": "cc_manage", "cc.attest": "cc_manage",
		"doctor.check": "doctor_check", "admin.db_backup": "doctor_check", "auth.whoami": "whoami", "audit.query": "audit_query", "events.wait": "events_wait",
	}
	for prim, tool := range covered {
		if !got[tool] {
			t.Errorf("capability %s is not reachable via MCP tool %s", prim, tool)
		}
	}
}

func TestMCPToolsAndResourcesEndToEnd(t *testing.T) {
	env := newMCPTestEnv(t, "tok", false)

	txt, isErr := callMCPToolReq(t, env, "tok", "device_manage", map[string]any{"action": "list", "limit": 1})
	if isErr || !strings.Contains(txt, env.devID) || strings.Contains(txt, "mcp-secret-cred-ref") {
		t.Fatalf("device_manage list unexpected isErr=%t txt=%s", isErr, txt)
	}
	txt, isErr = callMCPToolReq(t, env, "tok", "job_manage", map[string]any{"action": "list", "limit": 1})
	if isErr || !strings.Contains(txt, `"jobs"`) {
		t.Fatalf("job_manage list unexpected isErr=%t txt=%s", isErr, txt)
	}

	txt, isErr = callMCPToolReq(t, env, "tok", "device_manage", map[string]any{
		"action":             "set_state",
		"device_id":          env.devID,
		"state":              "available",
		"maintenance_mode":   true,
		"maintenance_reason": "mcp test",
	})
	if isErr || !strings.Contains(txt, `"maintenance_mode":true`) {
		t.Fatalf("device_manage set_state failed isErr=%t txt=%s", isErr, txt)
	}

	txt, isErr = callMCPToolReq(t, env, "tok", "job_manage", map[string]any{
		"action":       "start",
		"device_id":    env.devID,
		"bmc_endpoint": "https://192.0.2.20",
		"intent":       "MCP integration check",
	})
	if isErr {
		t.Fatalf("job_manage start failed: %s", txt)
	}
	var startRes primitives.StartJobResult
	if err := json.Unmarshal([]byte(txt), &startRes); err != nil {
		t.Fatal(err)
	}
	if startRes.MatchedVendorProfile == nil || startRes.MatchedVendorProfile.ID != "dell-idrac" {
		t.Fatalf("expected matched_vendor_profile dell-idrac on job_start, got %+v", startRes.MatchedVendorProfile)
	}
	jobID := startRes.Job.ID
	defer func() { _, _ = env.kern.CancelJob(t.Context(), jobID, "cleanup") }()

	if txt, isErr = callMCPToolReq(t, env, "tok", "job_manage", map[string]any{"action": "status", "job_id": jobID}); isErr || !strings.Contains(txt, jobID) {
		t.Fatalf("job_manage status failed isErr=%t txt=%s", isErr, txt)
	}
	if txt, isErr = callMCPToolReq(t, env, "tok", "events_wait", map[string]any{"job_id": jobID}); isErr || !strings.Contains(txt, "latest_seq") {
		t.Fatalf("events_wait failed isErr=%t txt=%s", isErr, txt)
	}
	if txt, isErr = callMCPToolReq(t, env, "tok", "redfish_request", map[string]any{"action": "map", "job_id": jobID}); isErr || !strings.Contains(txt, "Systems") {
		t.Fatalf("redfish_request map failed isErr=%t txt=%s", isErr, txt)
	}
	if txt, isErr = callMCPToolReq(t, env, "tok", "redfish_request", map[string]any{
		"job_id": jobID,
		"method": "GET",
		"path":   "/redfish/v1/Systems/1",
	}); isErr || !strings.Contains(txt, "Dell") {
		t.Fatalf("redfish_request GET failed isErr=%t txt=%s", isErr, txt)
	}
	if txt, isErr = callMCPToolReq(t, env, "tok", "redfish_request", map[string]any{
		"job_id": jobID,
		"method": "POST",
		"path":   "/redfish/v1/Systems/1/Actions/ComputerSystem.Reset",
		"body":   map[string]any{"ResetType": "ForceRestart"},
	}); !isErr || !strings.Contains(txt, "policy_blocked") {
		t.Fatalf("expected policy_blocked for reset without allow_disruptive, isErr=%t txt=%s", isErr, txt)
	}

	txt, isErr = callMCPToolReq(t, env, "tok", "blob_stage", map[string]any{
		"action":   "put",
		"job_id":   jobID,
		"filename": "hello.txt",
		"content":  "hello mcp",
	})
	if isErr {
		t.Fatalf("blob_stage put failed: %s", txt)
	}
	var putOut struct {
		Blob struct {
			ID string `json:"blob_id"`
		} `json:"blob"`
	}
	if err := json.Unmarshal([]byte(txt), &putOut); err != nil || putOut.Blob.ID == "" {
		t.Fatalf("decode blob put: err=%v txt=%s", err, txt)
	}
	if txt, isErr = callMCPToolReq(t, env, "tok", "blob_stage", map[string]any{"action": "list"}); isErr || !strings.Contains(txt, putOut.Blob.ID) {
		t.Fatalf("blob_stage list failed isErr=%t txt=%s", isErr, txt)
	}
	if txt, isErr = callMCPToolReq(t, env, "tok", "blob_stage", map[string]any{"action": "expose", "job_id": jobID, "blob_id": putOut.Blob.ID}); isErr || !strings.Contains(txt, "/iso/blobs/") {
		t.Fatalf("blob_stage expose failed isErr=%t txt=%s", isErr, txt)
	}
	if txt, isErr = callMCPToolReq(t, env, "tok", "blob_stage", map[string]any{"action": "evict", "blob_id": putOut.Blob.ID}); isErr || !strings.Contains(txt, `"evicted":true`) {
		t.Fatalf("blob_stage evict failed isErr=%t txt=%s", isErr, txt)
	}

	if txt, isErr = callMCPToolReq(t, env, "tok", "media_manage", map[string]any{
		"job_id":   jobID,
		"action":   "compose_iso",
		"base":     "empty",
		"label":    "MCPTEST",
		"overlays": []map[string]any{{"iso_path": "TEST.TXT", "inline_text": "ok"}},
	}); isErr || !strings.Contains(txt, "/iso/mounts/") {
		t.Fatalf("media_manage compose_iso failed isErr=%t txt=%s", isErr, txt)
	}
	if txt, isErr = callMCPToolReq(t, env, "tok", "media_manage", map[string]any{
		"job_id": jobID,
		"action": "eject",
	}); isErr || !strings.Contains(txt, `"ejected":true`) {
		t.Fatalf("media_manage eject failed isErr=%t txt=%s", isErr, txt)
	}
	shotReq, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      9,
		"method":  "tools/call",
		"params": map[string]any{
			"name":      "console",
			"arguments": map[string]any{"action": "screenshot", "job_id": jobID, "kind": "current"},
		},
	})
	stShot, _, shotBody := postMCP(t, env.ts.URL, "tok", "", string(shotReq))
	if stShot != http.StatusOK {
		t.Fatalf("console screenshot status=%d body=%s", stShot, shotBody)
	}
	var shotRPC struct {
		Result struct {
			Content []struct {
				Type     string `json:"type"`
				Text     string `json:"text"`
				Data     string `json:"data"`
				MimeType string `json:"mimeType"`
			} `json:"content"`
			IsError bool `json:"isError"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(shotBody), &shotRPC); err != nil {
		t.Fatalf("decode console screenshot: %v\n%s", err, shotBody)
	}
	if shotRPC.Result.IsError || len(shotRPC.Result.Content) != 2 ||
		shotRPC.Result.Content[0].Type != "text" ||
		shotRPC.Result.Content[1].Type != "image" ||
		shotRPC.Result.Content[1].MimeType != "image/png" ||
		shotRPC.Result.Content[1].Data == "" {
		t.Fatalf("unexpected console screenshot result: %+v", shotRPC.Result)
	}
	if txt, isErr = callMCPToolReq(t, env, "tok", "console", map[string]any{
		"action": "read",
		"job_id": jobID,
	}); strings.Contains(txt, "unknown tool") || strings.Contains(txt, "unknown console action") {
		t.Fatalf("console read not reachable isErr=%t txt=%s", isErr, txt)
	}
	if txt, isErr = callMCPToolReq(t, env, "tok", "redfish_cert", map[string]any{
		"action": "cert_inspect",
		"job_id": jobID,
	}); isErr {
		t.Fatalf("redfish_cert inspect failed isErr=%t txt=%s", isErr, txt)
	}
	if txt, isErr = callMCPToolReq(t, env, "tok", "redfish_rotate_password", map[string]any{
		"job_id":   jobID,
		"generate": true,
	}); !isErr || !strings.Contains(txt, "policy_blocked") {
		t.Fatalf("expected policy_blocked for redfish_rotate_password without allow_credential_mutation, isErr=%t txt=%s", isErr, txt)
	}
	if txt, isErr = callMCPToolReq(t, env, "tok", "redfish_power", map[string]any{
		"job_id":     jobID,
		"reset_type": "On",
	}); !isErr || !strings.Contains(txt, "policy_blocked") {
		t.Fatalf("expected policy_blocked for redfish_power without allow_disruptive, isErr=%t txt=%s", isErr, txt)
	}
	if txt, isErr = callMCPToolReq(t, env, "tok", "redfish_boot_override", map[string]any{
		"job_id": jobID,
		"target": "none",
	}); !isErr || !strings.Contains(txt, "policy_blocked") {
		t.Fatalf("expected policy_blocked for redfish_boot_override without allow_disruptive, isErr=%t txt=%s", isErr, txt)
	}
	if txt, isErr = callMCPToolReq(t, env, "tok", "verify", map[string]any{
		"job_id": jobID,
		"kind":   "bmc_hygiene",
	}); isErr || !strings.Contains(txt, `"passed":true`) {
		t.Fatalf("verify bmc_hygiene failed isErr=%t txt=%s", isErr, txt)
	}

	if st, _, body := postMCP(t, env.ts.URL, "tok", "", `{"jsonrpc":"2.0","id":10,"method":"resources/list"}`); st != http.StatusOK || !strings.Contains(body, "shoal://guide") {
		t.Fatalf("resources/list failed st=%d body=%s", st, body)
	}
	if st, _, body := postMCP(t, env.ts.URL, "tok", "", `{"jsonrpc":"2.0","id":11,"method":"resources/templates/list"}`); st != http.StatusOK || !strings.Contains(body, "shoal://vendors/{id}") || !strings.Contains(body, "shoal://devices/{id}/inventory/{kind}") {
		t.Fatalf("resources/templates/list failed st=%d body=%s", st, body)
	}

	for _, tc := range []struct {
		uri  string
		want string
	}{
		{"shoal://guide", "# Shoal Agent Guide"},
		{"shoal://jobs/" + jobID + "/trace", "trace_id"},
		{"shoal://primitives/job.start", "/v1/jobs"},
		{"shoal://vendors/dell-idrac", "dell_export_server_screenshot"},
	} {
		raw, _ := json.Marshal(map[string]any{
			"jsonrpc": "2.0",
			"id":      12,
			"method":  "resources/read",
			"params":  map[string]any{"uri": tc.uri},
		})
		st, _, body := postMCP(t, env.ts.URL, "tok", "", string(raw))
		if st != http.StatusOK || !bytes.Contains([]byte(body), []byte(tc.want)) {
			t.Fatalf("resources/read %s failed st=%d body=%s", tc.uri, st, body)
		}
	}

	if st, _, body := postMCP(t, env.ts.URL, "tok", "", `{"jsonrpc":"2.0","id":13,"method":"resources/read","params":{"uri":"shoal://unknown/x"}}`); st != http.StatusOK || !strings.Contains(body, "-32002") {
		t.Fatalf("unknown resource failed st=%d body=%s", st, body)
	}

	if txt, isErr = callMCPToolReq(t, env, "tok", "job_manage", map[string]any{"action": "cancel", "job_id": jobID, "reason": "done"}); isErr || !strings.Contains(txt, `"canceled"`) {
		t.Fatalf("job_manage cancel failed isErr=%t txt=%s", isErr, txt)
	}
}
