package job_test

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mattcburns/shoal/internal/common/models"
	"github.com/mattcburns/shoal/internal/common/redfish"
	"github.com/mattcburns/shoal/internal/common/secrets"
	"github.com/mattcburns/shoal/internal/deploy/job"
	"github.com/mattcburns/shoal/internal/deploy/jobstore"
)

func TestOrchestratorAgentPlanGeneratesSeedISOAndAttachesSecondMedia(t *testing.T) {
	ctx := context.Background()
	isoDir := t.TempDir()
	store := jobstore.NewMemory()
	sec := secrets.NewMemory()
	fakeBMC := redfish.NewFakeDualCD()
	watch := &recordingWatch{}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))

	orch := job.NewOrchestrator(job.Options{
		Log:        log,
		Store:      store,
		Secrets:    sec,
		NewBMC:     func(redfish.Config) (redfish.BMC, error) { return fakeBMC, nil },
		Watches:    watch,
		ISODir:     isoDir,
		ISOBaseURL: "http://192.168.1.10:8088/iso",
		AuthMode:   "basic",
		TLSMode:    "off",
	})
	defer orch.Stop()

	plan := json.RawMessage(`{"steps":[{"name":"sim","phase":"IMAGE_WRITE","builtin":"simulate"}]}`)
	j, err := orch.Start(ctx, models.StartJobRequest{
		DeviceID:    "node-1",
		BMCEndpoint: "https://bmc.local",
		BMCUsername: "root",
		BMCPassword: "secret",
		ISOURL:      "http://192.168.1.10:8088/iso/shoal-live-amd64.iso",
		AgentPlan:   plan,
	})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}

	seedPath := filepath.Join(isoDir, "seeds", j.ID+"-plan.iso")
	info, err := os.Stat(seedPath)
	if err != nil || info.Size() == 0 {
		t.Fatalf("expected seed ISO at %s: err=%v info=%v", seedPath, err, info)
	}

	if len(j.Stages) != 1 || j.Stages[0].SeedDelivery != models.SeedDeliverySecondMedia {
		t.Fatalf("expected second_media stage, got %+v", j.Stages)
	}
	wantSeedURL := "http://192.168.1.10:8088/iso/seeds/" + j.ID + "-plan.iso"
	if j.Stages[0].SeedMediaURL != wantSeedURL {
		t.Fatalf("SeedMediaURL=%q want %q", j.Stages[0].SeedMediaURL, wantSeedURL)
	}

	// Verify both CD slots received media (live ISO + generated seed ISO).
	inserted := fakeBMC.InsertedImages()
	var sawLive, sawSeed bool
	for _, img := range inserted {
		if strings.HasSuffix(img, "/shoal-live-amd64.iso") {
			sawLive = true
		}
		if img == wantSeedURL {
			sawSeed = true
		}
	}
	if !sawLive || !sawSeed {
		t.Fatalf("expected both live and seed ISOs inserted, got %v", inserted)
	}
}

type fakeImagePuller struct {
	pulled []string
	tar    string
}

func (f *fakeImagePuller) PullToCache(_ context.Context, imageRef string) (string, error) {
	f.pulled = append(f.pulled, imageRef)
	return f.tar, nil
}

func TestOrchestratorAgentPlanBundlesPulledContainersAndSkipsPreloaded(t *testing.T) {
	ctx := context.Background()
	isoDir := t.TempDir()
	fakeTar := filepath.Join(t.TempDir(), "perccli.tar")
	if err := os.WriteFile(fakeTar, []byte("FAKE-DOCKER-ARCHIVE-TAR-DATA"), 0o644); err != nil {
		t.Fatal(err)
	}

	puller := &fakeImagePuller{tar: fakeTar}
	store := jobstore.NewMemory()
	sec := secrets.NewMemory()
	fakeBMC := redfish.NewFakeDualCD()
	watch := &recordingWatch{}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))

	orch := job.NewOrchestrator(job.Options{
		Log:         log,
		Store:       store,
		Secrets:     sec,
		NewBMC:      func(redfish.Config) (redfish.BMC, error) { return fakeBMC, nil },
		Watches:     watch,
		ISODir:      isoDir,
		ISOBaseURL:  "http://192.168.1.10:8088/iso",
		ImagePuller: puller,
		AuthMode:    "basic",
		TLSMode:     "off",
	})
	defer orch.Stop()

	plan := json.RawMessage(`{
		"steps": [
			{"name":"raid","phase":"RAID","image":"nexus.local/shoal/perccli:1.2"},
			{"name":"base","phase":"DETECT","image":"nexus.local/shoal/base:1.0","preloaded":true},
			{"name":"sim","phase":"IMAGE_WRITE","builtin":"simulate"}
		]
	}`)
	j, err := orch.Start(ctx, models.StartJobRequest{
		DeviceID:    "node-2",
		BMCEndpoint: "https://bmc.local",
		BMCUsername: "root",
		BMCPassword: "secret",
		ISOURL:      "http://192.168.1.10:8088/iso/shoal-live-amd64.iso",
		AgentPlan:   plan,
	})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	if len(puller.pulled) != 1 || puller.pulled[0] != "nexus.local/shoal/perccli:1.2" {
		t.Fatalf("unexpected pulled images: %v", puller.pulled)
	}
	seedBytes, err := os.ReadFile(filepath.Join(isoDir, "seeds", j.ID+"-plan.iso"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(seedBytes), "IMG_0.TAR;1") || !strings.Contains(string(seedBytes), "FAKE-DOCKER-ARCHIVE-TAR-DATA") {
		t.Fatal("expected bundled IMG_0.TAR;1 and payload inside generated seed ISO")
	}
}
