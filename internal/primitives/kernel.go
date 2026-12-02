// SPDX-License-Identifier: AGPL-3.0-or-later

package primitives

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/mattcburns/shoal/internal/agent"
	"github.com/mattcburns/shoal/internal/common/blobstore"
	"github.com/mattcburns/shoal/internal/common/directory"
	"github.com/mattcburns/shoal/internal/common/eventlog"
	"github.com/mattcburns/shoal/internal/common/models"
	"github.com/mattcburns/shoal/internal/common/observability"
	"github.com/mattcburns/shoal/internal/common/ocipull"
	"github.com/mattcburns/shoal/internal/common/redfish"
	"github.com/mattcburns/shoal/internal/common/secrets"
	"github.com/mattcburns/shoal/internal/common/seediso"
	"github.com/mattcburns/shoal/internal/core/ocr"
	"github.com/mattcburns/shoal/internal/observe/sol"
	"github.com/mattcburns/shoal/internal/primitives/guidance"
)

// ImagePuller pulls an OCI container image to a local .tar archive on disk.
type ImagePuller interface {
	PullToCache(ctx context.Context, imageRef string) (string, error)
}

// ReadObservedVirtualISORegistrar registers zero-copy VirtualISOs and invokes onRead
// whenever an HTTP client (such as a BMC) reads bytes from the mounted image.
type ReadObservedVirtualISORegistrar interface {
	RegisterObserved(name string, iso *seediso.VirtualISO, onRead func(offset int64, n int))
	Unregister(name string)
}

// KernelOptions configures the agentic capability Kernel.
type KernelOptions struct {
	Log                *slog.Logger
	JobsDir            string // durable directory for AgentJob JSON snapshots
	Events             eventlog.Store
	Blobs              *blobstore.Store
	Guidance           *guidance.Store
	Secrets            secrets.Backend
	Directory          directory.Store
	NewBMC             redfish.Factory
	ProbeLogin         func(ctx context.Context, cfg redfish.Config, accountURI string) error
	NewSOLTransport    func(models.WatchSession) sol.Transport
	OCRService         *ocr.Service
	VirtualISOs        ReadObservedVirtualISORegistrar
	ImagePuller        ImagePuller
	ISOBaseURL         string // e.g. "http://192.168.1.10:8088/iso"
	GuestBaseURL       string // externally reachable base URL dialed by in-band shoal-guestd
	GuestCASHA256      string // optional lowercase 64-hex SHA-256 cert/CA pin for HTTPS guest transport
	HTTPListenAddr     string // fallback for local bmc_url generation when ISOBaseURL empty
	LiveImageDir       string
	SerialTransport    string // "redfish_sol" (default) | "tcp_sol"
	SOLLinePace        time.Duration
	AuthMode           string
	TLSMode            string
	CAFile             string
	DefaultBMCUsername string
	DefaultBMCPassword string
	Tracer             *observability.Tracer
}

// OverlaySpec describes one overlay item passed to ComposeISO.
type OverlaySpec struct {
	ISOPath    string `json:"iso_path"`
	BlobID     string `json:"blob_id,omitempty"`
	InlineText string `json:"inline_text,omitempty"`
}

// ComposeISORequest synthesizes a zero-copy VirtualISO for an active job.
type ComposeISORequest struct {
	JobID       string        `json:"job_id"`
	Base        string        `json:"base"` // "shoal-live" | "empty" | <blob_id>
	Overlays    []OverlaySpec `json:"overlays,omitempty"`
	VolumeLabel string        `json:"volume_label,omitempty"`
}

// ComposeISOResult describes a newly mounted in-RAM VirtualISO.
type ComposeISOResult struct {
	Mount         MountedVirtualISO `json:"mount"`
	LayoutSummary string            `json:"layout_summary"`
	LatestSeq     uint64            `json:"latest_seq"`
}

type mountTracker struct {
	jobID      string
	deviceID   string
	mountID    string
	totalBytes int64
	firstSeen  atomic.Bool
	served     atomic.Int64
	lastBucket atomic.Int32 // 0, 25, 50, 75, 100
}

// Kernel enforces device leases, safety interceptors, event emission, plan tracking,
// media composition, OOB verification gates, and guidance persistence.
type Kernel struct {
	log             *slog.Logger
	jobsDir         string
	events          eventlog.Store
	blobs           *blobstore.Store
	guidance        *guidance.Store
	secrets         secrets.Backend
	dir             directory.Store
	newBMC          redfish.Factory
	probeLogin      func(ctx context.Context, cfg redfish.Config, accountURI string) error
	rotateBackoffs  []time.Duration
	newSOLTransport func(models.WatchSession) sol.Transport
	ocrSvc          *ocr.Service
	virtualISOs     ReadObservedVirtualISORegistrar
	imagePuller     ImagePuller
	isoBaseURL      string
	guestBaseURL    string
	guestCASHA256   string
	httpAddr        string
	liveImgDir      string
	serialTransport string
	solLinePace     time.Duration
	authMode        string
	tlsMode         string
	caFile          string
	defBMCUser      string
	defBMCPass      string
	tracer          *observability.Tracer

	mu           sync.Mutex
	draining     bool
	jobs         map[string]*AgentJob // jobID -> AgentJob
	deviceLeases map[string]string    // deviceID -> active jobID
	solSessions  map[string]*jobSOLSession
	guestBroker  *GuestBroker
	verifiers    map[string]VerifierProvider
}

// NewKernel constructs and recovers a Kernel.
func NewKernel(opts KernelOptions) (*Kernel, error) {
	log := opts.Log
	if log == nil {
		log = slog.Default()
	}
	ev := opts.Events
	if ev == nil {
		ev = eventlog.NewMemoryStore(eventlog.DefaultRingCapacity)
	}
	blobs := opts.Blobs
	if blobs == nil {
		blobs, _ = blobstore.New(blobstore.Options{})
	}
	guid := opts.Guidance
	if guid == nil {
		guid, _ = guidance.New("")
	}
	sec := opts.Secrets
	if sec == nil {
		sec = secrets.NewMemory()
	}
	newBMC := opts.NewBMC
	if newBMC == nil {
		newBMC = redfish.NewBMC
	}
	probeLogin := opts.ProbeLogin
	if probeLogin == nil {
		probeLogin = redfish.ProbeLogin
	}
	auth := opts.AuthMode
	if auth == "" {
		auth = "basic"
	}
	tlsMode := opts.TLSMode
	if tlsMode == "" {
		tlsMode = "off"
	}
	jobsDir := strings.TrimSpace(opts.JobsDir)
	if jobsDir != "" {
		if err := os.MkdirAll(jobsDir, 0o700); err != nil {
			return nil, fmt.Errorf("primitives: mkdir jobs dir: %w", err)
		}
	}

	tracer := opts.Tracer
	if tracer == nil {
		tracer = observability.NewTracer("", observability.DefaultRingSize, "", log)
	}

	k := &Kernel{
		log:             log,
		jobsDir:         jobsDir,
		events:          ev,
		blobs:           blobs,
		guidance:        guid,
		secrets:         sec,
		dir:             opts.Directory,
		newBMC:          newBMC,
		probeLogin:      probeLogin,
		rotateBackoffs:  defaultRotateBackoffs,
		newSOLTransport: opts.NewSOLTransport,
		ocrSvc:          opts.OCRService,
		virtualISOs:     opts.VirtualISOs,
		imagePuller:     opts.ImagePuller,
		isoBaseURL:      strings.TrimRight(strings.TrimSpace(opts.ISOBaseURL), "/"),
		guestBaseURL:    strings.TrimRight(strings.TrimSpace(opts.GuestBaseURL), "/"),
		guestCASHA256:   strings.ToLower(strings.TrimSpace(opts.GuestCASHA256)),
		httpAddr:        strings.TrimSpace(opts.HTTPListenAddr),
		liveImgDir:      strings.TrimSpace(opts.LiveImageDir),
		serialTransport: strings.TrimSpace(opts.SerialTransport),
		solLinePace:     opts.SOLLinePace,
		authMode:        auth,
		tlsMode:         tlsMode,
		caFile:          opts.CAFile,
		defBMCUser:      opts.DefaultBMCUsername,
		defBMCPass:      opts.DefaultBMCPassword,
		tracer:          tracer,
		jobs:            make(map[string]*AgentJob),
		deviceLeases:    make(map[string]string),
		solSessions:     make(map[string]*jobSOLSession),
		verifiers:       make(map[string]VerifierProvider),
	}
	k.guestBroker = NewGuestBroker(func(ctx context.Context, jobID, deviceID string, hello agent.GuestHello) {
		k.recordGuestReady(ctx, jobID, deviceID, GuestTransportHTTP, hello)
	})
	if jobsDir != "" {
		k.loadJobs()
	}
	k.RegisterVerifier(&kvmOCRVerifier{k: k})
	return k, nil
}

// GuestBroker returns the Kernel's in-memory HTTP guest session broker.
func (k *Kernel) GuestBroker() *GuestBroker {
	return k.guestBroker
}

// GuestBaseURL returns the configured base URL that in-band shoal-guestd dials.
func (k *Kernel) GuestBaseURL() string {
	return k.guestBaseURL
}

// GuestCASHA256 returns the configured SHA-256 certificate pin for HTTPS guest transport.
func (k *Kernel) GuestCASHA256() string {
	return k.guestCASHA256
}

// LiveImageDir returns the configured SHOAL_LIVE_IMAGE_DIR path (may be empty).
func (k *Kernel) LiveImageDir() string {
	return k.liveImgDir
}

// RegisterVerifier registers an additional VerifierProvider (architectural seam for
// future KVM OCR, workload-network L3 probes, or non-BMC transports).
func (k *Kernel) RegisterVerifier(v VerifierProvider) {
	if v == nil || v.Scheme() == "" {
		return
	}
	k.mu.Lock()
	k.verifiers[v.Scheme()] = v
	k.mu.Unlock()
}

// Events returns the Kernel's underlying causal event store.
func (k *Kernel) Events() eventlog.Store { return k.events }

// Blobs returns the Kernel's blob store.
func (k *Kernel) Blobs() *blobstore.Store { return k.blobs }

// Guidance returns the Kernel's guidance store.
func (k *Kernel) Guidance() *guidance.Store { return k.guidance }

// Tracer returns the Kernel's W3C trace ring & optional OTLP exporter.
func (k *Kernel) Tracer() *observability.Tracer { return k.tracer }

// JobTrace returns the job's TraceID and all recorded spans from the in-memory ring.
func (k *Kernel) JobTrace(jobID string) (string, []observability.Span, error) {
	j, err := k.GetJob(jobID)
	if err != nil {
		return "", nil, err
	}
	if k.tracer == nil {
		return j.TraceID, []observability.Span{}, nil
	}
	return j.TraceID, k.tracer.JobTrace(j.ID), nil
}

func (k *Kernel) startSpan(jobID, name, kind string, attrs map[string]string) *observability.ActiveSpan {
	if k.tracer == nil || strings.TrimSpace(jobID) == "" {
		return nil
	}
	var traceID, parentID, devID string
	k.mu.Lock()
	if j, ok := k.jobs[strings.TrimSpace(jobID)]; ok {
		traceID = j.TraceID
		parentID = j.RootSpanID
		devID = j.DeviceID
	}
	k.mu.Unlock()
	if traceID == "" {
		return nil
	}
	return k.tracer.StartSpan(traceID, parentID, jobID, devID, name, kind, attrs)
}

