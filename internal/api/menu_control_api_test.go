// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/mattcburns/shoal/internal/common/auth"
	"github.com/mattcburns/shoal/internal/common/blobstore"
	"github.com/mattcburns/shoal/internal/common/config"
	"github.com/mattcburns/shoal/internal/common/directory"
	"github.com/mattcburns/shoal/internal/common/eventlog"
	"github.com/mattcburns/shoal/internal/common/models"
	"github.com/mattcburns/shoal/internal/common/redfish"
	"github.com/mattcburns/shoal/internal/common/sqlite"
	"github.com/mattcburns/shoal/internal/observe/sol"
	"github.com/mattcburns/shoal/internal/primitives"
)

type apiMenuSOL struct {
	mu       sync.Mutex
	title    string
	item     string
	echo     bool
	ch       chan string
	observer func([]byte)
	filter   func([]byte) []byte
	closed   bool
}

func (s *apiMenuSOL) SetRawObserver(fn func([]byte)) {
	s.mu.Lock()
	s.observer = fn
	s.mu.Unlock()
}

func (s *apiMenuSOL) SetByteFilter(fn func([]byte) []byte) {
	s.mu.Lock()
	s.filter = fn
	s.mu.Unlock()
}

func (s *apiMenuSOL) emit(raw string) {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	f := s.filter
	obs := s.observer
	ch := s.ch
	s.mu.Unlock()

	data := []byte(raw)
	if f != nil {
		data = f(data)
	}
	if len(data) == 0 {
		return
	}
	if obs != nil {
		obs(data)
	}
	if ch != nil {
		select {
		case ch <- string(data):
		default:
		}
	}
}

func (s *apiMenuSOL) Open(context.Context, string) (<-chan string, error) {
	s.mu.Lock()
	s.ch = make(chan string, 32)
	ch := s.ch
	title := s.title
	item := s.item
	s.mu.Unlock()
	s.emit(fmt.Sprintf("\x1b[2J\x1b[1;1H%s\x1b[4;4H\x1b[7m%s\x1b[0m\r\n", title, item))
	return ch, nil
}

func (s *apiMenuSOL) Write(p []byte) (int, error) {
	s.mu.Lock()
	echo := s.echo
	if string(p) == "\x1b[B" {
		s.item = "Boot Settings"
	} else if string(p) == "\x1b[A" {
		s.item = "System BIOS"
	}
	title := s.title
	item := s.item
	s.mu.Unlock()

	if echo {
		s.emit(string(p))
	} else {
		s.emit(fmt.Sprintf("\x1b[2J\x1b[1;1H%s\x1b[4;4H\x1b[7m%s\x1b[0m\r\n", title, item))
	}
	return len(p), nil
}

func (s *apiMenuSOL) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.closed {
		s.closed = true
		if s.ch != nil {
			close(s.ch)
		}
	}
	return nil
}

type menuAPIFixture struct {
	srv        *Server
	ts         *httptest.Server
	kern       *primitives.Kernel
	solMock    *apiMenuSOL
	roToken    string
	adminToken string
	devID      string
}

