// SPDX-License-Identifier: AGPL-3.0-or-later

package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/mattcburns/shoal/internal/api"
	"github.com/mattcburns/shoal/internal/common/audit"
	"github.com/mattcburns/shoal/internal/common/auth"
	"github.com/mattcburns/shoal/internal/common/config"
	"github.com/mattcburns/shoal/internal/common/directory"
	"github.com/mattcburns/shoal/internal/common/eventlog"
	"github.com/mattcburns/shoal/internal/common/netvrf"
	"github.com/mattcburns/shoal/internal/common/observability"
	"github.com/mattcburns/shoal/internal/common/redact"
	"github.com/mattcburns/shoal/internal/common/redfish"
	"github.com/mattcburns/shoal/internal/common/redfish/profiles"
	"github.com/mattcburns/shoal/internal/common/secrets"
	"github.com/mattcburns/shoal/internal/common/security"
	"github.com/mattcburns/shoal/internal/common/telemetry"
	"github.com/mattcburns/shoal/internal/common/tlsutil"
	"github.com/mattcburns/shoal/internal/discover"
	"github.com/mattcburns/shoal/internal/observe"
	"github.com/mattcburns/shoal/internal/observe/poll"
	"github.com/mattcburns/shoal/internal/primitives"
	"github.com/mattcburns/shoal/internal/primitives/attest"
	"github.com/mattcburns/shoal/internal/primitives/bundle"
	"github.com/mattcburns/shoal/internal/primitives/script"
	"github.com/mattcburns/shoal/internal/primitives/trustbundle"
)

var Version = "0.8.0"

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
	case "guide":
		return cmdGuide(args[1:])
	case "mcp":
		return cmdMCP(args[1:])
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
	case "vendor":
		return cmdVendor(args[1:])
	case "device":
		return cmdDevice(args[1:])
	case "auth":
		return cmdAuth(args[1:])
	case "audit":
		return cmdAudit(args[1:])
	case "security":
		return cmdSecurity(args[1:])
	case "attest":
		return cmdAttest(args[1:])
	case "sanitize":
		return cmdSanitize(args[1:])
	case "trust-bundle":
		return cmdTrustBundle(args[1:])
	case "cc":
		return cmdCC(args[1:])
	case "db":
		return cmdDB(args[1:])
	case "rotate":
		return cmdRotate(args[1:])
	case "openapi":
		return cmdOpenAPI(args[1:])
	case "doctor":
		return cmdDoctor(args[1:])
	case "secrets":
		return cmdSecrets(args[1:])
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
	_, _ = fmt.Fprintf(w, `shoal — cross-platform BMC-centric bare-metal lifecycle

Usage:
  shoal <command> [flags]

Commands:
  version    Print version and exit
  serve      Run the HTTP API (/v1/*) and built-in ISO/VirtualISO server (/iso/)
  discover   Assets: probe | ingest
  observe    Monitoring: status | poll | screenshot | power

Primitives Kernel (CLI -> shoal serve):
  guide      Single-command AI agent context loader (online + offline fallback)
  mcp        Stdio-to-HTTP MCP bridge for local MCP clients (forwards to POST /mcp)
  primitives Self-discovery: list | describe <name>
  job        Device lease & receipt: start | status | list | trace | complete | cancel
  events     Causal event stream: since | wait | history
  plan       Dynamic plan ledger: set | checkpoint | pause
  redfish    Authenticated BMC access: map | request | power | boot-override | wait-task | push-firmware | rotate-password | cert | secure-boot | sanitize
  blob       Artifact & secret store: list | put | fetch | pull-oci | inspect-iso | expose | evict
  media      Zero-copy VirtualISO: compose-iso | insert | eject
  console    SOL & KVM I/O: read | expect | send | screenshot
  guest      Live Linux over SOL/HTTPS: boot-live | exec | stream-image | put-file | get-file | sanitize
  verify     OOB correctness proofs: bmc-hygiene | redfish | inband | boot-evidence | confidential-compute
  guidance   In-context memory: match | search | get | save | feedback | delete
  script     Portable operator scripts: schema | list | show | validate | save | run | delete
  bundle     Unextracted content bundles: list | export | import | sync | remove
  vendor     Declarative vendor profiles: schema | list | get | put | delete | validate | match
  device     Device inventory & credentials: list | get | upsert | delete | set-state | credentials-get | credentials-put | firmware | bios | storage | network | bmc
  auth       Access control & RBAC: whoami | key | role | oidc-mapping
  audit      Security audit log: query
  security   Security signing keys & metadata: signing-key | keygen
  attest     TPM 2.0 attestation: tpm | policy | receipt
  sanitize   NIST SP 800-88 sanitization: run | redfish | cert
  trust-bundle Offline HW trust bundles: schema | list | get | import | put | export | verify | delete
  cc         Confidential computing: configure | probe | attest
  rotate     Bulk BMC rotation: passwords | certs | list | get | items | pause | resume | cancel | retry | delete
  db         SQLite operational stores: backup
  openapi    OpenAPI 3.1 spec: export | validate
  doctor     Preflight & live operational diagnostics (-local, -probe-bmcs, -strict, -json)
  secrets    Encrypted local secrets maintenance: rekey

Examples:
  shoal guide
  shoal serve -addr :8088 -iso-dir ./isos
  shoal discover probe -bmc-url https://192.168.1.100 -bmc-user root -bmc-pass …
  shoal observe poll -device-id node-1 -bmc-url https://192.168.1.100
  shoal job start -device node-1 -intent "Provision Ubuntu 24.04" -allow-disruptive -allow-destructive
`)
}

