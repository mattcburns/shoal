// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mattcburns/shoal/internal/common/blobstore"
	"github.com/mattcburns/shoal/internal/common/config"
	"github.com/mattcburns/shoal/internal/common/directory"
	"github.com/mattcburns/shoal/internal/common/eventlog"
	"github.com/mattcburns/shoal/internal/common/models"
	"github.com/mattcburns/shoal/internal/common/redfish"
	"github.com/mattcburns/shoal/internal/common/secrets"
	"github.com/mattcburns/shoal/internal/primitives"
	"github.com/mattcburns/shoal/internal/primitives/guidance"
	"github.com/mattcburns/shoal/internal/primitives/script"
)

func callMCPTool(t *testing.T, tsURL, name string, args map[string]any) (mcpCallToolResult, []byte) {
	t.Helper()
	payload, err := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "tools/call",
		"params": map[string]any{
			"name":      name,
			"arguments": args,
		},
	})
	if err != nil {
		t.Fatalf("marshal tools/call: %v", err)
	}
	resp, body := postMCP(t, tsURL, string(payload), nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("tools/call(%s) HTTP %d: %s", name, resp.StatusCode, string(body))
	}
	var out struct {
		Result mcpCallToolResult `json:"result"`
		Error  *jsonrpcError     `json:"error"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatalf("decode tools/call(%s): %v (raw=%s)", name, err, string(body))
	}
	if out.Error != nil {
		t.Fatalf("tools/call(%s) JSON-RPC error: %+v", name, out.Error)
	}
	return out.Result, body
}

func mcpErrorCodeFromResult(res mcpCallToolResult) string {
	sc, _ := res.StructuredContent.(map[string]any)
	c, _ := sc["code"].(string)
	return c
}

func newFakeRedfishBMC(t *testing.T, initPass string) (*httptest.Server, func() string) {
	t.Helper()
	var mu sync.Mutex
	curPass := initPass
	inserted := false
	bootOverride := "Disabled"

	writeJSON := func(w http.ResponseWriter, v any) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(v)
	}
	checkAuth := func(w http.ResponseWriter, r *http.Request) bool {
		u, p, ok := r.BasicAuth()
		mu.Lock()
		want := curPass
		mu.Unlock()
		if !ok || u != "admin" || p != want {
			w.WriteHeader(http.StatusUnauthorized)
			return false
		}
		return true
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/redfish/v1/", func(w http.ResponseWriter, r *http.Request) {
		if !checkAuth(w, r) {
			return
		}
		writeJSON(w, map[string]any{
			"@odata.id":      "/redfish/v1/",
			"RedfishVersion": "1.18.0",
			"Systems":        map[string]any{"@odata.id": "/redfish/v1/Systems"},
			"Managers":       map[string]any{"@odata.id": "/redfish/v1/Managers"},
			"UpdateService":  map[string]any{"@odata.id": "/redfish/v1/UpdateService"},
			"AccountService": map[string]any{"@odata.id": "/redfish/v1/AccountService"},
		})
	})
	mux.HandleFunc("/redfish/v1/Systems", func(w http.ResponseWriter, r *http.Request) {
		if !checkAuth(w, r) {
			return
		}
		writeJSON(w, map[string]any{"Members": []any{map[string]any{"@odata.id": "/redfish/v1/Systems/1"}}})
	})
	mux.HandleFunc("/redfish/v1/Systems/1", func(w http.ResponseWriter, r *http.Request) {
		if !checkAuth(w, r) {
			return
		}
		if r.Method == http.MethodPatch {
			var patch struct {
				Boot struct {
					BootSourceOverrideEnabled string `json:"BootSourceOverrideEnabled"`
				} `json:"Boot"`
			}
			_ = json.NewDecoder(r.Body).Decode(&patch)
			mu.Lock()
			if patch.Boot.BootSourceOverrideEnabled != "" {
				bootOverride = patch.Boot.BootSourceOverrideEnabled
			}
			mu.Unlock()
			w.WriteHeader(http.StatusOK)
			writeJSON(w, map[string]any{"ok": true})
			return
		}
		mu.Lock()
		bo := bootOverride
		mu.Unlock()
		writeJSON(w, map[string]any{
			"@odata.id":    "/redfish/v1/Systems/1",
			"Id":           "1",
			"Manufacturer": "Dell Inc.",
			"Model":        "PowerEdge R760",
			"PowerState":   "On",
			"Boot":         map[string]any{"BootSourceOverrideEnabled": bo},
		})
	})
	mux.HandleFunc("/redfish/v1/Managers", func(w http.ResponseWriter, r *http.Request) {
		if !checkAuth(w, r) {
			return
		}
		writeJSON(w, map[string]any{"Members": []any{map[string]any{"@odata.id": "/redfish/v1/Managers/1"}}})
	})
	mux.HandleFunc("/redfish/v1/Managers/1", func(w http.ResponseWriter, r *http.Request) {
		if !checkAuth(w, r) {
			return
		}
		writeJSON(w, map[string]any{
			"@odata.id":    "/redfish/v1/Managers/1",
			"Id":           "1",
			"VirtualMedia": map[string]any{"@odata.id": "/redfish/v1/Managers/1/VirtualMedia"},
		})
	})
	mux.HandleFunc("/redfish/v1/Managers/1/VirtualMedia", func(w http.ResponseWriter, r *http.Request) {
		if !checkAuth(w, r) {
			return
		}
		writeJSON(w, map[string]any{"Members": []any{map[string]any{"@odata.id": "/redfish/v1/Managers/1/VirtualMedia/CD"}}})
	})
	mux.HandleFunc("/redfish/v1/Managers/1/VirtualMedia/CD", func(w http.ResponseWriter, r *http.Request) {
		if !checkAuth(w, r) {
			return
		}
		mu.Lock()
		ins := inserted
		mu.Unlock()
		writeJSON(w, map[string]any{
			"@odata.id":  "/redfish/v1/Managers/1/VirtualMedia/CD",
			"Id":         "CD",
			"MediaTypes": []string{"CD", "DVD"},
			"Inserted":   ins,
			"Actions": map[string]any{
				"#VirtualMedia.InsertMedia": map[string]any{"target": "/redfish/v1/Managers/1/VirtualMedia/CD/Actions/VirtualMedia.InsertMedia"},
				"#VirtualMedia.EjectMedia":  map[string]any{"target": "/redfish/v1/Managers/1/VirtualMedia/CD/Actions/VirtualMedia.EjectMedia"},
			},
		})
	})
	mux.HandleFunc("/redfish/v1/Managers/1/VirtualMedia/CD/Actions/VirtualMedia.InsertMedia", func(w http.ResponseWriter, r *http.Request) {
		if !checkAuth(w, r) {
			return
		}
		mu.Lock()
		inserted = true
		mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("/redfish/v1/Managers/1/VirtualMedia/CD/Actions/VirtualMedia.EjectMedia", func(w http.ResponseWriter, r *http.Request) {
		if !checkAuth(w, r) {
			return
		}
		mu.Lock()
		inserted = false
		mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("/redfish/v1/UpdateService", func(w http.ResponseWriter, r *http.Request) {
		if !checkAuth(w, r) {
			return
		}
		writeJSON(w, map[string]any{
			"@odata.id":            "/redfish/v1/UpdateService",
			"MultipartHttpPushUri": "/redfish/v1/UpdateService/upload",
		})
	})
	mux.HandleFunc("/redfish/v1/UpdateService/upload", func(w http.ResponseWriter, r *http.Request) {
		if !checkAuth(w, r) {
			return
		}
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Location", "/redfish/v1/TaskService/Tasks/101")
		w.WriteHeader(http.StatusAccepted)
	})
	mux.HandleFunc("/redfish/v1/TaskService/Tasks/101", func(w http.ResponseWriter, r *http.Request) {
		if !checkAuth(w, r) {
			return
		}
		writeJSON(w, map[string]any{
			"@odata.id":       "/redfish/v1/TaskService/Tasks/101",
			"Id":              "101",
			"TaskState":       "Completed",
			"TaskStatus":      "OK",
			"PercentComplete": 100,
		})
	})
	mux.HandleFunc("/redfish/v1/AccountService", func(w http.ResponseWriter, r *http.Request) {
		if !checkAuth(w, r) {
			return
		}
		writeJSON(w, map[string]any{
			"@odata.id": "/redfish/v1/AccountService",
			"Accounts":  map[string]any{"@odata.id": "/redfish/v1/AccountService/Accounts"},
		})
	})
	mux.HandleFunc("/redfish/v1/AccountService/Accounts", func(w http.ResponseWriter, r *http.Request) {
		if !checkAuth(w, r) {
			return
		}
		writeJSON(w, map[string]any{
			"Members": []any{map[string]any{"@odata.id": "/redfish/v1/AccountService/Accounts/2"}},
		})
	})
	mux.HandleFunc("/redfish/v1/AccountService/Accounts/2", func(w http.ResponseWriter, r *http.Request) {
		if !checkAuth(w, r) {
			return
		}
		if r.Method == http.MethodPatch {
			var body struct {
				Password string `json:"Password"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body.Password != "" {
				mu.Lock()
				curPass = body.Password
				mu.Unlock()
			}
			w.WriteHeader(http.StatusOK)
			writeJSON(w, map[string]any{"@odata.id": "/redfish/v1/AccountService/Accounts/2", "UserName": "admin"})
			return
		}
		w.Header().Set("ETag", `"v1"`)
		writeJSON(w, map[string]any{
			"@odata.id": "/redfish/v1/AccountService/Accounts/2",
			"Id":        "2",
			"UserName":  "admin",
		})
	})

	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv, func() string {
		mu.Lock()
		defer mu.Unlock()
		return curPass
	}
}

