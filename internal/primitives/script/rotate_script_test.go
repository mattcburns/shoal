// SPDX-License-Identifier: AGPL-3.0-or-later

package script

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/mattcburns/shoal/internal/common/blobstore"
	"github.com/mattcburns/shoal/internal/common/directory"
	"github.com/mattcburns/shoal/internal/common/eventlog"
	"github.com/mattcburns/shoal/internal/common/models"
	"github.com/mattcburns/shoal/internal/common/secrets"
	"github.com/mattcburns/shoal/internal/primitives"
)

func TestValidateRotatePasswordScript(t *testing.T) {
	base := func(allowCred bool) Package {
		return Package{
			Script: Script{
				Schema:        SchemaURI,
				SchemaVersion: SchemaVersion,
				ID:            "rotate-bmc",
				Version:       "1.0.0",
				Title:         "Rotate BMC password",
				Capabilities:  Capabilities{AllowCredentialMutation: allowCred},
				Steps: []Step{
					{
						ID:        "rotate",
						Title:     "Rotate password",
						Primitive: "redfish.rotate-password",
						With:      map[string]any{"generate": true, "length": 20},
						Register:  map[string]string{"rotated": "$.rotated"},
					},
					{
						ID:        "hygiene",
						Title:     "Verify BMC hygiene",
						Primitive: "verify.bmc-hygiene",
					},
				},
			},
		}
	}

	if errs := Validate(base(true)); len(errs) != 0 {
		t.Fatalf("expected valid script, got errors: %v", errs)
	}
	errs := Validate(base(false))
	if len(errs) == 0 || !strings.Contains(strings.Join(errs, "; "), "allow_credential_mutation") {
		t.Fatalf("expected allow_credential_mutation error, got: %v", errs)
	}
}

func TestRunnerRotatePasswordScript(t *testing.T) {
	const oldPass = "OldScriptPass-11!"
	var mu sync.Mutex
	curPass := oldPass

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
	writeJSON := func(w http.ResponseWriter, v any) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(v)
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/redfish/v1/", func(w http.ResponseWriter, r *http.Request) {
		if !check(w, r) {
			return
		}
		writeJSON(w, map[string]any{
			"@odata.id":      "/redfish/v1/",
			"Systems":        map[string]any{"@odata.id": "/redfish/v1/Systems"},
			"Managers":       map[string]any{"@odata.id": "/redfish/v1/Managers"},
			"AccountService": map[string]any{"@odata.id": "/redfish/v1/AccountService"},
		})
	})
	mux.HandleFunc("/redfish/v1/Systems", func(w http.ResponseWriter, r *http.Request) {
		if !check(w, r) {
			return
		}
		writeJSON(w, map[string]any{"Members": []any{map[string]any{"@odata.id": "/redfish/v1/Systems/1"}}})
	})
	mux.HandleFunc("/redfish/v1/Systems/1", func(w http.ResponseWriter, r *http.Request) {
		if !check(w, r) {
			return
		}
		writeJSON(w, map[string]any{
			"@odata.id": "/redfish/v1/Systems/1",
			"Id":        "1",
			"Name":      "System.1",
			"Boot":      map[string]any{"BootSourceOverrideEnabled": "Disabled", "BootSourceOverrideTarget": "Hdd"},
		})
	})
	mux.HandleFunc("/redfish/v1/Managers", func(w http.ResponseWriter, r *http.Request) {
		if !check(w, r) {
			return
		}
		writeJSON(w, map[string]any{"Members": []any{}})
	})
	mux.HandleFunc("/redfish/v1/AccountService", func(w http.ResponseWriter, r *http.Request) {
		if !check(w, r) {
			return
		}
		writeJSON(w, map[string]any{"Accounts": map[string]any{"@odata.id": "/redfish/v1/AccountService/Accounts"}})
	})
	mux.HandleFunc("/redfish/v1/AccountService/Accounts", func(w http.ResponseWriter, r *http.Request) {
		if !check(w, r) {
			return
		}
		writeJSON(w, map[string]any{"Members": []any{map[string]any{"@odata.id": "/redfish/v1/AccountService/Accounts/1"}}})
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
		writeJSON(w, map[string]any{"@odata.id": "/redfish/v1/AccountService/Accounts/1", "Id": "1", "UserName": "root"})
	})

	bmcSrv := httptest.NewServer(mux)
	defer bmcSrv.Close()

	ctx := context.Background()
	dir := directory.NewMemory()
	_, _ = dir.UpsertDevice(ctx, models.DeviceIdentity{
		ID:             "node-sc-rot",
		BMCIP:          bmcSrv.URL,
		LifecycleState: models.StateActive,
		CredentialRef:  "bmc-sc-rot",
	})
	sec := secrets.NewMemory()
	_ = sec.Put(ctx, "bmc-sc-rot", secrets.Credential{Username: "root", Password: oldPass})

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
	st, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Save(Package{
		Script: Script{
			Schema:        SchemaURI,
			SchemaVersion: SchemaVersion,
			ID:            "rotate-bmc",
			Version:       "1.0.0",
			Title:         "Rotate BMC password",
			Capabilities:  Capabilities{AllowCredentialMutation: true},
			Steps: []Step{
				{
					ID:        "rotate",
					Title:     "Rotate password",
					Primitive: "redfish.rotate-password",
					With:      map[string]any{"generate": true, "length": 22},
					Register:  map[string]string{"rotated": "$.rotated"},
				},
				{
					ID:        "hygiene",
					Title:     "Verify BMC hygiene",
					Primitive: "verify.bmc-hygiene",
				},
			},
		},
	}); err != nil {
		t.Fatal(err)
	}

	runner := &Runner{Store: st, Kernel: k, Secrets: sec}
	res, err := runner.Run(ctx, RunRequest{
		ScriptID: "rotate-bmc",
		DeviceID: "node-sc-rot",
	})
	if err != nil {
		t.Fatalf("runner.Run: %v", err)
	}
	if res.Status != "completed" || res.Vars["rotated"] != "true" {
		t.Fatalf("unexpected RunResult: %+v", res)
	}
	got, err := sec.Get(ctx, "bmc-sc-rot")
	if err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	finalBMC := curPass
	mu.Unlock()
	if got.Password != finalBMC || got.Password == oldPass || len(got.Password) != 22 {
		t.Fatalf("stored password not updated cleanly (len=%d)", len(got.Password))
	}
	rawRes, _ := json.Marshal(res)
	if strings.Contains(string(rawRes), oldPass) || strings.Contains(string(rawRes), got.Password) {
		t.Fatal("password leaked into RunResult")
	}
}
