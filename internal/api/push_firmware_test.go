// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/mattcburns/shoal/internal/common/blobstore"
	"github.com/mattcburns/shoal/internal/common/config"
	"github.com/mattcburns/shoal/internal/common/eventlog"
	"github.com/mattcburns/shoal/internal/common/redfish"
	"github.com/mattcburns/shoal/internal/primitives"
)

func TestAgentRedfishPushFirmwareAPI(t *testing.T) {
	ctx := context.Background()
	bmcMux := http.NewServeMux()
	bmcMux.HandleFunc("/redfish/v1/", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"@odata.id":     "/redfish/v1/",
			"UpdateService": map[string]any{"@odata.id": "/redfish/v1/UpdateService"},
		})
	})
	bmcMux.HandleFunc("/redfish/v1/UpdateService", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"@odata.id":            "/redfish/v1/UpdateService",
			"MultipartHttpPushUri": "/redfish/v1/UpdateService/upload",
		})
	})
	bmcMux.HandleFunc("/redfish/v1/UpdateService/upload", func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Location", "/redfish/v1/TaskService/Tasks/55")
		w.WriteHeader(http.StatusAccepted)
	})
	bmcSrv := httptest.NewServer(bmcMux)
	defer bmcSrv.Close()

	bs, err := blobstore.New(blobstore.Options{Dir: t.TempDir()})
	if err != nil {
		t.Fatalf("blobstore.New: %v", err)
	}
	meta, err := bs.Put(ctx, blobstore.PutRequest{Filename: "fw.bin", Data: []byte("fw-payload")})
	if err != nil {
		t.Fatalf("blobstore.Put: %v", err)
	}

	k, err := primitives.NewKernel(primitives.KernelOptions{
		JobsDir: t.TempDir(),
		Events:  eventlog.NewMemoryStore(64),
		Blobs:   bs,
		NewBMC:  redfish.NewBMC,
	})
	if err != nil {
		t.Fatalf("NewKernel: %v", err)
	}
	res, err := k.StartJob(ctx, primitives.StartJobInput{
		DeviceID:        "dev-api-push",
		BMCEndpoint:     bmcSrv.URL,
		BMCUsername:     "admin",
		BMCPassword:     "pass",
		Intent:          "flash",
		AllowDisruptive: true,
	})
	if err != nil {
		t.Fatalf("StartJob: %v", err)
	}

	srv := New(config.Config{}, slog.Default())
	srv.WithPrimitives(k)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	body, _ := json.Marshal(map[string]any{
		"blob_id": meta.ID,
		"targets": []string{"/redfish/v1/Managers/1"},
	})
	resp, err := http.Post(ts.URL+"/v1/agent/jobs/"+res.Job.ID+"/redfish/push-firmware", "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatalf("POST push-firmware: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("status = %d, body = %s", resp.StatusCode, string(b))
	}
	var out primitives.PushFirmwareResult
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if out.TaskURI != "/redfish/v1/TaskService/Tasks/55" || out.LatestSeq == 0 {
		t.Fatalf("unexpected response: %+v", out)
	}

	// Policy denial returns 403.
	resNoDisrupt, err := k.StartJob(ctx, primitives.StartJobInput{
		DeviceID:        "dev-api-nodisrupt",
		BMCEndpoint:     bmcSrv.URL,
		Intent:          "flash",
		AllowDisruptive: false,
	})
	if err != nil {
		t.Fatalf("StartJob 2: %v", err)
	}
	resp2, err := http.Post(ts.URL+"/v1/agent/jobs/"+resNoDisrupt.Job.ID+"/redfish/push-firmware", "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatalf("POST push-firmware 2: %v", err)
	}
	defer resp2.Body.Close()
	if resp2.StatusCode != http.StatusForbidden {
		t.Fatalf("status without allow_disruptive = %d, want 403", resp2.StatusCode)
	}
}