func cmdVersion(w io.Writer) int {
	_, _ = fmt.Fprintln(w, Version)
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
	storageProfile := fs.String("storage-profile", cfg.StorageProfile, "storage profile: standard | switch")
	httpVRF := fs.String("http-vrf", cfg.HTTPVRF, "optional Linux VRF interface for northbound HTTP listener")
	isoAddr := fs.String("iso-addr", cfg.ISOHTTPAddr, "optional dedicated listen address for BMC-facing /iso/* traffic")
	isoVRF := fs.String("iso-vrf", cfg.ISOHTTPVRF, "optional Linux VRF interface for dedicated /iso/* listener")
	bmcVRF := fs.String("bmc-vrf", cfg.BMCVRF, "optional Linux VRF interface for outbound BMC dialers")
	artifactVRF := fs.String("artifact-vrf", cfg.ArtifactVRF, "optional Linux VRF interface for outbound artifact/OCI dialers")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	cfg.HTTPAddr = *addr
	cfg.ISODir = *isoDir
	cfg.StorageProfile = strings.ToLower(strings.TrimSpace(*storageProfile))
	cfg.HTTPVRF = strings.TrimSpace(*httpVRF)
	cfg.ISOHTTPAddr = strings.TrimSpace(*isoAddr)
	cfg.ISOHTTPVRF = strings.TrimSpace(*isoVRF)
	cfg.BMCVRF = strings.TrimSpace(*bmcVRF)
	cfg.ArtifactVRF = strings.TrimSpace(*artifactVRF)
	cfg.ApplySwitchDefaults(
		strings.TrimSpace(os.Getenv("SHOAL_TELEMETRY_STORE")) != "",
		strings.TrimSpace(os.Getenv("SHOAL_MAX_CONCURRENT_POLLS")) != "",
		strings.TrimSpace(os.Getenv("SHOAL_TRACE_RING_SIZE")) != "",
	)
	if err := cfg.Validate(); err != nil {
		fmt.Fprintf(os.Stderr, "config: %v\n", err)
		return 1
	}

	log := newLoggerWithFormat(cfg.LogLevel, cfg.LogFormat)
	slog.SetDefault(log)

	srvAPI := api.New(cfg, log).WithVersion(Version)
	if cfg.PprofEnabled {
		srvAPI.WithPprof()
		log.Warn("pprof debug endpoints enabled at /debug/pprof/")
	}
	secretBackend, err := openSecrets(cfg, log)
	if err != nil {
		log.Error("secrets backend unavailable", "backend", cfg.SecretsBackend, "err", err.Error())
		return 1
	}
	stores, err := openRuntimeStores(cfg, log)
	if err != nil {
		log.Error("sqlite stores unavailable", "err", err.Error())
		return 1
	}
	defer func() { _ = stores.Close() }()
	dirStore := stores.dir
	vendorReg, vErr := openVendorRegistry(cfg)
	if vErr != nil {
		log.Warn("vendor profiles registry unavailable; falling back to builtins", "err", vErr.Error())
		vendorReg = profiles.DefaultRegistry()
	}
	srvAPI.WithVendors(vendorReg)
	authStore := stores.auth
	var oidcVerifier *auth.OIDCVerifier
	if cfg.OIDCIssuer != "" || cfg.OIDCJWKSURL != "" {
		ov, oErr := auth.NewOIDCVerifier(auth.OIDCConfig{
			Issuer:      cfg.OIDCIssuer,
			Audience:    cfg.OIDCAudience,
			JWKSURL:     cfg.OIDCJWKSURL,
			RolesClaim:  cfg.OIDCRolesClaim,
			ScopeClaim:  cfg.OIDCScopeClaim,
			CAFile:      cfg.OIDCCAFile,
			TLSPQCMode:  cfg.TLSPQCMode,
			AllowedAlgs: cfg.OIDCAllowedAlgs,
		})
		if oErr != nil {
			log.Error("OIDC verifier configuration invalid", "err", oErr.Error())
			return 1
		}
		oidcVerifier = ov
		log.Info("OIDC JWT bearer verification enabled", "issuer", cfg.OIDCIssuer, "audience", cfg.OIDCAudience)
	}
	authenticator := auth.NewAuthenticator(auth.Config{
		StaticAPIToken: cfg.APIToken,
		AuthRequired:   cfg.AuthRequired,
		Store:          authStore,
		OIDC:           oidcVerifier,
	})
	srvAPI.WithAuth(authStore, authenticator)
	if !authenticator.AuthActive() {
		log.Warn("authentication is disabled (no SHOAL_API_TOKEN, API keys, or OIDC issuer configured); running in anonymous local dev mode")
	} else if cfg.AuthRequired && cfg.APIToken == "" && oidcVerifier == nil && !authStore.HasKeys() {
		log.Warn("SHOAL_AUTH_REQUIRED=true with no configured auth sources; all /v1/* and /mcp requests will fail closed with 401")
	}
	auditStore := stores.audit
	if st, ok := auditStore.(*audit.SQLiteStore); ok {
		var fwds []audit.Forwarder
		if cfg.AuditWebhookURL != "" {
			fwds = append(fwds, audit.NewWebhookForwarder(cfg.AuditWebhookURL, cfg.AuditWebhookToken, tlsutil.PQCMode(cfg.TLSPQCMode), log))
		}
		if cfg.AuditSyslogAddr != "" {
			if sf, serr := audit.NewSyslogForwarder(cfg.AuditSyslogAddr, tlsutil.PQCMode(cfg.TLSPQCMode), log); serr == nil {
				fwds = append(fwds, sf)
			} else {
				log.Warn("audit syslog forwarder disabled", "err", serr.Error())
			}
		}
		if len(fwds) > 0 {
			st.SetForwarders(fwds...)
		}
	}
	srvAPI.WithAudit(auditStore)
	srvAPI.WithDBBackup(stores.pair)
	credsSvc := deviceCreds{secrets: secretBackend, dir: dirStore}
	srvAPI.WithDeviceCredentials(credsSvc)
	srvAPI.WithDevicePower(devicePower{cfg: cfg, newBMC: redfish.NewBMC, vendorProfiles: vendorReg})
	srvAPI.WithDirectory(dirStore)
	var bgWG sync.WaitGroup
	virtISOs := api.NewVirtualISORegistry()
	defer virtISOs.Close()
	defer bgWG.Wait()
	ctx, stop := notifyContext(context.Background())
	defer stop()

	disc := discover.New(log, secretBackend, dirStore)
	srvAPI.WithDiscover(disc)
	log.Info("discover API enabled")

	imgPuller := openImagePuller(cfg)

	evStore := stores.events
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
	if err := tracer.SetTLSPQCMode(tlsutil.PQCMode(cfg.TLSPQCMode)); err != nil {
		log.Warn("OTLP TLS PQC mode configuration failed", "err", err.Error())
	}
	defer func() {
		flushCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		tracer.Close(flushCtx)
	}()
	if cfg.OTLPEndpoint != "" {
		log.Info("OTLP trace exporter enabled", "endpoint", cfg.OTLPEndpoint, "ring_size", cfg.TraceRingSize)
	}
	var tlsCertSHA256 string
	if cfg.TLSCertFile != "" {
		pin, perr := tlsutil.CertFileSHA256(cfg.TLSCertFile)
		if perr != nil {
			log.Warn("failed to compute TLS cert sha256 pin for guest transport", "err", perr.Error())
		} else {
			tlsCertSHA256 = pin
		}
	}
	receiptSigner, rsErr := security.NewReceiptSignerFromFile(cfg.ReceiptSigningKeyFile)
	if rsErr != nil {
		log.Error("receipt signing key configuration invalid", "err", rsErr.Error())
		return 1
	}
	if !receiptSigner.Enabled() {
		log.Warn(security.StartupSigningDisabledLog)
	}
	tbStore, tbErr := trustbundle.NewStore(cfg.TrustBundlesDir)
	if tbErr != nil {
		log.Warn("trust bundle store unavailable", "err", tbErr.Error())
	}
	attStore := stores.attest
	attVer := attest.NewVerifier(attest.VerifierOptions{
		ExternalURL: cfg.AttestVerifierURL,
		ExternalCmd: cfg.AttestVerifierCmd,
	})
	sanStore := stores.sanitize
	primKernel, pkErr := primitives.NewKernel(primitives.KernelOptions{
		Log:                   log,
		JobsDir:               jobsDir(cfg),
		JobStore:              stores.jobs,
		Events:                evStore,
		Blobs:                 blobStore,
		Guidance:              guidStore,
		VendorProfiles:        vendorReg,
		Secrets:               secretBackend,
		Directory:             dirStore,
		NewBMC:                redfish.NewBMC,
		VirtualISOs:           virtISOs,
		ImagePuller:           imgPuller,
		ISOBaseURL:            cfg.ISOBaseURL,
		ISODebugDir:           cfg.ISODebugDir,
		HTTPListenAddr:        cfg.HTTPAddr,
		ISOListenAddr:         cfg.ISOHTTPAddr,
		LiveImageDir:          cfg.LiveImageDir,
		EphemeralDir:          cfg.EphemeralDir,
		BMCVRF:                cfg.BMCVRF,
		SerialTransport:       cfg.SerialTransport,
		GuestTransport:        cfg.GuestTransport,
		GuestBaseURL:          cfg.GuestBaseURL,
		GuestRPCMaxBytes:      cfg.GuestRPCMaxBytes,
		TLSCertSHA256:         tlsCertSHA256,
		SOLLinePace:           5 * time.Millisecond,
		AuthMode:              cfg.RedfishAuthMode,
		RedfishInsecure:       cfg.RedfishInsecure,
		TLSPQCMode:            cfg.TLSPQCMode,
		CAFile:                cfg.RedfishCAFile,
		CADir:                 bmcCADir(cfg),
		SSHHostKeyFingerprint: cfg.BMCSSHHostKeyFingerprint,
		SSHStrictHostKey:      cfg.BMCSSHStrictHostKey,
		SSHRequirePQKEX:       cfg.BMCSSHRequirePQKEX,
		DefaultBMCUsername:    cfg.BMCUsername,
		DefaultBMCPassword:    cfg.BMCPassword,
		Tracer:                tracer,
		ReceiptSigner:         receiptSigner,
		TrustBundles:          tbStore,
		AttestStore:           attStore,
		AttestVerifier:        attVer,
		SanitizeStore:         sanStore,
		AuditStore:            auditStore,
		RotationStore:         stores.rotations,
		APIKeyRevoker:         authKeyRevokerAdapter{store: authStore},
		HotTerminalJobs:       cfg.HotJobCache,
		MaxConcurrentJobs:     cfg.MaxConcurrentJobs,
		MaxConcurrentBoots:    cfg.MaxConcurrentBoots,
	})
	if pkErr != nil {
		log.Warn("primitives kernel unavailable", "err", pkErr.Error())
	} else {
		defer primKernel.StopRotations()
		reconciled := primKernel.ReconcileOrphans(ctx)
		if reconciled > 0 {
			log.Info("reconciled orphaned agent leases on startup", "count", reconciled)
		}
		bgWG.Go(func() {
			primKernel.RunCleanupSweeper(ctx, 60*time.Second)
		})
		srvAPI.WithPrimitives(primKernel)
		srvAPI.WithDrainHook(func() {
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
				bStore.SetVendorRegistry(vendorReg)
				srvAPI.WithBundles(bStore)
				log.Info("bundle overlay store enabled", "bundles", len(bStore.List()))
			}
			log.Info("operator script store enabled", "count", len(scStore.List("")))
		}
		log.Info("primitives kernel enabled")
	}

	telemStore := stores.telem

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
		poller.SetMaxConcurrent(cfg.MaxConcurrentPolls)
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
		var leaseJobs leaseHoldingJobs
		if primKernel != nil {
			leaseJobs = primKernel
		}
		seedPollTargets(ctx, poller, dirStore, leaseJobs, cfg, secretBackend, vendorReg)
		bgWG.Go(func() {
			ticker := time.NewTicker(30 * time.Second)
			defer ticker.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-ticker.C:
					seedPollTargets(ctx, poller, dirStore, leaseJobs, cfg, secretBackend, vendorReg)
				}
			}
		})
		bgWG.Go(func() {
			poller.Run(ctx)
		})
		srvAPI.WithDevicePoll(devicePoll{p: poller, cfg: cfg})
		log.Info("observe SEL/sensor poller started",
			"idle", poller.IdleInterval.String(),
			"watch", poller.WatchInterval.String(),
		)
	}

	effectiveISODir := cfg.ISODir
	if cfg.StorageProfile == "switch" && effectiveISODir != "" {
		log.Warn("SHOAL_ISO_DIR local disk serving is disabled under SHOAL_STORAGE_PROFILE=switch", "dir", effectiveISODir)
		effectiveISODir = ""
	}
	if effectiveISODir != "" {
		if err := os.MkdirAll(effectiveISODir, 0o750); err != nil {
			log.Warn("iso dir unavailable", "dir", effectiveISODir, "err", err.Error())
		}
	}
	isoHandler := http.StripPrefix("/iso/", api.NewISOHandlerWithVirtual(effectiveISODir, virtISOs))
	splitISO := cfg.ISOHTTPAddr != ""

	var httpHandler http.Handler
	if splitISO {
		httpHandler = srvAPI.Handler()
	} else {
		topMux := http.NewServeMux()
		topMux.Handle("/", srvAPI.Handler())
		topMux.Handle("/iso/", isoHandler)
		httpHandler = topMux
		log.Info("built-in ISO HTTP server enabled", "dir", effectiveISODir, "live_image", cfg.LiveImageDir, "debug_dir", cfg.ISODebugDir, "path", "/iso/")
	}

	httpSrv := &http.Server{
		Addr:              cfg.HTTPAddr,
		Handler:           httpHandler,
		ReadHeaderTimeout: 10 * time.Second,
	}
	if cfg.TLSCertFile != "" {
		tlsCfg, terr := tlsutil.ServerConfig(tlsutil.ServerOptions{
			CertFile:     cfg.TLSCertFile,
			KeyFile:      cfg.TLSKeyFile,
			ClientCAFile: cfg.TLSClientCAFile,
			Mode:         tlsutil.PQCMode(cfg.TLSPQCMode),
			Logger:       log,
		})
		if terr != nil {
			log.Error("api server TLS config failed", "err", terr.Error())
			return 1
		}
		httpSrv.TLSConfig = tlsCfg
	}

	httpLn, err := netvrf.Listen(ctx, "tcp", cfg.HTTPAddr, cfg.HTTPVRF)
	if err != nil {
		log.Error("api listener bind failed", "addr", cfg.HTTPAddr, "vrf", cfg.HTTPVRF, "err", err.Error())
		return 1
	}

	var isoSrv *http.Server
	var isoLn interface{ Close() error }
	if splitISO {
		isoMux := http.NewServeMux()
		isoMux.Handle("/iso/", isoHandler)
		isoSrv = &http.Server{
			Addr:              cfg.ISOHTTPAddr,
			Handler:           isoMux,
			ReadHeaderTimeout: 10 * time.Second,
		}
		ln, lerr := netvrf.Listen(ctx, "tcp", cfg.ISOHTTPAddr, cfg.ISOHTTPVRF)
		if lerr != nil {
			_ = httpLn.Close()
			log.Error("iso listener bind failed", "addr", cfg.ISOHTTPAddr, "vrf", cfg.ISOHTTPVRF, "err", lerr.Error())
			return 1
		}
		isoLn = ln
		log.Info("dedicated ISO HTTP listener enabled", "addr", cfg.ISOHTTPAddr, "vrf", cfg.ISOHTTPVRF, "storage_profile", cfg.StorageProfile)
		errCh := make(chan error, 2)
		if cfg.EventRetentionDays > 0 || cfg.TelemetryRetentionDays > 0 || cfg.AuditRetentionDays > 0 {
			bgWG.Go(func() {
				runRetentionPruner(ctx, log, evStore, telemStore, auditStore, primKernel, cfg)
			})
		}
		go func() {
			if httpSrv.TLSConfig != nil {
				log.Info("shoal serve listening (TLS 1.3)", "addr", cfg.HTTPAddr, "vrf", cfg.HTTPVRF, "version", Version, "pqc_mode", cfg.TLSPQCMode, "mtls", cfg.TLSClientCAFile != "")
				errCh <- httpSrv.ServeTLS(httpLn, "", "")
				return
			}
			log.Info("shoal serve listening", "addr", cfg.HTTPAddr, "vrf", cfg.HTTPVRF, "version", Version, "storage_profile", cfg.StorageProfile)
			errCh <- httpSrv.Serve(httpLn)
		}()
		go func() {
			errCh <- isoSrv.Serve(ln)
		}()
		return waitForShutdown(ctx, stop, errCh, func() {
			drainAndShutdown(log, primKernel, virtISOs, cfg, httpSrv, isoSrv)
		}, func(err error) int {
			_ = isoLn.Close()
			_ = httpLn.Close()
			if err != nil && !errors.Is(err, http.ErrServerClosed) {
				log.Error("server error", "err", err.Error())
				return 1
			}
			return 0
		})
	}

	if cfg.EventRetentionDays > 0 || cfg.TelemetryRetentionDays > 0 || cfg.AuditRetentionDays > 0 {
		bgWG.Go(func() {
			runRetentionPruner(ctx, log, evStore, telemStore, auditStore, primKernel, cfg)
		})
	}

	errCh := make(chan error, 1)
	go func() {
		if httpSrv.TLSConfig != nil {
			log.Info("shoal serve listening (TLS 1.3)", "addr", cfg.HTTPAddr, "vrf", cfg.HTTPVRF, "version", Version, "pqc_mode", cfg.TLSPQCMode, "mtls", cfg.TLSClientCAFile != "")
			errCh <- httpSrv.ServeTLS(httpLn, "", "")
			return
		}
		log.Info("shoal serve listening", "addr", cfg.HTTPAddr, "vrf", cfg.HTTPVRF, "version", Version, "storage_profile", cfg.StorageProfile)
		errCh <- httpSrv.Serve(httpLn)
	}()

	return waitForShutdown(ctx, stop, errCh, func() {
		drainAndShutdown(log, primKernel, virtISOs, cfg, httpSrv, nil)
	}, func(err error) int {
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Error("server error", "err", err.Error())
			return 1
		}
		return 0
	})
}