// HasWatch reports whether deviceID currently holds an active job lease (used by
// background SEL/sensor polling to elevate watch cadence during active jobs).
func (k *Kernel) HasWatch(deviceID string) bool {
	if strings.TrimSpace(deviceID) == "" {
		return false
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	_, ok := k.deviceLeases[deviceID]
	return ok
}

// SetDraining toggles graceful drain mode (rejecting new job leases while allowing
// in-flight leases and /iso/mounts/* HTTP streams to finish).
func (k *Kernel) SetDraining(v bool) {
	k.mu.Lock()
	k.draining = v
	k.mu.Unlock()
}

// IsDraining reports whether the Kernel is currently draining.
func (k *Kernel) IsDraining() bool {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.draining
}

// ActiveJobCount returns the number of currently leased jobs.
func (k *Kernel) ActiveJobCount() int {
	k.mu.Lock()
	defer k.mu.Unlock()
	return len(k.deviceLeases)
}

// MinActiveEventSeq returns the minimum non-zero StartSeq across all non-terminal
// jobs (lease-holding states) and jobs whose device has cleanup_pending set.
// Returns math.MaxUint64 when no such job exists.
func (k *Kernel) MinActiveEventSeq(ctx context.Context) uint64 {
	cleanupDevices := map[string]bool{}
	if k.dir != nil {
		if devs, err := k.dir.ListDevices(ctx); err == nil {
			for _, d := range devs {
				if d.CleanupPending {
					cleanupDevices[d.ID] = true
				}
			}
		}
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	minSeq := uint64(math.MaxUint64)
	for _, j := range k.jobs {
		if j.StartSeq == 0 {
			continue
		}
		if isLeaseHoldingState(j.State) || cleanupDevices[j.DeviceID] {
			if j.StartSeq < minSeq {
				minSeq = j.StartSeq
			}
		}
	}
	return minSeq
}

// ReconcileOrphans recovers active/paused jobs left over from an unclean daemon crash.
// Jobs with flash_lock=true are marked failed without issuing any power reset/eject;
// rescue-held jobs are preserved; all other orphaned leases run best-effort BMC
// CleanupMediaAndBoot (marking cleanup_pending if the BMC is unreachable) and release.
func (k *Kernel) ReconcileOrphans(ctx context.Context) int {
	k.mu.Lock()
	var orphans []AgentJob
	for _, j := range k.jobs {
		if isLeaseHoldingState(j.State) && j.HoldState != "rescue" {
			orphans = append(orphans, cloneJob(j))
		}
	}
	k.mu.Unlock()

	recovered := 0
	for _, orig := range orphans {
		recovered++
		rotationUnknown := false
		if orig.RotationPending != nil {
			rotationUnknown = k.reconcileInterruptedRotation(ctx, orig)
		}

		now := time.Now().UTC()
		k.mu.Lock()
		j := k.jobs[orig.ID]
		if j != nil {
			j.State = JobStateFailed
			j.CompletedAt = &now
			j.UpdatedAt = now
			delete(k.deviceLeases, j.DeviceID)
			_ = k.persistJobLocked(j)
		}
		k.mu.Unlock()

		if rotationUnknown {
			k.teardownJobEphemeral(orig.ID, orig.Mounts)
			k.setDeviceRestingState(ctx, orig.DeviceID, models.StateFailed)
			_, _ = k.events.Append(ctx, eventlog.Event{
				DeviceID: orig.DeviceID,
				JobID:    orig.ID,
				Source:   "lease",
				Type:     "lease.orphan_recovered",
				Severity: eventlog.SeverityCritical,
				Summary:  "recovered orphaned job after interrupted password rotation; credential state unknown",
				Data:     map[string]any{"credential_state_unknown": true},
			})
			_, _ = k.events.Append(ctx, eventlog.Event{
				DeviceID: orig.DeviceID,
				JobID:    orig.ID,
				Source:   "lease",
				Type:     "job.failed",
				Severity: eventlog.SeverityCritical,
				Summary:  "credential_state_unknown: interrupted rotation could not verify old or new credential",
				Data:     map[string]any{"reason": "credential_state_unknown"},
			})
			k.events.UnpinJob(orig.ID)
			continue
		}

		if orig.FlashLock {
			k.setDeviceRestingState(ctx, orig.DeviceID, models.StateFailed)
			_, _ = k.events.Append(ctx, eventlog.Event{
				DeviceID: orig.DeviceID,
				JobID:    orig.ID,
				Source:   "lease",
				Type:     "lease.orphan_recovered",
				Severity: eventlog.SeverityCritical,
				Summary:  "shoal service restarted during firmware flash; host power left untouched",
				Data:     map[string]any{"flash_lock": true, "flash_task_uri": orig.FlashTaskURI},
			})
			k.events.UnpinJob(orig.ID)
		} else {
			cleanErr := k.cleanupJobBMC(ctx, orig)
			if cleanErr != nil {
				k.markCleanupPending(ctx, orig.DeviceID, cleanErr.Error())
			} else {
				k.clearCleanupPending(ctx, orig.DeviceID)
			}
			k.teardownJobEphemeral(orig.ID, orig.Mounts)
			k.setDeviceRestingState(ctx, orig.DeviceID, models.StateFailed)
			_, _ = k.events.Append(ctx, eventlog.Event{
				DeviceID: orig.DeviceID,
				JobID:    orig.ID,
				Source:   "lease",
				Type:     "lease.orphan_recovered",
				Severity: eventlog.SeverityWarn,
				Summary:  "recovered orphaned job lease after daemon restart",
				Data:     map[string]any{"cleanup_pending": cleanErr != nil},
			})
			failSummary := "job interrupted by daemon restart"
			var failData map[string]any
			if orig.RotationPending != nil {
				failSummary = "interrupted_rotation: job interrupted during password rotation"
				failData = map[string]any{"reason": "interrupted_rotation"}
			}
			_, _ = k.events.Append(ctx, eventlog.Event{
				DeviceID: orig.DeviceID,
				JobID:    orig.ID,
				Source:   "lease",
				Type:     "job.failed",
				Severity: eventlog.SeverityError,
				Summary:  failSummary,
				Data:     failData,
			})
			k.events.UnpinJob(orig.ID)
		}
		// After the job is terminal. cleanup_pending keeps an inline cred for the sweeper.
		if live, gerr := k.GetJob(orig.ID); gerr == nil {
			k.releaseInlineCredential(ctx, live)
		}
	}
	return recovered
}

func (k *Kernel) cleanupJobBMC(ctx context.Context, j AgentJob) error {
	cctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	bmc, err := k.openJobBMC(cctx, j)
	if err != nil {
		return err
	}
	defer func() { _ = bmc.Close(context.Background()) }()
	sys, err := bmc.GetSystem(cctx, j.SystemID)
	if err != nil {
		return err
	}
	return bmc.CleanupMediaAndBoot(cctx, sys.ID)
}

// SweepPendingCleanups retries BMC VirtualMedia/BootOverride cleanup for any
// non-leased device flagged with cleanup_pending=true.
func (k *Kernel) SweepPendingCleanups(ctx context.Context) int {
	if k.dir == nil {
		return 0
	}
	devs, err := k.dir.ListDevices(ctx)
	if err != nil {
		return 0
	}
	cleared := 0
	for _, dev := range devs {
		if !dev.CleanupPending || k.HasWatch(dev.ID) {
			continue
		}
		bmcURL := strings.TrimSpace(dev.BMCIP)
		if bmcURL == "" {
			continue
		}
		if !strings.HasPrefix(bmcURL, "http://") && !strings.HasPrefix(bmcURL, "https://") {
			if k.tlsMode == "off" {
				bmcURL = "http://" + bmcURL
			} else {
				bmcURL = "https://" + bmcURL
			}
		}
		cctx, cancel := context.WithTimeout(ctx, 20*time.Second)
		bmc, berr := k.openBMCWith(cctx, bmcURL, dev.CredentialRef)
		if berr != nil {
			cancel()
			continue
		}
		sys, serr := bmc.GetSystem(cctx, "")
		if serr == nil {
			serr = bmc.CleanupMediaAndBoot(cctx, sys.ID)
		}
		_ = bmc.Close(context.Background())
		cancel()
		if serr == nil {
			k.clearCleanupPending(ctx, dev.ID)
			k.releaseDeviceInlineCredentials(ctx, dev.ID)
			cleared++
			_, _ = k.events.Append(ctx, eventlog.Event{
				DeviceID: dev.ID,
				Source:   "lease",
				Type:     "bmc.cleanup_recovered",
				Severity: eventlog.SeverityInfo,
				Summary:  fmt.Sprintf("background sweeper cleared pending BMC virtual media on %s", dev.ID),
			})
		}
	}
	return cleared
}

// RunCleanupSweeper periodically retries cleanup_pending devices until ctx is canceled.
func (k *Kernel) RunCleanupSweeper(ctx context.Context, interval time.Duration) {
	if interval <= 0 {
		interval = 60 * time.Second
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			k.SweepPendingCleanups(ctx)
		}
	}
}

func (k *Kernel) loadJobs() {
	ents, err := os.ReadDir(k.jobsDir)
	if err != nil {
		return
	}
	for _, ent := range ents {
		if ent.IsDir() || !strings.HasSuffix(ent.Name(), ".json") {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(k.jobsDir, ent.Name()))
		if err != nil {
			continue
		}
		var j AgentJob
		if json.Unmarshal(raw, &j) != nil || j.ID == "" {
			continue
		}
		cp := j
		k.jobs[cp.ID] = &cp
		if isLeaseHoldingState(cp.State) && cp.DeviceID != "" {
			k.deviceLeases[cp.DeviceID] = cp.ID
			k.events.PinJob(cp.ID)
		}
	}
}

func isLeaseHoldingState(st string) bool {
	return st == JobStateActive || st == JobStateAwaitingApproval
}

func isTerminalJobState(st string) bool {
	switch st {
	case JobStateCompleted, JobStateFailed, JobStateCanceled:
		return true
	default:
		return false
	}
}

// StartJob acquires an exclusive safety lease on DeviceID, fingerprints the server
// over Redfish (best-effort), records lease.acquired, and returns matched guidance.
func (k *Kernel) StartJob(ctx context.Context, in StartJobInput) (StartJobResult, error) {
	devID := strings.TrimSpace(in.DeviceID)
	intent := strings.TrimSpace(in.Intent)
	if devID == "" {
		return StartJobResult{}, fmt.Errorf("%w: device_id is required", ErrValidation)
	}
	if intent == "" {
		return StartJobResult{}, fmt.Errorf("%w: intent is required", ErrValidation)
	}
	transport := in.Transport
	if transport == "" {
		transport = ControlTransportOOBBMC
	}
	if transport != ControlTransportOOBBMC {
		return StartJobResult{}, fmt.Errorf("%w: transport %q is reserved for future expansion; only %q is active in v1", ErrValidation, transport, ControlTransportOOBBMC)
	}

	bmcURL := strings.TrimSpace(in.BMCEndpoint)
	sysID := strings.TrimSpace(in.SystemID)
	credRef := ""

	// Resolve device directory record if registered and enforce active-host maintenance gate.
	if k.dir != nil {
		if dev, ok, err := k.lookupDevice(ctx, devID); err == nil && ok {
			devID = dev.ID
			if (dev.LifecycleState == models.StateActive || dev.LifecycleState == models.StateProvisioned) &&
				!dev.MaintenanceMode && !in.MaintenanceOverride &&
				(in.AllowDisruptive || in.AllowDestructive) {
				return StartJobResult{}, fmt.Errorf("%w: device %q is %s without maintenance_mode; enable maintenance_mode or pass maintenance_override before disruptive/destructive jobs", ErrPolicyBlocked, devID, dev.LifecycleState)
			}
			if bmcURL == "" && dev.BMCIP != "" {
				if strings.HasPrefix(dev.BMCIP, "http://") || strings.HasPrefix(dev.BMCIP, "https://") {
					bmcURL = dev.BMCIP
				} else {
					scheme := "https://"
					if k.tlsMode == "off" {
						scheme = "http://"
					}
					bmcURL = scheme + dev.BMCIP
				}
			}
			if credRef == "" {
				credRef = dev.CredentialRef
			}
			if credRef == "" && k.secrets != nil {
				for _, cand := range []string{"bmc-" + dev.Serial, "bmc-" + dev.ID} {
					if cand != "bmc-" {
						if _, cerr := k.secrets.Get(ctx, cand); cerr == nil {
							credRef = cand
							break
						}
					}
				}
			}
		}
	}
	if bmcURL == "" {
		return StartJobResult{}, fmt.Errorf("%w: bmc_endpoint is required (device %q has no registered BMC address)", ErrValidation, devID)
	}

	jobID := "agjob_" + randToken(8)
	idemKey := strings.TrimSpace(in.IdempotencyKey)
	// Decide the start will be kept before writing an inline credential.
	// A duplicate, a drain, or a busy lease must not leave agcred-<jobID> behind.
	k.mu.Lock()
	if snap, ok := k.idempotentJob(devID, idemKey); ok {
		k.mu.Unlock()
		return k.idempotentStartResult(snap), nil
	}
	if err := k.jobStartBlocked(devID); err != nil {
		k.mu.Unlock()
		return StartJobResult{}, err
	}
	k.mu.Unlock()

	// Inline creds are stored per job so crash recovery can still eject media.
	// Default SHOAL_BMC_* credentials stay on the kernel and are applied by openBMCWith when the ref is empty.
	inline := strings.TrimSpace(in.BMCUsername) != "" || strings.TrimSpace(in.BMCPassword) != ""
	if inline {
		credRef = "agcred-" + jobID
		if err := k.secrets.Put(ctx, credRef, secrets.Credential{
			Username: in.BMCUsername,
			Password: in.BMCPassword,
		}); err != nil {
			if errors.Is(err, secrets.ErrNotImplemented) {
				return StartJobResult{}, fmt.Errorf("%w: secrets backend is read-only; register the credential externally", ErrValidation)
			}
			return StartJobResult{}, fmt.Errorf("store job credentials: %w", err)
		}
	}

	// The lease or an idempotent winner can appear while Put is in flight.
	k.mu.Lock()
	if snap, ok := k.idempotentJob(devID, idemKey); ok {
		k.mu.Unlock()
		k.abandonUnstoredInline(ctx, jobID, devID, inline)
		return k.idempotentStartResult(snap), nil
	}
	if err := k.jobStartBlocked(devID); err != nil {
		k.mu.Unlock()
		k.abandonUnstoredInline(ctx, jobID, devID, inline)
		return StartJobResult{}, err
	}
	now := time.Now().UTC()
	traceID := observability.NewTraceID()
	rootSpanID := observability.NewSpanID()
	j := &AgentJob{
		ID:                      jobID,
		DeviceID:                devID,
		Transport:               transport,
		BMCEndpoint:             bmcURL,
		SystemID:                sysID,
		SerialTarget:            strings.TrimSpace(in.SerialTarget),
		CredentialRef:           credRef,
		Intent:                  intent,
		State:                   JobStateActive,
		AllowDisruptive:         in.AllowDisruptive,
		AllowDestructive:        in.AllowDestructive,
		AllowCredentialMutation: in.AllowCredentialMutation,
		MaintenanceOverride:     in.MaintenanceOverride,
		IdempotencyKey:          idemKey,
		TraceID:                 traceID,
		RootSpanID:              rootSpanID,
		Plan:                    PlanLedger{Revision: 0, Tasks: []PlanTask{}},
		CreatedAt:               now,
		UpdatedAt:               now,
	}
	k.jobs[jobID] = j
	k.deviceLeases[devID] = jobID
	k.events.PinJob(jobID)
	k.mu.Unlock()

	sp := k.tracer.StartSpan(traceID, rootSpanID, jobID, devID, "job.start", "SERVER", map[string]string{
		"shoal.intent": intent,
	})
	defer func() { sp.End(nil) }()

	// Best-effort Redfish hardware fingerprint so guidance matches vendor/model immediately.
	fpTags, detectedSysID := k.probeFingerprint(ctx, bmcURL, credRef, sysID)

	ev, _ := k.events.Append(ctx, eventlog.Event{
		DeviceID: devID,
		JobID:    jobID,
		Source:   "lease",
		Type:     "lease.acquired",
		Summary:  fmt.Sprintf("acquired exclusive lease on %s (%s)", devID, intent),
		Data: map[string]any{
			"transport":          string(transport),
			"allow_disruptive":   in.AllowDisruptive,
			"allow_destructive":  in.AllowDestructive,
			"fingerprint_tags":   fpTags,
			"detected_system_id": detectedSysID,
		},
	})

	k.mu.Lock()
	j.FingerprintTags = fpTags
	if detectedSysID != "" {
		j.SystemID = detectedSysID
	}
	j.StartSeq = ev.Seq
	j.LatestSeq = ev.Seq
	_ = k.persistJobLocked(j)
	snap := cloneJob(j)
	k.mu.Unlock()

	matched := k.guidance.Match(fpTags, intent, 10)
	return StartJobResult{
		Job:             snap,
		MatchedGuidance: matched,
		LatestSeq:       k.events.LatestSeq(),
	}, nil
}

// GetJob returns a snapshot of an AgentJob.
func (k *Kernel) GetJob(jobID string) (AgentJob, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	j, ok := k.jobs[strings.TrimSpace(jobID)]
	if !ok {
		return AgentJob{}, fmt.Errorf("%w: job %q not found", ErrNotFound, jobID)
	}
	j.LatestSeq = k.events.LatestSeq()
	return cloneJob(j), nil
}

// ListJobs returns all AgentJobs newest-first.
func (k *Kernel) ListJobs(deviceID string) []AgentJob {
	k.mu.Lock()
	defer k.mu.Unlock()
	out := make([]AgentJob, 0, len(k.jobs))
	for _, j := range k.jobs {
		if deviceID != "" && j.DeviceID != deviceID {
			continue
		}
		out = append(out, cloneJob(j))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.After(out[j].CreatedAt) })
	return out
}

