// SPDX-License-Identifier: AGPL-3.0-or-later

package script

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/mattcburns/shoal/internal/common/blobstore"
	"github.com/mattcburns/shoal/internal/common/directory"
	"github.com/mattcburns/shoal/internal/common/eventlog"
	"github.com/mattcburns/shoal/internal/common/models"
	"github.com/mattcburns/shoal/internal/primitives"
)

func TestValidatePushFirmwareScript(t *testing.T) {
	makePkg := func(allowDisruptive bool) Package {
		return Package{
			Script: Script{
				Schema:        SchemaURI,
				SchemaVersion: SchemaVersion,
				ID:            "push-bmc-fw",
				Version:       "1.0.0",
				Title:         "Push BMC firmware",
				Capabilities:  Capabilities{AllowDisruptive: allowDisruptive},
				Params: map[string]ParamSpec{
					"fw_blob": {Type: "string", Required: true},
				},
				Steps: []Step{
					{
						ID:        "push",
						Title:     "Push firmware blob",
						Primitive: "redfish.push-firmware",
						With: map[string]any{
							"blob_id": "{{param.fw_blob}}",
							"targets": []any{"/redfish/v1/Managers/1"},
						},
						Register: map[string]string{"task_uri": "$.task_uri"},
					},
					{
						ID:        "wait",
						Title:     "Wait for flash task",
						Primitive: "redfish.wait-task",
						With:      map[string]any{"task_uri": "{{var.task_uri}}"},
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

	if errs := Validate(makePkg(true)); len(errs) != 0 {
		t.Fatalf("expected valid script, got errors: %v", errs)
	}
	errs := Validate(makePkg(false))
	if len(errs) == 0 || !strings.Contains(strings.Join(errs, "; "), "allow_disruptive") {
		t.Fatalf("expected allow_disruptive error, got: %v", errs)
	}
}

func TestRunnerPushFirmwareThenWaitTask(t *testing.T) {
	ctx := context.Background()
	const taskURI = "/redfish/v1/TaskService/Tasks/88"

	var mu sync.Mutex
	var order []string

	writeJSON := func(w http.ResponseWriter, v any) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(v)
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/redfish/v1/", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, map[string]any{
			"@odata.id":     "/redfish/v1/",
			"Systems":       map[string]any{"@odata.id": "/redfish/v1/Systems"},
			"Managers":      map[string]any{"@odata.id": "/redfish/v1/Managers"},
			"UpdateService": map[string]any{"@odata.id": "/redfish/v1/UpdateService"},
		})
	})
	mux.HandleFunc("/redfish/v1/Systems", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, map[string]any{"Members": []any{map[string]any{"@odata.id": "/redfish/v1/Systems/1"}}})
	})
	mux.HandleFunc("/redfish/v1/Systems/1", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, map[string]any{
			"@odata.id": "/redfish/v1/Systems/1",
			"Id":        "1",
			"Boot":      map[string]any{"BootSourceOverrideEnabled": "Disabled"},
		})
	})
	mux.HandleFunc("/redfish/v1/Managers", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, map[string]any{"Members": []any{map[string]any{"@odata.id": "/redfish/v1/Managers/1"}}})
	})
	mux.HandleFunc("/redfish/v1/Managers/1", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, map[string]any{
			"@odata.id":    "/redfish/v1/Managers/1",
			"Id":           "1",
			"VirtualMedia": map[string]any{"@odata.id": "/redfish/v1/Managers/1/VirtualMedia"},
		})
	})
	mux.HandleFunc("/redfish/v1/Managers/1/VirtualMedia", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, map[string]any{"Members": []any{}})
	})
	mux.HandleFunc("/redfish/v1/UpdateService", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, map[string]any{
			"@odata.id":            "/redfish/v1/UpdateService",
			"MultipartHttpPushUri": "/redfish/v1/UpdateService/upload",
		})
	})
	mux.HandleFunc("/redfish/v1/UpdateService/upload", func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		mu.Lock()
		order = append(order, "push")
		mu.Unlock()
		w.Header().Set("Location", taskURI)
		w.WriteHeader(http.StatusAccepted)
	})
	mux.HandleFunc(taskURI, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		order = append(order, "wait")
		mu.Unlock()
		writeJSON(w, map[string]any{
			"@odata.id":       taskURI,
			"Id":              "88",
			"TaskState":       "Completed",
			"TaskStatus":      "OK",
			"PercentComplete": 100,
		})
	})

	srv := httptest.NewServer(mux)
	defer srv.Close()

	bs, err := blobstore.New(blobstore.Options{Dir: t.TempDir()})
	if err != nil {
		t.Fatalf("blobstore.New: %v", err)
	}
	meta, err := bs.Put(ctx, blobstore.PutRequest{Filename: "bmc.fwpkg", Data: []byte("firmware-data")})
	if err != nil {
		t.Fatalf("blobstore.Put: %v", err)
	}

	dirStore := directory.NewMemory()
	if _, err := dirStore.UpsertDevice(ctx, models.DeviceIdentity{
		ID:             "dev-script-push",
		BMCIP:          srv.URL,
		LifecycleState: models.StateDiscovered,
	}); err != nil {
		t.Fatalf("UpsertDevice: %v", err)
	}

	k, err := primitives.NewKernel(primitives.KernelOptions{
		JobsDir:            t.TempDir(),
		Events:             eventlog.NewMemoryStore(128),
		Blobs:              bs,
		Directory:          dirStore,
		DefaultBMCUsername: "admin",
		DefaultBMCPassword: "pass",
	})
	if err != nil {
		t.Fatalf("NewKernel: %v", err)
	}

	st, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	pkg := Package{
		Script: Script{
			Schema:        SchemaURI,
			SchemaVersion: SchemaVersion,
			ID:            "push-bmc-fw",
			Version:       "1.0.0",
			Title:         "Push BMC firmware",
			Capabilities:  Capabilities{AllowDisruptive: true},
			Params: map[string]ParamSpec{
				"fw_blob": {Type: "string", Required: true},
			},
			Steps: []Step{
				{
					ID:        "push",
					Title:     "Push firmware blob",
					Primitive: "redfish.push-firmware",
					With: map[string]any{
						"blob_id": "{{param.fw_blob}}",
						"targets": []any{"/redfish/v1/Managers/1"},
					},
					Register: map[string]string{"task_uri": "$.task_uri"},
				},
				{
					ID:        "wait",
					Title:     "Wait for flash task",
					Primitive: "redfish.wait-task",
					With:      map[string]any{"task_uri": "{{var.task_uri}}"},
				},
				{
					ID:        "hygiene",
					Title:     "Verify BMC hygiene",
					Primitive: "verify.bmc-hygiene",
				},
			},
		},
	}
	if _, err := st.Save(pkg); err != nil {
		t.Fatalf("Save: %v", err)
	}

	runner := &Runner{Store: st, Kernel: k}
	res, err := runner.Run(ctx, RunRequest{
		ScriptID: "push-bmc-fw",
		DeviceID: "dev-script-push",
		Params:   map[string]any{"fw_blob": meta.ID},
	})
	if err != nil {
		t.Fatalf("Runner.Run: %v", err)
	}
	if res.Status != "completed" {
		t.Fatalf("Status = %q, want completed (res=%+v)", res.Status, res)
	}
	if res.Vars["task_uri"] != taskURI {
		t.Fatalf("Vars[task_uri] = %q, want %q", res.Vars["task_uri"], taskURI)
	}
	mu.Lock()
	gotOrder := strings.Join(order, ",")
	mu.Unlock()
	if gotOrder != "push,wait" {
		t.Fatalf("execution order = %q, want push,wait", gotOrder)
	}
}