func waitForShutdown(ctx context.Context, stop context.CancelFunc, errCh <-chan error, onSignal func(), onErr func(error) int) int {
	select {
	case <-ctx.Done():
		stop()
		onSignal()
		return 0
	case err := <-errCh:
		return onErr(err)
	}
}

type isoStreamCounter interface {
	ActiveStreamCount() int64
}

func drainAndShutdown(log *slog.Logger, primKernel *primitives.Kernel, isoStreams isoStreamCounter, cfg config.Config, httpSrv, isoSrv *http.Server) {
	activeStreams := func() int64 {
		if isoStreams == nil {
			return 0
		}
		return isoStreams.ActiveStreamCount()
	}
	if primKernel != nil {
		primKernel.SetDraining(true)
		if (primKernel.ActiveJobCount() > 0 || activeStreams() > 0) && cfg.DrainTimeout > 0 {
			log.Info("draining active jobs and ISO streams before shutdown", "active_jobs", primKernel.ActiveJobCount(), "active_iso_streams", activeStreams(), "timeout", cfg.DrainTimeout.String())
			deadline := time.Now().Add(cfg.DrainTimeout)
			ticker := time.NewTicker(500 * time.Millisecond)
			for (primKernel.ActiveJobCount() > 0 || activeStreams() > 0) && time.Now().Before(deadline) {
				<-ticker.C
			}
			ticker.Stop()
			if remJobs, remStreams := primKernel.ActiveJobCount(), activeStreams(); remJobs > 0 || remStreams > 0 {
				log.Warn("drain timeout reached with active work still running", "active_jobs", remJobs, "active_iso_streams", remStreams)
			}
		}
	}
	log.Info("shutting down")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := httpSrv.Shutdown(shutdownCtx); err != nil {
		log.Error("shutdown error", "err", err.Error())
	}
	if isoSrv != nil {
		if err := isoSrv.Shutdown(shutdownCtx); err != nil {
			log.Error("iso server shutdown error", "err", err.Error())
		}
	}
}