// SetPlan initializes or updates the dynamic Plan Ledger on an active job.
func (k *Kernel) SetPlan(ctx context.Context, jobID string, tasks []PlanTask, rationale string) (AgentJob, error) {
	if len(tasks) == 0 {
		return AgentJob{}, fmt.Errorf("%w: at least one plan task is required", ErrValidation)
	}
	now := time.Now().UTC()
	seen := map[string]bool{}
	cleanTasks := make([]PlanTask, 0, len(tasks))
	for _, t := range tasks {
		t.ID = strings.TrimSpace(t.ID)
		t.Title = strings.TrimSpace(t.Title)
		if t.ID == "" || t.Title == "" {
			return AgentJob{}, fmt.Errorf("%w: every plan task requires id and title", ErrValidation)
		}
		if seen[t.ID] {
			return AgentJob{}, fmt.Errorf("%w: duplicate task id %q", ErrValidation, t.ID)
		}
		seen[t.ID] = true
		if t.Status == "" {
			t.Status = "pending"
		}
		if !validTaskStatus(t.Status) {
			return AgentJob{}, fmt.Errorf("%w: invalid task status %q", ErrValidation, t.Status)
		}
		t.UpdatedAt = now
		cleanTasks = append(cleanTasks, t)
	}

	k.mu.Lock()
	j, err := k.requireActiveJobLocked(jobID)
	if err != nil {
		k.mu.Unlock()
		return AgentJob{}, err
	}
	for _, t := range cleanTasks {
		if t.Destructive && t.Status == "in_progress" && !j.AllowDestructive {
			k.mu.Unlock()
			return AgentJob{}, fmt.Errorf("%w: task %q is destructive but job lacks allow_destructive", ErrPolicyBlocked, t.ID)
		}
	}
	j.Plan.Revision++
	rev := j.Plan.Revision
	j.Plan.Tasks = cleanTasks
	if rev > 1 || strings.TrimSpace(rationale) != "" {
		j.Plan.ReplanLog = append(j.Plan.ReplanLog, ReplanEntry{
			Revision:  rev,
			At:        now,
			Rationale: strings.TrimSpace(rationale),
		})
	}
	j.UpdatedAt = now
	_ = k.persistJobLocked(j)
	devID := j.DeviceID
	k.mu.Unlock()

	ev, _ := k.events.Append(ctx, eventlog.Event{
		DeviceID: devID,
		JobID:    jobID,
		Source:   "plan",
		Type:     "plan.revised",
		Summary:  fmt.Sprintf("plan revision %d (%d tasks): %s", rev, len(cleanTasks), strings.TrimSpace(rationale)),
		Data:     map[string]any{"revision": rev, "task_count": len(cleanTasks), "rationale": rationale},
	})

	k.mu.Lock()
	j.LatestSeq = ev.Seq
	snap := cloneJob(j)
	k.mu.Unlock()
	return snap, nil
}

// CheckpointTask updates one task's status and evidence in the Job's Plan Ledger.
func (k *Kernel) CheckpointTask(ctx context.Context, jobID, taskID, status, evidence string) (AgentJob, error) {
	status = strings.ToLower(strings.TrimSpace(status))
	if !validTaskStatus(status) {
		return AgentJob{}, fmt.Errorf("%w: invalid task status %q", ErrValidation, status)
	}

	k.mu.Lock()
	j, err := k.requireActiveJobLocked(jobID)
	if err != nil {
		k.mu.Unlock()
		return AgentJob{}, err
	}
	idx := -1
	for i := range j.Plan.Tasks {
		if j.Plan.Tasks[i].ID == taskID {
			idx = i
			break
		}
	}
	if idx < 0 {
		k.mu.Unlock()
		return AgentJob{}, fmt.Errorf("%w: task %q not found in plan", ErrNotFound, taskID)
	}
	if j.Plan.Tasks[idx].Destructive && status == "in_progress" && !j.AllowDestructive {
		k.mu.Unlock()
		return AgentJob{}, fmt.Errorf("%w: task %q is destructive but job lacks allow_destructive", ErrPolicyBlocked, taskID)
	}
	now := time.Now().UTC()
	j.Plan.Tasks[idx].Status = status
	if strings.TrimSpace(evidence) != "" {
		j.Plan.Tasks[idx].Evidence = strings.TrimSpace(evidence)
	}
	j.Plan.Tasks[idx].UpdatedAt = now
	j.UpdatedAt = now
	title := j.Plan.Tasks[idx].Title
	devID := j.DeviceID
	_ = k.persistJobLocked(j)
	k.mu.Unlock()

	ev, _ := k.events.Append(ctx, eventlog.Event{
		DeviceID: devID,
		JobID:    jobID,
		Source:   "plan",
		Type:     "plan.task_updated",
		Summary:  fmt.Sprintf("task %s (%s) -> %s", taskID, title, status),
		Data:     map[string]any{"task_id": taskID, "status": status, "evidence": evidence},
	})

	k.mu.Lock()
	j.LatestSeq = ev.Seq
	snap := cloneJob(j)
	k.mu.Unlock()
	return snap, nil
}

// PauseForApproval parks an active job in awaiting_approval when unexpected state is found.
func (k *Kernel) PauseForApproval(ctx context.Context, jobID, prompt, detectedState string) (AgentJob, error) {
	if strings.TrimSpace(prompt) == "" {
		return AgentJob{}, fmt.Errorf("%w: approval prompt is required", ErrValidation)
	}
	k.mu.Lock()
	j, err := k.requireActiveJobLocked(jobID)
	if err != nil {
		k.mu.Unlock()
		return AgentJob{}, err
	}
	now := time.Now().UTC()
	j.State = JobStateAwaitingApproval
	j.Plan.PendingApproval = &ApprovalPrompt{
		Prompt:        strings.TrimSpace(prompt),
		DetectedState: strings.TrimSpace(detectedState),
		RequestedAt:   now,
	}
	j.UpdatedAt = now
	devID := j.DeviceID
	_ = k.persistJobLocked(j)
	k.mu.Unlock()

	_, _ = k.events.Append(ctx, eventlog.Event{
		DeviceID: devID,
		JobID:    jobID,
		Source:   "plan",
		Type:     "plan.awaiting_approval",
		Severity: eventlog.SeverityWarn,
		Summary:  prompt,
		Data:     map[string]any{"detected_state": detectedState},
	})
	return k.GetJob(jobID)
}

// RedfishMap returns the top-level Redfish topology map for the leased BMC.
func (k *Kernel) RedfishMap(ctx context.Context, jobID string) (redfish.ResourceMap, error) {
	j, err := k.getActiveOrPausedJob(jobID)
	if err != nil {
		return redfish.ResourceMap{}, err
	}
	bmc, err := k.openJobBMC(ctx, j)
	if err != nil {
		return redfish.ResourceMap{}, fmt.Errorf("%w: %v", ErrHardware, err)
	}
	defer func() { _ = bmc.Close(context.Background()) }()

	rc, ok := bmc.(redfish.RawClient)
	if !ok {
		return redfish.ResourceMap{}, fmt.Errorf("%w: BMC client does not implement RawClient", ErrHardware)
	}
	rm, err := rc.DiscoverMap(ctx)
	if err != nil {
		return redfish.ResourceMap{}, fmt.Errorf("%w: %v", ErrHardware, err)
	}
	return rm, nil
}