func newFullMCPTestEnv(t *testing.T, bmcURL, initPass string) (*Server, *primitives.Kernel, *blobstore.Store, *httptest.Server) {
	t.Helper()
	ctx := context.Background()

	dirStore := directory.NewMemory()
	_, err := dirStore.UpsertDevice(ctx, models.DeviceIdentity{
		ID:             "node-1",
		Name:           "rack1-node1",
		Serial:         "SN-1001",
		Vendor:         "Dell",
		Model:          "PowerEdge R760",
		BMCIP:          bmcURL,
		CredentialRef:  "bmc-node-1",
		LifecycleState: models.StateAvailable,
	})
	if err != nil {
		t.Fatalf("UpsertDevice node-1: %v", err)
	}
	_, err = dirStore.UpsertDevice(ctx, models.DeviceIdentity{
		ID:             "node-2",
		Name:           "rack1-node2",
		Serial:         "SN-1002",
		Vendor:         "HPE",
		Model:          "DL380",
		BMCIP:          bmcURL,
		LifecycleState: models.StateActive,
	})
	if err != nil {
		t.Fatalf("UpsertDevice node-2: %v", err)
	}

	secStore := secrets.NewMemory()
	if err := secStore.Put(ctx, "bmc-node-1", secrets.Credential{Username: "admin", Password: initPass}); err != nil {
		t.Fatalf("secrets.Put: %v", err)
	}

	bs, err := blobstore.New(blobstore.Options{Dir: t.TempDir()})
	if err != nil {
		t.Fatalf("blobstore.New: %v", err)
	}
	guidStore, err := guidance.New(t.TempDir())
	if err != nil {
		t.Fatalf("guidance.New: %v", err)
	}
	virtISOs := NewVirtualISORegistry()
	virtISOs.SetBlobStore(bs)

	k, err := primitives.NewKernel(primitives.KernelOptions{
		JobsDir:     t.TempDir(),
		Events:      eventlog.NewMemoryStore(256),
		Blobs:       bs,
		Guidance:    guidStore,
		Secrets:     secStore,
		Directory:   dirStore,
		NewBMC:      redfish.NewBMC,
		VirtualISOs: virtISOs,
		ISOBaseURL:  "http://127.0.0.1:8088/iso",
	})
	if err != nil {
		t.Fatalf("NewKernel: %v", err)
	}

	scStore, err := script.NewStore(t.TempDir())
	if err != nil {
		t.Fatalf("script.NewStore: %v", err)
	}
	scRunner := &script.Runner{Store: scStore, Kernel: k, Secrets: secStore}

	srv := New(config.Config{}, slog.Default()).WithVersion("v1.0.0-test")
	srv.WithDirectory(dirStore)
	srv.WithPrimitives(k)
	srv.WithScripts(scStore, scRunner)
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	return srv, k, bs, ts
}

