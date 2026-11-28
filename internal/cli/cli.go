// Package cli implements flag-based subcommands for the shoal binary.
package cli

import (
	"context"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"time"

	"github.com/mattcburns/shoal/internal/api"
	"github.com/mattcburns/shoal/internal/common/config"
	"github.com/mattcburns/shoal/internal/common/eventlog"
	"github.com/mattcburns/shoal/internal/common/jobport"
	"github.com/mattcburns/shoal/internal/common/models"
	"github.com/mattcburns/shoal/internal/common/redact"
	"github.com/mattcburns/shoal/internal/common/redfish"
	"github.com/mattcburns/shoal/internal/common/secrets"
	"github.com/mattcburns/shoal/internal/common/telemetry"
	"github.com/mattcburns/shoal/internal/core/ai"
	"github.com/mattcburns/shoal/internal/core/fewshot"
	"github.com/mattcburns/shoal/internal/core/ocr"
	"github.com/mattcburns/shoal/internal/core/profile"
	"github.com/mattcburns/shoal/internal/core/reconcile"
	"github.com/mattcburns/shoal/internal/deploy/job"
	"github.com/mattcburns/shoal/internal/deploy/jobstore"
	"github.com/mattcburns/shoal/internal/discover"
	"github.com/mattcburns/shoal/internal/observe"
	"github.com/mattcburns/shoal/internal/observe/poll"
	"github.com/mattcburns/shoal/internal/observe/sol"
	"github.com/mattcburns/shoal/internal/primitives"
	"github.com/mattcburns/shoal/internal/ui"
)

// Version is the application version string (overridable via -ldflags).
var Version = "0.8.0"

// Run dispatches subcommands. args should be os.Args[1:].
func Run(args []string) int {
	if len(args) < 1 {
		printUsage(os.Stderr)
		return 2
	}
	switch args[0] {
	case "version":
		return cmdVersion(os.Stdout)
	case "serve":
		return cmdServe(args[1:])
	case "deploy":
		return cmdDeploy(args[1:])
	case "discover":
		return cmdDiscover(args[1:])
	case "observe":
		return cmdObserve(args[1:])
	case "profile":
		return cmdProfile(args[1:])
	case "primitives":
		return cmdPrimitives(args[1:])
	case "job":
		return cmdAgentJob(args[1:])
	case "events":
		return cmdEvents(args[1:])
	case "plan":
		return cmdPlan(args[1:])
	case "redfish":
		return cmdRedfish(args[1:])
	case "blob":
		return cmdBlob(args[1:])
	case "media":
		return cmdMedia(args[1:])
	case "console":
		return cmdConsole(args[1:])
	case "guest":
		return cmdGuest(args[1:])
	case "verify":
		return cmdVerify(args[1:])
	case "guidance":
		return cmdGuidance(args[1:])
	case "help", "-h", "--help":
		printUsage(os.Stdout)
		return 0
	default:
		fmt.Fprintf(os.Stderr, "unknown command %q\n\n", args[0])
		printUsage(os.Stderr)
		return 2
	}
}

func printUsage(w io.Writer) {
	fmt.Fprintf(w, `shoal — cross-platform BMC-centric bare-metal lifecycle

Usage:
  shoal <command> [flags]

Commands:
  version    Print version and exit
  serve      Run the HTTP API and built-in Web UI (/ui/)
  deploy     Provisioning: run | status | cancel | deprovision
  discover   Assets: probe | ingest | confirm
  observe    Monitoring: status | poll | ocr | power
  profile    Profiles: generate | save | show | list | approve

Agentic Primitives (CLI -> shoal serve):
  primitives Self-discovery: list | describe <name>
  job        Device lease & receipt: start | status | list | complete | cancel
  events     Causal event stream: since | wait | history
  plan       Dynamic plan ledger: set | checkpoint | pause
  redfish    Authenticated BMC access: map | request | wait-task
  blob       Artifact & secret store: list | put | fetch | pull-oci | inspect-iso | expose
  media      Zero-copy VirtualISO: compose-iso | insert | eject
  console    SOL & KVM I/O: read | expect | send | screenshot
  guest      Live Linux over SOL: boot-live | exec | stream-image | put-file | get-file
  verify     OOB correctness proofs: bmc-hygiene | redfish | inband | boot-evidence
  guidance   In-context memory: match | search | get | save | feedback

Examples:
  shoal serve -addr :8088
  shoal discover probe -bmc-url https://192.168.1.100 -bmc-user root -bmc-pass …
  shoal discover ingest -kind redfish_json -file dump.json -bmc-ip 192.168.1.100
  shoal observe poll -device-id node-1 -bmc-url https://192.168.1.100
  shoal deploy run -device-id node-1 -bmc-url https://192.168.1.100 -iso-url http://192.168.1.10:8080/os.iso
`)
}