type leaseHoldingJobs interface {
	ListLeaseHoldingJobs() []primitives.AgentJob
}

func bmcCADir(cfg config.Config) string {
	if strings.TrimSpace(cfg.TrustDir) == "" {
		return ""
	}
	return filepath.Join(cfg.TrustDir, "bmc-cas")
}

func seedPollTargets(ctx context.Context, p *poll.Poller, dir directory.Store, jobs leaseHoldingJobs, cfg config.Config, sec secrets.Backend, vendorReg *profiles.Registry) {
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
		return "https://" + raw
	}
	resolveCreds := func(credRef string) (string, string) {
		user, pass := cfg.BMCUsername, cfg.BMCPassword
		if credRef != "" && sec != nil {
			if cred, err := sec.Get(ctx, credRef); err == nil {
				user, pass = cred.Username, cred.Password
			}
		}
		return user, pass
	}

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
				user, pass := resolveCreds(d.CredentialRef)
				_ = p.SetTarget(ctx, poll.Target{
					DeviceID: id,
					BMC: redfish.Config{
						BaseURL:               bmcURL,
						Username:              user,
						Password:              pass,
						AuthMode:              cfg.RedfishAuthMode,
						InsecureSkipVerify:    cfg.RedfishInsecure,
						TLSPQCMode:            cfg.TLSPQCMode,
						CAFile:                cfg.RedfishCAFile,
						CADir:                 bmcCADir(cfg),
						SSHHostKeyFingerprint: cfg.BMCSSHHostKeyFingerprint,
						SSHStrictHostKey:      cfg.BMCSSHStrictHostKey,
						SSHRequirePQKEX:       cfg.BMCSSHRequirePQKEX,
						VRF:                   cfg.BMCVRF,
						VendorProfiles:        vendorReg,
					},
				})
			}
		}
	}

	if jobs != nil {
		for _, j := range jobs.ListLeaseHoldingJobs() {
			if j.BMCEndpoint == "" || j.DeviceID == "" {
				continue
			}
			user, pass := resolveCreds(j.CredentialRef)
			_ = p.SetTarget(ctx, poll.Target{
				DeviceID: j.DeviceID,
				SystemID: j.SystemID,
				BMC: redfish.Config{
					BaseURL:               j.BMCEndpoint,
					Username:              user,
					Password:              pass,
					AuthMode:              cfg.RedfishAuthMode,
					InsecureSkipVerify:    cfg.RedfishInsecure,
					TLSPQCMode:            cfg.TLSPQCMode,
					CAFile:                cfg.RedfishCAFile,
					CADir:                 bmcCADir(cfg),
					SSHHostKeyFingerprint: cfg.BMCSSHHostKeyFingerprint,
					SSHStrictHostKey:      cfg.BMCSSHStrictHostKey,
					SSHRequirePQKEX:       cfg.BMCSSHRequirePQKEX,
					VRF:                   cfg.BMCVRF,
					VendorProfiles:        vendorReg,
				},
			})
		}
	}
}