func newMenuAPIServer(t *testing.T) menuAPIFixture {
	t.Helper()
	ctx := t.Context()
	db, err := sqlite.Open(ctx, sqlite.Options{Path: ":memory:", Memory: true, Kind: sqlite.KindShoal})
	if err != nil {
		t.Fatal(err)
	}
	dirStore, err := directory.NewSQLiteStore(db)
	if err != nil {
		t.Fatal(err)
	}
	authStore, err := auth.NewSQLiteStore(db)
	if err != nil {
		t.Fatal(err)
	}
	traceStore, err := primitives.NewSQLiteConsoleTraceStore(db)
	if err != nil {
		t.Fatal(err)
	}
	adminToken := "admin-tok"
	roRes, err := authStore.CreateKey(ctx, auth.CreateKeyInput{
		Name:   "ro-key",
		Roles:  []string{auth.RoleReadonly},
		Scopes: []auth.Scope{auth.WildcardScope()},
	})
	if err != nil {
		t.Fatal(err)
	}
	roToken := roRes.Token
	authenticator := auth.NewAuthenticator(auth.Config{
		Store:          authStore,
		StaticAPIToken: adminToken,
		AuthRequired:   true,
	})

	bmcMux := http.NewServeMux()
	bmcMux.HandleFunc("/redfish/v1/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/redfish/v1/", "/redfish/v1":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"Id":             "Root",
				"RedfishVersion": "1.15.0",
				"Systems":        map[string]any{"@odata.id": "/redfish/v1/Systems"},
				"Managers":       map[string]any{"@odata.id": "/redfish/v1/Managers"},
			})
		case "/redfish/v1/Systems":
			_ = json.NewEncoder(w).Encode(map[string]any{"Members": []map[string]any{{"@odata.id": "/redfish/v1/Systems/1"}}})
		case "/redfish/v1/Systems/1":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"@odata.id":    "/redfish/v1/Systems/1",
				"Id":           "1",
				"Name":         "Sys1",
				"Manufacturer": "Dell Inc.",
				"PowerState":   "On",
				"Boot":         map[string]any{"BootSourceOverrideTarget@Redfish.AllowableValues": []string{"Cd", "BiosSetup"}},
				"Bios":         map[string]any{"@odata.id": "/redfish/v1/Systems/1/Bios"},
				"Storage":      map[string]any{"@odata.id": "/redfish/v1/Systems/1/Storage"},
			})
		case "/redfish/v1/Systems/1/Bios":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"Id":                "Bios",
				"Attributes":        map[string]any{"SriovGlobalEnable": "Disabled"},
				"@Redfish.Settings": map[string]any{"SettingsObject": map[string]any{"@odata.id": "/redfish/v1/Systems/1/Bios/Settings"}},
			})
		case "/redfish/v1/Systems/1/Bios/Settings":
			w.Header().Set("Allow", "GET, PATCH")
			_ = json.NewEncoder(w).Encode(map[string]any{"Id": "Settings", "Attributes": map[string]any{"SriovGlobalEnable": "Disabled"}})
		case "/redfish/v1/Systems/1/Storage":
			_ = json.NewEncoder(w).Encode(map[string]any{"Members": []map[string]any{{"@odata.id": "/redfish/v1/Systems/1/Storage/RAID.1"}}})
		case "/redfish/v1/Systems/1/Storage/RAID.1":
			_ = json.NewEncoder(w).Encode(map[string]any{"Id": "RAID.1", "Name": "PERC", "Volumes": map[string]any{"@odata.id": "/redfish/v1/Systems/1/Storage/RAID.1/Volumes"}})
		case "/redfish/v1/Systems/1/Storage/RAID.1/Volumes":
			w.Header().Set("Allow", "GET")
			_ = json.NewEncoder(w).Encode(map[string]any{"Members": []any{}, "Actions": map[string]any{}})
		case "/redfish/v1/Managers":
			_ = json.NewEncoder(w).Encode(map[string]any{"Members": []map[string]any{{"@odata.id": "/redfish/v1/Managers/BMC.1"}}})
		case "/redfish/v1/Managers/BMC.1":
			_ = json.NewEncoder(w).Encode(map[string]any{"@odata.id": "/redfish/v1/Managers/BMC.1", "Id": "BMC.1", "Name": "iDRAC", "Model": "iDRAC"})
		case "/redfish/v1/Managers/BMC.1/Actions/Oem/EID_674_Manager.ExportServerScreenShot":
			_ = json.NewEncoder(w).Encode(map[string]any{"ServerScreenShot": "iVBORw0KGgo="})
		default:
			http.NotFound(w, r)
		}
	})
	bmcTS := httptest.NewServer(bmcMux)
	t.Cleanup(bmcTS.Close)

	upID, err := dirStore.UpsertDevice(ctx, models.DeviceIdentity{
		ID:     "menu-srv-1",
		Name:   "menu-srv-1",
		Serial: "SN-MENU-1",
		BMCIP:  bmcTS.URL,
	})
	if err != nil {
		t.Fatal(err)
	}
	devID := upID

	blobs, err := blobstore.New(blobstore.Options{Dir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	solMock := &apiMenuSOL{title: "BIOS Setup", item: "System BIOS"}
	kern, err := primitives.NewKernel(primitives.KernelOptions{
		JobsDir:           t.TempDir(),
		Directory:         dirStore,
		Events:            eventlog.NewMemoryStore(256),
		Blobs:             blobs,
		ConsoleTraceStore: traceStore,
		NewBMC: func(cfg redfish.Config) (redfish.BMC, error) {
			cfg.BaseURL = bmcTS.URL
			return redfish.NewBMC(cfg)
		},
		NewSOLTransport: func(models.WatchSession) sol.Transport { return solMock },
	})
	if err != nil {
		t.Fatal(err)
	}
	srv := New(config.Config{APIToken: adminToken, AuthRequired: true}, nil).
		WithDirectory(dirStore).
		WithAuth(authStore, authenticator).
		WithPrimitives(kern)
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(func() {
		ts.Close()
		_ = db.Close()
	})
	return menuAPIFixture{
		srv:        srv,
		ts:         ts,
		kern:       kern,
		solMock:    solMock,
		roToken:    roToken,
		adminToken: adminToken,
		devID:      devID,
	}
}

func TestMenuControlHTTPAndMCPAndResourceParity(t *testing.T) {
	fx := newMenuAPIServer(t)
	ts := fx.ts
	kern := fx.kern
	solMock := fx.solMock
	roTok := fx.roToken
	adminTok := fx.adminToken
	devID := fx.devID
	ctx := t.Context()

	doReq := func(tok, method, path, body string) (int, []byte, string) {
		t.Helper()
		var rdr io.Reader
		if body != "" {
			rdr = strings.NewReader(body)
		}
		req, err := http.NewRequestWithContext(ctx, method, ts.URL+path, rdr)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+tok)
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, b, resp.Header.Get("Content-Type")
	}

	st, body, _ := doReq(adminTok, http.MethodPost, "/v1/jobs", fmt.Sprintf(`{"device_id":%q,"intent":"menu-api-test","allow_disruptive":true}`, devID))
	if st != http.StatusCreated {
		t.Fatalf("start job st=%d body=%s", st, body)
	}
	var startRes primitives.StartJobResult
	if err := json.Unmarshal(body, &startRes); err != nil {
		t.Fatal(err)
	}
	jobID := startRes.Job.ID
	defer func() { _, _ = kern.CancelJob(context.Background(), jobID, "done") }()

	st, capBody, _ := doReq(roTok, http.MethodGet, "/v1/jobs/"+jobID+"/redfish/capabilities?bios_attributes=SriovGlobalEnable,Missing", "")
	if st != http.StatusOK {
		t.Fatalf("capabilities st=%d body=%s", st, capBody)
	}
	var caps primitives.RedfishCapabilitiesResult
	if err := json.Unmarshal(capBody, &caps); err != nil {
		t.Fatal(err)
	}
	if !caps.BIOS.Writable || !caps.Boot.BIOSSetupSupported || caps.Console.VendorProfileID != "dell-idrac" {
		t.Fatalf("unexpected capabilities: %+v", caps)
	}

	st, scrBody, _ := doReq(roTok, http.MethodGet, "/v1/jobs/"+jobID+"/console/screen?cols=80&rows=25", "")
	if st != http.StatusOK {
		t.Fatalf("console screen st=%d body=%s", st, scrBody)
	}
	var scr primitives.ConsoleScreenResult
	if err := json.Unmarshal(scrBody, &scr); err != nil {
		t.Fatal(err)
	}
	if !scr.NonEmpty || scr.ScreenHash == "" || len(scr.Highlighted) == 0 {
		t.Fatalf("unexpected screen: %+v", scr)
	}

	st, mismatchBody, _ := doReq(adminTok, http.MethodPost, "/v1/jobs/"+jobID+"/console/send", `{"keys":["DOWN"],"delay_ms":0,"expect_screen_hash":"wrong"}`)
	if st != http.StatusConflict || !strings.Contains(string(mismatchBody), `"screen_changed"`) {
		t.Fatalf("expected 409 screen_changed, got st=%d body=%s", st, mismatchBody)
	}

	st, sendBody, _ := doReq(adminTok, http.MethodPost, "/v1/jobs/"+jobID+"/console/send", fmt.Sprintf(`{"keys":["DOWN"],"delay_ms":0,"expect_screen_hash":%q,"wait_settle_ms":150}`, scr.ScreenHash))
	if st != http.StatusOK {
		t.Fatalf("console send st=%d body=%s", st, sendBody)
	}
	var sendRes primitives.ConsoleSendResult
	if err := json.Unmarshal(sendBody, &sendRes); err != nil {
		t.Fatal(err)
	}
	if !sendRes.Changed || sendRes.Screen == nil {
		t.Fatalf("expected changed screen, got %+v", sendRes)
	}

	st, destBody, _ := doReq(adminTok, http.MethodPost, "/v1/jobs/"+jobID+"/console/send", `{"keys":["ENTER"],"destructive":true}`)
	if st != http.StatusForbidden {
		t.Fatalf("expected 403 for destructive send without allow_destructive, got st=%d body=%s", st, destBody)
	}

	solMock.mu.Lock()
	solMock.echo = true
	solMock.mu.Unlock()
	secretText := "ApiSecretPass999"
	st, blobBody, _ := doReq(adminTok, http.MethodPost, "/v1/blobs/put", fmt.Sprintf(`{"job_id":%q,"filename":"p.txt","content_text":%q,"secret":true}`, jobID, secretText))
	if st != http.StatusCreated {
		t.Fatalf("blob put st=%d body=%s", st, blobBody)
	}
	var blobResp struct {
		Blob struct {
			ID string `json:"blob_id"`
		} `json:"blob"`
	}
	if err := json.Unmarshal(blobBody, &blobResp); err != nil {
		t.Fatal(err)
	}
	st, secSendBody, _ := doReq(adminTok, http.MethodPost, "/v1/jobs/"+jobID+"/console/send", fmt.Sprintf(`{"secret_blob_id":%q,"append_enter":true,"wait_settle_ms":100}`, blobResp.Blob.ID))
	if st != http.StatusOK {
		t.Fatalf("secret send st=%d body=%s", st, secSendBody)
	}

	st, shotBody, _ := doReq(adminTok, http.MethodPost, "/v1/jobs/"+jobID+"/console/screenshot", `{"ephemeral":true}`)
	if st != http.StatusOK {
		t.Fatalf("ephemeral screenshot st=%d body=%s", st, shotBody)
	}
	var shotRes primitives.ConsoleScreenshotResult
	if err := json.Unmarshal(shotBody, &shotRes); err != nil {
		t.Fatal(err)
	}
	if shotRes.ImageBase64 == "" || shotRes.Blob.ID != "" {
		t.Fatalf("expected inline-only ephemeral screenshot, got %+v", shotRes)
	}

	st, mdBody, ct := doReq(roTok, http.MethodGet, "/v1/jobs/"+jobID+"/console/trace?format=markdown", "")
	if st != http.StatusOK || !strings.Contains(ct, "text/markdown") || !strings.Contains(string(mdBody), "# Console Menu Trace") {
		t.Fatalf("trace markdown failed st=%d ct=%q body=%s", st, ct, mdBody)
	}
	if strings.Contains(string(mdBody), secretText) {
		t.Fatalf("secret leaked in trace markdown: %s", mdBody)
	}

	st, trBody, _ := doReq(roTok, http.MethodGet, "/v1/jobs/"+jobID+"/console/trace?format=json&include_screens=true&after_step=1&limit=2", "")
	if st != http.StatusOK {
		t.Fatalf("trace json failed st=%d body=%s", st, trBody)
	}
	if strings.Contains(string(trBody), secretText) {
		t.Fatalf("secret leaked in trace json: %s", trBody)
	}
	var replayDoc primitives.ConsoleTraceDocument
	if err := json.Unmarshal(trBody, &replayDoc); err != nil {
		t.Fatal(err)
	}
	if len(replayDoc.Steps) == 0 || len(replayDoc.Steps) > 2 {
		t.Fatalf("unexpected filtered replay steps: %+v", replayDoc.Steps)
	}

	mcpCall := func(tok, method string, params any) (int, []byte) {
		t.Helper()
		raw, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": method, "params": params})
		st, b, _ := doReq(tok, http.MethodPost, "/mcp", string(raw))
		return st, b
	}

	_, listBody := mcpCall(adminTok, "tools/list", map[string]any{})
	var listResp struct {
		Result struct {
			Tools []mcpToolSpec `json:"tools"`
		} `json:"result"`
	}
	if err := json.Unmarshal(listBody, &listResp); err != nil {
		t.Fatal(err)
	}
	if len(listResp.Result.Tools) != 23 {
		t.Fatalf("expected 23 MCP tools preserved, got %d", len(listResp.Result.Tools))
	}

	_, capMCP := mcpCall(roTok, "tools/call", map[string]any{
		"name":      "redfish_request",
		"arguments": map[string]any{"action": "capabilities", "job_id": jobID, "bios_attributes": []string{"SriovGlobalEnable"}},
	})
	if strings.Contains(string(capMCP), `"isError":true`) || !strings.Contains(string(capMCP), "dell-idrac") {
		t.Fatalf("MCP capabilities failed: %s", capMCP)
	}

	_, scrMCP := mcpCall(roTok, "tools/call", map[string]any{
		"name":      "console",
		"arguments": map[string]any{"action": "screen", "job_id": jobID},
	})
	if strings.Contains(string(scrMCP), `"isError":true`) || !strings.Contains(string(scrMCP), "screen_hash") {
		t.Fatalf("MCP console screen failed: %s", scrMCP)
	}

	_, sendErrMCP := mcpCall(adminTok, "tools/call", map[string]any{
		"name":      "console",
		"arguments": map[string]any{"action": "send", "job_id": jobID, "keys": []string{"UP"}, "expect_screen_hash": "bad"},
	})
	if !strings.Contains(string(sendErrMCP), `"isError":true`) || !strings.Contains(string(sendErrMCP), "screen_changed") {
		t.Fatalf("expected MCP screen_changed error, got: %s", sendErrMCP)
	}

	_, traceMCP := mcpCall(roTok, "tools/call", map[string]any{
		"name":      "console",
		"arguments": map[string]any{"action": "trace", "job_id": jobID, "format": "markdown"},
	})
	if strings.Contains(string(traceMCP), `"isError":true`) || !strings.Contains(string(traceMCP), "serial_tui") {
		t.Fatalf("MCP console trace failed: %s", traceMCP)
	}

	_, tmplBody := mcpCall(roTok, "resources/templates/list", map[string]any{})
	if !strings.Contains(string(tmplBody), "shoal://jobs/{id}/console/trace") {
		t.Fatalf("missing console/trace MCP resource template: %s", tmplBody)
	}
	_, resBody := mcpCall(roTok, "resources/read", map[string]any{"uri": "shoal://jobs/" + jobID + "/console/trace"})
	if !bytes.Contains(resBody, []byte("serial_tui")) || bytes.Contains(resBody, []byte(secretText)) {
		t.Fatalf("unexpected MCP console/trace resource body: %s", resBody)
	}
}
