// SPDX-License-Identifier: AGPL-3.0-or-later

package primitives_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mattcburns/shoal/internal/common/blobstore"
	"github.com/mattcburns/shoal/internal/common/directory"
	"github.com/mattcburns/shoal/internal/common/eventlog"
	"github.com/mattcburns/shoal/internal/common/models"
	"github.com/mattcburns/shoal/internal/common/redfish"
	"github.com/mattcburns/shoal/internal/common/seediso"
	"github.com/mattcburns/shoal/internal/primitives"
)

type h5VisoReg struct {
	isos map[string]*seediso.VirtualISO
}

func (r *h5VisoReg) RegisterObserved(name string, iso *seediso.VirtualISO, _ func(int64, int)) {
	r.isos[name] = iso
}

func (r *h5VisoReg) Unregister(name string) {
	if iso := r.isos[name]; iso != nil {
		_ = iso.Close()
	}
	delete(r.isos, name)
}

func (r *h5VisoReg) ActiveCount() int { return len(r.isos) }

func TestH5OrphanFlashTaskReattach(t *testing.T) {
	taskState := "Completed"
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/redfish/v1/":
			_ = json.NewEncoder(w).Encode(map[string]any{"@odata.id": "/redfish/v1/"})
		case "/redfish/v1/TaskService/Tasks/77":
			_ = json.NewEncoder(w).Encode(map[string]any{"@odata.id": r.URL.Path, "TaskState": taskState})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer ts.Close()

	runCase := func(name, state string, wantLocked bool) {
		t.Run(name, func(t *testing.T) {
			taskState = state
			jobStore := primitives.NewMemoryJobStore()
			dir := directory.NewMemory()
			_, _ = dir.UpsertDevice(t.Context(), models.DeviceIdentity{ID: "fl-dev", BMCIP: ts.URL, LifecycleState: models.StateAvailable})
			ev1 := eventlog.NewMemoryStore(64)
			defer func() { _ = ev1.Close() }()
			k1, err := primitives.NewKernel(primitives.KernelOptions{
				JobsDir:   t.TempDir(),
				JobStore:  jobStore,
				Events:    ev1,
				Directory: dir,
				AuthMode:  "basic",
				NewBMC:    redfish.NewBMC,
			})
			if err != nil {
				t.Fatal(err)
			}
			started, err := k1.StartJob(t.Context(), primitives.StartJobInput{DeviceID: "fl-dev", BMCEndpoint: ts.URL, Intent: "flash", AllowDisruptive: true})
			if err != nil {
				t.Fatal(err)
			}
			if resp, _, err := k1.RedfishRequest(t.Context(), started.Job.ID, redfish.RawHTTPRequest{
				Method: http.MethodPost,
				Path:   "/redfish/v1/UpdateService/Actions/UpdateService.SimpleUpdate",
				Body:   []byte(`{"Targets":["/redfish/v1/Managers/1"]}`),
			}); err != nil || resp.StatusCode != http.StatusNotFound {
				t.Fatalf("expected 404 from test server SimpleUpdate, got status=%d err=%v", resp.StatusCode, err)
			}
			jSnap, _ := k1.GetJob(started.Job.ID)
			jSnap.FlashLock = true
			jSnap.FlashTaskURI = "/redfish/v1/TaskService/Tasks/77"
			_ = jobStore.SaveJob(jSnap)

			ev2 := eventlog.NewMemoryStore(64)
			defer func() { _ = ev2.Close() }()
			k2, err := primitives.NewKernel(primitives.KernelOptions{
				JobsDir:   t.TempDir(),
				JobStore:  jobStore,
				Events:    ev2,
				Directory: dir,
				AuthMode:  "basic",
				NewBMC:    redfish.NewBMC,
			})
			if err != nil {
				t.Fatal(err)
			}
			if got := k2.ReconcileOrphans(t.Context()); got != 1 {
				t.Fatalf("reconciled=%d want 1", got)
			}
			after, _ := k2.GetJob(started.Job.ID)
			if after.FlashLock != wantLocked {
				t.Fatalf("FlashLock=%v want %v", after.FlashLock, wantLocked)
			}
			if k2.HasWatch("fl-dev") != wantLocked {
				t.Fatalf("HasWatch=%v want %v", k2.HasWatch("fl-dev"), wantLocked)
			}
		})
	}

	runCase("completed_releases_lock", "Completed", false)
	runCase("running_preserves_lock", "Running", true)
}

