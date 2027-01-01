// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/mattcburns/shoal/internal/common/auth"
	"github.com/mattcburns/shoal/internal/common/config"
	"github.com/mattcburns/shoal/internal/common/eventlog"
	"github.com/mattcburns/shoal/internal/doctor"
	"github.com/mattcburns/shoal/internal/primitives"
)

func TestAdminDoctorEndpointAndRBAC(t *testing.T) {
	ev := eventlog.NewMemoryStore(32)
	defer func() { _ = ev.Close() }()
	k, err := primitives.NewKernel(primitives.KernelOptions{Events: ev})
	if err != nil {
		t.Fatal(err)
	}
	authStore, err := auth.NewStore()
	if err != nil {
		t.Fatal(err)
	}
	viewerKey, err := authStore.CreateKey(t.Context(), auth.CreateKeyInput{
		Name:  "viewer-key",
		Roles: []string{auth.RoleReadonly},
	})
	if err != nil {
		t.Fatal(err)
	}
	authn := auth.NewAuthenticator(auth.Config{
		Store:        authStore,
		AuthRequired: true,
	})
	srv := New(config.Config{
		StorageProfile: "standard",
		TelemetryStore: "memory",
		DataDir:        t.TempDir(),
		AuthRequired:   true,
	}, nil).
		WithPrimitives(k).
		WithAuth(authStore, authn)
	h := srv.Handler()

	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/v1/admin/doctor?category=config,runtime", http.NoBody)
	req.Header.Set("Authorization", "Bearer "+viewerKey.Token)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("viewer doctor status=%d body=%s", w.Code, w.Body.String())
	}
	var rep doctor.Report
	if err := json.Unmarshal(w.Body.Bytes(), &rep); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if rep.Mode != "server" || len(rep.Checks) == 0 {
		t.Fatalf("unexpected report: %+v", rep)
	}

	probeReq := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/v1/admin/doctor?probe_bmcs=true", http.NoBody)
	probeReq.Header.Set("Authorization", "Bearer "+viewerKey.Token)
	wProbe := httptest.NewRecorder()
	h.ServeHTTP(wProbe, probeReq)
	if wProbe.Code != http.StatusForbidden {
		t.Fatalf("viewer probe_bmcs status=%d want 403 body=%s", wProbe.Code, wProbe.Body.String())
	}

	mcpBody, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "tools/call",
		"params": map[string]any{
			"name":      "doctor_check",
			"arguments": map[string]any{"categories": []string{"config"}},
		},
	})
	mcpReq := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/mcp", bytes.NewReader(mcpBody))
	mcpReq.Header.Set("Authorization", "Bearer "+viewerKey.Token)
	mcpReq.Header.Set("Content-Type", "application/json")
	wMCP := httptest.NewRecorder()
	h.ServeHTTP(wMCP, mcpReq)
	if wMCP.Code != http.StatusOK {
		t.Fatalf("mcp doctor_check status=%d body=%s", wMCP.Code, wMCP.Body.String())
	}
	if bytes.Contains(wMCP.Body.Bytes(), []byte(`"isError":true`)) {
		t.Fatalf("mcp doctor_check returned error: %s", wMCP.Body.String())
	}
}
