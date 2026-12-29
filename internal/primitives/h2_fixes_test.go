// SPDX-License-Identifier: AGPL-3.0-or-later

package primitives_test

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mattcburns/shoal/internal/common/directory"
	"github.com/mattcburns/shoal/internal/common/eventlog"
	"github.com/mattcburns/shoal/internal/common/models"
	"github.com/mattcburns/shoal/internal/common/redfish"
	"github.com/mattcburns/shoal/internal/common/secrets"
	"github.com/mattcburns/shoal/internal/primitives"
)

func TestFlashLockBlocksChassisReset(t *testing.T) {
	ev := eventlog.NewMemoryStore(64)
	defer func() { _ = ev.Close() }()
	kern, err := primitives.NewKernel(primitives.KernelOptions{
		JobsDir: t.TempDir(),
		Events:  ev,
		NewBMC:  func(redfish.Config) (redfish.BMC, error) { return redfish.NewFake(), nil },
	})
	if err != nil {
		t.Fatal(err)
	}

	s1, err := kern.StartJob(t.Context(), primitives.StartJobInput{
		DeviceID:        "ch-node-1",
		BMCEndpoint:     "http://fake",
		Intent:          "chassis reset without disruptive",
		AllowDisruptive: false,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _, _ = kern.CancelJob(t.Context(), s1.Job.ID, "cleanup") }()
	if _, _, err := kern.RedfishRequest(t.Context(), s1.Job.ID, redfish.RawHTTPRequest{
		Method: http.MethodPost,
		Path:   "/redfish/v1/Chassis/1/Actions/Chassis.Reset",
		Body:   []byte(`{"ResetType":"PowerCycle"}`),
	}); !errors.Is(err, primitives.ErrPolicyBlocked) || !strings.Contains(err.Error(), "allow_disruptive") {
		t.Fatalf("expected allow_disruptive policy block for Chassis.Reset, got %v", err)
	}

	s2, err := kern.StartJob(t.Context(), primitives.StartJobInput{
		DeviceID:        "ch-node-2",
		BMCEndpoint:     "http://fake",
		Intent:          "chassis reset under flash lock",
		AllowDisruptive: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _, _ = kern.CancelJob(t.Context(), s2.Job.ID, "cleanup") }()

	if _, _, err := kern.RedfishRequest(t.Context(), s2.Job.ID, redfish.RawHTTPRequest{
		Method: http.MethodPost,
		Path:   "/redfish/v1/UpdateService/Actions/UpdateService.SimpleUpdate",
		Body:   []byte(`{"ImageURI":"http://192.0.2.1/fw.bin"}`),
	}); err != nil {
		t.Fatalf("SimpleUpdate failed: %v", err)
	}
	if _, _, err := kern.RedfishRequest(t.Context(), s2.Job.ID, redfish.RawHTTPRequest{
		Method: http.MethodPost,
		Path:   "/redfish/v1/Chassis/1/Actions/Chassis.Reset",
		Body:   []byte(`{"ResetType":"ForceRestart"}`),
	}); !errors.Is(err, primitives.ErrPolicyBlocked) || !strings.Contains(err.Error(), "flash_lock") {
		t.Fatalf("expected flash_lock policy block for Chassis.Reset, got %v", err)
	}
}

func TestSecretsCachedInvalidatedOnRedfish401(t *testing.T) {
	var mu sync.Mutex
	activePass := "new-pass"
	basicReqCount := 0
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		want := activePass
		mu.Unlock()
		switch r.URL.Path {
		case "/redfish/v1/":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"@odata.id": "/redfish/v1/",
				"Links": map[string]any{
					"Sessions": map[string]any{"@odata.id": "/redfish/v1/SessionService/Sessions"},
				},
			})
		case "/redfish/v1/SessionService/Sessions":
			if r.Method == http.MethodDelete {
				w.WriteHeader(http.StatusNoContent)
				return
			}
			var body map[string]string
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body["Password"] != want {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			w.Header().Set("X-Auth-Token", "tok-1")
			w.Header().Set("Location", "/redfish/v1/SessionService/Sessions/1")
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"@odata.id": "/redfish/v1/SessionService/Sessions/1"})
		case "/redfish/v1/Systems/1":
			mu.Lock()
			basicReqCount++
			n := basicReqCount
			mu.Unlock()
			_, pass, _ := r.BasicAuth()
			if n == 1 || pass != want {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"@odata.id": "/redfish/v1/Systems/1", "PowerState": "On"})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer ts.Close()

	inner := secrets.NewMemory()
	credRef := "bmc-cache-401"
	if err := inner.Put(t.Context(), credRef, secrets.Credential{Username: "admin", Password: "old-pass"}); err != nil {
		t.Fatal(err)
	}
	cached := secrets.NewCached(inner, time.Minute)
	if _, err := cached.Get(t.Context(), credRef); err != nil {
		t.Fatal(err)
	}
	if err := inner.Put(t.Context(), credRef, secrets.Credential{Username: "admin", Password: "new-pass"}); err != nil {
		t.Fatal(err)
	}

	dir := directory.NewMemory()
	devID, err := dir.UpsertDevice(t.Context(), models.DeviceIdentity{
		Name:           "cache-401",
		Serial:         "SN-CACHE-401",
		BMCIP:          "192.0.2.77",
		CredentialRef:  credRef,
		LifecycleState: models.StateAvailable,
	})
	if err != nil {
		t.Fatal(err)
	}
	ev := eventlog.NewMemoryStore(64)
	defer func() { _ = ev.Close() }()
	kern, err := primitives.NewKernel(primitives.KernelOptions{
		JobsDir:   t.TempDir(),
		Events:    ev,
		Directory: dir,
		Secrets:   cached,
		NewBMC:    redfish.NewBMC,
	})
	if err != nil {
		t.Fatal(err)
	}
	started, err := kern.StartJob(t.Context(), primitives.StartJobInput{
		DeviceID:    devID,
		BMCEndpoint: ts.URL,
		Intent:      "test cached 401 retry on open",
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _, _ = kern.CancelJob(t.Context(), started.Job.ID, "cleanup") }()

	if _, _, err := kern.RedfishRequest(t.Context(), started.Job.ID, redfish.RawHTTPRequest{
		Method: http.MethodGet,
		Path:   "/redfish/v1/Systems/1",
	}); err != nil {
		t.Fatalf("expected Open 401 cache invalidation retry to succeed, got %v", err)
	}

	kernBasic, err := primitives.NewKernel(primitives.KernelOptions{
		JobsDir:   t.TempDir(),
		Events:    ev,
		Directory: dir,
		Secrets:   cached,
		AuthMode:  "basic",
		NewBMC:    redfish.NewBMC,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := inner.Put(t.Context(), credRef, secrets.Credential{Username: "admin", Password: "rotated-pass"}); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	activePass = "rotated-pass"
	basicReqCount = 0
	mu.Unlock()
	sb, err := kernBasic.StartJob(t.Context(), primitives.StartJobInput{
		DeviceID:    devID,
		BMCEndpoint: ts.URL,
		Intent:      "test cached 401 retry on raw request",
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _, _ = kernBasic.CancelJob(t.Context(), sb.Job.ID, "cleanup") }()

	resp, _, err := kernBasic.RedfishRequest(t.Context(), sb.Job.ID, redfish.RawHTTPRequest{
		Method: http.MethodGet,
		Path:   "/redfish/v1/Systems/1",
	})
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("expected RawRequest 401 cache invalidation retry to return 200, got err=%v status=%d", err, resp.StatusCode)
	}
}
