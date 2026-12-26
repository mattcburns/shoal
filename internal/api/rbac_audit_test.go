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
	"github.com/mattcburns/shoal/internal/common/config"
	"github.com/mattcburns/shoal/internal/common/directory"
	"github.com/mattcburns/shoal/internal/common/eventlog"
	"github.com/mattcburns/shoal/internal/common/models"
	"github.com/mattcburns/shoal/internal/common/redfish"
	"github.com/mattcburns/shoal/internal/primitives"
)

func TestScopedRBACAuditAndDeviceLabelsEndToEnd(t *testing.T) {
	dir, err := directory.NewFileStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	inScopeID, err := dir.UpsertDevice(t.Context(), models.DeviceIdentity{
		Name:           "rack1-node",
		Serial:         "SN-R1",
		BMCIP:          "192.0.2.10",
		LifecycleState: models.StateAvailable,
		Labels:         map[string]string{"rack": "r1", "env": "lab"},
	})
	if err != nil {
		t.Fatal(err)
	}
	outScopeID, err := dir.UpsertDevice(t.Context(), models.DeviceIdentity{
		Name:           "rack2-node",
		Serial:         "SN-R2",
		BMCIP:          "192.0.2.20",
		LifecycleState: models.StateAvailable,
		Labels:         map[string]string{"rack": "r2", "env": "prod"},
	})
	if err != nil {
		t.Fatal(err)
	}

	ev := eventlog.NewMemoryStore(64)
	t.Cleanup(func() { _ = ev.Close() })
	authStore, err := auth.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	auditStore := audit.NewMemoryStore(256)
	t.Cleanup(func() { _ = auditStore.Close() })

	authenticator := auth.NewAuthenticator(auth.Config{
		StaticAPIToken: "admin-root-tok",
		AuthRequired:   true,
		Store:          authStore,
	})
	kern, err := primitives.NewKernel(primitives.KernelOptions{
		JobsDir:   t.TempDir(),
		Events:    ev,
		Directory: dir,
		NewBMC:    func(redfish.Config) (redfish.BMC, error) { return redfish.NewFake(), nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	srv := api.New(config.Config{APIToken: "admin-root-tok", AuthRequired: true}, nil).
		WithDirectory(dir).
		WithPrimitives(kern).
		WithAuth(authStore, authenticator).
		WithAudit(auditStore)
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	doReq := func(tok, method, path, body string) (status int, respBody string) {
		t.Helper()
		var r io.Reader = http.NoBody
		if body != "" {
			r = bytes.NewBufferString(body)
		}
		req, err := http.NewRequestWithContext(t.Context(), method, ts.URL+path, r)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		if tok != "" {
			req.Header.Set("Authorization", "Bearer "+tok)
		}
		resp, err := (&http.Client{}).Do(req)
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		return resp.StatusCode, string(raw)
	}

	if st, body := doReq("admin-root-tok", http.MethodGet, "/v1/auth/whoami", ""); st != http.StatusOK || !strings.Contains(body, `"static:api-token"`) {
		t.Fatalf("whoami failed st=%d body=%s", st, body)
	}

	if st, body := doReq("admin-root-tok", http.MethodGet, "/v1/devices?label=rack=r1", ""); st != http.StatusOK || !strings.Contains(body, inScopeID) || strings.Contains(body, outScopeID) {
		t.Fatalf("label filter failed st=%d body=%s", st, body)
	}

	viewerRes, err := authStore.CreateKey(auth.CreateKeyInput{
		Name:   "viewer",
		Roles:  []string{auth.RoleViewer},
		Scopes: []auth.Scope{auth.WildcardScope()},
	})
	if err != nil {
		t.Fatal(err)
	}
	provRes, err := authStore.CreateKey(auth.CreateKeyInput{
		Name:   "prov-r1",
		Roles:  []string{auth.RoleProvisioner},
		Scopes: []auth.Scope{{DeviceSelector: map[string]string{"rack": "r1", "env": "lab"}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	audRes, err := authStore.CreateKey(auth.CreateKeyInput{
		Name:   "auditor",
		Roles:  []string{auth.RoleAuditor},
		Scopes: []auth.Scope{auth.WildcardScope()},
	})
	if err != nil {
		t.Fatal(err)
	}

	if st, _ := doReq(viewerRes.Token, http.MethodGet, "/v1/devices", ""); st != http.StatusOK {
		t.Fatalf("viewer GET devices failed st=%d", st)
	}
	if st, _ := doReq(viewerRes.Token, http.MethodPost, "/v1/agent/jobs", `{"device_id":"`+inScopeID+`","intent":"bad","allow_disruptive":true}`); st != http.StatusForbidden {
		t.Fatalf("expected viewer 403 on job start, got %d", st)
	}
	if st, _ := doReq(viewerRes.Token, http.MethodGet, "/v1/audit", ""); st != http.StatusForbidden {
		t.Fatalf("expected viewer 403 on /v1/audit, got %d", st)
	}

	if st, body := doReq(provRes.Token, http.MethodGet, "/v1/devices", ""); st != http.StatusOK || !strings.Contains(body, inScopeID) || strings.Contains(body, outScopeID) {
		t.Fatalf("scoped provisioner list mismatch st=%d body=%s", st, body)
	}
	if st, _ := doReq(provRes.Token, http.MethodGet, "/v1/devices/"+outScopeID, ""); st != http.StatusForbidden {
		t.Fatalf("expected 403 reading out-of-scope device, got %d", st)
	}
	if st, _ := doReq(provRes.Token, http.MethodPost, "/v1/agent/jobs", `{"device_id":"`+outScopeID+`","intent":"cross-scope","allow_disruptive":true}`); st != http.StatusForbidden {
		t.Fatalf("expected 403 starting job on out-of-scope device, got %d", st)
	}
	if st, _ := doReq(provRes.Token, http.MethodPost, "/v1/agent/jobs", `{"device_id":"`+inScopeID+`","intent":"cred-mut","allow_credential_mutation":true}`); st != http.StatusForbidden {
		t.Fatalf("expected 403 on credential mutation above ceiling, got %d", st)
	}
	st, jobBody := doReq(provRes.Token, http.MethodPost, "/v1/agent/jobs", `{"device_id":"`+inScopeID+`","intent":"deploy","allow_disruptive":true,"allow_destructive":true}`)
	if st != http.StatusCreated {
		t.Fatalf("expected in-scope provisioner job created, got st=%d body=%s", st, jobBody)
	}
	var started primitives.StartJobResult
	if err := json.Unmarshal([]byte(jobBody), &started); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = kern.CancelJob(t.Context(), started.Job.ID, "cleanup") })
	if started.Job.CreatedBy != "key:"+provRes.Key.KeyID {
		t.Fatalf("expected created_by attributed to key, got %q", started.Job.CreatedBy)
	}

	if st, body := doReq(audRes.Token, http.MethodGet, "/v1/audit?decision=deny", ""); st != http.StatusOK || !strings.Contains(body, viewerRes.Key.KeyID) || strings.Contains(body, viewerRes.Token) {
		t.Fatalf("audit deny query unexpected st=%d body=%s", st, body)
	}

	if st, body := doReq("admin-root-tok", http.MethodPost, "/v1/auth/roles", `{"id":"temp-role","permissions":["device:read"]}`); st != http.StatusCreated || !strings.Contains(body, "temp-role") {
		t.Fatalf("create role failed st=%d body=%s", st, body)
	}
	if st, _ := doReq("admin-root-tok", http.MethodDelete, "/v1/auth/roles/temp-role", ""); st != http.StatusOK {
		t.Fatalf("delete role failed st=%d", st)
	}
	if st, body := doReq("admin-root-tok", http.MethodPost, "/v1/auth/oidc-mappings", `{"id":"map-1","claim":"groups","match_value":"ops","roles":["operator"],"scopes":[{"device_selector":{"*":"*"}}]}`); st != http.StatusCreated || !strings.Contains(body, "map-1") {
		t.Fatalf("create oidc mapping failed st=%d body=%s", st, body)
	}
	if st, _ := doReq("admin-root-tok", http.MethodDelete, "/v1/auth/oidc-mappings/map-1", ""); st != http.StatusOK {
		t.Fatalf("delete oidc mapping failed st=%d", st)
	}
	if st, _ := doReq("admin-root-tok", http.MethodPost, "/v1/auth/keys/"+provRes.Key.KeyID+"/revoke", ""); st != http.StatusOK {
		t.Fatalf("revoke key failed st=%d", st)
	}
	if st, _ := doReq(provRes.Token, http.MethodGet, "/v1/auth/whoami", ""); st != http.StatusUnauthorized {
		t.Fatalf("expected 401 after key revoke, got %d", st)
	}
}
