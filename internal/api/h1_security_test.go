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
	"github.com/mattcburns/shoal/internal/common/audit"
	"github.com/mattcburns/shoal/internal/common/auth"
	"github.com/mattcburns/shoal/internal/common/blobstore"
	"github.com/mattcburns/shoal/internal/common/config"
	"github.com/mattcburns/shoal/internal/common/directory"
	"github.com/mattcburns/shoal/internal/common/eventlog"
	"github.com/mattcburns/shoal/internal/common/models"
	"github.com/mattcburns/shoal/internal/common/observability"
	"github.com/mattcburns/shoal/internal/common/redfish"
	"github.com/mattcburns/shoal/internal/primitives"
	"github.com/mattcburns/shoal/internal/primitives/attest"
	"github.com/mattcburns/shoal/internal/primitives/sanitize"
	"github.com/mattcburns/shoal/internal/primitives/script"
	"github.com/mattcburns/shoal/internal/primitives/trustbundle"
)

func TestH1RBACScopeMCPSecurityHardening(t *testing.T) {
	dir := directory.NewMemory()
	r1ID, err := dir.UpsertDevice(t.Context(), models.DeviceIdentity{
		Name:           "h1-r1",
		Serial:         "SN-H1-R1",
		BMCIP:          "192.0.2.11",
		LifecycleState: models.StateAvailable,
		Labels:         map[string]string{"rack": "r1"},
	})
	if err != nil {
		t.Fatal(err)
	}
	r2ID, err := dir.UpsertDevice(t.Context(), models.DeviceIdentity{
		Name:           "h1-r2",
		Serial:         "SN-H1-R2",
		BMCIP:          "192.0.2.22",
		LifecycleState: models.StateAvailable,
		Labels:         map[string]string{"rack": "r2"},
	})
	if err != nil {
		t.Fatal(err)
	}

	ev := eventlog.NewMemoryStore(128)
	defer func() { _ = ev.Close() }()
	blobs, err := blobstore.New(blobstore.Options{Dir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	scStore, err := script.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	virtISOs := api.NewVirtualISORegistry()
	virtISOs.SetBlobStore(blobs)
	authStore, err := auth.NewStore()
	if err != nil {
		t.Fatal(err)
	}
	auditStore := audit.NewMemoryStore(512)
	defer func() { _ = auditStore.Close() }()
	authenticator := auth.NewAuthenticator(auth.Config{
		StaticAPIToken: "root-admin-tok",
		AuthRequired:   true,
		Store:          authStore,
	})
	tbStore, err := trustbundle.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	attStore := attest.NewStore()
	sanStore := sanitize.NewStore()
	tracer := observability.NewTracer("", 64, "test", nil)
	kern, err := primitives.NewKernel(primitives.KernelOptions{
		JobsDir:       t.TempDir(),
		Events:        ev,
		Blobs:         blobs,
		Directory:     dir,
		VirtualISOs:   virtISOs,
		ISOBaseURL:    "http://192.0.2.1:8088/iso",
		Tracer:        tracer,
		TrustBundles:  tbStore,
		AttestStore:   attStore,
		SanitizeStore: sanStore,
		NewBMC:        func(redfish.Config) (redfish.BMC, error) { return redfish.NewFake(), nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	runner := &script.Runner{Store: scStore, Kernel: kern}
	srv := api.New(config.Config{APIToken: "root-admin-tok", AuthRequired: true}, nil).
		WithDirectory(dir).
		WithPrimitives(kern).
		WithScripts(scStore, runner).
		WithAuth(authStore, authenticator).
		WithAudit(auditStore)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	doReq := func(tok, method, path, body string) (status int, respBody string) {
		t.Helper()
		var r io.Reader = http.NoBody
		if body != "" {
			r = bytes.NewBufferString(body)
		}
		req, reqErr := http.NewRequestWithContext(t.Context(), method, ts.URL+path, r)
		if reqErr != nil {
			t.Fatal(reqErr)
		}
		req.Header.Set("Content-Type", "application/json")
		if tok != "" {
			req.Header.Set("Authorization", "Bearer "+tok)
		}
		resp, doErr := (&http.Client{}).Do(req)
		if doErr != nil {
			t.Fatal(doErr)
		}
		raw, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		return resp.StatusCode, string(raw)
	}

	mcpCall := func(tok, method string, params map[string]any) (status int, respBody string) {
		t.Helper()
		raw, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": method, "params": params})
		return doReq(tok, http.MethodPost, "/mcp", string(raw))
	}

	viewerKey, err := authStore.CreateKey(t.Context(), auth.CreateKeyInput{
		Name:   "h1-viewer",
		Roles:  []string{auth.RoleViewer},
		Scopes: []auth.Scope{auth.WildcardScope()},
	})
	if err != nil {
		t.Fatal(err)
	}
	auditorKey, err := authStore.CreateKey(t.Context(), auth.CreateKeyInput{
		Name:   "h1-auditor",
		Roles:  []string{auth.RoleAuditor},
		Scopes: []auth.Scope{auth.WildcardScope()},
	})
	if err != nil {
		t.Fatal(err)
	}
	secKey, err := authStore.CreateKey(t.Context(), auth.CreateKeyInput{
		Name:   "h1-sec-r1",
		Roles:  []string{auth.RoleSecurityOfficer},
		Scopes: []auth.Scope{{DeviceSelector: map[string]string{"rack": "r1"}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	provR1Key, err := authStore.CreateKey(t.Context(), auth.CreateKeyInput{
		Name:   "h1-prov-r1",
		Roles:  []string{auth.RoleProvisioner},
		Scopes: []auth.Scope{{DeviceSelector: map[string]string{"rack": "r1"}}},
	})
	if err != nil {
		t.Fatal(err)
	}

	tbPayload := `{"id":"tb-h1","version":"1.0.0","files":[{"category":"amd_sev","path":"amd_sev/min_tcb.json","content":"{\"snp\":1}"}]}`
	if st, body := doReq("root-admin-tok", http.MethodPut, "/v1/agent/trust-bundles/tb-h1", tbPayload); st != http.StatusOK {
		t.Fatalf("seed trust bundle failed st=%d body=%s", st, body)
	}

	st, r2StartBody := doReq("root-admin-tok", http.MethodPost, "/v1/agent/jobs", `{"device_id":"`+r2ID+`","intent":"r2-job","allow_disruptive":true,"allow_sanitize":true}`)
	if st != http.StatusCreated {
		t.Fatalf("start r2 job failed st=%d body=%s", st, r2StartBody)
	}
	var r2Start primitives.StartJobResult
	if err := json.Unmarshal([]byte(r2StartBody), &r2Start); err != nil {
		t.Fatal(err)
	}
	r2JobID := r2Start.Job.ID
	defer func() { _, _ = kern.CancelJob(t.Context(), r2JobID, "cleanup") }()

	st, r1StartBody := doReq(secKey.Token, http.MethodPost, "/v1/agent/jobs", `{"device_id":"`+r1ID+`","intent":"r1-job","allow_disruptive":true,"allow_sanitize":true}`)
	if st != http.StatusCreated {
		t.Fatalf("start r1 job failed st=%d body=%s", st, r1StartBody)
	}
	var r1Start primitives.StartJobResult
	if err := json.Unmarshal([]byte(r1StartBody), &r1Start); err != nil {
		t.Fatal(err)
	}
	r1JobID := r1Start.Job.ID
	defer func() { _, _ = kern.CancelJob(t.Context(), r1JobID, "cleanup") }()

	r1Receipt, err := attStore.SaveReceipt(t.Context(), attest.Receipt{Kind: "tpm", JobID: r1JobID, DeviceID: r1ID, Passed: true})
	if err != nil {
		t.Fatal(err)
	}
	r2Receipt, err := attStore.SaveReceipt(t.Context(), attest.Receipt{Kind: "tpm", JobID: r2JobID, DeviceID: r2ID, Passed: true})
	if err != nil {
		t.Fatal(err)
	}
	r1Cert, err := sanStore.Save(t.Context(), sanitize.Certificate{Standard: "NIST-SP-800-88r1", JobID: r1JobID, Device: sanitize.DeviceMetadata{DeviceID: r1ID}, Level: "clear", Plane: "inband", Passed: true})
	if err != nil {
		t.Fatal(err)
	}
	r2Cert, err := sanStore.Save(t.Context(), sanitize.Certificate{Standard: "NIST-SP-800-88r1", JobID: r2JobID, Device: sanitize.DeviceMetadata{DeviceID: r2ID}, Level: "clear", Plane: "inband", Passed: true})
	if err != nil {
		t.Fatal(err)
	}

	if st, body := doReq(viewerKey.Token, http.MethodGet, "/v1/attest/receipts", ""); st != http.StatusOK || !strings.Contains(body, r1Receipt.ReceiptID) {
		t.Fatalf("viewer GET receipts expected 200, got st=%d body=%s", st, body)
	}
	if st, body := doReq(viewerKey.Token, http.MethodGet, "/v1/sanitization/certificates", ""); st != http.StatusOK || !strings.Contains(body, r1Cert.CertID) {
		t.Fatalf("viewer GET sanitize certs expected 200, got st=%d body=%s", st, body)
	}
	if st, body := doReq(viewerKey.Token, http.MethodGet, "/v1/agent/trust-bundles", ""); st != http.StatusOK || !strings.Contains(body, "tb-h1") {
		t.Fatalf("viewer GET trust bundles expected 200, got st=%d body=%s", st, body)
	}
	if st, _ := doReq(viewerKey.Token, http.MethodPost, "/v1/agent/jobs/"+r1JobID+"/attest/tpm", `{}`); st != http.StatusForbidden {
		t.Fatalf("viewer POST attest/tpm expected 403, got %d", st)
	}
	if st, _ := doReq(auditorKey.Token, http.MethodPost, "/v1/agent/jobs/"+r1JobID+"/attest/tpm", `{}`); st != http.StatusForbidden {
		t.Fatalf("auditor POST attest/tpm expected 403, got %d", st)
	}
	if st, _ := doReq(auditorKey.Token, http.MethodPost, "/v1/agent/jobs/"+r1JobID+"/cc/probe", `{}`); st != http.StatusForbidden {
		t.Fatalf("auditor POST cc/probe expected 403, got %d", st)
	}
	if st, _ := doReq(auditorKey.Token, http.MethodPost, "/v1/agent/jobs/"+r1JobID+"/guest/sanitize", `{}`); st != http.StatusForbidden {
		t.Fatalf("auditor POST guest/sanitize expected 403, got %d", st)
	}

	if st, _ := doReq(provR1Key.Token, http.MethodPost, "/v1/devices", `{"name":"oos-new","serial":"SN-OOS","labels":{"rack":"r2"}}`); st != http.StatusForbidden {
		t.Fatalf("create device outside scope expected 403, got %d", st)
	}
	if st, _ := doReq(provR1Key.Token, http.MethodPost, "/v1/devices", `{"name":"h1-r2","serial":"SN-H1-R2","labels":{"rack":"r1"}}`); st != http.StatusForbidden {
		t.Fatalf("hijack existing out-of-scope device expected 403, got %d", st)
	}

	for _, tc := range []struct {
		method string
		path   string
		body   string
	}{
		{http.MethodGet, "/v1/agent/jobs/" + r2JobID + "/redfish/map", ``},
		{http.MethodPost, "/v1/agent/blobs/put", `{"job_id":"` + r2JobID + `","filename":"x.txt","content_text":"hi"}`},
		{http.MethodPost, "/v1/agent/jobs/" + r2JobID + "/media/compose-iso", `{"base":"empty","label":"X","overlays":[{"iso_path":"A.TXT","inline_text":"x"}]}`},
		{http.MethodPost, "/v1/agent/jobs/" + r2JobID + "/verify/bmc-hygiene", `{}`},
		{http.MethodPost, "/v1/agent/jobs/" + r2JobID + "/attest/tpm", `{}`},
	} {
		tok := provR1Key.Token
		if strings.HasSuffix(tc.path, "/attest/tpm") {
			tok = secKey.Token
		}
		if st, body := doReq(tok, tc.method, tc.path, tc.body); st != http.StatusForbidden {
			t.Fatalf("cross-scope %s %s expected 403, got st=%d body=%s", tc.method, tc.path, st, body)
		}
	}

	if st, body := doReq(secKey.Token, http.MethodGet, "/v1/attest/receipts", ""); st != http.StatusOK || !strings.Contains(body, r1Receipt.ReceiptID) || strings.Contains(body, r2Receipt.ReceiptID) {
		t.Fatalf("receipts list scope filter mismatch st=%d body=%s", st, body)
	}
	if st, _ := doReq(secKey.Token, http.MethodGet, "/v1/attest/receipts/"+r2Receipt.ReceiptID, ""); st != http.StatusForbidden {
		t.Fatalf("out-of-scope receipt get expected 403, got %d", st)
	}
	if st, body := doReq(secKey.Token, http.MethodGet, "/v1/sanitization/certificates", ""); st != http.StatusOK || !strings.Contains(body, r1Cert.CertID) || strings.Contains(body, r2Cert.CertID) {
		t.Fatalf("certs list scope filter mismatch st=%d body=%s", st, body)
	}
	if st, _ := doReq(secKey.Token, http.MethodGet, "/v1/sanitization/certificates/"+r2Cert.CertID, ""); st != http.StatusForbidden {
		t.Fatalf("out-of-scope cert get expected 403, got %d", st)
	}
	if st, _ := doReq(secKey.Token, http.MethodGet, "/v1/events/since?job_id="+r2JobID, ""); st != http.StatusForbidden {
		t.Fatalf("out-of-scope events/since expected 403, got %d", st)
	}
	if st, _ := doReq(secKey.Token, http.MethodGet, "/v1/events/wait?job_id="+r2JobID+"&timeout=50ms", ""); st != http.StatusForbidden {
		t.Fatalf("out-of-scope events/wait expected 403, got %d", st)
	}
	if st, _ := doReq(secKey.Token, http.MethodGet, "/v1/events/history?device_id="+r2ID, ""); st != http.StatusForbidden {
		t.Fatalf("out-of-scope events/history expected 403, got %d", st)
	}
	if _, err := ev.Append(t.Context(), eventlog.Event{DeviceID: r1ID, JobID: r1JobID, Type: "h1.ev.r1"}); err != nil {
		t.Fatal(err)
	}
	if _, err := ev.Append(t.Context(), eventlog.Event{DeviceID: r2ID, JobID: r2JobID, Type: "h1.ev.r2"}); err != nil {
		t.Fatal(err)
	}
	if st, body := doReq(secKey.Token, http.MethodGet, "/v1/events/since?after_seq=0", ""); st != http.StatusOK || !strings.Contains(body, "h1.ev.r1") || strings.Contains(body, "h1.ev.r2") {
		t.Fatalf("events/since fleet filter mismatch st=%d body=%s", st, body)
	}

	st, putBody := doReq(provR1Key.Token, http.MethodPost, "/v1/agent/blobs/put", `{"job_id":"`+r1JobID+`","filename":"expose.txt","content_text":"hi"}`)
	if st != http.StatusCreated {
		t.Fatalf("r1 blob put failed st=%d body=%s", st, putBody)
	}
	var putRes struct {
		Blob struct {
			ID string `json:"blob_id"`
		} `json:"blob"`
	}
	if err := json.Unmarshal([]byte(putBody), &putRes); err != nil {
		t.Fatal(err)
	}
	if st, _ := doReq(provR1Key.Token, http.MethodPost, "/v1/agent/blobs/expose", `{"job_id":"`+r2JobID+`","blob_id":"`+putRes.Blob.ID+`"}`); st != http.StatusForbidden {
		t.Fatalf("cross-scope blob expose expected 403, got %d", st)
	}

	for _, tc := range []struct {
		tok  string
		name string
		args map[string]any
	}{
		{provR1Key.Token, "job_status", map[string]any{"job_id": r2JobID}},
		{provR1Key.Token, "script_list", map[string]any{"match_job": r2JobID}},
		{provR1Key.Token, "events_wait", map[string]any{"job_id": r2JobID}},
		{provR1Key.Token, "blob_stage", map[string]any{"action": "expose", "job_id": r2JobID, "blob_id": putRes.Blob.ID}},
		{secKey.Token, "attest_verify", map[string]any{"action": "get_receipt", "receipt_id": r2Receipt.ReceiptID}},
		{secKey.Token, "sanitize", map[string]any{"action": "get_cert", "cert_id": r2Cert.CertID}},
		{auditorKey.Token, "attest_verify", map[string]any{"action": "tpm", "job_id": r1JobID}},
		{auditorKey.Token, "sanitize", map[string]any{"action": "guest", "job_id": r1JobID}},
	} {
		st, body := mcpCall(tc.tok, "tools/call", map[string]any{"name": tc.name, "arguments": tc.args})
		if st != http.StatusOK || (!strings.Contains(body, `"isError":true`) && !strings.Contains(body, "forbidden")) {
			t.Fatalf("mcp tool %s expected denied/error, got st=%d body=%s", tc.name, st, body)
		}
	}

	if st, body := mcpCall(secKey.Token, "tools/call", map[string]any{"name": "attest_verify", "arguments": map[string]any{"action": "list_receipts"}}); st != http.StatusOK || !strings.Contains(body, r1Receipt.ReceiptID) || strings.Contains(body, r2Receipt.ReceiptID) {
		t.Fatalf("mcp list_receipts filter mismatch st=%d body=%s", st, body)
	}
	if st, body := mcpCall(secKey.Token, "tools/call", map[string]any{"name": "sanitize", "arguments": map[string]any{"action": "list_certs"}}); st != http.StatusOK || !strings.Contains(body, r1Cert.CertID) || strings.Contains(body, r2Cert.CertID) {
		t.Fatalf("mcp list_certs filter mismatch st=%d body=%s", st, body)
	}

	for _, uri := range []string{
		"shoal://jobs/" + r2JobID + "/trace",
		"shoal://attest/receipts/" + r2Receipt.ReceiptID,
		"shoal://sanitization/" + r2Cert.CertID,
	} {
		st, body := mcpCall(secKey.Token, "resources/read", map[string]any{"uri": uri})
		if st != http.StatusOK || !strings.Contains(body, `"error"`) || (!strings.Contains(body, "forbidden") && !strings.Contains(body, "outside principal scope")) {
			t.Fatalf("mcp resource %s expected forbidden error, got st=%d body=%s", uri, st, body)
		}
	}
	if st, body := mcpCall(viewerKey.Token, "resources/read", map[string]any{"uri": "shoal://trust-bundles/tb-h1"}); st != http.StatusOK || !strings.Contains(body, "tb-h1") {
		t.Fatalf("viewer mcp trust-bundles resource expected 200, got st=%d body=%s", st, body)
	}

	if _, err := kern.CancelJob(t.Context(), r1JobID, "test allow_sanitize"); err != nil {
		t.Fatal(err)
	}
	st, mcpStartBody := mcpCall(secKey.Token, "tools/call", map[string]any{
		"name": "job_start",
		"arguments": map[string]any{
			"device_id":      r1ID,
			"intent":         "mcp allow_sanitize check",
			"allow_sanitize": true,
		},
	})
	if st != http.StatusOK || strings.Contains(mcpStartBody, `"isError":true`) {
		t.Fatalf("mcp job_start allow_sanitize failed st=%d body=%s", st, mcpStartBody)
	}
	var mcpStartRPC struct {
		Result struct {
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(mcpStartBody), &mcpStartRPC); err != nil {
		t.Fatal(err)
	}
	var mcpStartRes primitives.StartJobResult
	if err := json.Unmarshal([]byte(mcpStartRPC.Result.Content[0].Text), &mcpStartRes); err != nil {
		t.Fatal(err)
	}
	defer func() { _, _ = kern.CancelJob(t.Context(), mcpStartRes.Job.ID, "cleanup") }()
	if !mcpStartRes.Job.AllowSanitize {
		t.Fatalf("expected MCP job_start to forward allow_sanitize=true, got %+v", mcpStartRes.Job)
	}

	st, ccBody := mcpCall(secKey.Token, "tools/call", map[string]any{
		"name": "cc_manage",
		"arguments": map[string]any{
			"action":     "attest",
			"job_id":     mcpStartRes.Job.ID,
			"technology": "amd_sev_snp",
			"evidence": map[string]any{
				"sev_snp": map[string]any{
					"measurement": "abc",
				},
			},
		},
	})
	if st != http.StatusOK || strings.Contains(ccBody, "evidence bundle required") {
		t.Fatalf("expected mcp cc_manage to forward evidence bundle, got st=%d body=%s", st, ccBody)
	}

	recs, err := auditStore.Query(t.Context(), audit.QueryFilter{Limit: 200})
	if err != nil {
		t.Fatal(err)
	}
	foundHTTPTrace := false
	foundMCPDeviceJob := false
	for _, rec := range recs {
		if rec.Surface == "http" && rec.JobID == r1JobID && rec.TraceID != "" && rec.DeviceID == r1ID {
			foundHTTPTrace = true
		}
		if rec.Surface == "mcp" && rec.Action == "mcp:job_status" && rec.JobID == r2JobID && rec.DeviceID == r2ID && rec.TraceID != "" {
			foundMCPDeviceJob = true
		}
	}
	if !foundHTTPTrace {
		t.Fatalf("expected http audit record with trace_id and device_id for job %s", r1JobID)
	}
	if !foundMCPDeviceJob {
		t.Fatalf("expected mcp audit record with trace_id, device_id, and job_id for job %s", r2JobID)
	}
}

func TestH1AnonymousPprofLoopbackOnly(t *testing.T) {
	srv := api.New(config.Config{AuthRequired: false, PprofEnabled: true}, nil).WithPprof()
	h := srv.Handler()

	reqRemote := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/debug/pprof/", http.NoBody)
	reqRemote.RemoteAddr = "203.0.113.9:12345"
	rrRemote := httptest.NewRecorder()
	h.ServeHTTP(rrRemote, reqRemote)
	if rrRemote.Code != http.StatusForbidden {
		t.Fatalf("expected non-loopback pprof 403 in anonymous mode, got %d", rrRemote.Code)
	}

	reqLocal := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/debug/pprof/", http.NoBody)
	reqLocal.RemoteAddr = "127.0.0.1:12345"
	rrLocal := httptest.NewRecorder()
	h.ServeHTTP(rrLocal, reqLocal)
	if rrLocal.Code != http.StatusOK {
		t.Fatalf("expected loopback pprof 200 in anonymous mode, got %d", rrLocal.Code)
	}
}

func TestH1BlobFetchSpanRedactsPresignedURL(t *testing.T) {
	dir := directory.NewMemory()
	devID, err := dir.UpsertDevice(t.Context(), models.DeviceIdentity{
		Name:           "span-node",
		Serial:         "SN-SPAN-1",
		BMCIP:          "192.0.2.33",
		LifecycleState: models.StateAvailable,
	})
	if err != nil {
		t.Fatal(err)
	}
	ev := eventlog.NewMemoryStore(64)
	defer func() { _ = ev.Close() }()
	blobs, err := blobstore.New(blobstore.Options{Dir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	tracer := observability.NewTracer("", 64, "test", nil)
	kern, err := primitives.NewKernel(primitives.KernelOptions{
		JobsDir:   t.TempDir(),
		Events:    ev,
		Blobs:     blobs,
		Directory: dir,
		Tracer:    tracer,
		NewBMC:    func(redfish.Config) (redfish.BMC, error) { return redfish.NewFake(), nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	started, err := kern.StartJob(t.Context(), primitives.StartJobInput{DeviceID: devID, Intent: "span redaction"})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _, _ = kern.CancelJob(t.Context(), started.Job.ID, "cleanup") }()

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("payload"))
	}))
	defer upstream.Close()

	presigned := upstream.URL + "/image.raw?X-Amz-Signature=supersecretsig999"
	_, _ = kern.BlobFetchWithOptions(t.Context(), blobstore.FetchRequest{JobID: started.Job.ID, Source: presigned})
	spans := tracer.JobTrace(started.Job.ID)
	if len(spans) == 0 {
		t.Fatal("expected blob.fetch span to be recorded")
	}
	rawSpans, _ := json.Marshal(spans)
	if strings.Contains(string(rawSpans), "supersecretsig999") {
		t.Fatalf("presigned signature leaked into trace spans: %s", string(rawSpans))
	}
	if !strings.Contains(string(rawSpans), "/image.raw") {
		t.Fatalf("expected sanitized URL path in trace spans: %s", string(rawSpans))
	}
}
