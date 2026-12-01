// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/mattcburns/shoal/internal/common/blobstore"
	"github.com/mattcburns/shoal/internal/common/config"
	"github.com/mattcburns/shoal/internal/common/directory"
	"github.com/mattcburns/shoal/internal/common/eventlog"
	"github.com/mattcburns/shoal/internal/common/models"
	"github.com/mattcburns/shoal/internal/common/secrets"
	"github.com/mattcburns/shoal/internal/primitives"
)

type apiReadOnlySecrets struct{ inner secrets.Backend }

func (r apiReadOnlySecrets) Get(ctx context.Context, ref string) (secrets.Credential, error) {
	return r.inner.Get(ctx, ref)
}
func (r apiReadOnlySecrets) Put(context.Context, string, secrets.Credential) error {
	return secrets.ErrNotImplemented
}
func (r apiReadOnlySecrets) Delete(context.Context, string) error { return secrets.ErrNotImplemented }

func TestAgentRedfishRotatePasswordAPI(t *testing.T) {
	const (
		oldPass = "OldApiRot-11!"
		newPass = "NewApiRot-22~"
	)
	var mu sync.Mutex
	curPass := oldPass

	mux := http.NewServeMux()
	check := func(w http.ResponseWriter, r *http.Request) bool {
		u, p, ok := r.BasicAuth()
		mu.Lock()
		want := curPass
		mu.Unlock()
		if !ok || u != "root" || p != want {
			w.WriteHeader(http.StatusUnauthorized)
			return false
		}
		return true
	}
	mux.HandleFunc("/redfish/v1/", func(w http.ResponseWriter, r *http.Request) {
		if !check(w, r) {
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"@odata.id":      "/redfish/v1/",
			"AccountService": map[string]any{"@odata.id": "/redfish/v1/AccountService"},
		})
	})
	mux.HandleFunc("/redfish/v1/AccountService", func(w http.ResponseWriter, r *http.Request) {
		if !check(w, r) {
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"@odata.id": "/redfish/v1/AccountService",
			"Accounts":  map[string]any{"@odata.id": "/redfish/v1/AccountService/Accounts"},
		})
	})
	mux.HandleFunc("/redfish/v1/AccountService/Accounts", func(w http.ResponseWriter, r *http.Request) {
		if !check(w, r) {
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"Members": []any{map[string]any{"@odata.id": "/redfish/v1/AccountService/Accounts/1"}},
		})
	})
	mux.HandleFunc("/redfish/v1/AccountService/Accounts/1", func(w http.ResponseWriter, r *http.Request) {
		if !check(w, r) {
			return
		}
		if r.Method == http.MethodPatch {
			var body struct {
				Password string `json:"Password"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			curPass = body.Password
			mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
			return
		}
		w.Header().Set("ETag", `"e1"`)
		writeJSON(w, http.StatusOK, map[string]any{
			"@odata.id": "/redfish/v1/AccountService/Accounts/1",
			"Id":        "1",
			"UserName":  "root",
		})
	})
	bmcSrv := httptest.NewServer(mux)
	defer bmcSrv.Close()

	ctx := context.Background()
	dir := directory.NewMemory()
	_, _ = dir.UpsertDevice(ctx, models.DeviceIdentity{
		ID:             "dev-rot",
		BMCIP:          bmcSrv.URL,
		LifecycleState: models.StateActive,
		CredentialRef:  "bmc-dev-rot",
	})
	sec := secrets.NewMemory()
	_ = sec.Put(ctx, "bmc-dev-rot", secrets.Credential{Username: "root", Password: oldPass})

	blobs, _ := blobstore.New(blobstore.Options{Dir: t.TempDir()})
	k, err := primitives.NewKernel(primitives.KernelOptions{
		JobsDir:   t.TempDir(),
		Events:    eventlog.NewMemoryStore(64),
		Blobs:     blobs,
		Directory: dir,
		Secrets:   sec,
	})
	if err != nil {
		t.Fatal(err)
	}
	srv := New(config.Config{}, nil).WithDirectory(dir).WithPrimitives(k)
	h := srv.Handler()

	// 1. Happy path via -from-secret
	start, err := k.StartJob(ctx, primitives.StartJobInput{
		DeviceID:                "dev-rot",
		Intent:                  "rotate password",
		AllowCredentialMutation: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _, _ = k.CancelJob(ctx, start.Job.ID, "done") }()

	secBlob, err := k.BlobPut(ctx, start.Job.ID, "pw.json", []byte(`{"password":"`+newPass+`"}`), true)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/v1/agent/jobs/"+start.Job.ID+"/redfish/rotate-password",
		strings.NewReader(`{"from_secret":"`+secBlob.ID+`"}`))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), oldPass) || strings.Contains(rec.Body.String(), newPass) {
		t.Fatal("password leaked in HTTP response")
	}
	var out primitives.RotatePasswordResult
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || !out.Rotated || out.LatestSeq == 0 {
		t.Fatalf("unexpected body: %s", rec.Body.String())
	}

	// 2. Read-only secrets backend returns 501 Not Implemented.
	kRO, err := primitives.NewKernel(primitives.KernelOptions{
		JobsDir:   t.TempDir(),
		Events:    eventlog.NewMemoryStore(64),
		Blobs:     blobs,
		Directory: dir,
		Secrets:   apiReadOnlySecrets{inner: sec},
	})
	if err != nil {
		t.Fatal(err)
	}
	jRO, err := kRO.StartJob(ctx, primitives.StartJobInput{
		DeviceID:                "dev-rot",
		Intent:                  "rotate ro",
		AllowCredentialMutation: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _, _ = kRO.CancelJob(ctx, jRO.Job.ID, "done") }()

	srvRO := New(config.Config{}, nil).WithDirectory(dir).WithPrimitives(kRO)
	reqRO := httptest.NewRequest(http.MethodPost, "/v1/agent/jobs/"+jRO.Job.ID+"/redfish/rotate-password", strings.NewReader(`{}`))
	recRO := httptest.NewRecorder()
	srvRO.Handler().ServeHTTP(recRO, reqRO)
	if recRO.Code != http.StatusNotImplemented {
		t.Fatalf("read-only status=%d want 501 body=%s", recRO.Code, recRO.Body.String())
	}
}
