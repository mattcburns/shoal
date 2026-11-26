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
	"github.com/mattcburns/shoal/internal/common/seediso"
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

type fakeVirtReg struct {
	registered   map[string]*seediso.VirtualISO
	unregistered []string
}

func (r *fakeVirtReg) Register(name string, iso *seediso.VirtualISO) {
	if r.registered == nil {
		r.registered = map[string]*seediso.VirtualISO{}
	}
	r.registered[name] = iso
}

func (r *fakeVirtReg) Unregister(name string) {
	r.unregistered = append(r.unregistered, name)
	delete(r.registered, name)
}

func TestOrchestratorZeroCopyVirtualSingleISOAndDebugDump(t *testing.T) {
	ctx := context.Background()
	bkDir := t.TempDir()
	for _, f := range []string{"vmlinuz", "initrd.gz", "efiboot.img", "isolinux.bin", "ldlinux.c32", "filesystem.squashfs"} {
		if err := os.WriteFile(filepath.Join(bkDir, f), make([]byte, 2048), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	dbgDir := t.TempDir()
	vreg := &fakeVirtReg{}
	store := jobstore.NewMemory()
	sec := secrets.NewMemory()
	// Single-CD BMC (like HPE iLO, Supermicro, sushy-tools) — NOT dual-CD!
	fakeBMC := redfish.NewFake()
	watch := &recordingWatch{}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))

	orch := job.NewOrchestrator(job.Options{
		Log:         log,
		Store:       store,
		Secrets:     sec,
		NewBMC:      func(redfish.Config) (redfish.BMC, error) { return fakeBMC, nil },
		Watches:     watch,
		LiveImageDir: bkDir,
		ISOBaseURL:  "http://192.168.1.10:8088/iso",
		ISODebugDir: dbgDir,
		VirtualISOs: vreg,
		AuthMode:    "basic",
		TLSMode:     "off",
	})
	defer orch.Stop()

	plan := json.RawMessage(`{"steps":[{"name":"sim","phase":"IMAGE_WRITE","builtin":"simulate"}]}`)
	j, err := orch.Start(ctx, models.StartJobRequest{
		DeviceID:     "hpe-node-1",
		BMCEndpoint:  "https://ilo.local",
		BMCUsername:  "admin",
		BMCPassword:  "secret",
		AgentPlan:    plan,
		DebugSaveISO: true,
	})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	rel := "jobs/" + j.ID + ".iso"
	if _, ok := vreg.registered[rel]; !ok {
		t.Fatalf("expected virtual ISO %q registered, got %v", rel, vreg.registered)
	}
	wantURL := "http://192.168.1.10:8088/iso/" + rel
	if j.ISOURL != wantURL {
		t.Fatalf("ISOURL=%q want %q", j.ISOURL, wantURL)
	}
	// Verify debug dump ISO + layout map were written.
	if _, err := os.Stat(filepath.Join(dbgDir, j.ID+".iso")); err != nil {
		t.Fatalf("expected debug ISO dump: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dbgDir, j.ID+".layout.txt")); err != nil {
		t.Fatalf("expected debug layout dump: %v", err)
	}
	// Verify HandleTerminal unregisters the virtual ISO automatically.
	if err := orch.HandleTerminal(ctx, j.ID, job.ReasonDoneOK); err != nil {
		t.Fatalf("HandleTerminal: %v", err)
	}
	if len(vreg.unregistered) == 0 || vreg.unregistered[0] != rel {
		t.Fatalf("expected virtual ISO %q unregistered on terminal, got %v", rel, vreg.unregistered)
	}
}
