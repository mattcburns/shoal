package cli

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"time"

	"github.com/mattcburns/shoal/internal/common/config"
	"github.com/mattcburns/shoal/internal/common/directory"
	"github.com/mattcburns/shoal/internal/common/models"
	"github.com/mattcburns/shoal/internal/common/redfish"
	"github.com/mattcburns/shoal/internal/common/secrets"
	"github.com/mattcburns/shoal/internal/common/telemetry"
	"github.com/mattcburns/shoal/internal/common/watchport"
	"github.com/mattcburns/shoal/internal/core/profile"
	"github.com/mattcburns/shoal/internal/deploy/job"
	"github.com/mattcburns/shoal/internal/deploy/jobstore"
	"github.com/mattcburns/shoal/internal/observe/sol"
)

type deployOrchestratorDeps struct {
	Store     jobstore.Store
	Secrets   secrets.Backend
	Watches   watchport.WatchRegistrar
	Directory directory.Store
	Telemetry telemetry.Store
	Profiles  profile.Store
}

func buildOrchestratorOptions(cfg config.Config, log *slog.Logger, deps deployOrchestratorDeps) job.Options {
	return job.Options{
		Log:                    log,
		Store:                  deps.Store,
		Secrets:                deps.Secrets,
		NewBMC:                 redfish.NewBMC,
		Watches:                deps.Watches,
		Directory:              deps.Directory,
		Telemetry:              deps.Telemetry,
		Profiles:               deps.Profiles,
		ISOBaseURL:             cfg.ISOBaseURL,
		ISODir:                 cfg.ISODir,
		LiveImageDir:           cfg.LiveImageDir,
		ISODebugDir:            cfg.ISODebugDir,
		ImagePuller:            openImagePuller(cfg),
		AuthMode:               cfg.RedfishAuthMode,
		TLSMode:                cfg.RedfishTLSMode,
		CAFile:                 cfg.RedfishCAFile,
		ReconcileFailOrphan:    cfg.ReconcileFailOrphans,
		DefaultSerialTransport: cfg.SerialTransport,
		DefaultBMCUsername:     cfg.BMCUsername,
		DefaultBMCPassword:     cfg.BMCPassword,
	}
}

func cmdDeploy(args []string) int {
	if len(args) < 1 {
		fmt.Fprintln(os.Stderr, "usage: shoal deploy <run|status|cancel|deprovision> [flags]")
		return 2
	}
	switch args[0] {
	case "run":
		return cmdDeployRun(args[1:])
	case "status":
		return cmdDeployStatus(args[1:])
	case "cancel":
		return cmdDeployCancel(args[1:])
	case "deprovision":
		return cmdDeployDeprovision(args[1:])
	default:
		fmt.Fprintf(os.Stderr, "unknown deploy subcommand %q\n", args[0])
		return 2
	}
}