// RedfishRequest executes a safety-screened raw Redfish HTTP call against the leased BMC.
func (k *Kernel) RedfishRequest(ctx context.Context, jobID string, req redfish.RawHTTPRequest) (redfish.RawHTTPResponse, uint64, error) {
	method := strings.ToUpper(strings.TrimSpace(req.Method))
	if method == "" {
		method = http.MethodGet
	}
	req.Method = method
	subPath := strings.TrimSpace(req.Path)

	jobCopy, err := k.checkRedfishPolicy(ctx, jobID, method, subPath, req.Body)
	if err != nil {
		return redfish.RawHTTPResponse{}, k.events.LatestSeq(), err
	}

	resp, err := k.rawWithAuthRetry(ctx, jobCopy.BMCEndpoint, jobCopy.CredentialRef, req)
	if err != nil {
		return redfish.RawHTTPResponse{}, k.events.LatestSeq(), fmt.Errorf("%w: %v", ErrHardware, err)
	}

	// Emit mutation & flash_lock events on state-changing Redfish calls.
	if method != http.MethodGet && method != http.MethodHead {
		k.recordRedfishMutation(ctx, jobID, jobCopy.DeviceID, method, subPath, req.Body, resp.StatusCode, resp.TaskURI)
	}
	return resp, k.events.LatestSeq(), nil
}

// checkRedfishPolicy validates that jobID is active and permitted to execute method+subPath.
// On policy denial it appends a policy.blocked event before returning the error.
func (k *Kernel) checkRedfishPolicy(ctx context.Context, jobID, method, subPath string, body []byte) (AgentJob, error) {
	k.mu.Lock()
	j, err := k.requireActiveJobLocked(jobID)
	if err != nil {
		k.mu.Unlock()
		return AgentJob{}, err
	}
	if err := evaluateRedfishPolicy(j, method, subPath, body); err != nil {
		devID := j.DeviceID
		k.mu.Unlock()
		_, _ = k.events.Append(ctx, eventlog.Event{
			DeviceID: devID,
			JobID:    jobID,
			Source:   "lease",
			Type:     "policy.blocked",
			Severity: eventlog.SeverityWarn,
			Summary:  err.Error(),
			Data:     map[string]any{"method": method, "path": subPath},
		})
		return AgentJob{}, err
	}
	jobCopy := cloneJob(j)
	k.mu.Unlock()
	return jobCopy, nil
}

// recordRedfishMutation appends the redfish.mutated event, updates media/boot and
// flash_lock job state, and emits lease.flash_lock_changed when a firmware update succeeded.
func (k *Kernel) recordRedfishMutation(ctx context.Context, jobID, deviceID, method, subPath string, body []byte, statusCode int, taskURI string) {
	ev, _ := k.events.Append(ctx, eventlog.Event{
		DeviceID: deviceID,
		JobID:    jobID,
		Source:   "redfish",
		Type:     "redfish.mutated",
		Summary:  fmt.Sprintf("%s %s -> HTTP %d", method, subPath, statusCode),
		Data: map[string]any{
			"method":      method,
			"path":        subPath,
			"status_code": statusCode,
			"task_uri":    taskURI,
		},
	})

	isFlash := isFirmwareUpdatePath(subPath) && statusCode >= 200 && statusCode < 300
	isMediaOrBoot := isMediaOrBootMutation(method, subPath, body) && statusCode >= 200 && statusCode < 300

	k.mu.Lock()
	if live, ok := k.jobs[jobID]; ok {
		live.LatestSeq = ev.Seq
		if isMediaOrBoot {
			live.LastMediaBootMutSeq = ev.Seq
		}
		if isFlash {
			live.FlashLock = true
			live.FlashTaskURI = taskURI
		}
		live.UpdatedAt = time.Now().UTC()
		_ = k.persistJobLocked(live)
	}
	k.mu.Unlock()

	if isFlash {
		_, _ = k.events.Append(ctx, eventlog.Event{
			DeviceID: deviceID,
			JobID:    jobID,
			Source:   "lease",
			Type:     "lease.flash_lock_changed",
			Severity: eventlog.SeverityWarn,
			Summary:  "engaged anti-bricking flash_lock during firmware update",
			Data:     map[string]any{"flash_lock": true, "task_uri": taskURI},
		})
	}
}

// evaluateRedfishPolicy enforces capability gates and anti-bricking flash_lock at the kernel boundary.
func evaluateRedfishPolicy(j *AgentJob, method, subPath string, body []byte) error {
	if strings.HasPrefix(subPath, "http://") || strings.HasPrefix(subPath, "https://") || !strings.HasPrefix(subPath, "/redfish") {
		return fmt.Errorf("%w: path %q must be a relative /redfish/... URI on the leased BMC", ErrValidation, subPath)
	}
	if method == http.MethodGet || method == http.MethodHead {
		return nil
	}
	lp := strings.ToLower(subPath)

	// 1. Raw password writes on an account member are rejected before the
	// AccountService allow return below. That return would make this check
	// unreachable, and a raw PATCH would leave the stored credential stale.
	if isAccountMemberPath(lp) && bodyHasPassword(body) {
		return fmt.Errorf("%w: use redfish.rotate-password", ErrPolicyBlocked)
	}

	// 2. Other AccountService mutations require only allow_credential_mutation.
	// Credential-only jobs do not need allow_disruptive, so StartJob also
	// skips the maintenance_mode gate for them.
	if strings.Contains(lp, "/accountservice") {
		if !j.AllowCredentialMutation {
			return fmt.Errorf("%w: AccountService mutation requires allow_credential_mutation", ErrPolicyBlocked)
		}
		return nil
	}

	// 3. Anti-bricking flash_lock blocks host power resets even when allow_disruptive is true.
	if strings.Contains(lp, "computersystem.reset") || strings.HasSuffix(lp, "/actions/ chassis.reset") {
		if j.FlashLock {
			return fmt.Errorf("%w: flash_lock is active (%s); power resets are blocked to prevent hardware bricking", ErrPolicyBlocked, j.FlashTaskURI)
		}
		if !j.AllowDisruptive {
			return fmt.Errorf("%w: ComputerSystem.Reset requires allow_disruptive", ErrPolicyBlocked)
		}
		return nil
	}

	// 4. Destructive storage volume operations require allow_destructive + allow_disruptive.
	if strings.Contains(lp, "/volumes") && (method == http.MethodDelete || method == http.MethodPost || strings.Contains(lp, "initialize")) {
		if !j.AllowDisruptive || !j.AllowDestructive {
			return fmt.Errorf("%w: storage volume mutation requires allow_disruptive and allow_destructive", ErrPolicyBlocked)
		}
		return nil
	}

	// 5. Other host-affecting mutations require allow_disruptive.
	if !j.AllowDisruptive {
		return fmt.Errorf("%w: mutating %s %s requires allow_disruptive", ErrPolicyBlocked, method, subPath)
	}
	return nil
}

// passwordFieldRe matches a Password field. It does not match
// PasswordChangeRequired or MinPasswordLength.
var passwordFieldRe = regexp.MustCompile(`(?i)(^|[{,\s])"password"\s*:|(^|[{\s,&])password\s*[:=]`)

// isAccountMemberPath reports whether lp is /AccountService/Accounts/{id}...
// lp is already lowercased. The collection itself is not a member.
func isAccountMemberPath(lp string) bool {
	if i := strings.IndexAny(lp, "?#"); i >= 0 {
		lp = lp[:i]
	}
	const marker = "/accountservice/accounts/"
	i := strings.Index(lp, marker)
	if i < 0 {
		return false
	}
	return strings.Trim(lp[i+len(marker):], "/") != ""
}

// bodyHasPassword reports whether body sets a Password field.
// A JSON key named Password (any case, including \u escapes) matches, as does
// a raw Password field in a body that is not valid JSON.
func bodyHasPassword(body []byte) bool {
	if len(bytes.TrimSpace(body)) == 0 {
		return false
	}
	if passwordFieldRe.Match(body) {
		return true
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return false
	}
	return valueHasPasswordKey(v)
}

func valueHasPasswordKey(v any) bool {
	switch t := v.(type) {
	case map[string]any:
		for k, child := range t {
			if strings.EqualFold(k, "Password") {
				return true
			}
			if valueHasPasswordKey(child) {
				return true
			}
		}
	case []any:
		for _, child := range t {
			if valueHasPasswordKey(child) {
				return true
			}
		}
	}
	return false
}

func isFirmwareUpdatePath(subPath string) bool {
	lp := strings.ToLower(subPath)
	return strings.Contains(lp, "updateservice.simpleupdate") || strings.Contains(lp, "updateservice") && !strings.HasSuffix(lp, "/firmwareinventory")
}

func isMediaOrBootMutation(method, subPath string, body []byte) bool {
	lp := strings.ToLower(subPath)
	if strings.Contains(lp, "insertmedia") {
		return true
	}
	if method == http.MethodPatch && (strings.Contains(lp, "/systems/") || strings.Contains(lp, "dellattributes") || strings.Contains(lp, "/attributes")) {
		lb := strings.ToLower(string(body))
		if strings.Contains(lb, "bootsourceoverride") || strings.Contains(lb, "firstbootdevice") || strings.Contains(lb, "bootonce") {
			return true
		}
	}
	return false
}

// RedfishWaitTask polls a Redfish Task URI to completion, tolerating BMC self-reboots
// when bmcRebootExpected is true, and clears flash_lock upon completion.
func (k *Kernel) RedfishWaitTask(ctx context.Context, jobID, taskURI string, bmcRebootExpected bool, pollInterval time.Duration) (map[string]any, error) {
	taskURI = strings.TrimSpace(taskURI)
	if !strings.HasPrefix(taskURI, "/redfish/") {
		return nil, fmt.Errorf("%w: task_uri must start with /redfish/", ErrValidation)
	}
	if pollInterval <= 0 {
		pollInterval = 2 * time.Second
	}
	j, err := k.getActiveOrPausedJob(jobID)
	if err != nil {
		return nil, err
	}

	lastState := ""
	lastPct := -1
	for {
		resp, err := k.pollTaskOnce(ctx, j, taskURI)
		if err != nil {
			if !bmcRebootExpected {
				return nil, fmt.Errorf("%w: poll task %s: %v", ErrHardware, taskURI, err)
			}
			// Transient BMC reset expected during iLO/iDRAC firmware flash; wait and retry.
		} else if m, ok := resp.BodyJSON.(map[string]any); ok {
			state, _ := m["TaskState"].(string)
			if state == "" {
				state, _ := m["JobState"].(string)
				_ = state
			}
			pct := -1
			if f, ok := m["PercentComplete"].(float64); ok {
				pct = int(f)
			}
			if state != lastState || pct != lastPct {
				lastState = state
				lastPct = pct
				_, _ = k.events.Append(ctx, eventlog.Event{
					DeviceID: j.DeviceID,
					JobID:    jobID,
					Source:   "redfish",
					Type:     "redfish.task_updated",
					Summary:  fmt.Sprintf("task %s state=%s (%d%%)", taskURI, state, pct),
					Data:     map[string]any{"task_uri": taskURI, "task_state": state, "percent": pct},
				})
			}
			if isTerminalRedfishTaskState(state) {
				k.clearFlashLockIfMatch(ctx, jobID, j.DeviceID, taskURI)
				_, _ = k.events.Append(ctx, eventlog.Event{
					DeviceID: j.DeviceID,
					JobID:    jobID,
					Source:   "redfish",
					Type:     "redfish.task_completed",
					Summary:  fmt.Sprintf("task %s finished with state=%s", taskURI, state),
					Data:     map[string]any{"task_uri": taskURI, "task_state": state, "percent": pct},
				})
				return m, nil
			}
		}

		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("%w: waiting for task %s: %v", ErrTimeout, taskURI, ctx.Err())
		case <-time.After(pollInterval):
		}
	}
}

func (k *Kernel) pollTaskOnce(ctx context.Context, j AgentJob, taskURI string) (redfish.RawHTTPResponse, error) {
	return k.rawWithAuthRetry(ctx, j.BMCEndpoint, j.CredentialRef, redfish.RawHTTPRequest{Method: http.MethodGet, Path: taskURI})
}

func isTerminalRedfishTaskState(st string) bool {
	switch strings.ToLower(strings.TrimSpace(st)) {
	case "completed", "completedwithwarnings", "exception", "killed", "cancelled", "canceled", "failed":
		return true
	}
	return false
}

func (k *Kernel) clearFlashLockIfMatch(ctx context.Context, jobID, devID, taskURI string) {
	k.mu.Lock()
	cleared := false
	if j, ok := k.jobs[jobID]; ok && j.FlashLock && (j.FlashTaskURI == "" || j.FlashTaskURI == taskURI) {
		j.FlashLock = false
		j.FlashTaskURI = ""
		_ = k.persistJobLocked(j)
		cleared = true
	}
	k.mu.Unlock()
	if cleared {
		_, _ = k.events.Append(ctx, eventlog.Event{
			DeviceID: devID,
			JobID:    jobID,
			Source:   "lease",
			Type:     "lease.flash_lock_changed",
			Summary:  "released flash_lock after firmware task reached terminal state",
			Data:     map[string]any{"flash_lock": false, "task_uri": taskURI},
		})
	}
}

