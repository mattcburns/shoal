// SPDX-License-Identifier: AGPL-3.0-or-later

package api_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/mattcburns/shoal/internal/api"
	"github.com/mattcburns/shoal/internal/common/auth"
	"github.com/mattcburns/shoal/internal/common/blobstore"
	"github.com/mattcburns/shoal/internal/common/config"
	"github.com/mattcburns/shoal/internal/common/directory"
	"github.com/mattcburns/shoal/internal/common/eventlog"
	"github.com/mattcburns/shoal/internal/common/models"
	"github.com/mattcburns/shoal/internal/common/redfish"
	"github.com/mattcburns/shoal/internal/common/secrets"
	"github.com/mattcburns/shoal/internal/primitives"
)

func newRotationAPIEnv(t *testing.T) (ts *httptest.Server, adminTok, scopedTok, auditorTok string) {
	t.Helper()
	ctx := t.Context()
	mem := secrets.NewMemory()
	_ = mem.Put(ctx, "bmc-shared", secrets.Credential{Username: "root", Password: "old-password"})

	dir := directory.NewMemory()
	_, _ = dir.UpsertDevice(ctx, models.DeviceIdentity{ID: "dev-prod", Name: "prod-1", BMCIP: "10.2.0.1", CredentialRef: "bmc-shared", Labels: map[string]string{"env": "prod"}})
	_, _ = dir.UpsertDevice(ctx, models.DeviceIdentity{ID: "dev-stage", Name: "stage-1", BMCIP: "10.2.0.2", CredentialRef: "bmc-shared", Labels: map[string]string{"env": "stage"}})

	ev := eventlog.NewMemoryStore(128)
	t.Cleanup(func() { _ = ev.Close() })
	blobs, _ := blobstore.New(blobstore.Options{Dir: t.TempDir()})
	k, err := primitives.NewKernel(primitives.KernelOptions{
		JobsDir:   t.TempDir(),
		Events:    ev,
		Blobs:     blobs,
		Secrets:   mem,
		Directory: dir,
		NewBMC: func(_ redfish.Config) (redfish.BMC, error) {
			return redfish.NewFake(), nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(k.StopRotations)

	authStore, err := auth.NewStore()
	if err != nil {
		t.Fatal(err)
	}
	adminRes, err := authStore.CreateKey(ctx, auth.CreateKeyInput{
		Name:  "admin",
		Roles: []string{auth.RoleAdmin},
	})
	if err != nil {
		t.Fatal(err)
	}
	scopedRes, err := authStore.CreateKey(ctx, auth.CreateKeyInput{
		Name:  "prod-sec",
		Roles: []string{auth.RoleSecurityOfficer},
		Scopes: []auth.Scope{{
			DeviceSelector:  map[string]string{"env": "prod"},
			MaxCapabilities: []string{auth.CapBMCAuthMutation},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	audRes, err := authStore.CreateKey(ctx, auth.CreateKeyInput{
		Name:  "auditor",
		Roles: []string{auth.RoleAuditor},
	})
	if err != nil {
		t.Fatal(err)
	}
	authn := auth.NewAuthenticator(auth.Config{
		AuthRequired: true,
		Store:        authStore,
	})
	srv := api.New(config.Config{AuthRequired: true}, nil).
		WithDirectory(dir).
		WithPrimitives(k).
		WithAuth(authStore, authn)
	ts = httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	return ts, adminRes.Token, scopedRes.Token, audRes.Token
}

func doAuthJSON(t *testing.T, method, url, tok string, body any) (status int, respBody string) {
	t.Helper()
	var rdr *bytes.Reader
	if body != nil {
		raw, _ := json.Marshal(body)
		rdr = bytes.NewReader(raw)
	} else {
		rdr = bytes.NewReader(nil)
	}
	req, err := http.NewRequestWithContext(t.Context(), method, url, rdr)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	var buf bytes.Buffer
	_, _ = buf.ReadFrom(resp.Body)
	return resp.StatusCode, buf.String()
}

func TestRotationAPIScopeRBACAndLifecycle(t *testing.T) {
	ts, adminTok, scopedTok, auditorTok := newRotationAPIEnv(t)

	st, body := doAuthJSON(t, http.MethodPost, ts.URL+"/v1/security/rotations", scopedTok, map[string]any{
		"kind":       "password",
		"mode":       "emergency",
		"device_ids": []string{"dev-prod", "dev-stage"},
		"dry_run":    true,
	})
	if st != http.StatusForbidden {
		t.Fatalf("expected 403 for out-of-scope target, got %d body=%s", st, body)
	}
	if strings.Contains(body, "dev-stage") || !strings.Contains(body, "out_of_scope_count") {
		t.Fatalf("expected out_of_scope_count without leaking device ID, got %s", body)
	}

	cutoff := time.Now().UTC().Format(time.RFC3339)
	st, body = doAuthJSON(t, http.MethodPost, ts.URL+"/v1/security/rotations", scopedTok, map[string]any{
		"kind":                   "password",
		"mode":                   "emergency",
		"device_ids":             []string{"dev-prod"},
		"revoke_api_keys_before": cutoff,
	})
	if st != http.StatusForbidden {
		t.Fatalf("expected 403 when lacking auth:manage for revoke_api_keys_before, got %d body=%s", st, body)
	}

	st, body = doAuthJSON(t, http.MethodPost, ts.URL+"/v1/security/rotations", adminTok, map[string]any{
		"kind": "password",
		"mode": "emergency",
	})
	if st != http.StatusAccepted {
		t.Fatalf("expected 202 Accepted, got %d body=%s", st, body)
	}
	var created primitives.RotationRunSummary
	if err := json.Unmarshal([]byte(body), &created); err != nil {
		t.Fatal(err)
	}

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		st, body = doAuthJSON(t, http.MethodGet, ts.URL+"/v1/security/rotations/"+created.Run.ID, auditorTok, nil)
		if st != http.StatusOK {
			t.Fatalf("expected auditor GET 200, got %d body=%s", st, body)
		}
		var got primitives.RotationRunSummary
		_ = json.Unmarshal([]byte(body), &got)
		if got.Run.State == primitives.RotationRunCompleted {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}

	st, body = doAuthJSON(t, http.MethodGet, ts.URL+"/v1/security/rotations/"+created.Run.ID+"/items", auditorTok, nil)
	if st != http.StatusOK || !strings.Contains(body, "bmc-dev-prod") {
		t.Fatalf("GET items status=%d body=%s", st, body)
	}

	st, body = doAuthJSON(t, http.MethodDelete, ts.URL+"/v1/security/rotations/"+created.Run.ID, adminTok, nil)
	if st != http.StatusOK {
		t.Fatalf("DELETE terminal run status=%d body=%s", st, body)
	}
}

func TestRotationMCPToolAndResource(t *testing.T) {
	ts, adminTok, _, auditorTok := newRotationAPIEnv(t)

	_, sid, _ := postMCP(t, ts.URL, adminTok, "", `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26","capabilities":{},"clientInfo":{"name":"test","version":"1"}}}`)
	callBody := `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"bmc_rotate","arguments":{"action":"run_create","kind":"password","mode":"emergency","dry_run":true}}}`
	st, _, body := postMCP(t, ts.URL, adminTok, sid, callBody)
	if st != http.StatusOK || !strings.Contains(body, "dry_run") {
		t.Fatalf("bmc_rotate dry_run failed st=%d body=%s", st, body)
	}

	createBody := `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"bmc_rotate","arguments":{"action":"run_create","kind":"password","mode":"emergency"}}}`
	st, _, body = postMCP(t, ts.URL, adminTok, sid, createBody)
	if st != http.StatusOK || !strings.Contains(body, "rot-") {
		t.Fatalf("bmc_rotate run_create failed st=%d body=%s", st, body)
	}
	var rpc struct {
		Result struct {
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
		} `json:"result"`
	}
	_ = json.Unmarshal([]byte(body), &rpc)
	var sum primitives.RotationRunSummary
	_ = json.Unmarshal([]byte(rpc.Result.Content[0].Text), &sum)

	_, audSID, _ := postMCP(t, ts.URL, auditorTok, "", `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26","capabilities":{},"clientInfo":{"name":"aud","version":"1"}}}`)
	resBody := `{"jsonrpc":"2.0","id":4,"method":"resources/read","params":{"uri":"shoal://security/rotations/` + sum.Run.ID + `"}}`
	st, _, body = postMCP(t, ts.URL, auditorTok, audSID, resBody)
	if st != http.StatusOK || !strings.Contains(body, sum.Run.ID) {
		t.Fatalf("read shoal://security/rotations/{id} failed st=%d body=%s", st, body)
	}
}
