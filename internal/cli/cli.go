// SPDX-License-Identifier: AGPL-3.0-or-later

// Package cli implements flag-based subcommands for the shoal binary.
package cli

import (
	"context"
	"crypto/tls"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/mattcburns/shoal/internal/api"
	"github.com/mattcburns/shoal/internal/common/config"
	"github.com/mattcburns/shoal/internal/common/directory"
	"github.com/mattcburns/shoal/internal/common/eventlog"
	"github.com/mattcburns/shoal/internal/common/observability"
	"github.com/mattcburns/shoal/internal/common/redact"
	"github.com/mattcburns/shoal/internal/common/redfish"
	"github.com/mattcburns/shoal/internal/common/secrets"
	"github.com/mattcburns/shoal/internal/common/telemetry"
	"github.com/mattcburns/shoal/internal/core/ai"
	"github.com/mattcburns/shoal/internal/core/fewshot"
	"github.com/mattcburns/shoal/internal/core/ocr"
	"github.com/mattcburns/shoal/internal/core/reconcile"
	"github.com/mattcburns/shoal/internal/discover"
	"github.com/mattcburns/shoal/internal/observe"
	"github.com/mattcburns/shoal/internal/observe/poll"
	"github.com/mattcburns/shoal/internal/primitives"
	"github.com/mattcburns/shoal/internal/primitives/bundle"
	"github.com/mattcburns/shoal/internal/primitives/script"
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
	case "discover":
		return cmdDiscover(args[1:])
	case "observe":
		return cmdObserve(args[1:])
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
	case "script":
		return cmdScript(args[1:])
	case "bundle":
		return cmdBundle(args[1:])
	case "mcp":
		return cmdMCP(args[1:])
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
	fmt.Fprintf(w, `shoal — AI-native bare-metal management platform & capability kernel

Usage:
  shoal <command> [flags]

Commands:
  version    Print version and exit
  serve      Run the HTTP API (/v1/*) and built-in ISO/VirtualISO server (/iso/)
  discover   Assets: probe | ingest | confirm
  observe    Monitoring: status | poll | ocr | power

Primitives Kernel (CLI -> shoal serve):
  primitives Self-discovery: list | describe <name>
  job        Device lease & receipt: start | status | list | complete | cancel
  events     Causal event stream: since | wait | history
  plan       Dynamic plan ledger: set | checkpoint | pause
  redfish    Authenticated BMC access: map | request | wait-task | push-firmware | rotate-password
  blob       Artifact & secret store: list | put | fetch | pull-oci | inspect-iso | expose
  media      Zero-copy VirtualISO: compose-iso | insert | eject
  console    SOL & KVM I/O: read | expect | send | screenshot
  guest      Live Linux over SOL: boot-live | exec | stream-image | put-file | get-file
  verify     OOB correctness proofs: bmc-hygiene | redfish | inband | boot-evidence
  guidance   In-context memory: match | search | get | save | feedback
  script     Portable operator scripts: schema | list | show | validate | save | run | delete
  bundle     Unextracted content bundles: list | export | import | sync | remove
  mcp        Stdio-to-HTTP MCP bridge: shoal mcp -api <url> [-token <tok>]

Examples:
  shoal serve -addr :8088 -iso-dir ./isos
  shoal discover probe -bmc-url https://192.168.1.100 -bmc-user root -bmc-pass …
  shoal observe poll -device-id node-1 -bmc-url https://192.168.1.100
  shoal job start -device node-1 -intent "Provision Ubuntu 24.04" -allow-disruptive -allow-destructive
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
	tlsCertFile := fs.String("tls-cert", cfg.TLSCertFile, "optional PEM TLS certificate file to enable HTTPS")
	tlsKeyFile := fs.String("tls-key", cfg.TLSKeyFile, "optional PEM TLS private key file to enable HTTPS")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	cfg.HTTPAddr = *addr
	cfg.ISODir = *isoDir
	cfg.TLSCertFile = strings.TrimSpace(*tlsCertFile)
	cfg.TLSKeyFile = strings.TrimSpace(*tlsKeyFile)
	if (cfg.TLSCertFile != "") != (cfg.TLSKeyFile != "") {
		fmt.Fprintln(os.Stderr, "config: SHOAL_TLS_CERT_FILE/-tls-cert and SHOAL_TLS_KEY_FILE/-tls-key must both be set")
		return 1
	}

	log := newLoggerWithFormat(cfg.LogLevel, cfg.LogFormat)
	slog.SetDefault(log)

	var tlsCfg *tls.Config
	if cfg.TLSCertFile != "" {
		cert, err := tls.LoadX509KeyPair(cfg.TLSCertFile, cfg.TLSKeyFile)
		if err != nil {
			log.Error("failed to load TLS certificate/key", "cert_file", cfg.TLSCertFile, "err", err.Error())
			return 1
		}
		tlsCfg = &tls.Config{
			MinVersion:   tls.VersionTLS12,
			Certificates: []tls.Certificate{cert},
		}
	}
	guestCASHA256, err := config.ResolveGuestCASHA256(cfg)
	if err != nil {
		log.Error("failed to resolve guest TLS pin", "err", err.Error())
		return 1
	}
	guestBaseURL := config.ResolveGuestBaseURL(cfg)

	srvAPI := api.New(cfg, log).WithVersion(Version)
	if cfg.PprofEnabled {
		srvAPI.WithPprof()
		log.Warn("pprof debug endpoints enabled at /debug/pprof/")
	}
	secretBackend, err := openSecrets(cfg, log)
	if err != nil {
		log.Error("secrets backend unavailable", "err", err.Error())
		return 1
	}
	dirStore, err := buildDirectory(cfg, log)
	if err != nil {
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
	tracer := observability.NewTracer(cfg.OTLPEndpoint, cfg.TraceRingSize, Version, log)
	defer func() {
		flushCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		tracer.Close(flushCtx)
	}()
	if cfg.OTLPEndpoint != "" {
		log.Info("OTLP trace exporter enabled", "endpoint", cfg.OTLPEndpoint, "ring_size", cfg.TraceRingSize)
	}
	primKernel, pkErr := primitives.NewKernel(primitives.KernelOptions{
		Log:                log,
		JobsDir:            jobsDir(cfg),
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
		GuestBaseURL:       guestBaseURL,
		GuestCASHA256:      guestCASHA256,
		HTTPListenAddr:     cfg.HTTPAddr,
		LiveImageDir:       cfg.LiveImageDir,
		SerialTransport:    cfg.SerialTransport,
		SOLLinePace:        5 * time.Millisecond,
		AuthMode:           cfg.RedfishAuthMode,
		TLSMode:            cfg.RedfishTLSMode,
		CAFile:             cfg.RedfishCAFile,
		DefaultBMCUsername: cfg.BMCUsername,
		DefaultBMCPassword: cfg.BMCPassword,
		Tracer:             tracer,
	})
	pruneCtx, cancelPrune := context.WithCancel(ctx)
	defer cancelPrune()
	if pkErr != nil {
		log.Warn("primitives kernel unavailable", "err", pkErr.Error())
	} else {
		reconciled := primKernel.ReconcileOrphans(ctx)
		if reconciled > 0 {
			log.Info("reconciled orphaned agent leases on startup", "count", reconciled)
		}
		go primKernel.RunCleanupSweeper(ctx, 60*time.Second)
		srvAPI.WithPrimitives(primKernel)
		srvAPI.WithDrainHook(func() {
			cancelPrune()
			log.Info("admin drain triggered via API", "active_jobs", primKernel.ActiveJobCount())
		})
		if scStore, scErr := script.NewStore(filepath.Join(cfg.DataDir, "scripts")); scErr != nil {
			log.Warn("script store unavailable", "err", scErr.Error())
		} else {
			scRunner := &script.Runner{
				Store:   scStore,
				Kernel:  primKernel,
				Secrets: secretBackend,
			}
			srvAPI.WithScripts(scStore, scRunner)
			if bStore, bErr := bundle.NewStore(filepath.Join(cfg.DataDir, "bundles"), Version, scStore, guidStore); bErr != nil {
				log.Warn("bundle store unavailable", "err", bErr.Error())
			} else {
				srvAPI.WithBundles(bStore)
				log.Info("bundle overlay store enabled", "bundles", len(bStore.List()))
			}
			log.Info("operator script store enabled", "count", len(scStore.List("")))
		}
		log.Info("primitives kernel enabled")
	}

	var telemStore telemetry.Store
	if ts, tCloser, err := openTelemetryStore(cfg); err != nil {
		log.Error("telemetry store open failed; observe events/poll disabled", "err", err.Error())
	} else {
		if tCloser != nil {
			defer tCloser()
		}
		telemStore = ts
	}

	var evPruner eventlogPruner
	if p, ok := evStore.(eventlogPruner); ok {
		evPruner = p
	}
	var tPruner telemetryPruner
	if p, ok := telemStore.(telemetryPruner); ok {
		tPruner = p
	}
	pruneOpts := retentionPrunerOptions{
		Log:                    log,
		EventStore:             evPruner,
		TelemetryStore:         tPruner,
		EventRetentionDays:     cfg.EventRetentionDays,
		TelemetryRetentionDays: cfg.TelemetryRetentionDays,
		Interval:               24 * time.Hour,
	}
	if primKernel != nil {
		pruneOpts.MinActiveSeq = primKernel.MinActiveEventSeq
		pruneOpts.IsDraining = primKernel.IsDraining
	}
	go runRetentionPruner(pruneCtx, pruneOpts)

	var jobSource observe.JobSource
	var watchState observe.WatchState
	if primKernel != nil {
		jobSource = primKernel
		watchState = primKernel
	}
	obsSvc := observe.New(log, jobSource, telemStore, watchState)
	srvAPI.WithObserve(obsSvc)
	log.Info("observe device status API enabled", "telemetry", telemStore != nil)

	if telemStore != nil {
		poller := poll.New(log, telemStore, redfish.NewBMC)
		if cfg.PollIdleInterval > 0 {
			poller.IdleInterval = cfg.PollIdleInterval
		}
		if cfg.PollWatchInterval > 0 {
			poller.WatchInterval = cfg.PollWatchInterval
		}
		if primKernel != nil {
			poller.Watching = primKernel
		}
		poller.EventLog = evStore
		if rec != nil {
			poller.Events = rec
		}
		seedPollTargets(ctx, poller, dirStore, jobSource, cfg, secretBackend)
		go func() {
			ticker := time.NewTicker(30 * time.Second)
			defer ticker.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-ticker.C:
					seedPollTargets(ctx, poller, dirStore, jobSource, cfg, secretBackend)
				}
			}
		}()
		go poller.Run(ctx)
		srvAPI.WithDevicePoll(devicePoll{p: poller, cfg: cfg})
		log.Info("observe SEL/sensor poller started",
			"idle", poller.IdleInterval.String(),
			"watch", poller.WatchInterval.String(),
		)
	}

	topMux := http.NewServeMux()
	topMux.Handle("/", srvAPI.Handler())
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
		TLSConfig:         tlsCfg,
		ReadHeaderTimeout: 10 * time.Second,
	}

	errCh := make(chan error, 1)
	go func() {
		if tlsCfg != nil {
			log.Info("shoal serve listening", "addr", cfg.HTTPAddr, "tls", true, "guest_url", guestBaseURL, "guest_ca_sha256", guestCASHA256, "version", Version)
			errCh <- httpSrv.ListenAndServeTLS("", "")
			return
		}
		log.Info("shoal serve listening", "addr", cfg.HTTPAddr, "tls", false, "version", Version)
		errCh <- httpSrv.ListenAndServe()
	}()

	select {
	case <-ctx.Done():
		if primKernel != nil {
			primKernel.SetDraining(true)
			if active := primKernel.ActiveJobCount(); active > 0 && cfg.DrainTimeout > 0 {
				log.Info("draining active jobs before shutdown", "active_jobs", active, "timeout", cfg.DrainTimeout.String())
				deadline := time.Now().Add(cfg.DrainTimeout)
				ticker := time.NewTicker(500 * time.Millisecond)
				for primKernel.ActiveJobCount() > 0 && time.Now().Before(deadline) {
					<-ticker.C
				}
				ticker.Stop()
				if rem := primKernel.ActiveJobCount(); rem > 0 {
					log.Warn("drain timeout reached with active jobs still running", "active_jobs", rem)
				}
			}
		}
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

// seedPollTargets registers BMC endpoints from the device directory and durable
// Primitives Kernel jobs for background SEL/sensor polling, always preferring
// each device's/job's stored CredentialRef over global SHOAL_BMC_* defaults so
// real iDRAC/iLO BMCs are never locked out by wrong fallback credentials.
func seedPollTargets(ctx context.Context, p *poll.Poller, dir directory.Store, jobs observe.JobSource, cfg config.Config, sec secrets.Backend) {
	if p == nil {
		return
	}
	endpointFor := func(raw string) string {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			return ""
		}
		if strings.HasPrefix(raw, "http://") || strings.HasPrefix(raw, "https://") {
			return raw
		}
		if cfg.RedfishTLSMode == "off" {
			return "http://" + raw
		}
		return "https://" + raw
	}
	p.SetDefaultCreds(cfg.BMCUsername, cfg.BMCPassword)

	if dir != nil {
		if devs, err := dir.ListDevices(ctx); err == nil {
			for _, d := range devs {
				id := strings.TrimSpace(d.ID)
				if id == "" {
					id = strings.TrimSpace(d.Serial)
				}
				bmcURL := endpointFor(d.BMCIP)
				if id == "" || bmcURL == "" {
					continue
				}
				_ = p.SetTarget(poll.Target{
					DeviceID:      id,
					CredentialRef: d.CredentialRef,
					Secrets:       sec,
					BMC: redfish.Config{
						BaseURL:  bmcURL,
						AuthMode: cfg.RedfishAuthMode,
						TLSMode:  cfg.RedfishTLSMode,
						CAFile:   cfg.RedfishCAFile,
					},
				})
			}
		}
	}

	if jobs != nil {
		for _, j := range jobs.ListJobs("") {
			if j.BMCEndpoint == "" || j.DeviceID == "" {
				continue
			}
			_ = p.SetTarget(poll.Target{
				DeviceID:      j.DeviceID,
				SystemID:      j.SystemID,
				CredentialRef: j.CredentialRef,
				Secrets:       sec,
				BMC: redfish.Config{
					BaseURL:  j.BMCEndpoint,
					AuthMode: cfg.RedfishAuthMode,
					TLSMode:  cfg.RedfishTLSMode,
					CAFile:   cfg.RedfishCAFile,
				},
			})
		}
	}
}

func newLogger(level string) *slog.Logger {
	return newLoggerWithFormat(level, os.Getenv("SHOAL_LOG_FORMAT"))
}

func newLoggerWithFormat(level, format string) *slog.Logger {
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
	opts := &slog.HandlerOptions{
		Level:       lv,
		ReplaceAttr: redact.ReplaceAttr,
	}
	var h slog.Handler
	if strings.EqualFold(strings.TrimSpace(format), "text") {
		h = slog.NewTextHandler(os.Stderr, opts)
	} else {
		h = slog.NewJSONHandler(os.Stderr, opts)
	}
	return slog.New(h)
}
