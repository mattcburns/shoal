// SPDX-License-Identifier: AGPL-3.0-or-later

package primitives

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mattcburns/shoal/internal/common/blobstore"
	"github.com/mattcburns/shoal/internal/common/eventlog"
	"github.com/mattcburns/shoal/internal/common/redfish"
)

func newPushTestKernel(t *testing.T, bs *blobstore.Store) *Kernel {
	t.Helper()
	k, err := NewKernel(KernelOptions{
		JobsDir: t.TempDir(),
		Events:  eventlog.NewMemoryStore(256),
		Blobs:   bs,
		NewBMC:  redfish.NewBMC,
	})
	if err != nil {
		t.Fatalf("NewKernel: %v", err)
	}
	return k
}

func putTestBlob(t *testing.T, bs *blobstore.Store, content string) string {
	t.Helper()
	meta, err := bs.Put(context.Background(), blobstore.PutRequest{
		Filename: "fw.bin",
		Data:     []byte(content),
	})
	if err != nil {
		t.Fatalf("blobstore.Put: %v", err)
	}
	return meta.ID
}

func TestPushFirmwareGateDenialAndMissingBlob(t *testing.T) {
	ctx := context.Background()
	bs, err := blobstore.New(blobstore.Options{Dir: t.TempDir()})
	if err != nil {
		t.Fatalf("blobstore.New: %v", err)
	}
	blobID := putTestBlob(t, bs, "firmware-bytes")
	k := newPushTestKernel(t, bs)

	// Job without allow_disruptive -> policy_blocked.
	resNoDisrupt, err := k.StartJob(ctx, StartJobInput{
		DeviceID:        "dev-nodisrupt",
		BMCEndpoint:     "http://127.0.0.1:1",
		Intent:          "push-test",
		AllowDisruptive: false,
	})
	if err != nil {
		t.Fatalf("StartJob: %v", err)
	}
	if _, err := k.PushFirmware(ctx, resNoDisrupt.Job.ID, blobID, nil); !errors.Is(err, ErrPolicyBlocked) {
		t.Fatalf("expected ErrPolicyBlocked without allow_disruptive, got: %v", err)
	}
	j, _ := k.GetJob(resNoDisrupt.Job.ID)
	if j.FlashLock {
		t.Fatalf("flash_lock must not be set on policy denial")
	}

	// Job with allow_disruptive but missing blob -> ErrNotFound.
	resDisrupt, err := k.StartJob(ctx, StartJobInput{
		DeviceID:        "dev-missingblob",
		BMCEndpoint:     "http://127.0.0.1:1",
		Intent:          "push-test",
		AllowDisruptive: true,
	})
	if err != nil {
		t.Fatalf("StartJob: %v", err)
	}
	if _, err := k.PushFirmware(ctx, resDisrupt.Job.ID, "sha256:doesnotexist", nil); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound for missing blob, got: %v", err)
	}
	j2, _ := k.GetJob(resDisrupt.Job.ID)
	if j2.FlashLock {
		t.Fatalf("flash_lock must not be set when blob is missing")
	}
}

func TestPushFirmwareSuccessLockBlocksResetAndWaitTaskReleases(t *testing.T) {
	ctx := context.Background()
	const taskURI = "/redfish/v1/TaskService/Tasks/77"

	mux := http.NewServeMux()
	mux.HandleFunc("/redfish/v1/", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"@odata.id":     "/redfish/v1/",
			"UpdateService": map[string]any{"@odata.id": "/redfish/v1/UpdateService"},
		})
	})
	mux.HandleFunc("/redfish/v1/UpdateService", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"@odata.id":            "/redfish/v1/UpdateService",
			"MultipartHttpPushUri": "/redfish/v1/UpdateService/upload",
		})
	})
	mux.HandleFunc("/redfish/v1/UpdateService/upload", func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Location", taskURI)
		w.WriteHeader(http.StatusAccepted)
	})
	mux.HandleFunc(taskURI, func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"@odata.id":       taskURI,
			"Id":              "77",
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
	blobID := putTestBlob(t, bs, "firmware-image-payload")
	k := newPushTestKernel(t, bs)

	res, err := k.StartJob(ctx, StartJobInput{
		DeviceID:        "dev-push-ok",
		BMCEndpoint:     srv.URL,
		BMCUsername:     "admin",
		BMCPassword:     "pass",
		Intent:          "flash-bmc",
		AllowDisruptive: true,
	})
	if err != nil {
		t.Fatalf("StartJob: %v", err)
	}
	jobID := res.Job.ID

	pushRes, err := k.PushFirmware(ctx, jobID, blobID, []string{"/redfish/v1/Managers/1"})
	if err != nil {
		t.Fatalf("PushFirmware: %v", err)
	}
	if pushRes.TaskURI != taskURI {
		t.Fatalf("TaskURI = %q, want %q", pushRes.TaskURI, taskURI)
	}

	// FlashLock must be held with FlashTaskURI == taskURI, and PlanLedger note recorded.
	j, err := k.GetJob(jobID)
	if err != nil {
		t.Fatalf("GetJob: %v", err)
	}
	if !j.FlashLock || j.FlashTaskURI != taskURI {
		t.Fatalf("FlashLock=%v FlashTaskURI=%q, want true / %q", j.FlashLock, j.FlashTaskURI, taskURI)
	}
	if len(j.Plan.ReplanLog) == 0 || !strings.Contains(j.Plan.ReplanLog[len(j.Plan.ReplanLog)-1].Rationale, blobID) {
		t.Fatalf("expected PlanLedger note referencing blobID, got %+v", j.Plan.ReplanLog)
	}

	// ComputerSystem.Reset must be refused while flash_lock is active.
	_, _, err = k.RedfishRequest(ctx, jobID, redfish.RawHTTPRequest{
		Method: http.MethodPost,
		Path:   "/redfish/v1/Systems/1/Actions/ComputerSystem.Reset",
		Body:   json.RawMessage(`{"ResetType":"ForceRestart"}`),
	})
	if !errors.Is(err, ErrPolicyBlocked) {
		t.Fatalf("expected ErrPolicyBlocked on Reset during flash_lock, got: %v", err)
	}

	// CompleteJob must also be refused while flash_lock is active.
	if _, err := k.CompleteJob(ctx, jobID, "done", false); !errors.Is(err, ErrPolicyBlocked) {
		t.Fatalf("expected ErrPolicyBlocked on CompleteJob during flash_lock, got: %v", err)
	}

	// RedfishWaitTask on the returned task URI completes and releases flash_lock.
	waitRes, err := k.RedfishWaitTask(ctx, jobID, taskURI, false, 10*time.Second)
	if err != nil {
		t.Fatalf("RedfishWaitTask: %v", err)
	}
	if st, _ := waitRes["TaskState"].(string); st != "Completed" {
		t.Fatalf("TaskState = %q, want Completed (full=%+v)", st, waitRes)
	}
	jAfter, _ := k.GetJob(jobID)
	if jAfter.FlashLock || jAfter.FlashTaskURI != "" {
		t.Fatalf("expected flash_lock cleared after WaitTask, got FlashLock=%v FlashTaskURI=%q", jAfter.FlashLock, jAfter.FlashTaskURI)
	}
}