func TestMCPToolsListExact17AndNoPasswordFields(t *testing.T) {
	bmc, _ := newFakeRedfishBMC(t, "InitialBMCPass!99")
	_, _, _, ts := newFullMCPTestEnv(t, bmc.URL, "InitialBMCPass!99")

	_, body := postMCP(t, ts.URL, `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`, nil)
	var out struct {
		Result struct {
			Tools []mcpTool `json:"tools"`
		} `json:"result"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatalf("decode tools/list: %v", err)
	}

	wantTools := []string{
		"device_list",
		"device_enroll",
		"device_set_state",
		"script_list",
		"script_run",
		"job_start",
		"job_status",
		"job_complete",
		"job_cancel",
		"events_wait",
		"redfish_map",
		"redfish_request",
		"blob_stage",
		"media_manage",
		"guest_boot_live",
		"guest_rpc",
		"verify",
		"console_screenshot",
		"console_read",
		"console_send",
		"guidance_save",
		"device_telemetry",
	}
	if len(out.Result.Tools) != len(wantTools) {
		t.Fatalf("tools/list count = %d, want %d", len(out.Result.Tools), len(wantTools))
	}
	for i, want := range wantTools {
		if out.Result.Tools[i].Name != want {
			t.Fatalf("tool[%d] = %q, want %q", i, out.Result.Tools[i].Name, want)
		}
	}

	// job_start must reject bmc_password / bmc_username as unknown arguments.
	res, raw := callMCPTool(t, ts.URL, "job_start", map[string]any{
		"device_id":    "node-1",
		"intent":       "try-pass",
		"bmc_password": "leaked-password",
	})
	if !res.IsError || mcpErrorCodeFromResult(res) != "invalid_argument" {
		t.Fatalf("expected invalid_argument when bmc_password supplied, got %+v", res)
	}
	if strings.Contains(string(raw), "leaked-password") {
		t.Fatalf("password echoed back in error: %s", string(raw))
	}
}

func TestMCPToolsFleetScriptsJobsEventsAndE2E(t *testing.T) {
	const initPass = "InitialBMCPass!99"
	bmc, _ := newFakeRedfishBMC(t, initPass)
	_, _, _, ts := newFullMCPTestEnv(t, bmc.URL, initPass)

	// 6.1: device_list (filtered) and device_set_state.
	res, raw := callMCPTool(t, ts.URL, "device_list", map[string]any{"vendor": "Dell"})
	if res.IsError {
		t.Fatalf("device_list error: %+v", res)
	}
	if strings.Contains(string(raw), initPass) {
		t.Fatalf("password leaked in device_list")
	}
	sc := res.StructuredContent.(map[string]any)
	devs := sc["devices"].([]any)
	if len(devs) != 1 || devs[0].(map[string]any)["id"] != "node-1" {
		t.Fatalf("device_list filtered = %+v", devs)
	}

	res, _ = callMCPTool(t, ts.URL, "device_set_state", map[string]any{"device_id": "node-2"})
	if !res.IsError || mcpErrorCodeFromResult(res) != "invalid_argument" {
		t.Fatalf("device_set_state empty should fail invalid_argument, got %+v", res)
	}
	res, _ = callMCPTool(t, ts.URL, "device_set_state", map[string]any{
		"device_id":          "node-2",
		"maintenance_mode":   true,
		"maintenance_reason": "firmware window",
	})
	if res.IsError {
		t.Fatalf("device_set_state error: %+v", res)
	}
	if res.StructuredContent.(map[string]any)["maintenance_mode"] != true {
		t.Fatalf("maintenance_mode not updated: %+v", res.StructuredContent)
	}

	// 6.2: script_list and script_run (inspect-hardware).
	res, _ = callMCPTool(t, ts.URL, "script_list", map[string]any{})
	if res.IsError || !strings.Contains(res.Content[0].Text, "inspect-hardware") {
		t.Fatalf("script_list missing inspect-hardware: %+v", res)
	}
	res, raw = callMCPTool(t, ts.URL, "script_run", map[string]any{
		"script_id": "inspect-hardware",
		"device_id": "node-1",
	})
	if res.IsError {
		t.Fatalf("script_run inspect-hardware failed: %+v", res)
	}
	if strings.Contains(string(raw), initPass) {
		t.Fatalf("password leaked in script_run")
	}

	// 6.3 + 6.4 + 6.8 + 6.9 E2E interactive flow:
	// job_start -> job_status -> events_wait -> redfish_map -> verify bmc_hygiene -> job_complete
	startRes, raw := callMCPTool(t, ts.URL, "job_start", map[string]any{
		"device_id": "node-1",
		"intent":    "inspect and verify",
	})
	if startRes.IsError || strings.Contains(string(raw), initPass) {
		t.Fatalf("job_start failed or leaked pass: %+v", startRes)
	}
	jobID := startRes.StructuredContent.(map[string]any)["job"].(map[string]any)["job_id"].(string)

	// job_status
	stRes, _ := callMCPTool(t, ts.URL, "job_status", map[string]any{"job_id": jobID})
	if stRes.IsError || stRes.StructuredContent.(map[string]any)["job_id"] != jobID {
		t.Fatalf("job_status = %+v", stRes)
	}

	// events_wait with timeout_s=0 (Since) and invalid timeout_s=61.
	evRes, _ := callMCPTool(t, ts.URL, "events_wait", map[string]any{"after_seq": 0, "job_id": jobID, "timeout_s": 0})
	if evRes.IsError {
		t.Fatalf("events_wait(0) failed: %+v", evRes)
	}
	evBad, _ := callMCPTool(t, ts.URL, "events_wait", map[string]any{"after_seq": 0, "timeout_s": 61})
	if !evBad.IsError || mcpErrorCodeFromResult(evBad) != "invalid_argument" {
		t.Fatalf("events_wait(61) expected invalid_argument, got %+v", evBad)
	}

	// job_complete before hygiene -> policy_blocked.
	compBlocked, _ := callMCPTool(t, ts.URL, "job_complete", map[string]any{"job_id": jobID})
	if !compBlocked.IsError || mcpErrorCodeFromResult(compBlocked) != "policy_blocked" {
		t.Fatalf("job_complete before hygiene expected policy_blocked, got %+v", compBlocked)
	}

	// redfish_map + verify bmc_hygiene + verify redfish -> job_complete succeeds!
	mapRes, _ := callMCPTool(t, ts.URL, "redfish_map", map[string]any{"job_id": jobID})
	if mapRes.IsError {
		t.Fatalf("redfish_map failed: %+v", mapRes)
	}
	hygRes, _ := callMCPTool(t, ts.URL, "verify", map[string]any{"job_id": jobID, "action": "bmc_hygiene"})
	if hygRes.IsError {
		t.Fatalf("verify bmc_hygiene failed: %+v", hygRes)
	}
	vrfRes, _ := callMCPTool(t, ts.URL, "verify", map[string]any{
		"job_id": jobID,
		"action": "redfish",
		"path":   "/redfish/v1/Systems/1",
		"expect": map[string]any{"PowerState": "On"},
	})
	if vrfRes.IsError {
		t.Fatalf("verify redfish failed: %+v", vrfRes)
	}
	compOK, _ := callMCPTool(t, ts.URL, "job_complete", map[string]any{"job_id": jobID, "summary": "all good"})
	if compOK.IsError || compOK.StructuredContent.(map[string]any)["state"] != "completed" {
		t.Fatalf("job_complete = %+v", compOK)
	}
}

func TestMCPToolsRedfishAll4ActionsBlobMediaGuestAndVerifyValidation(t *testing.T) {
	const initPass = "InitialBMCPass!99"
	bmc, getPass := newFakeRedfishBMC(t, initPass)
	_, _, bs, ts := newFullMCPTestEnv(t, bmc.URL, initPass)

	// Put a firmware blob in CAS.
	meta, err := bs.Put(context.Background(), blobstore.PutRequest{
		Filename: "fw.bin",
		Data:     []byte("fake-firmware-payload"),
	})
	if err != nil {
		t.Fatalf("blobstore.Put: %v", err)
	}

	// Start a disruptive + credential-mutation job.
	startRes, _ := callMCPTool(t, ts.URL, "job_start", map[string]any{
		"device_id":                 "node-1",
		"intent":                    "flash and rotate",
		"allow_disruptive":          true,
		"allow_credential_mutation": true,
	})
	if startRes.IsError {
		t.Fatalf("job_start: %+v", startRes)
	}
	jobID := startRes.StructuredContent.(map[string]any)["job"].(map[string]any)["job_id"].(string)

	// 6.5: redfish_request — request, push_firmware, wait_task, rotate_password, plus mismatched field rejection.
	res, _ := callMCPTool(t, ts.URL, "redfish_request", map[string]any{
		"job_id": jobID,
		"action": "request",
		"method": "GET",
		"path":   "/redfish/v1/Systems/1",
	})
	if res.IsError {
		t.Fatalf("redfish_request(request): %+v", res)
	}

	// Mismatched per-action field (task_uri on action=request) -> invalid_argument.
	res, _ = callMCPTool(t, ts.URL, "redfish_request", map[string]any{
		"job_id":   jobID,
		"action":   "request",
		"method":   "GET",
		"path":     "/redfish/v1/Systems/1",
		"task_uri": "/redfish/v1/TaskService/Tasks/101",
	})
	if !res.IsError || mcpErrorCodeFromResult(res) != "invalid_argument" {
		t.Fatalf("expected invalid_argument for mismatched field, got %+v", res)
	}

	// push_firmware -> wait_task.
	pushRes, _ := callMCPTool(t, ts.URL, "redfish_request", map[string]any{
		"job_id":  jobID,
		"action":  "push_firmware",
		"blob_id": meta.ID,
		"targets": []string{"/redfish/v1/Managers/1"},
	})
	if pushRes.IsError {
		t.Fatalf("redfish_request(push_firmware): %+v", pushRes)
	}
	taskURI := pushRes.StructuredContent.(map[string]any)["task_uri"].(string)
	if taskURI != "/redfish/v1/TaskService/Tasks/101" {
		t.Fatalf("task_uri = %q", taskURI)
	}
	waitRes, _ := callMCPTool(t, ts.URL, "redfish_request", map[string]any{
		"job_id":    jobID,
		"action":    "wait_task",
		"task_uri":  taskURI,
		"timeout_s": 5,
	})
	if waitRes.IsError {
		t.Fatalf("redfish_request(wait_task): %+v", waitRes)
	}

	// rotate_password: BMC password changes and new password NEVER appears in MCP response!
	rotRes, raw := callMCPTool(t, ts.URL, "redfish_request", map[string]any{
		"job_id":   jobID,
		"action":   "rotate_password",
		"generate": true,
		"length":   20,
	})
	if rotRes.IsError {
		t.Fatalf("redfish_request(rotate_password): %+v", rotRes)
	}
	newPass := getPass()
	if newPass == initPass || newPass == "" {
		t.Fatalf("BMC password did not rotate")
	}
	if strings.Contains(string(raw), newPass) || strings.Contains(string(raw), initPass) {
		t.Fatalf("password leaked in rotate_password MCP response: %s", string(raw))
	}

	// 6.6: blob_stage (expose + mismatched field) and media_manage (compose_iso + insert + eject).
	expRes, _ := callMCPTool(t, ts.URL, "blob_stage", map[string]any{
		"action":  "expose",
		"job_id":  jobID,
		"blob_id": meta.ID,
	})
	if expRes.IsError {
		t.Fatalf("blob_stage(expose): %+v", expRes)
	}
	badBlob, _ := callMCPTool(t, ts.URL, "blob_stage", map[string]any{
		"action":    "expose",
		"job_id":    jobID,
		"blob_id":   meta.ID,
		"image_ref": "ghcr.io/example/tool:latest",
	})
	if !badBlob.IsError || mcpErrorCodeFromResult(badBlob) != "invalid_argument" {
		t.Fatalf("expected invalid_argument for mismatched blob_stage field, got %+v", badBlob)
	}

	compRes, _ := callMCPTool(t, ts.URL, "media_manage", map[string]any{
		"action":       "compose_iso",
		"job_id":       jobID,
		"base":         "empty",
		"volume_label": "CIDATA",
		"overlays": []map[string]any{
			{"iso_path": "meta-data", "inline_text": "instance-id: node-1\n"},
		},
	})
	if compRes.IsError {
		t.Fatalf("media_manage(compose_iso): %+v", compRes)
	}
	insRes, _ := callMCPTool(t, ts.URL, "media_manage", map[string]any{
		"action":    "insert",
		"job_id":    jobID,
		"image_url": "http://127.0.0.1:8088/iso/test.iso",
		"boot_once": true,
	})
	if insRes.IsError {
		t.Fatalf("media_manage(insert): %+v", insRes)
	}
	ejRes, _ := callMCPTool(t, ts.URL, "media_manage", map[string]any{
		"action": "eject",
		"job_id": jobID,
	})
	if ejRes.IsError {
		t.Fatalf("media_manage(eject): %+v", ejRes)
	}

	// 6.7: guest_boot_live bad timeout + guest_rpc enum & per-action validation.
	gblBad, _ := callMCPTool(t, ts.URL, "guest_boot_live", map[string]any{
		"job_id":  jobID,
		"timeout": "not-a-duration",
	})
	if !gblBad.IsError || mcpErrorCodeFromResult(gblBad) != "invalid_argument" {
		t.Fatalf("guest_boot_live bad timeout expected invalid_argument, got %+v", gblBad)
	}
	for _, badAction := range []string{"ping", "inband_check"} {
		grBad, _ := callMCPTool(t, ts.URL, "guest_rpc", map[string]any{
			"job_id": jobID,
			"action": badAction,
		})
		if !grBad.IsError || mcpErrorCodeFromResult(grBad) != "invalid_argument" {
			t.Fatalf("guest_rpc(%s) expected invalid_argument, got %+v", badAction, grBad)
		}
	}
	grMismatch, _ := callMCPTool(t, ts.URL, "guest_rpc", map[string]any{
		"job_id":  jobID,
		"action":  "exec",
		"command": "uname",
		"source":  "http://example.com/img.raw",
	})
	if !grMismatch.IsError || mcpErrorCodeFromResult(grMismatch) != "invalid_argument" {
		t.Fatalf("guest_rpc mismatched field expected invalid_argument, got %+v", grMismatch)
	}

	// 6.8: verify mismatched field rejected.
	vBad, _ := callMCPTool(t, ts.URL, "verify", map[string]any{
		"job_id": jobID,
		"action": "bmc_hygiene",
		"path":   "/redfish/v1/Systems/1",
	})
	if !vBad.IsError || mcpErrorCodeFromResult(vBad) != "invalid_argument" {
		t.Fatalf("verify mismatched field expected invalid_argument, got %+v", vBad)
	}

	// Cancel job cleanly.
	cancelRes, _ := callMCPTool(t, ts.URL, "job_cancel", map[string]any{
		"job_id": jobID,
		"reason": "test complete",
	})
	if cancelRes.IsError || cancelRes.StructuredContent.(map[string]any)["state"] != "canceled" {
		t.Fatalf("job_cancel = %+v", cancelRes)
	}
	_ = time.Second
}

func TestMCPConsoleScreenshotAndBlobDownload(t *testing.T) {
	tinyPNG := []byte{
		0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a,
		0x00, 0x00, 0x00, 0x0d, 0x49, 0x48, 0x44, 0x52,
		0x00, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x01,
		0x08, 0x02, 0x00, 0x00, 0x00, 0x90, 0x77, 0x53,
		0xde, 0x00, 0x00, 0x00, 0x0c, 0x49, 0x44, 0x41,
		0x54, 0x08, 0xd7, 0x63, 0xf8, 0xcf, 0xc0, 0x00,
		0x00, 0x03, 0x01, 0x01, 0x00, 0x18, 0xdd, 0x8d,
		0xb0, 0x00, 0x00, 0x00, 0x00, 0x49, 0x45, 0x4e,
		0x44, 0xae, 0x42, 0x60, 0x82,
	}

	fakeBMC := redfish.NewFake()
	fakeBMC.Screenshot = &redfish.Screenshot{
		Vendor:    redfish.VendorDell,
		MediaType: "image/png",
		Image:     tinyPNG,
	}

	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	dir := directory.NewMemory()
	_, _ = dir.UpsertDevice(context.Background(), models.DeviceIdentity{
		ID:             "shot-node",
		Name:           "shot-node",
		Serial:         "SN-SHOT",
		BMCIP:          "10.0.0.55",
		LifecycleState: models.StateManageable,
	})
	bs, err := blobstore.New(blobstore.Options{Dir: t.TempDir()})
	if err != nil {
		t.Fatalf("blobstore.New: %v", err)
	}
	kern, err := primitives.NewKernel(primitives.KernelOptions{
		Log:       log,
		JobsDir:   t.TempDir(),
		Events:    eventlog.NewMemoryStore(64),
		Blobs:     bs,
		Directory: dir,
		NewBMC:    func(redfish.Config) (redfish.BMC, error) { return fakeBMC, nil },
	})
	if err != nil {
		t.Fatalf("NewKernel: %v", err)
	}

	srv := New(config.Config{}, log)
	srv.WithDirectory(dir).WithPrimitives(kern)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	// Start a job via MCP.
	startRes, _ := callMCPTool(t, ts.URL, "job_start", map[string]any{
		"device_id":    "shot-node",
		"bmc_endpoint": "https://10.0.0.55",
		"intent":       "inspect screen",
	})
	if startRes.IsError {
		t.Fatalf("job_start: %+v", startRes)
	}
	jobID := startRes.StructuredContent.(map[string]any)["job"].(map[string]any)["job_id"].(string)

	// Call MCP console_screenshot and verify text + image blocks.
	shotRes, _ := callMCPTool(t, ts.URL, "console_screenshot", map[string]any{
		"job_id": jobID,
		"kind":   "current",
	})
	if shotRes.IsError {
		t.Fatalf("console_screenshot error: %+v", shotRes)
	}
	if len(shotRes.Content) != 2 {
		t.Fatalf("expected 2 content blocks (text + image), got %d: %+v", len(shotRes.Content), shotRes.Content)
	}
	if shotRes.Content[0].Type != "text" {
		t.Fatalf("content[0].type = %q, want text", shotRes.Content[0].Type)
	}
	if shotRes.Content[1].Type != "image" || shotRes.Content[1].MimeType != "image/png" {
		t.Fatalf("content[1] = %+v, want image/png", shotRes.Content[1])
	}
	decoded, err := base64.StdEncoding.DecodeString(shotRes.Content[1].Data)
	if err != nil {
		t.Fatalf("decode image base64: %v", err)
	}
	if !bytes.Equal(decoded, tinyPNG) {
		t.Fatalf("decoded PNG mismatch: got %d bytes, want %d", len(decoded), len(tinyPNG))
	}

	blobID := shotRes.StructuredContent.(map[string]any)["blob"].(map[string]any)["blob_id"].(string)

	// Download the same screenshot blob over REST GET /v1/agent/blobs/{id}.
	resp, err := http.Get(ts.URL + "/v1/agent/blobs/" + blobID)
	if err != nil {
		t.Fatalf("GET blob: %v", err)
	}
	gotBytes, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET blob status = %d, want 200 (body=%s)", resp.StatusCode, string(gotBytes))
	}
	if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "image/png") {
		t.Fatalf("Content-Type = %q, want image/png", ct)
	}
	if !bytes.Equal(gotBytes, tinyPNG) {
		t.Fatalf("REST blob bytes mismatch: got %d bytes, want %d", len(gotBytes), len(tinyPNG))
	}

	// Secret RAM blobs must be rejected with 403 Forbidden.
	secretMeta, err := bs.Put(context.Background(), blobstore.PutRequest{
		JobID:    jobID,
		Filename: "secret.txt",
		Data:     []byte("top-secret-value"),
		Secret:   true,
	})
	if err != nil {
		t.Fatalf("Put secret blob: %v", err)
	}
	sResp, err := http.Get(ts.URL + "/v1/agent/blobs/" + secretMeta.ID)
	if err != nil {
		t.Fatalf("GET secret blob: %v", err)
	}
	sBody, _ := io.ReadAll(sResp.Body)
	_ = sResp.Body.Close()
	if sResp.StatusCode != http.StatusForbidden {
		t.Fatalf("GET secret blob status = %d, want 403 (body=%s)", sResp.StatusCode, string(sBody))
	}
	if strings.Contains(string(sBody), "top-secret-value") {
		t.Fatalf("secret leaked in response body")
	}

	// Unknown blob returns 404.
	nfResp, err := http.Get(ts.URL + "/v1/agent/blobs/sha256:0000000000000000000000000000000000000000000000000000000000000000")
	if err != nil {
		t.Fatalf("GET unknown blob: %v", err)
	}
	_ = nfResp.Body.Close()
	if nfResp.StatusCode != http.StatusNotFound {
		t.Fatalf("GET unknown blob status = %d, want 404", nfResp.StatusCode)
	}
}