// BlobPut stores inline content (resolving any {{secret:<name>}} server-side from secrets.Backend).
func (k *Kernel) BlobPut(ctx context.Context, jobID, filename string, data []byte, secret bool) (blobstore.Meta, error) {
	if jobID != "" {
		if _, err := k.getActiveOrPausedJob(jobID); err != nil {
			return blobstore.Meta{}, err
		}
	}
	tmplSecrets := map[string]string{}
	if bytes.Contains(data, []byte("{{secret:")) {
		secret = true
		for _, key := range extractSecretPlaceholders(string(data)) {
			if cred, err := k.secrets.Get(ctx, key); err == nil {
				if cred.Password != "" {
					tmplSecrets[key] = cred.Password
				}
			}
		}
	}
	m, err := k.blobs.Put(ctx, blobstore.PutRequest{
		JobID:           jobID,
		Filename:        filename,
		Data:            data,
		Secret:          secret,
		TemplateSecrets: tmplSecrets,
	})
	if err != nil {
		return blobstore.Meta{}, fmt.Errorf("%w: %v", ErrValidation, err)
	}
	return m, nil
}

var secretPlaceholderRe = regexp.MustCompile(`\{\{secret:([a-zA-Z0-9._-]+)\}\}`)

func extractSecretPlaceholders(s string) []string {
	matches := secretPlaceholderRe.FindAllStringSubmatch(s, -1)
	var out []string
	for _, m := range matches {
		if len(m) == 2 {
			out = append(out, m[1])
		}
	}
	return out
}

// BlobFetch resolves a local ISO or pulls a remote artifact into CAS.
func (k *Kernel) BlobFetch(ctx context.Context, jobID, source, expectedSHA256, filename string) (_ blobstore.Meta, retErr error) {
	sp := k.startSpan(jobID, "blob.fetch", "CLIENT", map[string]string{"shoal.blob_source": source})
	defer func() { sp.End(retErr) }()
	var devID string
	if jobID != "" {
		j, err := k.getActiveOrPausedJob(jobID)
		if err != nil {
			return blobstore.Meta{}, err
		}
		devID = j.DeviceID
	}
	m, err := k.blobs.Fetch(ctx, blobstore.FetchRequest{
		JobID:          jobID,
		Source:         source,
		ExpectedSHA256: expectedSHA256,
		Filename:       filename,
	})
	if err != nil {
		return blobstore.Meta{}, fmt.Errorf("%w: %v", ErrValidation, err)
	}
	if jobID != "" {
		_, _ = k.events.Append(ctx, eventlog.Event{
			DeviceID: devID,
			JobID:    jobID,
			Source:   "blob",
			Type:     "blob.fetched",
			Summary:  fmt.Sprintf("resolved artifact %s (%d bytes)", m.Filename, m.SizeBytes),
			Data:     map[string]any{"blob_id": m.ID, "filename": m.Filename, "size_bytes": m.SizeBytes, "source": m.Source},
		})
	}
	return m, nil
}

// BlobPullOCI pulls an OCI container image to local cache, registers it as a blob,
// and surfaces any org.shoal.action.* image config labels in Meta.Labels.
func (k *Kernel) BlobPullOCI(ctx context.Context, jobID, imageRef string) (_ blobstore.Meta, retErr error) {
	sp := k.startSpan(jobID, "blob.pull_oci", "CLIENT", map[string]string{"shoal.image_ref": imageRef})
	defer func() { sp.End(retErr) }()
	if k.imagePuller == nil {
		return blobstore.Meta{}, fmt.Errorf("%w: OCI image puller not configured", ErrValidation)
	}
	tarPath, err := k.imagePuller.PullToCache(ctx, strings.TrimSpace(imageRef))
	if err != nil {
		return blobstore.Meta{}, fmt.Errorf("%w: oci pull %q: %v", ErrHardware, imageRef, err)
	}
	m, err := k.blobs.RegisterDiskFile(tarPath, filepath.Base(tarPath), "oci")
	if err != nil {
		return blobstore.Meta{}, err
	}
	if labels := ocipull.InspectActionLabels(tarPath); len(labels) > 0 {
		m = k.blobs.SetLabels(m.ID, labels)
	}
	if jobID != "" {
		k.blobs.Pin(jobID, m.ID)
	}
	return m, nil
}

// BlobEvict removes an unpinned CAS blob from disk.
func (k *Kernel) BlobEvict(blobID string) error {
	if err := k.blobs.Evict(blobID); err != nil {
		if errors.Is(err, blobstore.ErrBlobPinned) {
			return fmt.Errorf("%w: %v", ErrLeaseConflict, err)
		}
		if errors.Is(err, blobstore.ErrNotEvictable) {
			return fmt.Errorf("%w: %v", ErrPolicyBlocked, err)
		}
		return fmt.Errorf("%w: %v", ErrNotFound, err)
	}
	return nil
}

// BlobInspectISO indexes an ISO blob and optionally reads a text config file from inside it.
func (k *Kernel) BlobInspectISO(blobID, readPath string) (*seediso.BaseISOIndex, string, error) {
	res, err := k.blobs.Resolve(blobID)
	if err != nil {
		return nil, "", fmt.Errorf("%w: %v", ErrNotFound, err)
	}
	if res.DiskPath == "" {
		idx, err := seediso.IndexReaderAt(bytes.NewReader(res.RAMData), int64(len(res.RAMData)), "")
		if err != nil {
			return nil, "", fmt.Errorf("%w: %v", ErrValidation, err)
		}
		return idx, "", nil
	}
	idx, err := seediso.IndexISO(res.DiskPath)
	if err != nil {
		return nil, "", fmt.Errorf("%w: %v", ErrValidation, err)
	}
	content := ""
	if strings.TrimSpace(readPath) != "" {
		raw, err := seediso.ReadIndexedFile(idx, readPath, 256<<10)
		if err != nil {
			return nil, "", fmt.Errorf("%w: %v", ErrNotFound, err)
		}
		content = string(raw)
	}
	return idx, content, nil
}

// BlobExpose exposes a blob on Shoal's /iso/ HTTP server with a capability token bound to jobID.
func (k *Kernel) BlobExpose(jobID, blobID, filename string) (string, blobstore.Exposure, error) {
	if _, err := k.getActiveOrPausedJob(jobID); err != nil {
		return "", blobstore.Exposure{}, err
	}
	exp, err := k.blobs.Expose(jobID, blobID, filename)
	if err != nil {
		return "", blobstore.Exposure{}, fmt.Errorf("%w: %v", ErrNotFound, err)
	}
	return k.buildISOURL(exp.RelPath), exp, nil
}

// ResolveGuestBlob resolves a blob for an authenticated HTTP shoal-guestd session
// bound to jobID. Blobs must be explicitly pinned to jobID, and ephemeral RAM
// secret blobs must be strictly owned by jobID so cross-job isolation holds.
func (k *Kernel) ResolveGuestBlob(jobID, blobID string) (blobstore.ResolvedSource, error) {
	if _, err := k.getActiveOrPausedJob(jobID); err != nil {
		return blobstore.ResolvedSource{}, err
	}
	if !k.blobs.IsPinnedBy(jobID, blobID) {
		return blobstore.ResolvedSource{}, fmt.Errorf("%w: blob %q is not pinned to job %q", ErrPolicyBlocked, blobID, jobID)
	}
	res, err := k.blobs.Resolve(blobID)
	if err != nil {
		return blobstore.ResolvedSource{}, fmt.Errorf("%w: %v", ErrNotFound, err)
	}
	if res.Meta.EphemeralRAM && res.Meta.JobID != jobID {
		return blobstore.ResolvedSource{}, fmt.Errorf("%w: ephemeral blob %q is not owned by job %q", ErrPolicyBlocked, blobID, jobID)
	}
	return res, nil
}

// ComposeISO synthesizes a zero-copy VirtualISO in RAM and mounts it on /iso/mounts/<id>.iso.
func (k *Kernel) ComposeISO(ctx context.Context, req ComposeISORequest) (_ ComposeISOResult, retErr error) {
	sp := k.startSpan(req.JobID, "media.compose_iso", "INTERNAL", map[string]string{"shoal.base": req.Base})
	defer func() { sp.End(retErr) }()
	if k.virtualISOs == nil {
		return ComposeISOResult{}, fmt.Errorf("%w: VirtualISO HTTP registry is not configured", ErrValidation)
	}
	k.mu.Lock()
	j, err := k.requireActiveJobLocked(req.JobID)
	if err != nil {
		k.mu.Unlock()
		return ComposeISOResult{}, err
	}
	devID := j.DeviceID
	k.mu.Unlock()

	base := strings.TrimSpace(req.Base)
	if base == "" {
		base = "empty"
	}
	var compOpts seediso.ComposeOptions
	compOpts.VolumeID = req.VolumeLabel

	switch base {
	case "empty":
	case "shoal-live":
		if k.liveImgDir == "" {
			return ComposeISOResult{}, fmt.Errorf("%w: base 'shoal-live' requires SHOAL_LIVE_IMAGE_DIR", ErrValidation)
		}
		liveDir := k.liveImgDir
		if resolved, rerr := filepath.EvalSymlinks(liveDir); rerr == nil && resolved != "" {
			liveDir = resolved
		}
		compOpts.LiveImage = &seediso.LiveImageConfig{Dir: liveDir}
	default:
		res, err := k.blobs.Resolve(base)
		if err != nil {
			return ComposeISOResult{}, fmt.Errorf("%w: resolve base blob %q: %v", ErrNotFound, base, err)
		}
		if res.DiskPath == "" {
			return ComposeISOResult{}, fmt.Errorf("%w: base ISO %q must be a file-backed blob", ErrValidation, base)
		}
		idx, err := seediso.IndexISO(res.DiskPath)
		if err != nil {
			return ComposeISOResult{}, fmt.Errorf("%w: index base ISO %q: %v", ErrValidation, base, err)
		}
		compOpts.BaseISO = idx
	}

	for _, ov := range req.Overlays {
		isoPath := strings.TrimSpace(ov.ISOPath)
		if isoPath == "" {
			return ComposeISOResult{}, fmt.Errorf("%w: overlay iso_path is required", ErrValidation)
		}
		if strings.TrimSpace(ov.BlobID) != "" {
			res, err := k.blobs.Resolve(ov.BlobID)
			if err != nil {
				return ComposeISOResult{}, fmt.Errorf("%w: resolve overlay blob %q: %v", ErrNotFound, ov.BlobID, err)
			}
			compOpts.Overlays = append(compOpts.Overlays, seediso.OverlayFile{
				ISOPath:  isoPath,
				Data:     res.RAMData,
				DiskPath: res.DiskPath,
				Size:     res.Meta.SizeBytes,
			})
		} else {
			compOpts.Overlays = append(compOpts.Overlays, seediso.OverlayFile{
				ISOPath: isoPath,
				Data:    []byte(ov.InlineText),
			})
		}
	}

	viso, err := seediso.ComposeVirtualISO(compOpts)
	if err != nil {
		return ComposeISOResult{}, fmt.Errorf("%w: %v", ErrValidation, err)
	}

	mountID := "mnt_" + randToken(8)
	relPath := "mounts/" + mountID + ".iso"
	bmcURL := k.buildISOURL(relPath)

	tracker := &mountTracker{
		jobID:      req.JobID,
		deviceID:   devID,
		mountID:    mountID,
		totalBytes: viso.Size(),
	}
	k.virtualISOs.RegisterObserved(relPath, viso, func(offset int64, n int) {
		k.onMountBytesRead(tracker, offset, n)
	})

	mount := MountedVirtualISO{
		MountID:   mountID,
		RelPath:   relPath,
		BMCURL:    bmcURL,
		Base:      base,
		SizeBytes: viso.Size(),
		CreatedAt: time.Now().UTC(),
	}

	ev, _ := k.events.Append(ctx, eventlog.Event{
		DeviceID: devID,
		JobID:    req.JobID,
		Source:   "media",
		Type:     "media.composed",
		Summary:  fmt.Sprintf("composed VirtualISO %s (%d bytes, base=%s)", mountID, viso.Size(), base),
		Data: map[string]any{
			"mount_id":   mountID,
			"bmc_url":    bmcURL,
			"base":       base,
			"size_bytes": viso.Size(),
			"overlays":   len(req.Overlays),
		},
	})

	k.mu.Lock()
	if live, ok := k.jobs[req.JobID]; ok {
		live.Mounts = append(live.Mounts, mount)
		live.LatestSeq = ev.Seq
		live.UpdatedAt = time.Now().UTC()
		_ = k.persistJobLocked(live)
	}
	k.mu.Unlock()

	return ComposeISOResult{
		Mount:         mount,
		LayoutSummary: viso.LayoutSummary(),
		LatestSeq:     k.events.LatestSeq(),
	}, nil
}

