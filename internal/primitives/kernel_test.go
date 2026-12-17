// SPDX-License-Identifier: AGPL-3.0-or-later

package primitives

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"sync"
	"testing"
	"time"

	"github.com/mattcburns/shoal/internal/common/blobstore"
	"github.com/mattcburns/shoal/internal/common/eventlog"
	"github.com/mattcburns/shoal/internal/common/redfish"
	"github.com/mattcburns/shoal/internal/common/seediso"
	"github.com/mattcburns/shoal/internal/primitives/guidance"
)

type testVisoReg struct {
	mu      sync.Mutex
	isos    map[string]*seediso.VirtualISO
	hooks   map[string]func(int64, int)
}

func newTestVisoReg() *testVisoReg {
	return &testVisoReg{
		isos:  map[string]*seediso.VirtualISO{},
		hooks: map[string]func(int64, int){},
	}
}

func (r *testVisoReg) RegisterObserved(name string, iso *seediso.VirtualISO, onRead func(int64, int)) {
	r.mu.Lock()
	r.isos[name] = iso
	r.hooks[name] = onRead
	r.mu.Unlock()
}

func (r *testVisoReg) Unregister(name string) {
	r.mu.Lock()
	delete(r.isos, name)
	delete(r.hooks, name)
	r.mu.Unlock()
}

func (r *testVisoReg) simulateBMCRead(t *testing.T, name string) {
	t.Helper()
	r.mu.Lock()
	iso := r.isos[name]
	hook := r.hooks[name]
	r.mu.Unlock()
	if iso == nil {
		t.Fatalf("mount %s not registered", name)
	}
	rd := iso.NewReader()
	defer rd.Close()
	buf := make([]byte, 2048)
	_, _ = rd.Seek(16*2048, io.SeekStart)
	n, err := rd.Read(buf)
	if err != nil {
		t.Fatalf("read sector 16: %v", err)
	}
	if hook != nil {
		hook(16*2048, n)
	}
}

