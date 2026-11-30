// SPDX-License-Identifier: AGPL-3.0-or-later

package hub_test

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/mattcburns/shoal/internal/api"
	"github.com/mattcburns/shoal/internal/common/config"
	"github.com/mattcburns/shoal/internal/common/directory"
	"github.com/mattcburns/shoal/internal/common/eventlog"
	"github.com/mattcburns/shoal/internal/common/redfish"
	"github.com/mattcburns/shoal/internal/common/secrets"
	"github.com/mattcburns/shoal/internal/common/state"
	"github.com/mattcburns/shoal/internal/federation"
	"github.com/mattcburns/shoal/internal/hub"
	"github.com/mattcburns/shoal/internal/primitives"
	"github.com/mattcburns/shoal/internal/relay"
)

func TestHubRelayProxyReplayAndISO(t *testing.T) {
	const (
		siteToken = "site-token-e1"
		hubToken  = "hub-token-e1"
		bootToken = "boot-token-e1"
		credRef   = "cred-ref-hub-e4b1"
		bmcIP     = "10.44.44.44"
	)
	db, err := state.Open(filepath.Join(t.TempDir(), "state.db"), state.Options{SiteID: "iad1", TenantID: "default"})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	dir := directory.NewMemory()
	k, err := primitives.NewKernel(primitives.KernelOptions{
		JobsDir:   t.TempDir(),
		Events:    eventlog.NewMemoryStore(256),
		Secrets:   secrets.NewMemory(),
		Directory: dir,
		NewBMC: func(_ redfish.Config) (redfish.BMC, error) {
			return redfish.NewFake(), nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	siteAPI := api.New(config.Config{APIToken: siteToken}, slog.New(slog.DiscardHandler)).
		WithPrimitives(k).WithDirectory(dir).WithState(db)

	var mu sync.Mutex
	var isoHits int
	var tails []string
	var jobAuth string
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/iso" || strings.HasPrefix(r.URL.Path, "/iso/") {
			mu.Lock()
			isoHits++
			mu.Unlock()
		}
		if r.URL.Path == "/v1/internal/events/tail" {
			mu.Lock()
			tails = append(tails, r.URL.Query().Get("after_seq"))
			mu.Unlock()
		}
		if r.Method == http.MethodPost && r.URL.Path == "/v1/agent/jobs" {
			mu.Lock()
			jobAuth = r.Header.Get("Authorization")
			mu.Unlock()
		}
		siteAPI.Handler().ServeHTTP(w, r)
	}))
	defer site.Close()

	mem := hub.NewMem()
	h, err := hub.New(hub.Config{
		Store:          mem,
		APIToken:       hubToken,
		BootstrapToken: bootToken,
		Version:        "0.8.0",
		Logger:         slog.New(slog.DiscardHandler),
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewUnstartedServer(h.Handler())
	ts.TLS = h.TLSConfig()
	ts.StartTLS()
	defer ts.Close()

	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(h.CACertPEM()) {
		t.Fatal("ca")
	}
	hubClient := &http.Client{Transport: federation.TLSTransport(&tls.Config{
		MinVersion: tls.VersionTLS12,
		RootCAs:    pool,
		NextProtos: []string{"http/1.1"},
	})}

	dialCtx, dialCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer dialCancel()
	wsURL := strings.Replace(ts.URL, "https://", "wss://", 1) + "/v1/hub/tunnel"
	if _, _, err := websocket.Dial(dialCtx, wsURL, &websocket.DialOptions{
		Subprotocols: []string{federation.Subprotocol},
		HTTPClient:   hubClient,
	}); err == nil {
		t.Fatal("tunnel dial without a client certificate succeeded")
	}

	createBody := []byte(`{"name":"node-e1","serial":"SN-E1","vendor":"dell","model":"r760","bmc_ip":"` + bmcIP + `","credential_ref":"` + credRef + `"}`)
	createReq, err := http.NewRequest(http.MethodPost, site.URL+"/v1/devices", bytes.NewReader(createBody))
	if err != nil {
		t.Fatal(err)
	}
	createReq.Header.Set("Authorization", "Bearer "+siteToken)
	createReq.Header.Set("Content-Type", "application/json")
	createResp, err := http.DefaultClient.Do(createReq)
	if err != nil {
		t.Fatal(err)
	}
	createRaw, _ := io.ReadAll(createResp.Body)
	createResp.Body.Close()
	if createResp.StatusCode != http.StatusCreated {
		t.Fatalf("create device %d %s", createResp.StatusCode, createRaw)
	}
	var created struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(createRaw, &created); err != nil || created.ID == "" {
		t.Fatalf("device id: %v %s", err, createRaw)
	}

	rel, err := relay.New(relay.Config{
		HubURL:            ts.URL,
		BootstrapToken:    bootToken,
		CACertPEM:         h.CACertPEM(),
		SiteID:            "iad1",
		RegionID:          "us-east",
		APIURL:            site.URL,
		APIToken:          siteToken,
		Version:           "0.8.0",
		HeartbeatInterval: 200 * time.Millisecond,
		PollInterval:      30 * time.Millisecond,
		Backoff:           func(int) time.Duration { return 30 * time.Millisecond },
		Logger:            slog.New(slog.DiscardHandler),
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = rel.Run(ctx) }()

	if !waitUntil(t, 10*time.Second, func() bool {
		list, err := mem.ListDevices(context.Background(), hub.DeviceFilter{SiteID: "iad1"})
		return err == nil && len(list) == 1 && list[0].ID == created.ID && list[0].CredentialRef == credRef
	}) {
		list, _ := mem.ListDevices(context.Background(), hub.DeviceFilter{})
		t.Fatalf("device did not sync: %+v connects=%d", list, rel.Connects())
	}

	mcpBody := []byte(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"device_list","arguments":{}}}`)
	mcpResp := hubDo(t, hubClient, ts.URL+"/mcp", hubToken, mcpBody)
	if mcpResp.StatusCode != http.StatusOK {
		t.Fatalf("mcp %d %s", mcpResp.StatusCode, mcpResp.Body)
	}
	if !strings.Contains(mcpResp.Body, "node-e1") || !strings.Contains(mcpResp.Body, "iad1") {
		t.Fatalf("device_list %s", mcpResp.Body)
	}
	if strings.Contains(mcpResp.Body, credRef) || strings.Contains(mcpResp.Body, bmcIP) {
		t.Fatalf("device_list leaked inventory secrets: %s", mcpResp.Body)
	}

	rest := hubDo(t, hubClient, ts.URL+"/v1/devices", hubToken, nil)
	if rest.StatusCode != http.StatusOK || !strings.Contains(rest.Body, credRef) {
		t.Fatalf("hub device list %d %s", rest.StatusCode, rest.Body)
	}

	opens := h.ProxyOpens()
	streams := rel.ProxyStreams()
	iso := hubDo(t, hubClient, ts.URL+"/iso/no-such", hubToken, nil)
	if iso.StatusCode != http.StatusNotFound {
		t.Fatalf("iso %d %s", iso.StatusCode, iso.Body)
	}
	mu.Lock()
	hits := isoHits
	mu.Unlock()
	if hits != 0 || h.ProxyOpens() != opens || rel.ProxyStreams() != streams {
		t.Fatalf("iso crossed the tunnel hits=%d opens=%d streams=%d", hits, h.ProxyOpens(), rel.ProxyStreams())
	}

	jobBody := []byte(`{"device_id":"` + created.ID + `","bmc_endpoint":"http://fake-bmc","intent":"federation probe"}`)
	jobResp := hubDo(t, hubClient, ts.URL+"/v1/agent/jobs", hubToken, jobBody)
	if jobResp.StatusCode != http.StatusCreated {
		t.Fatalf("proxied job %d %s", jobResp.StatusCode, jobResp.Body)
	}
	mu.Lock()
	auth := jobAuth
	mu.Unlock()
	if auth != "Bearer "+siteToken || strings.Contains(auth, hubToken) {
		t.Fatalf("site saw auth %q", auth)
	}
	var started struct {
		Job struct {
			ID string `json:"job_id"`
		} `json:"job"`
	}
	if err := json.Unmarshal([]byte(jobResp.Body), &started); err != nil || started.Job.ID == "" {
		t.Fatalf("job id: %v %s", err, jobResp.Body)
	}
	if h.ProxyOpens() <= opens {
		t.Fatal("job call did not open a proxy stream")
	}

	if !waitUntil(t, 10*time.Second, func() bool {
		job, ok, err := mem.GetJob(context.Background(), started.Job.ID)
		return err == nil && ok && job.State == "active" && rel.Acked() > 0
	}) {
		job, ok, _ := mem.GetJob(context.Background(), started.Job.ID)
		t.Fatalf("job projection ok=%v job=%+v acked=%d", ok, job, rel.Acked())
	}

	acked := rel.Acked()
	mu.Lock()
	mark := len(tails)
	mu.Unlock()
	conns := rel.Connects()
	h.DropSite("iad1")
	if !waitUntil(t, 10*time.Second, func() bool { return rel.Connects() > conns }) {
		t.Fatalf("relay did not reconnect connects=%d", rel.Connects())
	}
	wantTail := strconv.FormatUint(acked, 10)
	if !waitUntil(t, 10*time.Second, func() bool {
		mu.Lock()
		defer mu.Unlock()
		for _, seq := range tails[mark:] {
			if seq == wantTail {
				return true
			}
		}
		return false
	}) {
		mu.Lock()
		got := append([]string(nil), tails...)
		mu.Unlock()
		t.Fatalf("reconnect did not tail after_seq=%s tails=%v", wantTail, got)
	}

	cancelReq, err := http.NewRequest(http.MethodPost, site.URL+"/v1/agent/jobs/"+started.Job.ID+"/cancel", strings.NewReader(`{"reason":"replay"}`))
	if err != nil {
		t.Fatal(err)
	}
	cancelReq.Header.Set("Authorization", "Bearer "+siteToken)
	cancelReq.Header.Set("Content-Type", "application/json")
	cancelResp, err := http.DefaultClient.Do(cancelReq)
	if err != nil {
		t.Fatal(err)
	}
	cancelRaw, _ := io.ReadAll(cancelResp.Body)
	cancelResp.Body.Close()
	if cancelResp.StatusCode != http.StatusOK {
		t.Fatalf("cancel %d %s", cancelResp.StatusCode, cancelRaw)
	}
	if !waitUntil(t, 10*time.Second, func() bool {
		job, ok, err := mem.GetJob(context.Background(), started.Job.ID)
		return err == nil && ok && job.State == "canceled"
	}) {
		job, _, _ := mem.GetJob(context.Background(), started.Job.ID)
		t.Fatalf("replayed cancel did not project: %+v acked=%d", job, rel.Acked())
	}
}

func TestHubMCPRejectsPassword(t *testing.T) {
	const secret = "pw-hub-secret-99"
	h, err := hub.New(hub.Config{
		Store:    hub.NewMem(),
		APIToken: "hub-token-e1",
	})
	if err != nil {
		t.Fatal(err)
	}
	body := `{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"device_list","arguments":{"password":"` + secret + `"}}}`
	req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer hub-token-e1")
	rr := httptest.NewRecorder()
	h.Handler().ServeHTTP(rr, req)
	if strings.Contains(rr.Body.String(), secret) {
		t.Fatalf("password echoed: %s", rr.Body.String())
	}
	if !strings.Contains(rr.Body.String(), "plaintext secrets are not accepted on /mcp") {
		t.Fatalf("%d %s", rr.Code, rr.Body.String())
	}
}

type hubResult struct {
	StatusCode int
	Body       string
}

func hubDo(t *testing.T, client *http.Client, url, token string, body []byte) hubResult {
	t.Helper()
	var reader io.Reader
	method := http.MethodGet
	if body != nil {
		method = http.MethodPost
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequest(method, url, reader)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	return hubResult{StatusCode: resp.StatusCode, Body: string(raw)}
}

func waitUntil(t *testing.T, d time.Duration, ok func() bool) bool {
	t.Helper()
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		if ok() {
			return true
		}
		time.Sleep(20 * time.Millisecond)
	}
	return false
}
