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