func TestKernelEndToEndSafetyLeaseEventsVerificationAndGuidance(t *testing.T) {
	ctx := context.Background()
	fakeBMC := redfish.NewFake()
	fakeBMC.Systems[0].Manufacturer = "Dell Inc."
	fakeBMC.Systems[0].Model = "PowerEdge R750"

	evStore := eventlog.NewMemoryStore(512)
	blobs, _ := blobstore.New(blobstore.Options{Dir: t.TempDir()})
	guid, _ := guidance.New(t.TempDir())
	_, _ = guid.Save(guidance.Entry{
		ID:   "dell-r750-vcd",
		Kind: guidance.KindQuirk,
		Tags: []string{"vendor:dell", "model:poweredge r750"},
		Body: "# Dell R750\nUse OEM VCD-DVD BootOnce.",
	})
	visoReg := newTestVisoReg()

	kern, err := NewKernel(KernelOptions{
		JobsDir:     t.TempDir(),
		Events:      evStore,
		Blobs:       blobs,
		Guidance:    guid,
		VirtualISOs: visoReg,
		NewBMC:      func(redfish.Config) (redfish.BMC, error) { return fakeBMC, nil },
	})
	if err != nil {
		t.Fatalf("NewKernel: %v", err)
	}

	// 1. Start read-only job first: verify mutating Redfish is blocked by Safety Kernel.
	roStart, err := kern.StartJob(ctx, StartJobInput{
		DeviceID:        "r750-01",
		BMCEndpoint:     "https://10.0.0.50",
		Intent:          "Inspect server state",
		AllowDisruptive: false,
	})
	if err != nil {
		t.Fatalf("StartJob ro: %v", err)
	}
	if len(roStart.MatchedGuidance) != 1 || roStart.MatchedGuidance[0].ID != "dell-r750-vcd" {
		t.Fatalf("expected auto-matched Dell R750 guidance, got %+v", roStart.MatchedGuidance)
	}

	// Second concurrent lease on same device rejected with ErrLeaseConflict!
	if _, err := kern.StartJob(ctx, StartJobInput{
		DeviceID:    "r750-01",
		BMCEndpoint: "https://10.0.0.50",
		Intent:      "Competing job",
	}); !errors.Is(err, ErrLeaseConflict) {
		t.Fatalf("expected ErrLeaseConflict, got %v", err)
	}

	// Mutating Redfish blocked when AllowDisruptive=false, while GET works.
	if _, _, err := kern.RedfishRequest(ctx, roStart.Job.ID, redfish.RawHTTPRequest{
		Method: "POST",
		Path:   "/redfish/v1/Systems/1/Actions/ComputerSystem.Reset",
		Body:   json.RawMessage(`{"ResetType":"ForceRestart"}`),
	}); !errors.Is(err, ErrPolicyBlocked) {
		t.Fatalf("expected ErrPolicyBlocked on read-only job reset, got %v", err)
	}
	if _, err := kern.CancelJob(ctx, roStart.Job.ID, "done inspecting"); err != nil {
		t.Fatalf("CancelJob: %v", err)
	}

	// 2. Start full provisioning job with AllowDisruptive + AllowDestructive.
	startRes, err := kern.StartJob(ctx, StartJobInput{
		DeviceID:         "r750-01",
		BMCEndpoint:      "https://10.0.0.50",
		Intent:           "Provision OS and flash firmware",
		AllowDisruptive:  true,
		AllowDestructive: true,
	})
	if err != nil {
		t.Fatalf("StartJob full: %v", err)
	}
	jobID := startRes.Job.ID

	// Plan tracking.
	if _, err := kern.SetPlan(ctx, jobID, []PlanTask{
		{ID: "t1", Title: "Flash BMC firmware"},
		{ID: "t2", Title: "Boot composed ISO", Destructive: true},
	}, "initial plan"); err != nil {
		t.Fatalf("SetPlan: %v", err)
	}
	if _, err := kern.CheckpointTask(ctx, jobID, "t1", "in_progress", "starting SimpleUpdate"); err != nil {
		t.Fatalf("CheckpointTask: %v", err)
	}

	// 3. Firmware SimpleUpdate engages anti-bricking flash_lock -> blocks ForceRestart until WaitTask finishes!
	_, _, err = kern.RedfishRequest(ctx, jobID, redfish.RawHTTPRequest{
		Method: "POST",
		Path:   "/redfish/v1/UpdateService/Actions/UpdateService.SimpleUpdate",
		Body:   json.RawMessage(`{"ImageURI":"http://shoal/fw.bin"}`),
	})
	if err != nil {
		t.Fatalf("SimpleUpdate: %v", err)
	}
	if _, _, err := kern.RedfishRequest(ctx, jobID, redfish.RawHTTPRequest{
		Method: "POST",
		Path:   "/redfish/v1/Systems/1/Actions/ComputerSystem.Reset",
		Body:   json.RawMessage(`{"ResetType":"ForceOff"}`),
	}); !errors.Is(err, ErrPolicyBlocked) {
		t.Fatalf("expected flash_lock to block ForceOff during SimpleUpdate, got %v", err)
	}
	if _, err := kern.RedfishWaitTask(ctx, jobID, "/redfish/v1/TaskService/Tasks/1", true, 10*time.Millisecond); err != nil {
		t.Fatalf("RedfishWaitTask: %v", err)
	}

	// 4. Compose VirtualISO, insert media, simulate BMC reading sector 16 -> verify media.first_byte_read event!
	comp, err := kern.ComposeISO(ctx, ComposeISORequest{
		JobID: jobID,
		Base:  "empty",
		Overlays: []OverlaySpec{
			{ISOPath: "KS.CFG", InlineText: "vmaccepteula\nreboot\n"},
		},
	})
	if err != nil {
		t.Fatalf("ComposeISO: %v", err)
	}
	beforeMountSeq := evStore.LatestSeq()
	if _, err := kern.MediaInsert(ctx, jobID, comp.Mount.BMCURL, true); err != nil {
		t.Fatalf("MediaInsert: %v", err)
	}
	if _, _, err := kern.RedfishRequest(ctx, jobID, redfish.RawHTTPRequest{
		Method: "POST",
		Path:   "/redfish/v1/Systems/1/Actions/ComputerSystem.Reset",
		Body:   json.RawMessage(`{"ResetType":"ForceRestart"}`),
	}); err != nil {
		t.Fatalf("ForceRestart after flash_lock cleared: %v", err)
	}

	visoReg.simulateBMCRead(t, comp.Mount.RelPath)
	wctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	waitRes, err := evStore.Wait(wctx, eventlog.WaitFilter{
		JobID:    jobID,
		AfterSeq: beforeMountSeq,
		Until:    []string{"media.first_byte_read"},
	})
	if err != nil || !waitRes.Matched {
		t.Fatalf("expected media.first_byte_read event, got %+v err=%v", waitRes, err)
	}

	// 5. Calling CompleteJob BEFORE ejecting media + running VerifyBMCHygiene is rejected!
	if _, err := kern.CompleteJob(ctx, jobID, "premature finish", false); !errors.Is(err, ErrPolicyBlocked) {
		t.Fatalf("expected CompleteJob blocked without post-mutation bmc-hygiene, got %v", err)
	}

	// Eject media, verify Redfish PowerState==On, verify BMC hygiene, save runbook, complete job!
	if _, err := kern.MediaEject(ctx, jobID); err != nil {
		t.Fatalf("MediaEject: %v", err)
	}
	rfAssert, err := kern.VerifyRedfish(ctx, jobID, "/redfish/v1/Systems/1", map[string]string{"PowerState": "On"})
	if err != nil || !rfAssert.Passed {
		t.Fatalf("VerifyRedfish failed: %+v err=%v", rfAssert, err)
	}
	hygAssert, err := kern.VerifyBMCHygiene(ctx, jobID)
	if err != nil || !hygAssert.Passed {
		t.Fatalf("VerifyBMCHygiene failed: %+v err=%v", hygAssert, err)
	}

	if _, err := kern.SaveGuidance(ctx, jobID, guidance.Entry{
		ID:   "dell-r750-os-runbook",
		Kind: guidance.KindRunbook,
		Tags: []string{"vendor:dell", "model:poweredge r750"},
		Body: "# Verified Runbook\n1. Flash via SimpleUpdate\n2. Compose & mount overlay ISO",
	}); err != nil {
		t.Fatalf("SaveGuidance runbook: %v", err)
	}

	doneJob, err := kern.CompleteJob(ctx, jobID, "provisioned cleanly", false)
	if err != nil {
		t.Fatalf("CompleteJob: %v", err)
	}
	if doneJob.State != JobStateCompleted || doneJob.Receipt == nil || len(doneJob.Receipt.Assertions) < 2 {
		t.Fatalf("unexpected completed job receipt: %+v", doneJob)
	}
}