func (k *Kernel) onMountBytesRead(tr *mountTracker, offset int64, n int) {
	if n <= 0 {
		return
	}
	totalServed := tr.served.Add(int64(n))
	if tr.firstSeen.CompareAndSwap(false, true) {
		_, _ = k.events.Append(context.Background(), eventlog.Event{
			DeviceID: tr.deviceID,
			JobID:    tr.jobID,
			Source:   "media",
			Type:     "media.first_byte_read",
			Summary:  fmt.Sprintf("BMC read first bytes from VirtualISO %s (offset=%d, bytes=%d)", tr.mountID, offset, n),
			Data:     map[string]any{"mount_id": tr.mountID, "first_offset": offset, "bytes": n},
		})
	}
	if tr.totalBytes > 0 {
		pct := int((totalServed * 100) / tr.totalBytes)
		if pct > 100 {
			pct = 100
		}
		bucket := int32((pct / 25) * 25)
		if bucket >= 25 {
			prev := tr.lastBucket.Load()
			if bucket > prev && tr.lastBucket.CompareAndSwap(prev, bucket) {
				_, _ = k.events.Append(context.Background(), eventlog.Event{
					DeviceID: tr.deviceID,
					JobID:    tr.jobID,
					Source:   "media",
					Type:     "media.progress",
					Summary:  fmt.Sprintf("VirtualISO %s streamed %d%% (%d bytes)", tr.mountID, bucket, totalServed),
					Data:     map[string]any{"mount_id": tr.mountID, "milestone_pct": bucket, "bytes_served": totalServed},
				})
			}
		}
	}
	k.mu.Lock()
	if j, ok := k.jobs[tr.jobID]; ok {
		for i := range j.Mounts {
			if j.Mounts[i].MountID == tr.mountID {
				j.Mounts[i].FirstByteRead = true
				j.Mounts[i].BytesServed = totalServed
				j.Mounts[i].LastMilestonePct = int(tr.lastBucket.Load())
				break
			}
		}
	}
	k.mu.Unlock()
}

// MediaInsert mounts imageURL onto the leased BMC's VirtualMedia CD slot(s) and optionally sets one-time CD boot.
func (k *Kernel) MediaInsert(ctx context.Context, jobID, imageURL string, bootOnce bool) (_ uint64, retErr error) {
	sp := k.startSpan(jobID, "media.insert", "CLIENT", map[string]string{"shoal.boot_once": fmt.Sprintf("%v", bootOnce)})
	defer func() { sp.End(retErr) }()
	imageURL = strings.TrimSpace(imageURL)
	if imageURL == "" {
		return 0, fmt.Errorf("%w: url is required", ErrValidation)
	}
	k.mu.Lock()
	j, err := k.requireActiveJobLocked(jobID)
	if err != nil {
		k.mu.Unlock()
		return 0, err
	}
	if !j.AllowDisruptive {
		k.mu.Unlock()
		return 0, fmt.Errorf("%w: media.insert requires allow_disruptive", ErrPolicyBlocked)
	}
	jobCopy := cloneJob(j)
	k.mu.Unlock()

	bmc, err := k.openJobBMC(ctx, jobCopy)
	if err != nil {
		return 0, fmt.Errorf("%w: %v", ErrHardware, err)
	}
	defer func() { _ = bmc.Close(context.Background()) }()

	sys, err := bmc.GetSystem(ctx, jobCopy.SystemID)
	if err != nil {
		return 0, fmt.Errorf("%w: get system: %v", ErrHardware, err)
	}
	vms, err := bmc.ListVirtualMedia(ctx, sys.ID)
	if err != nil {
		return 0, fmt.Errorf("%w: list virtual media: %v", ErrHardware, err)
	}
	var cdURIs []string
	for _, vm := range vms {
		if vm.SupportsCD {
			cdURIs = append(cdURIs, vm.URI)
		}
	}
	if len(cdURIs) == 0 {
		return 0, fmt.Errorf("%w: no CD-capable VirtualMedia slot on BMC", ErrHardware)
	}
	if err := bmc.InsertVirtualMedia(ctx, cdURIs[0], imageURL); err != nil {
		return 0, fmt.Errorf("%w: insert media: %v", ErrHardware, err)
	}
	for _, extra := range cdURIs[1:] {
		_ = bmc.InsertVirtualMedia(ctx, extra, imageURL)
	}
	if bootOnce {
		if err := bmc.SetBootOverrideOnceCD(ctx, sys.ID); err != nil {
			return 0, fmt.Errorf("%w: set one-time CD boot override: %v", ErrHardware, err)
		}
	}

	ev, _ := k.events.Append(ctx, eventlog.Event{
		DeviceID: jobCopy.DeviceID,
		JobID:    jobID,
		Source:   "media",
		Type:     "media.inserted",
		Summary:  fmt.Sprintf("inserted VirtualMedia %s (boot_once=%v)", imageURL, bootOnce),
		Data:     map[string]any{"url": imageURL, "slots": cdURIs, "boot_once": bootOnce},
	})

	k.mu.Lock()
	if live, ok := k.jobs[jobID]; ok {
		live.LastMediaBootMutSeq = ev.Seq
		live.LatestSeq = ev.Seq
		live.UpdatedAt = time.Now().UTC()
		_ = k.persistJobLocked(live)
	}
	k.mu.Unlock()
	return ev.Seq, nil
}

// MediaEject ejects all Virtual Media and clears boot overrides on the leased BMC.
func (k *Kernel) MediaEject(ctx context.Context, jobID string) (_ uint64, retErr error) {
	sp := k.startSpan(jobID, "media.eject", "CLIENT", nil)
	defer func() { sp.End(retErr) }()
	j, err := k.getActiveOrPausedJob(jobID)
	if err != nil {
		return 0, err
	}
	bmc, err := k.openJobBMC(ctx, j)
	if err != nil {
		return 0, fmt.Errorf("%w: %v", ErrHardware, err)
	}
	defer func() { _ = bmc.Close(context.Background()) }()

	sys, err := bmc.GetSystem(ctx, j.SystemID)
	if err != nil {
		return 0, fmt.Errorf("%w: get system: %v", ErrHardware, err)
	}
	if err := bmc.CleanupMediaAndBoot(ctx, sys.ID); err != nil {
		return 0, fmt.Errorf("%w: cleanup media and boot: %v", ErrHardware, err)
	}

	ev, _ := k.events.Append(ctx, eventlog.Event{
		DeviceID: j.DeviceID,
		JobID:    jobID,
		Source:   "media",
		Type:     "media.ejected",
		Summary:  "ejected VirtualMedia and cleared boot override",
	})
	return ev.Seq, nil
}

// VerifyBMCHygiene checks live Redfish state to prove VirtualMedia is ejected,
// boot overrides are cleared, and no new Critical SEL entries appeared during the job.
func (k *Kernel) VerifyBMCHygiene(ctx context.Context, jobID string) (_ VerificationAssertion, retErr error) {
	sp := k.startSpan(jobID, "verify.bmc_hygiene", "CLIENT", nil)
	defer func() { sp.End(retErr) }()
	j, err := k.getActiveOrPausedJob(jobID)
	if err != nil {
		return VerificationAssertion{}, err
	}
	bmc, err := k.openJobBMC(ctx, j)
	if err != nil {
		return VerificationAssertion{}, fmt.Errorf("%w: %v", ErrHardware, err)
	}
	defer func() { _ = bmc.Close(context.Background()) }()

	sys, err := bmc.GetSystem(ctx, j.SystemID)
	if err != nil {
		return VerificationAssertion{}, fmt.Errorf("%w: get system: %v", ErrHardware, err)
	}
	vms, err := bmc.ListVirtualMedia(ctx, sys.ID)
	if err != nil {
		return VerificationAssertion{}, fmt.Errorf("%w: list virtual media: %v", ErrHardware, err)
	}
	var stillInserted []string
	for _, vm := range vms {
		if vm.Inserted {
			stillInserted = append(stillInserted, vm.URI)
		}
	}
	boot, err := bmc.GetBoot(ctx, sys.ID)
	if err != nil {
		return VerificationAssertion{}, fmt.Errorf("%w: get boot: %v", ErrHardware, err)
	}
	bootClean := boot.OverrideEnabled == "" || strings.EqualFold(boot.OverrideEnabled, "Disabled") ||
		(strings.EqualFold(boot.OverrideEnabled, "Continuous") && strings.EqualFold(boot.OverrideTarget, "Hdd"))

	selEntries, _ := bmc.ListSEL(ctx, sys.ID, redfish.SELOptions{Since: j.CreatedAt, MaxEntries: 100})
	var critSEL []string
	for _, se := range selEntries {
		if strings.EqualFold(se.Severity, "Critical") {
			critSEL = append(critSEL, se.Message)
		}
	}

	passed := len(stillInserted) == 0 && bootClean && len(critSEL) == 0
	summary := "BMC hygiene verified: media ejected, boot override cleared, 0 critical SEL alerts"
	if !passed {
		summary = fmt.Sprintf("BMC hygiene failed: inserted=%v boot=%s/%s critical_sel=%d",
			stillInserted, boot.OverrideEnabled, boot.OverrideTarget, len(critSEL))
	}

	return k.recordAssertion(ctx, jobID, j.DeviceID, SchemeOOBBMCHygiene, passed, summary, map[string]any{
		"inserted_media":      stillInserted,
		"boot_override":       boot.OverrideEnabled,
		"boot_target":         boot.OverrideTarget,
		"critical_sel_alerts": critSEL,
	}, true)
}

// VerifyRedfish asserts dot-separated JSON field expectations on a live Redfish resource.
func (k *Kernel) VerifyRedfish(ctx context.Context, jobID, path string, expectations map[string]string) (VerificationAssertion, error) {
	if len(expectations) == 0 {
		return VerificationAssertion{}, fmt.Errorf("%w: at least one expectation (key=value) is required", ErrValidation)
	}
	resp, _, err := k.RedfishRequest(ctx, jobID, redfish.RawHTTPRequest{
		Method: http.MethodGet,
		Path:   path,
	})
	if err != nil {
		return VerificationAssertion{}, err
	}
	j, _ := k.getActiveOrPausedJob(jobID)
	doc, ok := resp.BodyJSON.(map[string]any)
	if !ok {
		return k.recordAssertion(ctx, jobID, j.DeviceID, SchemeOOBRedfish, false,
			fmt.Sprintf("GET %s returned non-object HTTP %d", path, resp.StatusCode), nil, false)
	}

	mismatches := map[string]string{}
	actuals := map[string]string{}
	for dotPath, want := range expectations {
		got, found := lookupDotPath(doc, dotPath)
		actuals[dotPath] = got
		if !found || got != want {
			mismatches[dotPath] = fmt.Sprintf("got %q, want %q", got, want)
		}
	}
	passed := resp.StatusCode >= 200 && resp.StatusCode < 300 && len(mismatches) == 0
	summary := fmt.Sprintf("Redfish %s matched %d assertion(s)", path, len(expectations))
	if !passed {
		summary = fmt.Sprintf("Redfish %s failed assertions: %v", path, mismatches)
	}
	return k.recordAssertion(ctx, jobID, j.DeviceID, SchemeOOBRedfish, passed, summary, map[string]any{
		"path":       path,
		"actuals":    actuals,
		"mismatches": mismatches,
	}, false)
}

