package cli

import (
	"log/slog"
	"path/filepath"
	"testing"

	"github.com/mattcburns/shoal/internal/common/config"
	"github.com/mattcburns/shoal/internal/common/secrets"
	"github.com/mattcburns/shoal/internal/common/telemetry"
	"github.com/mattcburns/shoal/internal/core/profile"
	"github.com/mattcburns/shoal/internal/deploy/job"
	"github.com/mattcburns/shoal/internal/deploy/jobstore"
	"github.com/mattcburns/shoal/internal/observe/sol"
)

func TestBuildOrchestratorOptionsSharesCommonFields(t *testing.T) {
	cfg := config.Config{
		ISOBaseURL:           "http://iso.example",
		RedfishAuthMode:      "session",
		RedfishTLSMode:       "custom_ca",
		RedfishCAFile:        filepath.Join(t.TempDir(), "ca.pem"),
		ReconcileFailOrphans: true,
		SerialTransport:      "redfish_sol",
	}
	log := slog.Default()
	store := jobstore.NewMemory()
	sec := secrets.NewMemory()
	watchSvc := sol.NewWatchService(log, nil)

	checkCommon := func(t *testing.T, opts job.Options) {
		t.Helper()
		if opts.ISOBaseURL != cfg.ISOBaseURL {
			t.Errorf("ISOBaseURL = %q, want %q", opts.ISOBaseURL, cfg.ISOBaseURL)
		}
		if opts.AuthMode != cfg.RedfishAuthMode {
			t.Errorf("AuthMode = %q, want %q", opts.AuthMode, cfg.RedfishAuthMode)
		}
		if opts.TLSMode != cfg.RedfishTLSMode {
			t.Errorf("TLSMode = %q, want %q", opts.TLSMode, cfg.RedfishTLSMode)
		}
		if opts.CAFile != cfg.RedfishCAFile {
			t.Errorf("CAFile = %q, want %q", opts.CAFile, cfg.RedfishCAFile)
		}
		if opts.ReconcileFailOrphan != cfg.ReconcileFailOrphans {
			t.Errorf("ReconcileFailOrphan = %v, want %v", opts.ReconcileFailOrphan, cfg.ReconcileFailOrphans)
		}
		if opts.DefaultSerialTransport != cfg.SerialTransport {
			t.Errorf("DefaultSerialTransport = %q, want %q", opts.DefaultSerialTransport, cfg.SerialTransport)
		}
		if opts.NewBMC == nil {
			t.Error("NewBMC not set")
		}
		if opts.Store == nil || opts.Secrets == nil || opts.Watches == nil {
			t.Errorf("core deps missing: store=%v secrets=%v watches=%v", opts.Store, opts.Secrets, opts.Watches)
		}
	}

	newWorkingOrchestrator := func(t *testing.T, opts job.Options) {
		t.Helper()
		orch := job.NewOrchestrator(opts)
		if orch == nil {
			t.Fatal("NewOrchestrator returned nil")
		}
		defer orch.Stop()
		if orch.ProgressPort() == nil {
			t.Error("ProgressPort() is nil")
		}
	}

	t.Run("run includes Telemetry/Profiles", func(t *testing.T) {
		telem := telemetry.NewMemory()
		prof := profile.NewMemory()
		opts := buildOrchestratorOptions(cfg, log, deployOrchestratorDeps{
			Store:     store,
			Secrets:   sec,
			Watches:   watchSvc,
			Telemetry: telem,
			Profiles:  prof,
		})
		checkCommon(t, opts)
		if opts.Telemetry != telem {
			t.Error("Telemetry not carried through")
		}
		if opts.Profiles != prof {
			t.Error("Profiles not carried through")
		}
		newWorkingOrchestrator(t, opts)
	})

	t.Run("cancel omits Telemetry/Profiles", func(t *testing.T) {
		opts := buildOrchestratorOptions(cfg, log, deployOrchestratorDeps{
			Store:   store,
			Secrets: sec,
			Watches: watchSvc,
		})
		checkCommon(t, opts)
		if opts.Telemetry != nil || opts.Profiles != nil {
			t.Errorf("cancel deps should leave Telemetry/Profiles nil: %+v", opts)
		}
		newWorkingOrchestrator(t, opts)
	})

	t.Run("deprovision includes Telemetry but omits Profiles", func(t *testing.T) {
		telem := telemetry.NewMemory()
		opts := buildOrchestratorOptions(cfg, log, deployOrchestratorDeps{
			Store:     store,
			Secrets:   sec,
			Watches:   watchSvc,
			Telemetry: telem,
		})
		checkCommon(t, opts)
		if opts.Telemetry != telem {
			t.Error("Telemetry not carried through")
		}
		if opts.Profiles != nil {
			t.Errorf("deprovision deps should leave Profiles nil: %+v", opts)
		}
		newWorkingOrchestrator(t, opts)
	})
}