func cmdVersion(w io.Writer) int {
	fmt.Fprintln(w, Version)
	return 0
}

func cmdServe(args []string) int {
	cfg, err := config.Load()
	if err != nil {
		fmt.Fprintf(os.Stderr, "config: %v\n", err)
		return 1
	}

	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	addr := fs.String("addr", cfg.HTTPAddr, "HTTP listen address")
	isoDir := fs.String("iso-dir", cfg.ISODir, "optional directory of ISO/media files to serve at /iso/")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	cfg.HTTPAddr = *addr
	cfg.ISODir = *isoDir

	log := newLogger(cfg.LogLevel)
	slog.SetDefault(log)

	srvAPI := api.New(cfg, log)
	secretBackend := openSecrets(cfg)
	dirStore, err := buildDirectory(cfg, log)
	if err != nil {
		// Non-fatal: the device directory backs optional lifecycle/identity
		// sync (NetBox field, discover upsert); a directory that failed to
		// open (e.g. an unwritable SHOAL_DEVICE_STORE_DIR) shouldn't take
		// down the whole server, matching every other optional store below
		// (fewshot/profile/telemetry all log.Warn and continue).
		log.Warn("device directory unavailable", "err", err.Error())
		dirStore = nil
	}
	credsSvc := deviceCreds{secrets: secretBackend, dir: dirStore}
	srvAPI.WithDeviceCredentials(credsSvc)
	srvAPI.WithDevicePower(devicePower{cfg: cfg, newBMC: redfish.NewBMC})
	srvAPI.WithDirectory(dirStore)
	ctx, stop := notifyContext(context.Background())
	defer stop()

	// Discover + optional AI / few-shot learning.
	var fsStore fewshot.Store
	var rec reconcile.Reconciler
	var ocrSvc *ocr.Service
	if cfg.FewShotDir != "" {
		if st, err := fewshot.NewFileStore(cfg.FewShotDir); err != nil {
			log.Warn("fewshot store unavailable", "err", err.Error())
		} else {
			fsStore = st
			log.Info("fewshot learning enabled", "dir", cfg.FewShotDir)
		}
	}
	if llm, err := ai.NewFromConfig(cfg); err != nil {
		log.Warn("ai client not configured", "err", err.Error())
	} else if llm != nil {
		r, err := reconcile.NewWithFewShot(llm, log, fsStore)
		if err != nil {
			log.Warn("reconciler init failed", "err", err.Error())
		} else {
			rec = r
		}
		if o, oerr := ocr.New(llm, log); oerr == nil {
			ocrSvc = o
		}
	}
	disc := discover.NewWithFewShot(log, rec, secretBackend, dirStore, fsStore)
	srvAPI.WithDiscover(disc)
	log.Info("discover API enabled", "ai", rec != nil)

	// Hoisted so the ui.Server wiring below (after this if/else) can reuse
	// whichever of these the job-store branch actually built, without the UI
	// package reaching into api.Server's unexported fields.
	var profStore profile.Store
	var orch *job.Orchestrator
	var obsSvc *observe.Service
	var pollSvc api.DevicePoll
	virtISOs := api.NewVirtualISORegistry()
	imgPuller := openImagePuller(cfg)

	evStore, evErr := openEventStore(cfg)
	if evErr != nil {
		log.Warn("eventlog file store unavailable; falling back to memory", "err", evErr.Error())
		evStore = eventlog.NewMemoryStore(eventlog.DefaultRingCapacity)
	} else {
		defer func() { _ = evStore.Close() }()
	}
	blobStore, bErr := openBlobStore(cfg)
	if bErr != nil {
		log.Warn("blob store unavailable", "err", bErr.Error())
	} else {
		virtISOs.SetBlobStore(blobStore)
	}
	guidStore, gErr := openGuidanceStore(cfg)
	if gErr != nil {
		log.Warn("guidance store unavailable", "err", gErr.Error())
	}
	primKernel, pkErr := primitives.NewKernel(primitives.KernelOptions{
		Log:                log,
		JobsDir:            agentJobsDir(cfg),
		Events:             evStore,
		Blobs:              blobStore,
		Guidance:           guidStore,
		Secrets:            secretBackend,
		Directory:          dirStore,
		NewBMC:             redfish.NewBMC,
		OCRService:         ocrSvc,
		VirtualISOs:        virtISOs,
		ImagePuller:        imgPuller,
		ISOBaseURL:         cfg.ISOBaseURL,
		HTTPListenAddr:     cfg.HTTPAddr,
		LiveImageDir:       cfg.LiveImageDir,
		SerialTransport:    cfg.SerialTransport,
		SOLLinePace:        5 * time.Millisecond,
		AuthMode:           cfg.RedfishAuthMode,
		TLSMode:            cfg.RedfishTLSMode,
		CAFile:             cfg.RedfishCAFile,
		DefaultBMCUsername: cfg.BMCUsername,
		DefaultBMCPassword: cfg.BMCPassword,
	})
	if pkErr != nil {
		log.Warn("primitives kernel unavailable", "err", pkErr.Error())
	} else {
		srvAPI.WithPrimitives(primKernel)
		log.Info("agentic primitives kernel enabled")
	}

	store, closer, err := openJobStore(cfg)
	if err != nil {
		log.Warn("job store unavailable for API", "err", err.Error())
	} else {
		if closer != nil {
			defer closer()
		}
		srvAPI.WithJobStore(store)
		// Wire Orchestrator so cancel works and orphans are reconciled on boot.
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
		if cfg.ProfileDir != "" {
			if st, err := profile.NewFileStore(cfg.ProfileDir); err != nil {
				log.Warn("profile store unavailable", "err", err.Error())
			} else {
				profStore = st
				log.Info("profile store enabled", "dir", cfg.ProfileDir)
			}
		}
		srvAPI.WithProfiles(profStore)
		var telemStore telemetry.Store
		if ts, tCloser, err := openTelemetryStore(cfg); err != nil {
			log.Error("telemetry store open failed; observe events/poll and job_log disabled", "err", err.Error())
		} else {
			if tCloser != nil {
				defer tCloser()
			}
			telemStore = ts
		}
		orchOpts := job.Options{
			Log:                    log,
			Store:                  store,
			Secrets:                secretBackend,
			NewBMC:                 redfish.NewBMC,
			Watches:                watchSvc,
			Directory:              dirStore,
			Telemetry:              telemStore,
			Profiles:               profStore,
			ISOBaseURL:             cfg.ISOBaseURL,
			ISODir:                 cfg.ISODir,
			LiveImageDir:           cfg.LiveImageDir,
			ISODebugDir:            cfg.ISODebugDir,
			VirtualISOs:            virtISOs,
			ImagePuller:            openImagePuller(cfg),
			AuthMode:               cfg.RedfishAuthMode,
			TLSMode:                cfg.RedfishTLSMode,
			CAFile:                 cfg.RedfishCAFile,
			ReconcileFailOrphan:    cfg.ReconcileFailOrphans,
			DefaultSerialTransport: cfg.SerialTransport,
			DefaultBMCUsername:     cfg.BMCUsername,
			DefaultBMCPassword:     cfg.BMCPassword,
		}
		orch = job.NewOrchestrator(orchOpts)
		defer orch.Stop()
		watchSvc.SetProgress(eventProgressTee{inner: orch.ProgressPort(), events: evStore})
		srvAPI.WithJobCanceler(orch)
		srvAPI.WithJobStarter(orch)
		if err := orch.ReconcileOrphans(ctx); err != nil {
			log.Warn("orphan reconcile", "err", err.Error())
		}

		obsSvc = observe.New(log, store, telemStore, watchSvc)
		srvAPI.WithObserve(obsSvc)
		log.Info("observe device status API enabled", "telemetry", telemStore != nil)

		// Background SEL/sensor poll only with durable telemetry.
		if telemStore != nil {
			poller := poll.New(log, telemStore, redfish.NewBMC)
			if cfg.PollIdleInterval > 0 {
				poller.IdleInterval = cfg.PollIdleInterval
			}
			if cfg.PollWatchInterval > 0 {
				poller.WatchInterval = cfg.PollWatchInterval
			}
			poller.Watching = watchSvc
			// Use real Core reconciler when AI is configured; else deterministic poll path.
			if rec != nil {
				poller.Events = rec
			}
			seedPollTargets(ctx, poller, store, cfg, secretBackend)
			go func() {
				ticker := time.NewTicker(30 * time.Second)
				defer ticker.Stop()
				for {
					select {
					case <-ctx.Done():
						return
					case <-ticker.C:
						seedPollTargets(ctx, poller, store, cfg, secretBackend)
					}
				}
			}()
			go poller.Run(ctx)
			pollSvc = devicePoll{p: poller, cfg: cfg}
			srvAPI.WithDevicePoll(pollSvc)
			log.Info("observe SEL/sensor poller started",
				"idle", poller.IdleInterval.String(),
				"watch", poller.WatchInterval.String(),
			)
		}
	}

	// Built-in web UI (internal/ui): its own mux/Handler(), mounted as a
	// sibling of the JSON API under one http.Server. "/ui/" is more specific
	// than "/" so net/http.ServeMux routes every /ui/* request to uiSrv and
	// everything else (/v1/*, /healthz, /readyz, /metrics) falls through to
	// srvAPI, regardless of registration order.
	//
	// Reuses the same dirStore buildDirectory (above, near the top of
	// cmdServe) already constructed for the API/discover/orchestrator wiring
	// -- NetBox-backed when configured, the local FileStore otherwise --
	// rather than opening a second, independent store that would always be
	// the local FileStore regardless of NetBox configuration.
	uiCfg := ui.Config{
		Directory: dirStore,
		Observe:   obsSvc,
		Jobs:      store,
		Profiles:  profStore,
		// Same deviceCreds value passed to srvAPI.WithDeviceCredentials above,
		// so the UI's credentials-edit action and the JSON API resolve BMC
		// credentials identically (NetBox/directory-aware, never a raw
		// secrets backend directly).
		Credentials:        credsSvc,
		Power:              devicePower{cfg: cfg, newBMC: redfish.NewBMC},
		Poll:               pollSvc,
		DefaultBMCUsername: cfg.BMCUsername,
		DefaultBMCPassword: cfg.BMCPassword,
		APIToken:           cfg.APIToken,
		Log:                log,
	}
	if orch != nil {
		// Only assign when non-nil: orch is a *job.Orchestrator, and a nil one
		// assigned directly into these interface-typed fields would produce a
		// non-nil api.JobStarter/JobCanceler wrapping a nil pointer -- the
		// classic typed-nil-in-interface trap. A future page handler doing
		// `if s.JobStarter != nil { s.JobStarter.StartAsync(...) }` would see a
		// non-nil interface and call into it, panicking inside
		// job.Orchestrator's methods instead of skipping the disabled path.
		uiCfg.JobStarter = orch
		uiCfg.JobCanceler = orch
	}
	uiSrv := ui.New(uiCfg)
	topMux := http.NewServeMux()
	topMux.Handle("/", srvAPI.Handler())
	topMux.Handle("/ui/", uiSrv.Handler())
	if cfg.ISODir != "" {
		if err := os.MkdirAll(cfg.ISODir, 0o755); err != nil {
			log.Warn("iso dir unavailable", "dir", cfg.ISODir, "err", err.Error())
		}
	}
	topMux.Handle("/iso/", http.StripPrefix("/iso/", api.NewISOHandlerWithVirtual(cfg.ISODir, virtISOs)))
	log.Info("built-in ISO HTTP server enabled", "dir", cfg.ISODir, "live_image", cfg.LiveImageDir, "debug_dir", cfg.ISODebugDir, "path", "/iso/")

	httpSrv := &http.Server{
		Addr:              cfg.HTTPAddr,
		Handler:           topMux,
		ReadHeaderTimeout: 10 * time.Second,
	}

	errCh := make(chan error, 1)
	go func() {
		log.Info("shoal serve listening", "addr", cfg.HTTPAddr, "version", Version)
		errCh <- httpSrv.ListenAndServe()
	}()

	select {
	case <-ctx.Done():
		log.Info("shutting down")
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := httpSrv.Shutdown(shutdownCtx); err != nil {
			log.Error("shutdown error", "err", err.Error())
			return 1
		}
		return 0
	case err := <-errCh:
		if err != nil && err != http.ErrServerClosed {
			log.Error("server error", "err", err.Error())
			return 1
		}
		return 0
	}
}