func cmdDeployRun(args []string) int {
	cfg, err := config.Load()
	if err != nil {
		fmt.Fprintf(os.Stderr, "config: %v\n", err)
		return 1
	}
	log := newLogger(cfg.LogLevel)

	fs := flag.NewFlagSet("deploy run", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	device := fs.String("device", "", "device id (alias for -device-id)")
	deviceID := fs.String("device-id", "", "device id for correlation")
	bmcURL := fs.String("bmc-url", "", "Redfish base URL")
	bmcUser := fs.String("bmc-user", cfg.BMCUsername, "BMC username")
	bmcPass := fs.String("bmc-pass", cfg.BMCPassword, "BMC password (never logged)")
	isoURL := fs.String("iso-url", "", "BMC-reachable ISO URL (optional if non-spike profile + SHOAL_ISO_BASE_URL)")
	systemID := fs.String("system-id", "", "optional Redfish system id or name")
	profileRef := fs.String("profile-ref", "spike", "profile ref (spike = no store; else SHOAL_PROFILE_DIR)")
	approveDestruct := fs.Bool("approve-destruct", false, "operator consent for NeedsApproval/DestructSteps profiles")
	installStrategy := fs.String("install-strategy", "", "simulate|image_write|operator_iso|scripted_iso")
	prep := fs.String("prep", "", "skip (default) | wipe_only")
	prepISO := fs.String("prep-iso-url", os.Getenv("SHOAL_PREP_ISO_URL"), "BMC-reachable prep live ISO (wipe_only)")
	wipeLevel := fs.String("wipe-level", "", "discard|zero")
	seedDelivery := fs.String("seed-delivery", "", "none|auto|second_media|config_drive")
	seedISO := fs.String("seed-iso-url", os.Getenv("SHOAL_SEED_ISO_URL"), "BMC-reachable seed ISO (NoCloud or Ignition)")
	planFile := fs.String("plan", "", "path to shoal-agent plan.json (generates per-job ISO)")
	debugSaveISO := fs.Bool("debug-save-iso", false, "write generated per-job ISO + sector layout to SHOAL_ISO_DEBUG_DIR (off by default)")
	osFamily := fs.String("os-family", "", "ubuntu|flatcar|esxi|windows")
	stageTimeout := fs.Duration("stage-timeout", 0, "coarse wait for operator_iso/scripted_iso (default 60m)")
	serialTransport := fs.String("serial-transport", cfg.SerialTransport, "redfish_sol | tcp_sol serial transport")
	serialTarget := fs.String("serial-target", "", "host:port for tcp_sol (QEMU/KVM lab serial port)")
	wait := fs.Bool("wait", true, "wait for terminal job state")
	waitTimeout := fs.Duration("wait-timeout", 30*time.Minute, "max wait when -wait")
	stallTimeout := fs.Duration("stall-timeout", 3*time.Minute, "SOL silence before stall failure")
	if err := fs.Parse(args); err != nil {
		return 2
	}

	var agentPlan json.RawMessage
	if *planFile != "" {
		b, err := os.ReadFile(*planFile)
		if err != nil {
			fmt.Fprintf(os.Stderr, "read plan: %v\n", err)
			return 1
		}
		agentPlan = json.RawMessage(b)
	}

	dev := *deviceID
	if dev == "" {
		dev = *device
	}
	req := models.StartJobRequest{
		DeviceID:        dev,
		ProfileRef:      *profileRef,
		ISOURL:          *isoURL,
		BMCEndpoint:     *bmcURL,
		BMCUsername:     *bmcUser,
		BMCPassword:     *bmcPass,
		SerialTransport: *serialTransport,
		SerialTarget:    *serialTarget,
		SystemID:        *systemID,
		StallTimeout:    *stallTimeout,
		ApproveDestruct: *approveDestruct,
		InstallStrategy: *installStrategy,
		Prep:            *prep,
		PrepISOURL:      *prepISO,
		WipeLevel:       *wipeLevel,
		SeedDelivery:    *seedDelivery,
		SeedISOURL:      *seedISO,
		OsFamily:        *osFamily,
		StageTimeout:    *stageTimeout,
		AgentPlan:       agentPlan,
		DebugSaveISO:    *debugSaveISO,
	}

	store, dbCloser, err := openJobStore(cfg)
	if err != nil {
		fmt.Fprintf(os.Stderr, "jobstore: %v\n", err)
		return 1
	}
	if dbCloser != nil {
		defer dbCloser()
	}

	secretBackend := openSecrets(cfg)

	watchSvc := sol.NewWatchService(log, nil)
	watchSvc.NewTransport = sol.NewTransportFactory(
		sol.RedfishSOLConfig{
			NewBMC:   redfish.NewBMC,
			Secrets:  secretBackend,
			AuthMode: cfg.RedfishAuthMode,
			TLSMode:  cfg.RedfishTLSMode,
			CAFile:   cfg.RedfishCAFile,
		},
	)
	dirStore, err := buildDirectory(cfg, log)
	if err != nil {
		log.Warn("device directory unavailable", "err", err.Error())
		dirStore = nil
	}
	var profStore profile.Store
	if cfg.ProfileDir != "" {
		st, err := profile.NewFileStore(cfg.ProfileDir)
		if err != nil {
			fmt.Fprintf(os.Stderr, "profile store: %v\n", err)
			return 1
		}
		profStore = st
	}
	var telemStore telemetry.Store
	if ts, tCloser, err := openTelemetryStore(cfg); err != nil {
		log.Warn("telemetry for job_log unavailable", "err", err.Error())
	} else {
		if tCloser != nil {
			defer tCloser()
		}
		telemStore = ts
	}
	orch := job.NewOrchestrator(buildOrchestratorOptions(cfg, log, deployOrchestratorDeps{
		Store:     store,
		Secrets:   secretBackend,
		Watches:   watchSvc,
		Directory: dirStore,
		Telemetry: telemStore,
		Profiles:  profStore,
	}))
	defer orch.Stop()
	watchSvc.SetProgress(orch.ProgressPort())

	ctx, stop := notifyContext(context.Background())
	defer stop()

	if err := orch.ReconcileOrphans(ctx); err != nil {
		log.Warn("orphan reconcile", "err", err.Error())
	}

	// Intentionally Start (blocking), not StartAsync: this in-process
	// orchestrator dies when the command returns, so the CLI must stay alive
	// through bring-up (see Orchestrator.StartAsync's doc comment). The HTTP
	// API uses StartAsync + context.WithoutCancel instead because an
	// unrelated event -- a browser tab closing, a proxy timing out the
	// request -- must not abort a physical BMC operation the operator still
	// wants to happen; here, ctx is tied to this process's own SIGINT/SIGTERM,
	// so cancellation only occurs when the same operator running this
	// command asks to stop, which is exactly when aborting is wanted.
	j, err := orch.Start(ctx, req)
	if err != nil {
		// may still have a job row
		fmt.Fprintf(os.Stderr, "deploy run failed: %v\n", err)
		if j.ID != "" {
			_ = json.NewEncoder(os.Stdout).Encode(j)
		}
		return 1
	}
	fmt.Fprintf(os.Stderr, "job %s started (state=%s)\n", j.ID, j.State)
	_ = json.NewEncoder(os.Stdout).Encode(j)

	if !*wait {
		return 0
	}

	deadline := time.Now().Add(*waitTimeout)
	for {
		if ctx.Err() != nil {
			fmt.Fprintln(os.Stderr, "interrupted; job continues until process exit cleanup")
			_ = orch.Cancel(context.Background(), j.ID)
			// give HandleTerminal a moment
			time.Sleep(500 * time.Millisecond)
			return 130
		}
		cur, err := orch.Get(ctx, j.ID)
		if err != nil {
			fmt.Fprintf(os.Stderr, "status: %v\n", err)
			return 1
		}
		if cur.State == models.StateProvisioned {
			_ = json.NewEncoder(os.Stdout).Encode(cur)
			fmt.Fprintln(os.Stderr, "provisioned OK")
			return 0
		}
		if cur.State == models.StateFailed {
			_ = json.NewEncoder(os.Stdout).Encode(cur)
			fmt.Fprintf(os.Stderr, "failed: %s\n", cur.Error)
			return 1
		}
		if time.Now().After(deadline) {
			fmt.Fprintln(os.Stderr, "wait timeout")
			return 1
		}
		time.Sleep(500 * time.Millisecond)
	}
}

func cmdDeployStatus(args []string) int {
	cfg, err := config.Load()
	if err != nil {
		fmt.Fprintf(os.Stderr, "config: %v\n", err)
		return 1
	}
	fs := flag.NewFlagSet("deploy status", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	jobID := fs.String("job", "", "job id")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *jobID == "" {
		fmt.Fprintln(os.Stderr, "-job is required")
		return 2
	}
	store, closer, err := openJobStore(cfg)
	if err != nil {
		fmt.Fprintf(os.Stderr, "jobstore: %v\n", err)
		return 1
	}
	if closer != nil {
		defer closer()
	}
	j, err := store.Get(context.Background(), *jobID)
	if err != nil {
		fmt.Fprintf(os.Stderr, "get job: %v\n", err)
		return 1
	}
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	_ = enc.Encode(j)
	return 0
}

func cmdDeployCancel(args []string) int {
	cfg, err := config.Load()
	if err != nil {
		fmt.Fprintf(os.Stderr, "config: %v\n", err)
		return 1
	}
	log := newLogger(cfg.LogLevel)
	fs := flag.NewFlagSet("deploy cancel", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	jobID := fs.String("job", "", "job id")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *jobID == "" {
		fmt.Fprintln(os.Stderr, "-job is required")
		return 2
	}
	store, closer, err := openJobStore(cfg)
	if err != nil {
		fmt.Fprintf(os.Stderr, "jobstore: %v\n", err)
		return 1
	}
	if closer != nil {
		defer closer()
	}
	// Cancel needs a live orchestrator with BMC factory for cleanup.
	secretBackend := openSecrets(cfg)
	watchSvc := sol.NewWatchService(log, nil)
	watchSvc.NewTransport = sol.NewTransportFactory(
		sol.RedfishSOLConfig{
			NewBMC:   redfish.NewBMC,
			Secrets:  secretBackend,
			AuthMode: cfg.RedfishAuthMode,
			TLSMode:  cfg.RedfishTLSMode,
			CAFile:   cfg.RedfishCAFile,
		},
	)
	dirStore, err := buildDirectory(cfg, log)
	if err != nil {
		log.Warn("device directory unavailable", "err", err.Error())
		dirStore = nil
	}
	orch := job.NewOrchestrator(buildOrchestratorOptions(cfg, log, deployOrchestratorDeps{
		Store:     store,
		Secrets:   secretBackend,
		Watches:   watchSvc,
		Directory: dirStore,
	}))
	defer orch.Stop()
	watchSvc.SetProgress(orch.ProgressPort())

	// Cancel is a single synchronous call (not Start/StartAsync), so the
	// blocking-vs-async distinction doesn't apply here; it just enqueues a
	// terminal transition for an already-running job.
	if err := orch.Cancel(context.Background(), *jobID); err != nil {
		fmt.Fprintf(os.Stderr, "cancel: %v\n", err)
		return 1
	}
	// Poll until terminal (HandleTerminal is async; cleanup may take tens of seconds).
	var j models.Job
	deadline := time.Now().Add(60 * time.Second)
	for time.Now().Before(deadline) {
		var err error
		j, err = store.Get(context.Background(), *jobID)
		if err != nil {
			fmt.Fprintf(os.Stderr, "get job: %v\n", err)
			return 1
		}
		if j.State != models.StateProvisioning {
			break
		}
		time.Sleep(200 * time.Millisecond)
	}
	_ = json.NewEncoder(os.Stdout).Encode(j)
	if j.State == models.StateProvisioning {
		fmt.Fprintln(os.Stderr, "cancel: still provisioning after wait (terminal async may still be running)")
		return 1
	}
	return 0
}

// cmdDeployDeprovision wipes a device's boot disk and returns it to
// lifecycle_state=ready (docs/deprovision-design.md). Sugar over
// POST-equivalent orch.Start with Kind=deprovision, prep=wipe_only, and no
// install fields -- same orchestrator wiring as cmdDeployRun, same
// wait-for-terminal shape as cmdDeployCancel's poll loop.
func cmdDeployDeprovision(args []string) int {
	cfg, err := config.Load()
	if err != nil {
		fmt.Fprintf(os.Stderr, "config: %v\n", err)
		return 1
	}
	log := newLogger(cfg.LogLevel)

	fs := flag.NewFlagSet("deploy deprovision", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	device := fs.String("device", "", "device id (alias for -device-id)")
	deviceID := fs.String("device-id", "", "device id for correlation")
	bmcURL := fs.String("bmc-url", "", "Redfish base URL")
	bmcUser := fs.String("bmc-user", cfg.BMCUsername, "BMC username (or rely on the device's stored credential_ref)")
	bmcPass := fs.String("bmc-pass", cfg.BMCPassword, "BMC password (never logged)")
	systemID := fs.String("system-id", "", "optional Redfish system id or name")
	wipeLevel := fs.String("wipe-level", "", "discard|zero (required, no default)")
	approveDestruct := fs.Bool("approve-destruct", false, "required operator consent (this permanently wipes the boot disk)")
	prepISO := fs.String("prep-iso-url", os.Getenv("SHOAL_PREP_ISO_URL"), "BMC-reachable prep live ISO")
	serialTransport := fs.String("serial-transport", cfg.SerialTransport, "redfish_sol | tcp_sol serial transport")
	serialTarget := fs.String("serial-target", "", "host:port for tcp_sol (QEMU/KVM lab serial port)")
	wait := fs.Bool("wait", true, "wait for terminal job state")
	waitTimeout := fs.Duration("wait-timeout", 30*time.Minute, "max wait when -wait")
	stallTimeout := fs.Duration("stall-timeout", 3*time.Minute, "SOL silence before stall failure")
	if err := fs.Parse(args); err != nil {
		return 2
	}

	dev := *deviceID
	if dev == "" {
		dev = *device
	}
	req := models.StartJobRequest{
		DeviceID:        dev,
		BMCEndpoint:     *bmcURL,
		BMCUsername:     *bmcUser,
		BMCPassword:     *bmcPass,
		SerialTransport: *serialTransport,
		SerialTarget:    *serialTarget,
		SystemID:        *systemID,
		StallTimeout:    *stallTimeout,
		Kind:            models.JobKindDeprovision,
		Prep:            "wipe_only",
		PrepISOURL:      *prepISO,
		WipeLevel:       *wipeLevel,
		ApproveDestruct: *approveDestruct,
	}

	store, dbCloser, err := openJobStore(cfg)
	if err != nil {
		fmt.Fprintf(os.Stderr, "jobstore: %v\n", err)
		return 1
	}
	if dbCloser != nil {
		defer dbCloser()
	}

	secretBackend := openSecrets(cfg)
	watchSvc := sol.NewWatchService(log, nil)
	watchSvc.NewTransport = sol.NewTransportFactory(
		sol.RedfishSOLConfig{
			NewBMC:   redfish.NewBMC,
			Secrets:  secretBackend,
			AuthMode: cfg.RedfishAuthMode,
			TLSMode:  cfg.RedfishTLSMode,
			CAFile:   cfg.RedfishCAFile,
		},
	)
	dirStore, err := buildDirectory(cfg, log)
	if err != nil {
		log.Warn("device directory unavailable", "err", err.Error())
		dirStore = nil
	}
	var telemStore telemetry.Store
	if ts, tCloser, err := openTelemetryStore(cfg); err != nil {
		log.Warn("telemetry for job_log unavailable", "err", err.Error())
	} else {
		if tCloser != nil {
			defer tCloser()
		}
		telemStore = ts
	}
	orch := job.NewOrchestrator(buildOrchestratorOptions(cfg, log, deployOrchestratorDeps{
		Store:     store,
		Secrets:   secretBackend,
		Watches:   watchSvc,
		Directory: dirStore,
		Telemetry: telemStore,
	}))
	defer orch.Stop()
	watchSvc.SetProgress(orch.ProgressPort())

	ctx, stop := notifyContext(context.Background())
	defer stop()

	if err := orch.ReconcileOrphans(ctx); err != nil {
		log.Warn("orphan reconcile", "err", err.Error())
	}

	// Intentionally Start (blocking), not StartAsync -- same reasoning as
	// cmdDeployRun above: this orchestrator is in-process and dies when the
	// command returns, and a Ctrl-C here means the operator running this
	// command wants the wipe aborted, unlike an HTTP client disconnect which
	// must not abort an in-flight BMC operation.
	j, err := orch.Start(ctx, req)
	if err != nil {
		fmt.Fprintf(os.Stderr, "deploy deprovision failed: %v\n", err)
		if j.ID != "" {
			_ = json.NewEncoder(os.Stdout).Encode(j)
		}
		return 1
	}
	fmt.Fprintf(os.Stderr, "job %s started (state=%s)\n", j.ID, j.State)
	_ = json.NewEncoder(os.Stdout).Encode(j)

	if !*wait {
		return 0
	}

	deadline := time.Now().Add(*waitTimeout)
	for {
		if ctx.Err() != nil {
			fmt.Fprintln(os.Stderr, "interrupted; job continues until process exit cleanup")
			_ = orch.Cancel(context.Background(), j.ID)
			time.Sleep(500 * time.Millisecond)
			return 130
		}
		cur, err := orch.Get(ctx, j.ID)
		if err != nil {
			fmt.Fprintf(os.Stderr, "status: %v\n", err)
			return 1
		}
		if cur.State == models.StateReady {
			_ = json.NewEncoder(os.Stdout).Encode(cur)
			fmt.Fprintln(os.Stderr, "deprovisioned OK")
			return 0
		}
		if cur.State == models.StateFailed {
			_ = json.NewEncoder(os.Stdout).Encode(cur)
			fmt.Fprintf(os.Stderr, "failed: %s\n", cur.Error)
			return 1
		}
		if time.Now().After(deadline) {
			fmt.Fprintln(os.Stderr, "wait timeout")
			return 1
		}
		time.Sleep(500 * time.Millisecond)
	}
}