func runRetentionPruner(ctx context.Context, log *slog.Logger, evStore eventlog.Store, telemStore telemetry.Store, auditStore audit.Store, kern *primitives.Kernel, cfg config.Config) {
	pruneOnce := func() {
		now := time.Now().UTC()
		if evSQL, ok := evStore.(*eventlog.SQLiteStore); ok && cfg.EventRetentionDays > 0 {
			var minKeep uint64
			if kern != nil {
				for _, j := range kern.ListLeaseHoldingJobs() {
					if j.StartSeq > 0 && (minKeep == 0 || j.StartSeq < minKeep) {
						minKeep = j.StartSeq
					}
				}
			}
			cutoff := now.AddDate(0, 0, -cfg.EventRetentionDays)
			if pruned, err := evSQL.PruneOlderThan(ctx, cutoff, minKeep); err != nil {
				log.Warn("eventlog retention prune failed", "err", err.Error())
			} else if pruned > 0 {
				log.Info("pruned expired eventlog rows", "count", pruned, "retention_days", cfg.EventRetentionDays)
			}
		}
		if tSQL, ok := telemStore.(*telemetry.SQLiteStore); ok && cfg.TelemetryRetentionDays > 0 {
			cutoff := now.AddDate(0, 0, -cfg.TelemetryRetentionDays)
			if dropped, err := tSQL.PruneOlderThan(ctx, cutoff); err != nil {
				log.Warn("telemetry retention prune failed", "err", err.Error())
			} else if dropped > 0 {
				log.Info("pruned expired telemetry samples", "count", dropped, "retention_days", cfg.TelemetryRetentionDays)
			}
		}
		if auditStore != nil && cfg.AuditRetentionDays > 0 {
			cutoff := now.AddDate(0, 0, -cfg.AuditRetentionDays)
			if pruned, err := auditStore.PruneOlderThan(ctx, cutoff); err != nil {
				log.Warn("audit retention prune failed", "err", err.Error())
			} else if pruned > 0 {
				log.Info("pruned expired audit rows", "count", pruned, "retention_days", cfg.AuditRetentionDays)
			}
		}
	}

	pruneOnce()
	ticker := time.NewTicker(24 * time.Hour)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			pruneOnce()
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
	return slog.New(observability.NewContextHandler(h))
}