// seedPollTargets registers BMC endpoints from durable jobs for SEL/sensor poll.
//
// Each job's own CredentialRef is resolved via the secrets backend when
// present -- the same credential the job itself used to reach the BMC.
// Falling back unconditionally to the global SHOAL_BMC_* lab defaults (as
// this did previously) means the background poller authenticates every real
// device with the lab's shared admin/password instead of that device's own
// stored credential. Real iDRACs rate-limit and temporarily block the source
// IP after repeated failed logins ("Login attempt alert ... IP will be
// blocked for 60 seconds") -- so a poller re-seeded every 30s (cli.go above)
// against a real BMC with the wrong password is a self-inflicted, periodic
// denial of service against the exact BMC a live job needs to reach --
// producing the "iDRAC session/rate hiccup" and mid-boot virtual-media
// failures chased as external flakiness for most of 2026-08-25/26
// (PROVISIONING_PROGRESS.md) before this was found.
func seedPollTargets(ctx context.Context, p *poll.Poller, store jobstore.Store, cfg config.Config, sec secrets.Backend) {
	if p == nil || store == nil {
		return
	}
	states := []models.LifecycleState{
		models.StateProvisioning,
		models.StateProvisioned,
		models.StateFailed,
	}
	for _, st := range states {
		list, err := store.ListByState(ctx, st)
		if err != nil {
			continue
		}
		for _, j := range list {
			if j.BMCEndpoint == "" || j.DeviceID == "" {
				continue
			}
			user, pass := cfg.BMCUsername, cfg.BMCPassword
			if j.CredentialRef != "" && sec != nil {
				if cred, err := sec.Get(ctx, j.CredentialRef); err == nil {
					user, pass = cred.Username, cred.Password
				}
			}
			_ = p.SetTarget(poll.Target{
				DeviceID: j.DeviceID,
				BMC: redfish.Config{
					BaseURL:  j.BMCEndpoint,
					Username: user,
					Password: pass,
					AuthMode: cfg.RedfishAuthMode,
					TLSMode:  cfg.RedfishTLSMode,
					CAFile:   cfg.RedfishCAFile,
				},
			})
		}
	}
}