func TestH5BMCOnlyUpdateGateAndISODebugDump(t *testing.T) {
	dir := directory.NewMemory()
	_, _ = dir.UpsertDevice(t.Context(), models.DeviceIdentity{ID: "act-1", BMCIP: "http://fake", LifecycleState: models.StateActive})
	ev := eventlog.NewMemoryStore(64)
	defer func() { _ = ev.Close() }()
	blobs, err := blobstore.New(blobstore.Options{Dir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	var logBuf bytes.Buffer
	log := slog.New(slog.NewJSONHandler(&logBuf, nil))
	debugDir := t.TempDir()
	reg := &h5VisoReg{isos: make(map[string]*seediso.VirtualISO)}
	kern, err := primitives.NewKernel(primitives.KernelOptions{
		Log:         log,
		JobsDir:     t.TempDir(),
		Events:      ev,
		Blobs:       blobs,
		Directory:   dir,
		VirtualISOs: reg,
		ISOBaseURL:  "http://192.0.2.1:8088/iso",
		ISODebugDir: debugDir,
		NewBMC:      func(redfish.Config) (redfish.BMC, error) { return redfish.NewFake(), nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	started, err := kern.StartJob(t.Context(), primitives.StartJobInput{DeviceID: "act-1", Intent: "bmc update", AllowDisruptive: false})
	if err != nil {
		t.Fatalf("expected non-disruptive job start allowed on active host: %v", err)
	}
	defer func() { _, _ = kern.CancelJob(t.Context(), started.Job.ID, "cleanup") }()

	if _, _, err := kern.RedfishRequest(t.Context(), started.Job.ID, redfish.RawHTTPRequest{
		Method: http.MethodPost,
		Path:   "/redfish/v1/UpdateService/Actions/UpdateService.SimpleUpdate",
		Body:   []byte(`{"Targets":["/redfish/v1/Systems/1"]}`),
	}); !errors.Is(err, primitives.ErrPolicyBlocked) {
		t.Fatalf("expected Systems SimpleUpdate blocked without allow_disruptive, got %v", err)
	}

	if _, _, err := kern.RedfishRequest(t.Context(), started.Job.ID, redfish.RawHTTPRequest{
		Method: http.MethodPost,
		Path:   "/redfish/v1/UpdateService/Actions/UpdateService.SimpleUpdate",
		Body:   []byte(`{"Targets":["/redfish/v1/Managers/1"]}`),
	}); err != nil {
		t.Fatalf("expected Managers-only SimpleUpdate allowed without allow_disruptive, got %v", err)
	}

	res, err := kern.ComposeISO(t.Context(), primitives.ComposeISORequest{
		JobID:       started.Job.ID,
		Base:        "empty",
		VolumeLabel: "DBGISO",
		Overlays:    []primitives.OverlaySpec{{ISOPath: "CFG.TXT", InlineText: "pw={{secret:bmc-pass}}"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(debugDir, res.Mount.MountID+".iso")); err != nil {
		t.Fatalf("expected debug ISO dump: %v", err)
	}
	if _, err := os.Stat(filepath.Join(debugDir, res.Mount.MountID+".map.json")); err != nil {
		t.Fatalf("expected debug map dump: %v", err)
	}
	if !strings.Contains(logBuf.String(), "SHOAL_ISO_DEBUG_DIR enabled on job with interpolated secrets") {
		t.Fatalf("expected secret warning in logs, got %s", logBuf.String())
	}

	kern.MarkDeviceFailed(t.Context(), "act-1")
	dev, _ := dir.GetDevice(t.Context(), "act-1")
	if dev.LifecycleState != models.StateFailed {
		t.Fatalf("expected device state=failed, got %q", dev.LifecycleState)
	}
}