// VerifyBootEvidence checks OOB SOL events/markers (or registered VerifierProviders)
// to prove target OS boot completion.
func (k *Kernel) VerifyBootEvidence(ctx context.Context, jobID, scheme, solPattern string, params map[string]any) (VerificationAssertion, error) {
	j, err := k.getActiveOrPausedJob(jobID)
	if err != nil {
		return VerificationAssertion{}, err
	}
	if scheme == "" {
		scheme = SchemeOOBSOL
	}
	k.mu.Lock()
	customVerifier := k.verifiers[scheme]
	k.mu.Unlock()
	if customVerifier != nil {
		a, err := customVerifier.Verify(ctx, &j, params)
		if err != nil {
			return VerificationAssertion{}, err
		}
		return k.recordAssertion(ctx, jobID, j.DeviceID, a.Scheme, a.Passed, a.Summary, a.Details, false)
	}
	if scheme != SchemeOOBSOL {
		return VerificationAssertion{}, fmt.Errorf("%w: verifier scheme %q is not active in v1 OOB mode (reserved extension seam)", ErrValidation, scheme)
	}
	if strings.TrimSpace(solPattern) == "" {
		solPattern = `DONE|FIRSTBOOT_OK|login:`
	}
	re, err := regexp.Compile(solPattern)
	if err != nil {
		return VerificationAssertion{}, fmt.Errorf("%w: invalid sol_pattern regex: %v", ErrValidation, err)
	}

	sinceRes, err := k.events.Since(ctx, eventlog.SinceFilter{
		JobID:    jobID,
		AfterSeq: j.StartSeq,
		Limit:    eventlog.MaxQueryLimit,
	})
	if err != nil {
		return VerificationAssertion{}, err
	}
	matchedLine := ""
	var matchedSeq uint64
	for _, ev := range sinceRes.Events {
		if strings.HasPrefix(ev.Type, "sol.") || strings.HasPrefix(ev.Type, "console.") || strings.HasPrefix(ev.Type, "guest.") {
			raw, _ := json.Marshal(ev.Data)
			hay := ev.Summary + " " + string(raw)
			if re.MatchString(hay) {
				matchedLine = ev.Summary
				matchedSeq = ev.Seq
				break
			}
		}
	}
	passed := matchedSeq > 0
	summary := fmt.Sprintf("OOB SOL boot evidence matched %q at event seq %d", solPattern, matchedSeq)
	if !passed {
		summary = fmt.Sprintf("no SOL/console event matched boot pattern %q yet", solPattern)
	}
	return k.recordAssertion(ctx, jobID, j.DeviceID, SchemeOOBSOL, passed, summary, map[string]any{
		"pattern":      solPattern,
		"matched_line": matchedLine,
		"matched_seq":  matchedSeq,
	}, false)
}

func (k *Kernel) recordAssertion(ctx context.Context, jobID, devID, scheme string, passed bool, summary string, details map[string]any, isHygiene bool) (VerificationAssertion, error) {
	sev := eventlog.SeverityInfo
	if !passed {
		sev = eventlog.SeverityWarn
	}
	ev, _ := k.events.Append(ctx, eventlog.Event{
		DeviceID: devID,
		JobID:    jobID,
		Source:   "verify",
		Type:     "verify.assertion_recorded",
		Severity: sev,
		Summary:  summary,
		Data:     map[string]any{"scheme": scheme, "passed": passed, "details": details},
	})
	a := VerificationAssertion{
		ID:        "ver_" + randToken(6),
		Scheme:    scheme,
		Passed:    passed,
		Summary:   summary,
		Details:   details,
		EventSeq:  ev.Seq,
		CheckedAt: ev.TS,
	}
	k.mu.Lock()
	if j, ok := k.jobs[jobID]; ok {
		j.Assertions = append(j.Assertions, a)
		if isHygiene && passed {
			j.HygieneVerifiedSeq = ev.Seq
		}
		j.LatestSeq = ev.Seq
		j.UpdatedAt = time.Now().UTC()
		_ = k.persistJobLocked(j)
	}
	k.mu.Unlock()
	return a, nil
}

// CompleteJob validates the VerificationReceipt gate, tears down ephemeral mounts/secrets,
// releases the exclusive device lease, and marks the job completed.
func (k *Kernel) CompleteJob(ctx context.Context, jobID, summary string, holdRescue bool) (_ AgentJob, retErr error) {
	sp := k.startSpan(jobID, "job.complete", "SERVER", map[string]string{"shoal.hold_rescue": fmt.Sprintf("%v", holdRescue)})
	defer func() { sp.End(retErr) }()
	k.mu.Lock()
	j, err := k.requireActiveJobLocked(jobID)
	if err != nil {
		k.mu.Unlock()
		return AgentJob{}, err
	}
	if j.FlashLock {
		k.mu.Unlock()
		return AgentJob{}, fmt.Errorf("%w: cannot complete job while flash_lock is active (%s)", ErrPolicyBlocked, j.FlashTaskURI)
	}
	if !holdRescue {
		if j.HygieneVerifiedSeq == 0 || j.HygieneVerifiedSeq < j.LastMediaBootMutSeq {
			k.mu.Unlock()
			return AgentJob{}, fmt.Errorf("%w: job.complete requires a passing verify.bmc-hygiene check recorded AFTER the last media/boot mutation (hygiene_seq=%d, last_mutation_seq=%d)",
				ErrPolicyBlocked, j.HygieneVerifiedSeq, j.LastMediaBootMutSeq)
		}
	}

	var passedAssertions []VerificationAssertion
	hygieneID := ""
	for _, a := range j.Assertions {
		if a.Passed {
			passedAssertions = append(passedAssertions, a)
			if a.Scheme == SchemeOOBBMCHygiene && a.EventSeq == j.HygieneVerifiedSeq {
				hygieneID = a.ID
			}
		}
	}
	now := time.Now().UTC()
	j.Receipt = &VerificationReceipt{
		CompletedAt:      now,
		Summary:          strings.TrimSpace(summary),
		HygieneAssertion: hygieneID,
		Assertions:       passedAssertions,
	}
	j.State = JobStateCompleted
	if holdRescue {
		j.HoldState = "rescue"
	}
	j.CompletedAt = &now
	j.UpdatedAt = now
	mounts := append([]MountedVirtualISO(nil), j.Mounts...)
	devID := j.DeviceID
	if !holdRescue {
		delete(k.deviceLeases, devID)
	}
	_ = k.persistJobLocked(j)
	k.mu.Unlock()

	if !holdRescue {
		k.teardownJobEphemeral(jobID, mounts)
	}

	_, _ = k.events.Append(ctx, eventlog.Event{
		DeviceID: devID,
		JobID:    jobID,
		Source:   "lease",
		Type:     "job.completed",
		Summary:  fmt.Sprintf("completed job (%d verified assertions): %s", len(passedAssertions), strings.TrimSpace(summary)),
		Data:     map[string]any{"hygiene_assertion_id": hygieneID, "hold_rescue": holdRescue},
	})
	if !holdRescue {
		k.setDeviceRestingState(ctx, devID, models.StateActive)
		_, _ = k.events.Append(ctx, eventlog.Event{
			DeviceID: devID,
			JobID:    jobID,
			Source:   "lease",
			Type:     "lease.released",
			Summary:  fmt.Sprintf("released device lease on %s", devID),
		})
		k.events.UnpinJob(jobID)
	} else {
		k.setDeviceRestingState(ctx, devID, models.StateRescue)
	}
	if done, gerr := k.GetJob(jobID); gerr == nil {
		k.releaseInlineCredential(ctx, done)
	}
	return k.GetJob(jobID)
}

func (k *Kernel) setDeviceRestingState(ctx context.Context, deviceID string, state models.LifecycleState) {
	if k.dir == nil || strings.TrimSpace(deviceID) == "" || state == "" {
		return
	}
	_ = k.dir.SetLifecycle(ctx, deviceID, state)
}

func (k *Kernel) markCleanupPending(ctx context.Context, deviceID, reason string) {
	if k.dir == nil || strings.TrimSpace(deviceID) == "" {
		return
	}
	dev, ok, err := k.lookupDevice(ctx, deviceID)
	if err != nil || !ok {
		return
	}
	dev.CleanupPending = true
	dev.CleanupReason = strings.TrimSpace(reason)
	_, _ = k.dir.UpsertDevice(ctx, dev)
}

func (k *Kernel) clearCleanupPending(ctx context.Context, deviceID string) {
	if k.dir == nil || strings.TrimSpace(deviceID) == "" {
		return
	}
	dev, ok, err := k.lookupDevice(ctx, deviceID)
	if err != nil || !ok || !dev.CleanupPending {
		return
	}
	dev.CleanupPending = false
	dev.CleanupReason = ""
	_, _ = k.dir.UpsertDevice(ctx, dev)
}

// CancelJob aborts an active or paused job, performs best-effort BMC media cleanup
// (respecting flash_lock), and releases the device lease.
func (k *Kernel) CancelJob(ctx context.Context, jobID, reason string) (_ AgentJob, retErr error) {
	sp := k.startSpan(jobID, "job.cancel", "SERVER", map[string]string{"shoal.reason": reason})
	defer func() { sp.End(retErr) }()
	k.mu.Lock()
	j, ok := k.jobs[strings.TrimSpace(jobID)]
	if !ok {
		k.mu.Unlock()
		return AgentJob{}, fmt.Errorf("%w: job %q not found", ErrNotFound, jobID)
	}
	if !isLeaseHoldingState(j.State) {
		snap := cloneJob(j)
		k.mu.Unlock()
		return snap, nil
	}
	flashLocked := j.FlashLock
	jobCopy := cloneJob(j)
	mounts := append([]MountedVirtualISO(nil), j.Mounts...)
	now := time.Now().UTC()
	j.State = JobStateCanceled
	j.CompletedAt = &now
	j.UpdatedAt = now
	delete(k.deviceLeases, j.DeviceID)
	_ = k.persistJobLocked(j)
	k.mu.Unlock()

	if !flashLocked {
		if cerr := k.cleanupJobBMC(ctx, jobCopy); cerr != nil {
			k.markCleanupPending(ctx, jobCopy.DeviceID, cerr.Error())
		} else {
			k.clearCleanupPending(ctx, jobCopy.DeviceID)
			if done, gerr := k.GetJob(jobID); gerr == nil {
				k.releaseInlineCredential(ctx, done)
			}
		}
		k.teardownJobEphemeral(jobID, mounts)
	} else {
		_, _ = k.events.Append(ctx, eventlog.Event{
			DeviceID: jobCopy.DeviceID,
			JobID:    jobID,
			Source:   "lease",
			Type:     "lease.flash_lock_preserved",
			Severity: eventlog.SeverityCritical,
			Summary:  "job canceled while firmware flash active; skipped BMC reset/eject to prevent hardware bricking",
		})
	}

	_, _ = k.events.Append(ctx, eventlog.Event{
		DeviceID: jobCopy.DeviceID,
		JobID:    jobID,
		Source:   "lease",
		Type:     "job.canceled",
		Severity: eventlog.SeverityWarn,
		Summary:  fmt.Sprintf("job canceled: %s", strings.TrimSpace(reason)),
	})
	_, _ = k.events.Append(ctx, eventlog.Event{
		DeviceID: jobCopy.DeviceID,
		JobID:    jobID,
		Source:   "lease",
		Type:     "lease.released",
		Summary:  fmt.Sprintf("released device lease on %s", jobCopy.DeviceID),
	})
	k.events.UnpinJob(jobID)
	return k.GetJob(jobID)
}

// idempotentJob returns the stored job that already used this key.
// The caller holds k.mu.
func (k *Kernel) idempotentJob(devID, idemKey string) (AgentJob, bool) {
	if idemKey == "" {
		return AgentJob{}, false
	}
	for _, existing := range k.jobs {
		if existing.IdempotencyKey == idemKey && existing.DeviceID == devID {
			return cloneJob(existing), true
		}
	}
	return AgentJob{}, false
}

func (k *Kernel) idempotentStartResult(snap AgentJob) StartJobResult {
	return StartJobResult{
		Job:             snap,
		MatchedGuidance: k.guidance.Match(snap.FingerprintTags, snap.Intent, 10),
		LatestSeq:       k.events.LatestSeq(),
	}
}

// jobStartBlocked reports why a new lease cannot be taken.
// The caller holds k.mu.
func (k *Kernel) jobStartBlocked(devID string) error {
	if k.draining {
		return fmt.Errorf("%w: shoal serve is draining; retry after restart", ErrDraining)
	}
	if activeID, busy := k.deviceLeases[devID]; busy {
		return fmt.Errorf("%w: device %q is already leased by active job %q", ErrLeaseConflict, devID, activeID)
	}
	return nil
}

// abandonUnstoredInline deletes an inline ref that Put stored before StartJob
// lost the race and never recorded the job. releaseInlineCredential is still
// the only delete.
func (k *Kernel) abandonUnstoredInline(ctx context.Context, jobID, devID string, inline bool) {
	if !inline {
		return
	}
	k.releaseInlineCredential(ctx, AgentJob{
		ID:            jobID,
		DeviceID:      devID,
		CredentialRef: "agcred-" + jobID,
		State:         JobStateCanceled,
	})
}