func newLogger(level string) *slog.Logger {
	var lv slog.Level
	switch level {
	case "debug":
		lv = slog.LevelDebug
	case "warn":
		lv = slog.LevelWarn
	case "error":
		lv = slog.LevelError
	default:
		lv = slog.LevelInfo
	}
	h := slog.NewJSONHandler(os.Stderr, &slog.HandlerOptions{
		Level:       lv,
		ReplaceAttr: redact.ReplaceAttr,
	})
	return slog.New(h)
}

type eventProgressTee struct {
	inner  jobport.JobProgress
	events eventlog.Store
}

func (t eventProgressTee) ApplyMarker(ctx context.Context, jobID string, m models.SOLMarker) error {
	if t.events != nil {
		sev := eventlog.SeverityInfo
		if m.State == "ERROR" {
			sev = eventlog.SeverityError
		} else if m.State == "WARN" {
			sev = eventlog.SeverityWarn
		}
		_, _ = t.events.Append(ctx, eventlog.Event{
			JobID:    jobID,
			Source:   "console",
			Type:     "sol.marker",
			Severity: sev,
			Summary:  fmt.Sprintf("SOL %s (%s) %s", m.Phase, m.State, m.Detail),
			Data: map[string]any{
				"phase":   m.Phase,
				"state":   m.State,
				"percent": m.Percent,
				"detail":  m.Detail,
			},
		})
	}
	if t.inner != nil {
		return t.inner.ApplyMarker(ctx, jobID, m)
	}
	return nil
}

func (t eventProgressTee) ReportStall(ctx context.Context, jobID, reason string) error {
	if t.events != nil {
		_, _ = t.events.Append(ctx, eventlog.Event{
			JobID:    jobID,
			Source:   "console",
			Type:     "sol.stalled",
			Severity: eventlog.SeverityWarn,
			Summary:  "SOL stall detected: " + reason,
		})
	}
	if t.inner != nil {
		return t.inner.ReportStall(ctx, jobID, reason)
	}
	return nil
}

func (t eventProgressTee) ReportTransportError(ctx context.Context, jobID string, err error) error {
	if t.events != nil && err != nil {
		_, _ = t.events.Append(ctx, eventlog.Event{
			JobID:    jobID,
			Source:   "console",
			Type:     "sol.disconnected",
			Severity: eventlog.SeverityWarn,
			Summary:  "SOL transport disconnected: " + err.Error(),
		})
	}
	if t.inner != nil {
		return t.inner.ReportTransportError(ctx, jobID, err)
	}
	return nil
}
