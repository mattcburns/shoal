// SPDX-License-Identifier: AGPL-3.0-or-later

package api_test

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/mattcburns/shoal/internal/api"
	"github.com/mattcburns/shoal/internal/common/auth"
	"github.com/mattcburns/shoal/internal/common/config"
	"github.com/mattcburns/shoal/internal/common/eventlog"
	"github.com/mattcburns/shoal/internal/primitives"
)

func TestRedfishCertHTTPRBAC(t *testing.T) {
	ev := eventlog.NewMemoryStore(16)
	defer func() { _ = ev.Close() }()
	k, err := primitives.NewKernel(primitives.KernelOptions{Events: ev})
	if err != nil {
		t.Fatal(err)
	}
	store, err := auth.NewStore()
	if err != nil {
		t.Fatal(err)
	}
	opKey, err := store.CreateKey(t.Context(), auth.CreateKeyInput{
		Name:  "op-key",
		Roles: []string{auth.RoleOperator},
	})
	if err != nil {
		t.Fatal(err)
	}
	authn := auth.NewAuthenticator(auth.Config{Store: store, AuthRequired: true})
	srv := api.New(config.Config{AuthRequired: true}, nil).WithPrimitives(k).WithAuth(store, authn)
	h := srv.Handler()

	csrReq := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/agent/jobs/agjob_1/redfish/cert/csr", bytes.NewBufferString(`{"common_name":"bmc.local"}`))
	csrReq.Header.Set("Authorization", "Bearer "+opKey.Token)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, csrReq)
	if w.Code != http.StatusForbidden {
		t.Fatalf("operator cert CSR expected 403 (missing device:credentials:write), got %d body=%s", w.Code, w.Body.String())
	}

	instReq := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/agent/jobs/agjob_1/redfish/cert/install", bytes.NewBufferString(`{"cert_pem":"bad"}`))
	instReq.Header.Set("Authorization", "Bearer "+opKey.Token)
	w2 := httptest.NewRecorder()
	h.ServeHTTP(w2, instReq)
	if w2.Code != http.StatusForbidden {
		t.Fatalf("operator cert install expected 403, got %d body=%s", w2.Code, w2.Body.String())
	}
}