// releaseInlineCredential is the only delete site for an inline agcred-<jobID> ref.
// A stored job is deleted only when it is terminal and the device has no cleanup_pending.
// A job that was never stored is deleted from the caller's terminal snapshot, because
// that ref was never used to eject media. Directory refs are left in place.
// ErrNotFound is success. Task 2.3 adds a RotationPending guard before the delete.
func (k *Kernel) releaseInlineCredential(ctx context.Context, job AgentJob) {
	id := strings.TrimSpace(job.ID)
	if id == "" || k.secrets == nil {
		return
	}
	k.mu.Lock()
	live, stored := k.jobs[id]
	var snap AgentJob
	if stored {
		snap = cloneJob(live)
	}
	k.mu.Unlock()
	if !stored {
		snap = job
	}

	ref := snap.CredentialRef
	if ref == "" || ref != "agcred-"+snap.ID {
		return
	}
	if !isTerminalJobState(snap.State) {
		return
	}
	// An unstored ref has no media to eject, so cleanup_pending does not keep it.
	if stored && k.deviceCleanupPending(ctx, snap.DeviceID) {
		return
	}
	if err := k.secrets.Delete(ctx, ref); err != nil && !errors.Is(err, secrets.ErrNotFound) {
		k.log.Warn("release inline credential", "job_id", snap.ID, "err", err.Error())
	}
}

// releaseDeviceInlineCredentials releases inline refs for terminal jobs on deviceID.
// The sweeper calls it after cleanup_pending has been cleared.
func (k *Kernel) releaseDeviceInlineCredentials(ctx context.Context, deviceID string) {
	if strings.TrimSpace(deviceID) == "" {
		return
	}
	k.mu.Lock()
	snaps := make([]AgentJob, 0, 1)
	for _, j := range k.jobs {
		if j.DeviceID == deviceID {
			snaps = append(snaps, cloneJob(j))
		}
	}
	k.mu.Unlock()
	for _, j := range snaps {
		k.releaseInlineCredential(ctx, j)
	}
}

func (k *Kernel) deviceCleanupPending(ctx context.Context, deviceID string) bool {
	if k.dir == nil || strings.TrimSpace(deviceID) == "" {
		return false
	}
	dev, ok, err := k.lookupDevice(ctx, deviceID)
	if err != nil || !ok {
		return false
	}
	return dev.CleanupPending
}

// SaveGuidance saves a quirk or runbook, requiring a verified job when saving a runbook.
func (k *Kernel) SaveGuidance(ctx context.Context, jobID string, entry guidance.Entry) (guidance.Entry, error) {
	var devID string
	if strings.EqualFold(entry.Kind, guidance.KindRunbook) {
		if strings.TrimSpace(jobID) == "" {
			return guidance.Entry{}, fmt.Errorf("%w: saving a runbook requires -job referencing a job with verified assertions", ErrPolicyBlocked)
		}
		j, err := k.GetJob(jobID)
		if err != nil {
			return guidance.Entry{}, err
		}
		devID = j.DeviceID
		hasPassed := false
		for _, a := range j.Assertions {
			if a.Passed {
				hasPassed = true
				break
			}
		}
		if !hasPassed {
			return guidance.Entry{}, fmt.Errorf("%w: saving a runbook requires at least one passed verify.* assertion on job %q", ErrPolicyBlocked, jobID)
		}
		entry.LastVerifiedJob = jobID
	} else if strings.TrimSpace(jobID) != "" {
		if j, err := k.GetJob(jobID); err == nil {
			devID = j.DeviceID
			entry.LastVerifiedJob = jobID
		}
	}

	saved, err := k.guidance.Save(entry)
	if err != nil {
		return guidance.Entry{}, fmt.Errorf("%w: %v", ErrValidation, err)
	}
	_, _ = k.events.Append(ctx, eventlog.Event{
		DeviceID: devID,
		JobID:    jobID,
		Source:   "guidance",
		Type:     "guidance.saved",
		Summary:  fmt.Sprintf("saved %s %q", saved.Kind, saved.ID),
		Data:     map[string]any{"id": saved.ID, "kind": saved.Kind, "tags": saved.Tags},
	})
	return saved, nil
}

func (k *Kernel) teardownJobEphemeral(jobID string, mounts []MountedVirtualISO) {
	k.mu.Lock()
	sess := k.solSessions[jobID]
	delete(k.solSessions, jobID)
	k.mu.Unlock()
	if sess != nil {
		sess.close()
	}
	if k.guestBroker != nil {
		k.guestBroker.RevokeJob(jobID)
	}
	if k.virtualISOs != nil {
		for _, m := range mounts {
			k.virtualISOs.Unregister(m.RelPath)
		}
	}
	k.blobs.ReleaseJob(jobID)
}

func (k *Kernel) probeFingerprint(ctx context.Context, bmcURL, credRef, wantSysID string) ([]string, string) {
	pctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	bmc, err := k.openBMCWith(pctx, bmcURL, credRef)
	if err != nil {
		return nil, wantSysID
	}
	defer func() { _ = bmc.Close(context.Background()) }()

	var tags []string
	detectedSys := wantSysID
	if rc, ok := bmc.(redfish.RawClient); ok {
		if rm, err := rc.DiscoverMap(pctx); err == nil {
			if rm.VendorHint != "" && rm.VendorHint != "unknown" {
				tags = append(tags, "vendor:"+strings.ToLower(rm.VendorHint))
			}
			for _, s := range rm.Systems {
				if detectedSys == "" || s.ID == detectedSys || strings.EqualFold(s.Name, detectedSys) {
					detectedSys = s.ID
					if s.Manufacturer != "" {
						tags = append(tags, "manufacturer:"+strings.ToLower(strings.TrimSpace(s.Manufacturer)))
					}
					if s.Model != "" {
						tags = append(tags, "model:"+strings.ToLower(strings.TrimSpace(s.Model)))
					}
					break
				}
			}
			for _, m := range rm.Managers {
				if m.FirmwareVersion != "" {
					tags = append(tags, "bmc_fw:"+strings.ToLower(strings.TrimSpace(m.FirmwareVersion)))
					break
				}
			}
			return tags, detectedSys
		}
	}
	if sys, err := bmc.GetSystem(pctx, wantSysID); err == nil {
		detectedSys = sys.ID
		if sys.Manufacturer != "" {
			tags = append(tags, "manufacturer:"+strings.ToLower(strings.TrimSpace(sys.Manufacturer)))
		}
		if sys.Model != "" {
			tags = append(tags, "model:"+strings.ToLower(strings.TrimSpace(sys.Model)))
		}
	}
	return tags, detectedSys
}

// probeSystemIdentity extracts SMBIOS UUID and EthernetInterfaces MACs from a live
// Redfish BMC (best-effort) so BYO-iPXE boot matching works even if the operator
// did not pre-register MACs/UUID in the device directory.
func probeSystemIdentity(ctx context.Context, bmc redfish.BMC, sys redfish.SystemInfo) (smbiosUUID string, macs []string) {
	smbiosUUID = strings.ToLower(strings.TrimSpace(sys.UUID))
	rc, ok := bmc.(redfish.RawClient)
	if !ok || strings.TrimSpace(sys.ODataID) == "" {
		return smbiosUUID, nil
	}
	ethCollURI := strings.TrimRight(sys.ODataID, "/") + "/EthernetInterfaces"
	res, err := rc.RawRequest(ctx, redfish.RawHTTPRequest{Method: "GET", Path: ethCollURI})
	if err != nil || res.StatusCode < 200 || res.StatusCode >= 300 || res.BodyJSON == nil {
		return smbiosUUID, nil
	}
	rawColl, err := json.Marshal(res.BodyJSON)
	if err != nil {
		return smbiosUUID, nil
	}
	var coll struct {
		Members []struct {
			ODataID string `json:"@odata.id"`
		} `json:"Members"`
	}
	if json.Unmarshal(rawColl, &coll) != nil {
		return smbiosUUID, nil
	}
	seen := map[string]struct{}{}
	for i, m := range coll.Members {
		if i >= 16 || strings.TrimSpace(m.ODataID) == "" {
			break
		}
		mRes, merr := rc.RawRequest(ctx, redfish.RawHTTPRequest{Method: "GET", Path: m.ODataID})
		if merr != nil || mRes.StatusCode < 200 || mRes.StatusCode >= 300 || mRes.BodyJSON == nil {
			continue
		}
		rawNIC, err := json.Marshal(mRes.BodyJSON)
		if err != nil {
			continue
		}
		var nic struct {
			MACAddress string `json:"MACAddress"`
		}
		if json.Unmarshal(rawNIC, &nic) != nil {
			continue
		}
		if norm, nerr := agent.NormalizeMAC(nic.MACAddress); nerr == nil {
			if _, dup := seen[norm]; !dup {
				seen[norm] = struct{}{}
				macs = append(macs, norm)
			}
		}
	}
	return smbiosUUID, macs
}

func (k *Kernel) openJobBMC(ctx context.Context, j AgentJob) (redfish.BMC, error) {
	return k.openBMCWith(ctx, j.BMCEndpoint, j.CredentialRef)
}

func (k *Kernel) lookupDevice(ctx context.Context, ref string) (models.DeviceIdentity, bool, error) {
	id, err := k.dir.ResolveDeviceID(ctx, ref)
	if err != nil {
		return models.DeviceIdentity{}, false, nil
	}
	d, err := k.dir.GetDevice(ctx, id)
	if err != nil {
		return models.DeviceIdentity{}, false, err
	}
	return d, true, nil
}

func (k *Kernel) requireActiveJobLocked(jobID string) (*AgentJob, error) {
	j, ok := k.jobs[strings.TrimSpace(jobID)]
	if !ok {
		return nil, fmt.Errorf("%w: job %q not found", ErrNotFound, jobID)
	}
	if j.State != JobStateActive {
		return nil, fmt.Errorf("%w: job %q is in state %q (must be active)", ErrPolicyBlocked, jobID, j.State)
	}
	return j, nil
}

func (k *Kernel) getActiveOrPausedJob(jobID string) (AgentJob, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	j, ok := k.jobs[strings.TrimSpace(jobID)]
	if !ok {
		return AgentJob{}, fmt.Errorf("%w: job %q not found", ErrNotFound, jobID)
	}
	if !isLeaseHoldingState(j.State) {
		return AgentJob{}, fmt.Errorf("%w: job %q is already terminal (%s)", ErrPolicyBlocked, jobID, j.State)
	}
	return cloneJob(j), nil
}

func (k *Kernel) persistJobLocked(j *AgentJob) error {
	if k.jobsDir == "" {
		return nil
	}
	raw, err := json.MarshalIndent(j, "", "  ")
	if err != nil {
		return err
	}
	dst := filepath.Join(k.jobsDir, j.ID+".json")
	tmp, err := os.CreateTemp(k.jobsDir, ".agjob-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(raw); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	return os.Rename(tmpName, dst)
}

func (k *Kernel) buildISOURL(relPath string) string {
	relPath = strings.TrimLeft(relPath, "/")
	if k.isoBaseURL != "" {
		return k.isoBaseURL + "/" + relPath
	}
	addr := k.httpAddr
	if addr == "" {
		addr = "localhost:8088"
	} else if strings.HasPrefix(addr, ":") {
		addr = "localhost" + addr
	}
	return "http://" + addr + "/iso/" + relPath
}

func cloneJob(j *AgentJob) AgentJob {
	b, _ := json.Marshal(j)
	var out AgentJob
	_ = json.Unmarshal(b, &out)
	return out
}

func validTaskStatus(s string) bool {
	switch s {
	case "pending", "in_progress", "done", "failed", "skipped":
		return true
	}
	return false
}

func lookupDotPath(doc map[string]any, dotPath string) (string, bool) {
	parts := strings.Split(strings.TrimSpace(dotPath), ".")
	var cur any = doc
	for _, p := range parts {
		m, ok := cur.(map[string]any)
		if !ok {
			return "", false
		}
		v, exists := m[p]
		if !exists {
			return "", false
		}
		cur = v
	}
	switch t := cur.(type) {
	case string:
		return t, true
	case nil:
		return "null", true
	default:
		return fmt.Sprint(t), true
	}
}

func randToken(nBytes int) string {
	b := make([]byte, nBytes)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}