func TestPushFirmwareFailureReleasesLockAndConcurrentWaitPreservesSentinel(t *testing.T) {
	ctx := context.Background()
	const otherTaskURI = "/redfish/v1/TaskService/Tasks/other"

	uploadStarted := make(chan struct{})
	releaseUpload := make(chan struct{})
	var startOnce sync.Once

	mux := http.NewServeMux()
	mux.HandleFunc("/redfish/v1/", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"@odata.id":     "/redfish/v1/",
			"UpdateService": map[string]any{"@odata.id": "/redfish/v1/UpdateService"},
		})
	})
	mux.HandleFunc("/redfish/v1/UpdateService", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"@odata.id":            "/redfish/v1/UpdateService",
			"MultipartHttpPushUri": "/redfish/v1/UpdateService/upload",
		})
	})
	mux.HandleFunc("/redfish/v1/UpdateService/upload", func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		startOnce.Do(func() { close(uploadStarted) })
		<-releaseUpload
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte("license required"))
	})
	mux.HandleFunc(otherTaskURI, func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"@odata.id":       otherTaskURI,
			"Id":              "other",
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
	blobID := putTestBlob(t, bs, string(bytes.Repeat([]byte("A"), 1024)))
	k := newPushTestKernel(t, bs)

	res, err := k.StartJob(ctx, StartJobInput{
		DeviceID:        "dev-push-fail",
		BMCEndpoint:     srv.URL,
		BMCUsername:     "admin",
		BMCPassword:     "pass",
		Intent:          "flash-bmc-fail",
		AllowDisruptive: true,
	})
	if err != nil {
		t.Fatalf("StartJob: %v", err)
	}
	jobID := res.Job.ID

	pushErrCh := make(chan error, 1)
	go func() {
		_, perr := k.PushFirmware(ctx, jobID, blobID, nil)
		pushErrCh <- perr
	}()

	// Wait until the upload is in flight, then verify sentinel is set.
	<-uploadStarted
	jMid, _ := k.GetJob(jobID)
	if !jMid.FlashLock || jMid.FlashTaskURI != pushPendingFlashURI {
		t.Fatalf("mid-stream FlashLock=%v FlashTaskURI=%q, want true / %q", jMid.FlashLock, jMid.FlashTaskURI, pushPendingFlashURI)
	}

	// Concurrent RedfishWaitTask for ANOTHER URI must NOT clear "push-pending".
	if _, err := k.RedfishWaitTask(ctx, jobID, otherTaskURI, false, 5*time.Second); err != nil {
		t.Fatalf("RedfishWaitTask(other): %v", err)
	}
	jAfterOther, _ := k.GetJob(jobID)
	if !jAfterOther.FlashLock || jAfterOther.FlashTaskURI != pushPendingFlashURI {
		t.Fatalf("other WaitTask dropped sentinel: FlashLock=%v FlashTaskURI=%q", jAfterOther.FlashLock, jAfterOther.FlashTaskURI)
	}

	// Let the upload fail (403) -> flash_lock must be released cleanly with no sentinel left behind.
	close(releaseUpload)
	pushErr := <-pushErrCh
	if pushErr == nil || !errors.Is(pushErr, ErrHardware) {
		t.Fatalf("expected ErrHardware on 403 push, got: %v", pushErr)
	}
	jFinal, _ := k.GetJob(jobID)
	if jFinal.FlashLock || jFinal.FlashTaskURI != "" {
		t.Fatalf("expected lock released after push failure, got FlashLock=%v FlashTaskURI=%q", jFinal.FlashLock, jFinal.FlashTaskURI)
	}
}
