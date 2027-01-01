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
	"io"
	"log/slog"
	"math/big"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/mattcburns/shoal/internal/common/audit"
	"github.com/mattcburns/shoal/internal/common/auth"
	"github.com/mattcburns/shoal/internal/common/blobstore"
	"github.com/mattcburns/shoal/internal/common/directory"
	"github.com/mattcburns/shoal/internal/common/eventlog"
	"github.com/mattcburns/shoal/internal/common/models"
	"github.com/mattcburns/shoal/internal/common/observability"
	"github.com/mattcburns/shoal/internal/common/ocipull"
	"github.com/mattcburns/shoal/internal/common/redact"
	"github.com/mattcburns/shoal/internal/common/redfish"
	"github.com/mattcburns/shoal/internal/common/redfish/profiles"
	"github.com/mattcburns/shoal/internal/common/secrets"
	"github.com/mattcburns/shoal/internal/common/security"
	"github.com/mattcburns/shoal/internal/common/seediso"
	"github.com/mattcburns/shoal/internal/common/sqlite"
	"github.com/mattcburns/shoal/internal/observe/sol"
	"github.com/mattcburns/shoal/internal/primitives/attest"
	"github.com/mattcburns/shoal/internal/primitives/guidance"
	"github.com/mattcburns/shoal/internal/primitives/sanitize"
	"github.com/mattcburns/shoal/internal/primitives/trustbundle"
)

type ImagePuller interface {
	PullToCache(ctx context.Context, imageRef string) (string, error)
}

type ReadObservedVirtualISORegistrar interface {
	RegisterObserved(name string, iso *seediso.VirtualISO, onRead func(offset int64, n int))
	Unregister(name string)
	ActiveCount() int
}

type KernelOptions struct {
	Log                   *slog.Logger
	JobsDir               string
	JobStore              JobStore
	Events                eventlog.Store
	Blobs                 *blobstore.Store
	Guidance              *guidance.Store
	VendorProfiles        *profiles.Registry
	Secrets               secrets.Backend
	Directory             directory.Store
	NewBMC                redfish.Factory
	NewSOLTransport       func(models.WatchSession) sol.Transport
	VirtualISOs           ReadObservedVirtualISORegistrar
	ImagePuller           ImagePuller
	ISOBaseURL            string
	ISODebugDir           string
	HTTPListenAddr        string
	ISOListenAddr         string
	LiveImageDir          string
	EphemeralDir          string
	BMCVRF                string
	SerialTransport       string
	GuestTransport        string
	GuestBaseURL          string
	GuestRPCMaxBytes      int64
	TLSCertSHA256         string
	GuestPollTimeout      time.Duration
	GuestHeartbeatTimeout time.Duration
	DualHTTPSGrace        time.Duration
	SOLLinePace           time.Duration
	AuthMode              string
	RedfishInsecure       bool
	TLSPQCMode            string
	CAFile                string
	CADir                 string
	SSHHostKeyFingerprint string
	SSHStrictHostKey      bool
	SSHRequirePQKEX       bool
	DefaultBMCUsername    string
	DefaultBMCPassword    string
	Tracer                *observability.Tracer
	ReceiptSigner         *security.ReceiptSigner
	TrustBundles          *trustbundle.Store
	AttestStore           *attest.Store
	AttestVerifier        *attest.Verifier
	SanitizeStore         *sanitize.Store
	AuditStore            audit.Store
	RotationStore         RotationStore
	APIKeyRevoker         APIKeyRevoker
	HotTerminalJobs       int
	MaxConcurrentJobs     int
	MaxConcurrentBoots    int
}

type OverlaySpec struct {
	ISOPath    string `json:"iso_path"`
	BlobID     string `json:"blob_id,omitempty"`
	InlineText string `json:"inline_text,omitempty"`
}

type ComposeISORequest struct {
	JobID       string        `json:"job_id"`
	Base        string        `json:"base"`
	Overlays    []OverlaySpec `json:"overlays,omitempty"`
	VolumeLabel string        `json:"volume_label,omitempty"`
}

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
	lastBucket atomic.Int32
}

type Kernel struct {
	log                      *slog.Logger
	jobsDir                  string
	jobStore                 JobStore
	events                   eventlog.Store
	blobs                    *blobstore.Store
	guidance                 *guidance.Store
	vendorProfiles           *profiles.Registry
	secrets                  secrets.Backend
	dir                      directory.Store
	newBMC                   redfish.Factory
	newSOLTransport          func(models.WatchSession) sol.Transport
	virtualISOs              ReadObservedVirtualISORegistrar
	imagePuller              ImagePuller
	isoBaseURL               string
	isoDebugDir              string
	httpAddr                 string
	isoListenAddr            string
	liveImgDir               string
	ephemeralDir             string
	bmcVRF                   string
	serialTransport          string
	defaultGuestTransport    string
	guestBaseURL             string
	guestRPCMaxBytes         int64
	tlsCertSHA256            string
	guestPollTimeout         time.Duration
	guestHeartbeatTimeoutVal time.Duration
	dualHTTPSGrace           time.Duration
	solLinePace              time.Duration
	authMode                 string
	redfishInsecure          bool
	tlsPQCMode               string
	caFile                   string
	caDir                    string
	sshHostKeyFP             string
	sshStrictKey             bool
	sshRequirePQKEX          bool
	defBMCUser               string
	defBMCPass               string
	tracer                   *observability.Tracer
	receiptSigner            *security.ReceiptSigner
	trustBundles             *trustbundle.Store
	attestStore              *attest.Store
	attestVerifier           *attest.Verifier
	sanitizeStore            *sanitize.Store
	auditStore               audit.Store
	rotations                RotationStore
	keyRevoker               APIKeyRevoker

	rotationMu      sync.Mutex
	rotationWG      sync.WaitGroup
	rotationCancels map[string]context.CancelFunc

	mu                 sync.Mutex
	draining           bool
	hotTerminalJobs    int
	maxConcurrentJobs  int
	maxConcurrentBoots int
	bgCancels          map[string]context.CancelFunc
	hotSeq             uint64
	hotAccess          map[string]uint64
	jobs               map[string]*AgentJob
	mountTrackers      map[string]*mountTracker
	deviceLeases       map[string]string
	solSessions        map[string]*jobSOLSession
	guestTokens        map[string]*guestBootstrapToken
	httpSessions       map[string]*jobHTTPSession
	httpSessionByID    map[string]*jobHTTPSession
	ipxeBindings       map[string]*ipxeBootBinding
	httpsWaiters       map[string]chan struct{}
	verifiers          map[string]VerifierProvider
}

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
	vp := opts.VendorProfiles
	if vp == nil {
		vp = profiles.DefaultRegistry()
	}
	sec := opts.Secrets
	if sec == nil {
		sec = secrets.NewMemory()
	}
	newBMC := opts.NewBMC
	if newBMC == nil {
		newBMC = redfish.NewBMC
	}
	authMode := opts.AuthMode
	if authMode == "" {
		authMode = "basic"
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
	signer := opts.ReceiptSigner
	if signer == nil {
		signer = security.NewDisabledSigner()
	}
	tbStore := opts.TrustBundles
	if tbStore == nil {
		tbStore, _ = trustbundle.NewStore("")
	}
	attStore := opts.AttestStore
	if attStore == nil {
		attStore = attest.NewStore()
	}
	attVer := opts.AttestVerifier
	if attVer == nil {
		attVer = attest.NewVerifier(attest.VerifierOptions{})
	}
	sanStore := opts.SanitizeStore
	if sanStore == nil {
		sanStore = sanitize.NewStore()
	}
	rotStore := opts.RotationStore
	if rotStore == nil {
		rotStore = NewMemoryRotationStore()
	}

	k := &Kernel{
		log:                      log,
		jobsDir:                  jobsDir,
		jobStore:                 opts.JobStore,
		events:                   ev,
		blobs:                    blobs,
		guidance:                 guid,
		vendorProfiles:           vp,
		secrets:                  sec,
		dir:                      opts.Directory,
		newBMC:                   newBMC,
		newSOLTransport:          opts.NewSOLTransport,
		virtualISOs:              opts.VirtualISOs,
		imagePuller:              opts.ImagePuller,
		isoBaseURL:               strings.TrimRight(strings.TrimSpace(opts.ISOBaseURL), "/"),
		isoDebugDir:              strings.TrimSpace(opts.ISODebugDir),
		httpAddr:                 strings.TrimSpace(opts.HTTPListenAddr),
		isoListenAddr:            strings.TrimSpace(opts.ISOListenAddr),
		liveImgDir:               strings.TrimSpace(opts.LiveImageDir),
		ephemeralDir:             strings.TrimSpace(opts.EphemeralDir),
		bmcVRF:                   strings.TrimSpace(opts.BMCVRF),
		serialTransport:          strings.TrimSpace(opts.SerialTransport),
		defaultGuestTransport:    strings.ToLower(strings.TrimSpace(opts.GuestTransport)),
		guestBaseURL:             strings.TrimRight(strings.TrimSpace(opts.GuestBaseURL), "/"),
		guestRPCMaxBytes:         opts.GuestRPCMaxBytes,
		tlsCertSHA256:            strings.TrimSpace(opts.TLSCertSHA256),
		guestPollTimeout:         opts.GuestPollTimeout,
		guestHeartbeatTimeoutVal: opts.GuestHeartbeatTimeout,
		dualHTTPSGrace:           opts.DualHTTPSGrace,
		solLinePace:              opts.SOLLinePace,
		authMode:                 authMode,
		redfishInsecure:          opts.RedfishInsecure,
		tlsPQCMode:               opts.TLSPQCMode,
		caFile:                   opts.CAFile,
		caDir:                    strings.TrimSpace(opts.CADir),
		sshHostKeyFP:             opts.SSHHostKeyFingerprint,
		sshStrictKey:             opts.SSHStrictHostKey,
		sshRequirePQKEX:          opts.SSHRequirePQKEX,
		defBMCUser:               opts.DefaultBMCUsername,
		defBMCPass:               opts.DefaultBMCPassword,
		tracer:                   tracer,
		receiptSigner:            signer,
		trustBundles:             tbStore,
		attestStore:              attStore,
		attestVerifier:           attVer,
		sanitizeStore:            sanStore,
		auditStore:               opts.AuditStore,
		rotations:                rotStore,
		keyRevoker:               opts.APIKeyRevoker,
		rotationCancels:          make(map[string]context.CancelFunc),
		hotTerminalJobs:          opts.HotTerminalJobs,
		maxConcurrentJobs:        opts.MaxConcurrentJobs,
		maxConcurrentBoots:       opts.MaxConcurrentBoots,
		bgCancels:                make(map[string]context.CancelFunc),
		hotAccess:                make(map[string]uint64),
		jobs:                     make(map[string]*AgentJob),
		mountTrackers:            make(map[string]*mountTracker),
		deviceLeases:             make(map[string]string),
		solSessions:              make(map[string]*jobSOLSession),
		guestTokens:              make(map[string]*guestBootstrapToken),
		httpSessions:             make(map[string]*jobHTTPSession),
		httpSessionByID:          make(map[string]*jobHTTPSession),
		ipxeBindings:             make(map[string]*ipxeBootBinding),
		httpsWaiters:             make(map[string]chan struct{}),
		verifiers:                make(map[string]VerifierProvider),
	}
	if k.hotTerminalJobs <= 0 {
		k.hotTerminalJobs = defaultHotTerminalJobs
	}
	if k.jobStore != nil {
		if err := k.loadJobs(); err != nil {
			return nil, fmt.Errorf("primitives: load jobs: %w", err)
		}
	}
	return k, nil
}

func (k *Kernel) RegisterVerifier(v VerifierProvider) {
	if v == nil || v.Scheme() == "" {
		return
	}
	k.mu.Lock()
	k.verifiers[v.Scheme()] = v
	k.mu.Unlock()
}

func (k *Kernel) Events() eventlog.Store { return k.events }

func (k *Kernel) Blobs() *blobstore.Store { return k.blobs }

func (k *Kernel) Guidance() *guidance.Store { return k.guidance }

func (k *Kernel) VendorProfiles() *profiles.Registry { return k.vendorProfiles }

func (k *Kernel) ReceiptSigner() *security.ReceiptSigner { return k.receiptSigner }

func (k *Kernel) TrustBundles() *trustbundle.Store { return k.trustBundles }

func (k *Kernel) AttestStore() *attest.Store { return k.attestStore }

func (k *Kernel) SanitizeStore() *sanitize.Store { return k.sanitizeStore }

func (k *Kernel) Tracer() *observability.Tracer { return k.tracer }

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

func (k *Kernel) HasWatch(deviceID string) bool {
	if strings.TrimSpace(deviceID) == "" {
		return false
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	_, ok := k.deviceLeases[deviceID]
	return ok
}

func (k *Kernel) SetDraining(v bool) {
	k.mu.Lock()
	k.draining = v
	k.mu.Unlock()
}

func (k *Kernel) IsDraining() bool {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.draining
}

func (k *Kernel) ActiveJobCount() int {
	k.mu.Lock()
	defer k.mu.Unlock()
	active := make(map[string]struct{}, len(k.deviceLeases)+len(k.bgCancels))
	for _, jobID := range k.deviceLeases {
		active[jobID] = struct{}{}
	}
	for jobID := range k.bgCancels {
		active[jobID] = struct{}{}
	}
	return len(active)
}

func (k *Kernel) VirtualISOCount() int {
	if k.virtualISOs == nil {
		return 0
	}
	return k.virtualISOs.ActiveCount()
}

func jobVendorID(j AgentJob) string {
	if j.MatchedVendorProfile != nil && strings.TrimSpace(j.MatchedVendorProfile.ID) != "" {
		return strings.TrimSpace(j.MatchedVendorProfile.ID)
	}
	return "unknown"
}

func (k *Kernel) recordJobRootSpan(j *AgentJob, end time.Time, outcome, errMsg string) {
	if k.tracer == nil || j == nil {
		return
	}
	status := "OK"
	if outcome != "completed" && errMsg != "" {
		status = "ERROR"
	}
	k.tracer.RecordCompletedSpan(observability.Span{
		TraceID:      j.TraceID,
		SpanID:       j.RootSpanID,
		ParentSpanID: j.ParentSpanID,
		JobID:        j.ID,
		DeviceID:     j.DeviceID,
		Name:         "agent.job",
		Kind:         "SERVER",
		StartTime:    j.CreatedAt,
		EndTime:      end,
		DurationMS:   end.Sub(j.CreatedAt).Milliseconds(),
		Status:       status,
		Error:        errMsg,
		Attrs: map[string]string{
			"shoal.intent":  j.Intent,
			"shoal.outcome": outcome,
		},
	})
}

func (k *Kernel) BeginBackgroundJob(jobID string, cancel context.CancelFunc) {
	k.mu.Lock()
	if k.bgCancels == nil {
		k.bgCancels = make(map[string]context.CancelFunc)
	}
	k.bgCancels[jobID] = cancel
	k.mu.Unlock()
}

func (k *Kernel) EndBackgroundJob(jobID string) {
	k.mu.Lock()
	delete(k.bgCancels, jobID)
	k.mu.Unlock()
}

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
		if orig.FlashLock {
			if orig.FlashTaskURI != "" && orig.BMCEndpoint != "" {
				if resp, perr := k.pollTaskOnce(ctx, orig, orig.FlashTaskURI); perr == nil {
					if m, ok := resp.BodyJSON.(map[string]any); ok {
						state, _ := m["TaskState"].(string)
						if state == "" {
							state, _ = m["JobState"].(string)
						}
						if isTerminalRedfishTaskState(state) {
							now := time.Now().UTC()
							k.mu.Lock()
							if j := k.jobs[orig.ID]; j != nil {
								j.FlashLock = false
								j.State = JobStateFailed
								j.CompletedAt = &now
								j.UpdatedAt = now
								delete(k.deviceLeases, j.DeviceID)
								_ = k.persistJobLocked(j)
							}
							k.mu.Unlock()
							k.setDeviceRestingState(ctx, orig.DeviceID, models.StateFailed)
							_, _ = k.events.Append(ctx, eventlog.Event{
								DeviceID: orig.DeviceID,
								JobID:    orig.ID,
								Source:   "lease",
								Type:     "lease.orphan_recovered",
								Severity: eventlog.SeverityWarn,
								Summary:  fmt.Sprintf("re-attached flash task %s reached terminal state %s; released flash_lock", orig.FlashTaskURI, state),
								Data:     map[string]any{"flash_lock": false, "flash_task_uri": orig.FlashTaskURI, "flash_task_reattached": true, "flash_task_state": state},
							})
							k.events.UnpinJob(orig.ID)
							continue
						}
					}
				}
			}
			k.setDeviceRestingState(ctx, orig.DeviceID, models.StateFailed)
			_, _ = k.events.Append(ctx, eventlog.Event{
				DeviceID: orig.DeviceID,
				JobID:    orig.ID,
				Source:   "lease",
				Type:     "lease.orphan_recovered",
				Severity: eventlog.SeverityCritical,
				Summary:  "shoal service restarted during firmware flash; keeping flash_lock and lease held with host power untouched",
				Data:     map[string]any{"flash_lock": true, "flash_task_uri": orig.FlashTaskURI, "flash_task_reattached": orig.FlashTaskURI != ""},
			})
			continue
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
		_, _ = k.events.Append(ctx, eventlog.Event{
			DeviceID: orig.DeviceID,
			JobID:    orig.ID,
			Source:   "lease",
			Type:     "job.failed",
			Severity: eventlog.SeverityError,
			Summary:  "job interrupted by daemon restart",
		})
		k.events.UnpinJob(orig.ID)
	}
	recovered += k.reconcileRotationOrphans(ctx)
	return recovered
}

func (k *Kernel) cleanupJobBMC(ctx context.Context, j AgentJob) error {
	cctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	bmc, err := k.openJobBMC(cctx, j)
	if err != nil {
		return err
	}
	defer func() { _ = bmc.Close(context.WithoutCancel(ctx)) }()
	sys, err := bmc.GetSystem(cctx, j.SystemID)
	if err != nil {
		return err
	}
	return bmc.CleanupMediaAndBoot(cctx, sys.ID)
}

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
			bmcURL = "https://" + bmcURL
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
		_ = bmc.Close(context.WithoutCancel(cctx))
		cancel()
		if serr == nil {
			k.clearCleanupPending(ctx, dev.ID)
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

func (k *Kernel) loadJobs() error {
	if k.jobStore == nil {
		return nil
	}
	jobs, err := k.jobStore.ListHotJobs(k.hotTerminalJobs)
	if err != nil {
		return err
	}
	for _, j := range jobs {
		if j.ID == "" {
			continue
		}
		cp := j
		k.jobs[cp.ID] = &cp
		k.touchHotLocked(cp.ID)
		if isLeaseHoldingState(cp.State) && cp.DeviceID != "" {
			k.deviceLeases[cp.DeviceID] = cp.ID
			k.events.PinJob(cp.ID)
		}
	}
	return nil
}

func isLeaseHoldingState(st string) bool {
	return st == JobStateActive || st == JobStateAwaitingApproval
}

func (k *Kernel) deviceLabels(ctx context.Context, deviceID string) map[string]string {
	if k.dir == nil || strings.TrimSpace(deviceID) == "" {
		return nil
	}
	if dev, ok, err := k.lookupDevice(ctx, deviceID); err == nil && ok {
		return dev.Labels
	}
	return nil
}

func (k *Kernel) AuthorizeDevice(ctx context.Context, deviceID string) error {
	p, ok := auth.PrincipalFromContext(ctx)
	if !ok {
		return nil
	}
	if p.MatchesDevice(k.deviceLabels(ctx, deviceID)) {
		return nil
	}
	return fmt.Errorf("%w: device %q is outside principal scope", ErrPolicyBlocked, deviceID)
}

func (k *Kernel) AuthorizeJob(ctx context.Context, jobID string) error {
	p, ok := auth.PrincipalFromContext(ctx)
	if !ok {
		return nil
	}
	j, lookupErr := k.lookupJob(jobID)
	if lookupErr != nil {
		return lookupErr
	}
	devID := j.DeviceID
	if p.MatchesDevice(k.deviceLabels(ctx, devID)) {
		return nil
	}
	return fmt.Errorf("%w: job %q device %q is outside principal scope", ErrPolicyBlocked, jobID, devID)
}

func (k *Kernel) StartJob(ctx context.Context, in StartJobInput) (StartJobResult, error) {
	devID := strings.TrimSpace(in.DeviceID)
	intent := strings.TrimSpace(in.Intent)
	if devID == "" {
		return StartJobResult{}, fmt.Errorf("%w: device_id is required", ErrValidation)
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
	var devLabels map[string]string

	if k.dir != nil {
		if dev, ok, err := k.lookupDevice(ctx, devID); err == nil && ok {
			devID = dev.ID
			devLabels = dev.Labels
			if (dev.LifecycleState == models.StateActive || dev.LifecycleState == models.StateProvisioned) &&
				!dev.MaintenanceMode && !in.MaintenanceOverride &&
				(in.AllowDisruptive || in.AllowDestructive) {
				return StartJobResult{}, fmt.Errorf("%w: device %q is %s without maintenance_mode; enable maintenance_mode or pass maintenance_override before disruptive/destructive jobs", ErrPolicyBlocked, devID, dev.LifecycleState)
			}
			if bmcURL == "" && dev.BMCIP != "" {
				if strings.HasPrefix(dev.BMCIP, "http://") || strings.HasPrefix(dev.BMCIP, "https://") {
					bmcURL = dev.BMCIP
				} else {
					bmcURL = "https://" + dev.BMCIP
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

	createdBy := ""
	if p, ok := auth.PrincipalFromContext(ctx); ok {
		if !p.HasPermission(auth.PermJobStart) {
			return StartJobResult{}, fmt.Errorf("%w: principal %q lacks %s permission", ErrPolicyBlocked, p.ID, auth.PermJobStart)
		}
		var reqCaps []string
		if in.AllowDisruptive {
			reqCaps = append(reqCaps, auth.CapDisruptive)
		}
		if in.AllowDestructive {
			reqCaps = append(reqCaps, auth.CapDestructive)
		}
		if in.AllowCredentialMutation {
			reqCaps = append(reqCaps, auth.CapBMCAuthMutation)
		}
		if in.AllowSanitize {
			reqCaps = append(reqCaps, auth.CapSanitize)
		}
		if allowed, reason := p.AllowsCapabilities(devLabels, reqCaps); !allowed {
			return StartJobResult{}, fmt.Errorf("%w: %s", ErrPolicyBlocked, reason)
		}
		createdBy = p.ID
	}

	jobID := "agjob_" + randToken(8)
	if strings.TrimSpace(in.BMCUsername) != "" || strings.TrimSpace(in.BMCPassword) != "" {
		credRef = "agcred-" + jobID
		if err := k.secrets.Put(ctx, credRef, secrets.Credential{
			Username: in.BMCUsername,
			Password: in.BMCPassword,
		}); err != nil {
			return StartJobResult{}, fmt.Errorf("store job credentials: %w", err)
		}
	} else if credRef == "" && k.defBMCUser != "" {
		credRef = "agcred-" + jobID
		if err := k.secrets.Put(ctx, credRef, secrets.Credential{
			Username: k.defBMCUser,
			Password: k.defBMCPass,
		}); err != nil {
			return StartJobResult{}, fmt.Errorf("store default job credentials: %w", err)
		}
	}

	idemKey := strings.TrimSpace(in.IdempotencyKey)
	if idemKey != "" {
		if snap, ok := k.findIdempotentJob(devID, idemKey); ok {
			matched := k.guidance.Match(snap.FingerprintTags, snap.Intent, 10)
			return StartJobResult{
				Job:                  snap,
				MatchedGuidance:      matched,
				MatchedVendorProfile: snap.MatchedVendorProfile,
				LatestSeq:            k.events.LatestSeq(),
				Reused:               true,
			}, nil
		}
	}
	k.mu.Lock()
	if idemKey != "" {
		for _, existing := range k.jobs {
			if existing.IdempotencyKey != idemKey || existing.DeviceID != devID {
				continue
			}
			k.foldMountStatsLocked(existing)
			snap := cloneJob(existing)
			k.mu.Unlock()
			matched := k.guidance.Match(snap.FingerprintTags, snap.Intent, 10)
			return StartJobResult{
				Job:                  snap,
				MatchedGuidance:      matched,
				MatchedVendorProfile: snap.MatchedVendorProfile,
				LatestSeq:            k.events.LatestSeq(),
				Reused:               true,
			}, nil
		}
	}
	if k.draining {
		k.mu.Unlock()
		return StartJobResult{}, fmt.Errorf("%w: shoal serve is draining; retry after restart", ErrDraining)
	}
	if k.maxConcurrentJobs > 0 && len(k.deviceLeases) >= k.maxConcurrentJobs {
		k.mu.Unlock()
		return StartJobResult{}, fmt.Errorf("%w: concurrent job limit %d reached", ErrAdmissionLimited, k.maxConcurrentJobs)
	}
	if activeID, busy := k.deviceLeases[devID]; busy {
		k.mu.Unlock()
		return StartJobResult{}, fmt.Errorf("%w: device %q is already leased by active job %q", ErrLeaseConflict, devID, activeID)
	}
	now := time.Now().UTC()
	traceID := strings.TrimSpace(in.TraceID)
	if tid, _, ok := observability.ParseTraceparent("00-" + traceID + "-0000000000000001-01"); ok {
		traceID = tid
	} else {
		traceID = observability.NewTraceID()
	}
	rootSpanID := observability.NewSpanID()
	parentSpanID := strings.TrimSpace(in.ParentSpanID)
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
		AllowSanitize:           in.AllowSanitize,
		RequireAttestation:      in.RequireAttestation,
		MaintenanceOverride:     in.MaintenanceOverride,
		CreatedBy:               createdBy,
		IdempotencyKey:          idemKey,
		TraceID:                 traceID,
		RootSpanID:              rootSpanID,
		ParentSpanID:            parentSpanID,
		Plan:                    PlanLedger{Revision: 0, Tasks: []PlanTask{}},
		CreatedAt:               now,
		UpdatedAt:               now,
	}
	k.jobs[jobID] = j
	k.touchHotLocked(jobID)
	k.deviceLeases[devID] = jobID
	k.events.PinJob(jobID)
	k.mu.Unlock()

	sp := k.tracer.StartSpan(traceID, rootSpanID, jobID, devID, "job.start", "SERVER", map[string]string{
		"shoal.intent": intent,
	})
	defer func() { sp.End(nil) }()

	fpTags, detectedSysID, matchedVendor, sysUUID, sysMACs := k.probeFingerprint(ctx, bmcURL, credRef, sysID)
	if sysUUID == "" && devLabels != nil {
		sysUUID = normalizeUUID(devLabels["uuid"])
	}
	if len(sysMACs) == 0 && devLabels != nil {
		if m := normalizeMAC(devLabels["mac"]); m != "" {
			sysMACs = []string{m}
		}
	}

	evData := map[string]any{
		"transport":          string(transport),
		"allow_disruptive":   in.AllowDisruptive,
		"allow_destructive":  in.AllowDestructive,
		"fingerprint_tags":   fpTags,
		"detected_system_id": detectedSysID,
	}
	if matchedVendor != nil {
		evData["matched_vendor_profile"] = matchedVendor
	}
	ev, _ := k.events.Append(ctx, eventlog.Event{
		DeviceID: devID,
		JobID:    jobID,
		Source:   "lease",
		Type:     "lease.acquired",
		Summary:  fmt.Sprintf("acquired exclusive lease on %s (%s)", devID, intent),
		Data:     evData,
	})

	k.mu.Lock()
	j.FingerprintTags = fpTags
	j.MatchedVendorProfile = matchedVendor
	j.SystemUUID = sysUUID
	j.SystemMACs = sysMACs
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
		Job:                  snap,
		MatchedGuidance:      matched,
		MatchedVendorProfile: snap.MatchedVendorProfile,
		LatestSeq:            k.events.LatestSeq(),
	}, nil
}

func (k *Kernel) GetJob(jobID string) (AgentJob, error) {
	j, err := k.lookupJob(jobID)
	if err != nil {
		return AgentJob{}, err
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	if live, ok := k.jobs[j.ID]; ok {
		live.LatestSeq = k.events.LatestSeq()
		k.foldMountStatsLocked(live)
		snap := cloneJob(live)
		snap.ActiveTransports = k.activeGuestTransportsLocked(live.ID)
		return snap, nil
	}
	j.LatestSeq = k.events.LatestSeq()
	return j, nil
}

func (k *Kernel) ListJobs(deviceID string) []AgentJob {
	page, err := k.ListJobsPage(JobListQuery{DeviceID: deviceID, Limit: sqlite.MaxPageLimit})
	if err != nil {
		return nil
	}
	out := page.Jobs
	for page.NextCursor != "" {
		page, err = k.ListJobsPage(JobListQuery{DeviceID: deviceID, Limit: sqlite.MaxPageLimit, Cursor: page.NextCursor})
		if err != nil {
			break
		}
		out = append(out, page.Jobs...)
	}
	return out
}

func (k *Kernel) ListJobsPage(q JobListQuery) (JobPage, error) {
	if k.jobStore != nil {
		page, err := k.jobStore.ListJobsPage(q)
		if err != nil {
			return JobPage{}, err
		}
		k.mu.Lock()
		defer k.mu.Unlock()
		for i := range page.Jobs {
			if live, ok := k.jobs[page.Jobs[i].ID]; ok {
				k.foldMountStatsLocked(live)
				page.Jobs[i] = cloneJob(live)
				page.Jobs[i].ActiveTransports = k.activeGuestTransportsLocked(live.ID)
			}
		}
		return page, nil
	}
	k.mu.Lock()
	all := make([]AgentJob, 0, len(k.jobs))
	for _, j := range k.jobs {
		k.foldMountStatsLocked(j)
		snap := cloneJob(j)
		snap.ActiveTransports = k.activeGuestTransportsLocked(j.ID)
		all = append(all, snap)
	}
	k.mu.Unlock()
	return pageJobs(all, q)
}

func (k *Kernel) ListLeaseHoldingJobs() []AgentJob {
	k.mu.Lock()
	defer k.mu.Unlock()
	out := make([]AgentJob, 0)
	for _, j := range k.jobs {
		if !isLeaseHoldingState(j.State) {
			continue
		}
		k.foldMountStatsLocked(j)
		snap := cloneJob(j)
		snap.ActiveTransports = k.activeGuestTransportsLocked(j.ID)
		out = append(out, snap)
	}
	return out
}

func (k *Kernel) foldMountStatsLocked(j *AgentJob) {
	if j == nil {
		return
	}
	for i := range j.Mounts {
		tr := k.mountTrackers[j.Mounts[i].MountID]
		if tr == nil {
			continue
		}
		j.Mounts[i].FirstByteRead = tr.firstSeen.Load()
		j.Mounts[i].BytesServed = tr.served.Load()
		j.Mounts[i].LastMilestonePct = int(tr.lastBucket.Load())
	}
}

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

	if err := k.AuthorizeJob(ctx, jobID); err != nil {
		return AgentJob{}, err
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

func (k *Kernel) CheckpointTask(ctx context.Context, jobID, taskID, status, evidence string) (AgentJob, error) {
	status = strings.ToLower(strings.TrimSpace(status))
	if !validTaskStatus(status) {
		return AgentJob{}, fmt.Errorf("%w: invalid task status %q", ErrValidation, status)
	}

	if err := k.AuthorizeJob(ctx, jobID); err != nil {
		return AgentJob{}, err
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

func (k *Kernel) PauseForApproval(ctx context.Context, jobID, prompt, detectedState string) (AgentJob, error) {
	if strings.TrimSpace(prompt) == "" {
		return AgentJob{}, fmt.Errorf("%w: approval prompt is required", ErrValidation)
	}
	if err := k.AuthorizeJob(ctx, jobID); err != nil {
		return AgentJob{}, err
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

func (k *Kernel) RedfishMap(ctx context.Context, jobID string) (_ redfish.ResourceMap, retErr error) {
	started := time.Now()
	j, err := k.getActiveOrPausedJob(ctx, jobID)
	if err != nil {
		return redfish.ResourceMap{}, err
	}
	vendor := jobVendorID(j)
	sp := k.startSpan(jobID, "redfish.map", "CLIENT", map[string]string{"shoal.vendor": vendor})
	defer func() {
		outcome := "ok"
		if retErr != nil {
			outcome = "error"
		}
		observability.ObserveRedfishRequest("map", vendor, outcome, time.Since(started))
		sp.End(retErr)
	}()
	bmc, err := k.openJobBMC(ctx, j)
	if err != nil {
		return redfish.ResourceMap{}, fmt.Errorf("%w: %w", ErrHardware, err)
	}
	defer func() { _ = bmc.Close(context.WithoutCancel(ctx)) }()

	rc, ok := bmc.(redfish.RawClient)
	if !ok {
		return redfish.ResourceMap{}, fmt.Errorf("%w: BMC client does not implement RawClient", ErrHardware)
	}
	rm, err := rc.DiscoverMap(ctx)
	if err != nil {
		return redfish.ResourceMap{}, fmt.Errorf("%w: %w", ErrHardware, err)
	}
	return rm, nil
}

func (k *Kernel) RedfishRequest(ctx context.Context, jobID string, req redfish.RawHTTPRequest) (_ redfish.RawHTTPResponse, _ uint64, retErr error) {
	started := time.Now()
	method := strings.ToUpper(strings.TrimSpace(req.Method))
	if method == "" {
		method = http.MethodGet
	}
	req.Method = method
	subPath := strings.TrimSpace(req.Path)

	if err := k.AuthorizeJob(ctx, jobID); err != nil {
		return redfish.RawHTTPResponse{}, 0, err
	}
	sp := k.startSpan(jobID, "redfish.request", "CLIENT", map[string]string{"http.method": method, "redfish.path": subPath})
	vendor := "unknown"
	defer func() {
		outcome := "ok"
		if retErr != nil {
			outcome = "error"
		}
		observability.ObserveRedfishRequest("request", vendor, outcome, time.Since(started))
		sp.End(retErr)
	}()
	k.mu.Lock()
	j, err := k.requireActiveJobLocked(jobID)
	if err != nil {
		k.mu.Unlock()
		return redfish.RawHTTPResponse{}, 0, err
	}
	vendor = jobVendorID(*j)
	if err := evaluateRedfishPolicy(j, method, subPath, req.Body); err != nil {
		k.mu.Unlock()
		_, _ = k.events.Append(ctx, eventlog.Event{
			DeviceID: j.DeviceID,
			JobID:    jobID,
			Source:   "lease",
			Type:     "policy.blocked",
			Severity: eventlog.SeverityWarn,
			Summary:  err.Error(),
			Data:     map[string]any{"method": method, "path": subPath},
		})
		return redfish.RawHTTPResponse{}, k.events.LatestSeq(), err
	}
	jobCopy := cloneJob(j)
	k.mu.Unlock()

	bmc, err := k.openJobBMC(ctx, jobCopy)
	if err != nil {
		return redfish.RawHTTPResponse{}, k.events.LatestSeq(), fmt.Errorf("%w: %w", ErrHardware, err)
	}
	defer func() { _ = bmc.Close(context.WithoutCancel(ctx)) }()

	rc, ok := bmc.(redfish.RawClient)
	if !ok {
		return redfish.RawHTTPResponse{}, k.events.LatestSeq(), fmt.Errorf("%w: BMC client does not implement RawClient", ErrHardware)
	}
	resp, err := rc.RawRequest(ctx, req)
	if err != nil {
		return redfish.RawHTTPResponse{}, k.events.LatestSeq(), fmt.Errorf("%w: %w", ErrHardware, err)
	}
	if resp.StatusCode == http.StatusUnauthorized && jobCopy.CredentialRef != "" && k.secrets != nil {
		if inv, ok := k.secrets.(secrets.Invalidator); ok {
			inv.Invalidate(jobCopy.CredentialRef)
			_ = bmc.Close(context.WithoutCancel(ctx))
			retryBMC, reopenErr := k.openJobBMC(ctx, jobCopy)
			if reopenErr != nil {
				return redfish.RawHTTPResponse{}, k.events.LatestSeq(), fmt.Errorf("%w: %w", ErrHardware, reopenErr)
			}
			bmc = retryBMC
			retryRC, ok := bmc.(redfish.RawClient)
			if !ok {
				return redfish.RawHTTPResponse{}, k.events.LatestSeq(), fmt.Errorf("%w: BMC client does not implement RawClient", ErrHardware)
			}
			resp, err = retryRC.RawRequest(ctx, req)
			if err != nil {
				return redfish.RawHTTPResponse{}, k.events.LatestSeq(), fmt.Errorf("%w: %w", ErrHardware, err)
			}
		}
	}

	if method != http.MethodGet && method != http.MethodHead {
		ev, _ := k.events.Append(ctx, eventlog.Event{
			DeviceID: jobCopy.DeviceID,
			JobID:    jobID,
			Source:   "redfish",
			Type:     "redfish.mutated",
			Summary:  fmt.Sprintf("%s %s -> HTTP %d", method, subPath, resp.StatusCode),
			Data: map[string]any{
				"method":      method,
				"path":        subPath,
				"status_code": resp.StatusCode,
				"task_uri":    resp.TaskURI,
			},
		})

		isFlash := isFirmwareUpdatePath(subPath) && resp.StatusCode >= 200 && resp.StatusCode < 300
		isMediaOrBoot := isMediaOrBootMutation(method, subPath, req.Body) && resp.StatusCode >= 200 && resp.StatusCode < 300

		k.mu.Lock()
		if live, ok := k.jobs[jobID]; ok {
			live.LatestSeq = ev.Seq
			if isMediaOrBoot {
				live.LastMediaBootMutSeq = ev.Seq
			}
			if isFlash {
				live.FlashLock = true
				live.FlashTaskURI = resp.TaskURI
			}
			live.UpdatedAt = time.Now().UTC()
			_ = k.persistJobLocked(live)
		}
		k.mu.Unlock()

		if isFlash {
			_, _ = k.events.Append(ctx, eventlog.Event{
				DeviceID: jobCopy.DeviceID,
				JobID:    jobID,
				Source:   "lease",
				Type:     "lease.flash_lock_changed",
				Severity: eventlog.SeverityWarn,
				Summary:  "engaged anti-bricking flash_lock during firmware update",
				Data:     map[string]any{"flash_lock": true, "task_uri": resp.TaskURI},
			})
		}
	}
	return resp, k.events.LatestSeq(), nil
}

func evaluateRedfishPolicy(j *AgentJob, method, subPath string, body []byte) error {
	if strings.HasPrefix(subPath, "http://") || strings.HasPrefix(subPath, "https://") || !strings.HasPrefix(subPath, "/redfish") {
		return fmt.Errorf("%w: path %q must be a relative /redfish/... URI on the leased BMC", ErrValidation, subPath)
	}
	if method == http.MethodGet || method == http.MethodHead {
		return nil
	}
	lp := strings.ToLower(subPath)

	if strings.Contains(lp, "/accountservice") && !j.AllowCredentialMutation {
		return fmt.Errorf("%w: AccountService mutation requires allow_credential_mutation", ErrPolicyBlocked)
	}

	if strings.Contains(lp, "computersystem.reset") || strings.HasSuffix(lp, "/actions/chassis.reset") {
		if j.FlashLock {
			return fmt.Errorf("%w: flash_lock is active (%s); power resets are blocked to prevent hardware bricking", ErrPolicyBlocked, j.FlashTaskURI)
		}
		if !j.AllowDisruptive {
			return fmt.Errorf("%w: ComputerSystem.Reset requires allow_disruptive", ErrPolicyBlocked)
		}
		return nil
	}

	if strings.Contains(lp, "/volumes") && (method == http.MethodDelete || method == http.MethodPost || strings.Contains(lp, "initialize")) {
		if !j.AllowDisruptive || !j.AllowDestructive {
			return fmt.Errorf("%w: storage volume mutation requires allow_disruptive and allow_destructive", ErrPolicyBlocked)
		}
		return nil
	}

	if isBMCOnlyUpdate(method, subPath, body) {
		return nil
	}
	if !j.AllowDisruptive {
		return fmt.Errorf("%w: mutating %s %s requires allow_disruptive", ErrPolicyBlocked, method, subPath)
	}
	return nil
}

func isBMCOnlyUpdate(method, subPath string, body []byte) bool {
	if method != http.MethodPost && method != http.MethodPatch {
		return false
	}
	lp := strings.ToLower(subPath)
	if strings.Contains(lp, "/accountservice") || strings.Contains(lp, "/systems/") || strings.Contains(lp, "/bios") || strings.Contains(lp, "/chassis/") {
		return false
	}
	if strings.HasPrefix(lp, "/redfish/v1/managers/") && !strings.Contains(lp, "virtualmedia") {
		return true
	}
	if strings.Contains(lp, "updateservice.simpleupdate") && len(body) > 0 {
		var payload struct {
			Targets []string `json:"Targets"`
		}
		if json.Unmarshal(body, &payload) == nil && len(payload.Targets) > 0 {
			for _, tgt := range payload.Targets {
				lt := strings.ToLower(strings.TrimSpace(tgt))
				if !strings.HasPrefix(lt, "/redfish/v1/managers/") {
					return false
				}
			}
			return true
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

func (k *Kernel) RedfishWaitTask(ctx context.Context, jobID, taskURI string, bmcRebootExpected bool, pollInterval time.Duration) (_ map[string]any, retErr error) {
	started := time.Now()
	taskURI = strings.TrimSpace(taskURI)
	if !strings.HasPrefix(taskURI, "/redfish/") {
		return nil, fmt.Errorf("%w: task_uri must start with /redfish/", ErrValidation)
	}
	if pollInterval <= 0 {
		pollInterval = 2 * time.Second
	}
	j, err := k.getActiveOrPausedJob(ctx, jobID)
	if err != nil {
		return nil, err
	}
	vendor := jobVendorID(j)
	sp := k.startSpan(jobID, "redfish.wait-task", "CLIENT", map[string]string{"redfish.task_uri": taskURI, "shoal.vendor": vendor})
	defer func() {
		outcome := "ok"
		if retErr != nil {
			outcome = "error"
		}
		observability.ObserveRedfishRequest("wait_task", vendor, outcome, time.Since(started))
		sp.End(retErr)
	}()

	lastState := ""
	lastPct := -1
	for {
		resp, err := k.pollTaskOnce(ctx, j, taskURI)
		if err != nil {
			if !bmcRebootExpected {
				return nil, fmt.Errorf("%w: poll task %s: %w", ErrHardware, taskURI, err)
			}
		} else if m, ok := resp.BodyJSON.(map[string]any); ok {
			state, _ := m["TaskState"].(string)
			if state == "" {
				state, _ = m["JobState"].(string)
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
			return nil, fmt.Errorf("%w: waiting for task %s: %w", ErrTimeout, taskURI, ctx.Err())
		case <-time.After(pollInterval):
		}
	}
}

func (k *Kernel) pollTaskOnce(ctx context.Context, j AgentJob, taskURI string) (redfish.RawHTTPResponse, error) {
	bmc, err := k.openJobBMC(ctx, j)
	if err != nil {
		return redfish.RawHTTPResponse{}, err
	}
	defer func() { _ = bmc.Close(context.WithoutCancel(ctx)) }()
	rc, ok := bmc.(redfish.RawClient)
	if !ok {
		return redfish.RawHTTPResponse{}, fmt.Errorf("BMC client lacks RawClient")
	}
	return rc.RawRequest(ctx, redfish.RawHTTPRequest{Method: http.MethodGet, Path: taskURI})
}

type RedfishPushFirmwareRequest struct {
	BlobID    string   `json:"blob_id"`
	PushURI   string   `json:"push_uri,omitempty"`
	Targets   []string `json:"targets,omitempty"`
	ApplyTime string   `json:"apply_time,omitempty"`
	ForceRaw  bool     `json:"force_raw,omitempty"`
}

type RedfishPushFirmwareResult struct {
	PushURI    string `json:"push_uri,omitempty"`
	Multipart  bool   `json:"multipart"`
	StatusCode int    `json:"status_code"`
	TaskURI    string `json:"task_uri,omitempty"`
	BodyJSON   any    `json:"body_json,omitempty"`
	BodyText   string `json:"body_text,omitempty"`
	FlashLock  bool   `json:"flash_lock"`
	LatestSeq  uint64 `json:"latest_seq"`
}

func isBMCOnlyTargets(targets []string) bool {
	if len(targets) == 0 {
		return false
	}
	for _, tgt := range targets {
		lt := strings.ToLower(strings.TrimSpace(tgt))
		if !strings.HasPrefix(lt, "/redfish/v1/managers/") {
			return false
		}
	}
	return true
}

func (k *Kernel) RedfishPushFirmware(ctx context.Context, jobID string, req RedfishPushFirmwareRequest) (_ RedfishPushFirmwareResult, retErr error) {
	started := time.Now()
	j, err := k.getActiveOrPausedJob(ctx, jobID)
	if err != nil {
		return RedfishPushFirmwareResult{}, err
	}
	vendor := jobVendorID(j)
	sp := k.startSpan(jobID, "redfish.push_firmware", "CLIENT", map[string]string{"shoal.vendor": vendor})
	defer func() {
		outcome := "ok"
		if retErr != nil {
			outcome = "error"
		}
		observability.ObserveRedfishRequest("push_firmware", vendor, outcome, time.Since(started))
		sp.End(retErr)
	}()

	blobID := strings.TrimSpace(req.BlobID)
	if blobID == "" {
		return RedfishPushFirmwareResult{}, fmt.Errorf("%w: blob_id is required", ErrValidation)
	}
	if !isBMCOnlyTargets(req.Targets) && !j.AllowDisruptive {
		return RedfishPushFirmwareResult{}, fmt.Errorf("%w: firmware push requires allow_disruptive unless all targets are under /redfish/v1/Managers/", ErrPolicyBlocked)
	}
	if k.blobs == nil {
		return RedfishPushFirmwareResult{}, fmt.Errorf("%w: blob store not configured", ErrValidation)
	}
	resolved, err := k.blobs.Resolve(blobID)
	if err != nil {
		return RedfishPushFirmwareResult{}, fmt.Errorf("%w: blob %q: %w", ErrNotFound, blobID, err)
	}
	var (
		dataReader io.Reader
		contentLen = resolved.Meta.SizeBytes
	)
	switch {
	case resolved.DiskPath != "":
		root, oerr := os.OpenRoot(filepath.Dir(resolved.DiskPath))
		if oerr != nil {
			return RedfishPushFirmwareResult{}, fmt.Errorf("%w: open blob dir: %w", ErrValidation, oerr)
		}
		f, oerr := root.Open(filepath.Base(resolved.DiskPath))
		if oerr != nil {
			_ = root.Close()
			return RedfishPushFirmwareResult{}, fmt.Errorf("%w: open blob file: %w", ErrValidation, oerr)
		}
		defer func() {
			_ = f.Close()
			_ = root.Close()
		}()
		dataReader = f
	case resolved.ReaderAt != nil:
		dataReader = io.NewSectionReader(resolved.ReaderAt, 0, resolved.Meta.SizeBytes)
	default:
		dataReader = bytes.NewReader(resolved.RAMData)
		contentLen = int64(len(resolved.RAMData))
	}

	bmc, err := k.openJobBMC(ctx, j)
	if err != nil {
		return RedfishPushFirmwareResult{}, fmt.Errorf("%w: %w", ErrHardware, err)
	}
	defer func() { _ = bmc.Close(context.WithoutCancel(ctx)) }()

	pc, ok := bmc.(redfish.PushFirmwareClient)
	if !ok {
		return RedfishPushFirmwareResult{}, fmt.Errorf("%w: BMC client lacks PushFirmwareClient", ErrHardware)
	}

	filename := resolved.Meta.Filename
	if strings.TrimSpace(filename) == "" {
		filename = "firmware.bin"
	}
	resp, err := pc.PushFirmware(ctx, redfish.PushFirmwareRequest{
		PushURI:       strings.TrimSpace(req.PushURI),
		ForceRaw:      req.ForceRaw,
		Filename:      filename,
		Data:          dataReader,
		ContentLength: contentLen,
		Targets:       req.Targets,
		ApplyTime:     strings.TrimSpace(req.ApplyTime),
	})
	if err != nil {
		return RedfishPushFirmwareResult{}, fmt.Errorf("%w: push firmware: %w", ErrHardware, err)
	}

	flashLocked := false
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		flashLocked = true
		k.mu.Lock()
		if cur, ok := k.jobs[jobID]; ok {
			cur.FlashLock = true
			if resp.TaskURI != "" {
				cur.FlashTaskURI = resp.TaskURI
			}
			cur.UpdatedAt = time.Now().UTC()
			_ = k.persistJobLocked(cur)
		}
		k.mu.Unlock()
	}

	ev, _ := k.events.Append(ctx, eventlog.Event{
		DeviceID: j.DeviceID,
		JobID:    jobID,
		Source:   "redfish",
		Type:     "redfish.firmware_pushed",
		Severity: eventlog.SeverityInfo,
		Summary:  fmt.Sprintf("redfish.push-firmware %s (HTTP %d)", filename, resp.StatusCode),
		Data: map[string]any{
			"blob_id":     blobID,
			"filename":    filename,
			"push_uri":    req.PushURI,
			"multipart":   !req.ForceRaw,
			"status_code": resp.StatusCode,
			"task_uri":    resp.TaskURI,
			"flash_lock":  flashLocked,
			"targets":     req.Targets,
		},
	})
	return RedfishPushFirmwareResult{
		PushURI:    strings.TrimSpace(req.PushURI),
		Multipart:  !req.ForceRaw,
		StatusCode: resp.StatusCode,
		TaskURI:    resp.TaskURI,
		BodyJSON:   resp.BodyJSON,
		BodyText:   resp.BodyText,
		FlashLock:  flashLocked,
		LatestSeq:  ev.Seq,
	}, nil
}

var validResetTypes = map[string]bool{
	"On":               true,
	"ForceOff":         true,
	"GracefulShutdown": true,
	"GracefulRestart":  true,
	"ForceRestart":     true,
	"Nmi":              true,
	"ForceOn":          true,
	"PushPowerButton":  true,
	"PowerCycle":       true,
}

func (k *Kernel) RedfishPower(ctx context.Context, jobID string, req RedfishPowerRequest) (_ RedfishPowerResult, retErr error) {
	started := time.Now()
	j, err := k.getActiveOrPausedJob(ctx, jobID)
	if err != nil {
		return RedfishPowerResult{}, err
	}
	vendor := jobVendorID(j)
	sp := k.startSpan(jobID, "redfish.power", "CLIENT", map[string]string{"shoal.vendor": vendor})
	defer func() {
		outcome := "ok"
		if retErr != nil {
			outcome = "error"
		}
		observability.ObserveRedfishRequest("power", vendor, outcome, time.Since(started))
		sp.End(retErr)
	}()
	if j.FlashLock {
		return RedfishPowerResult{}, fmt.Errorf("%w: power action blocked while flash_lock is active (%s)", ErrFlashLocked, j.FlashTaskURI)
	}
	if !j.AllowDisruptive {
		return RedfishPowerResult{}, fmt.Errorf("%w: redfish.power requires allow_disruptive", ErrPolicyBlocked)
	}
	resetType := strings.TrimSpace(req.ResetType)
	if resetType == "" {
		resetType = "ForceRestart"
	}
	if !validResetTypes[resetType] {
		return RedfishPowerResult{}, fmt.Errorf("%w: unsupported reset_type %q", ErrValidation, resetType)
	}
	bmc, err := k.openJobBMC(ctx, j)
	if err != nil {
		return RedfishPowerResult{}, fmt.Errorf("%w: %w", ErrHardware, err)
	}
	defer func() { _ = bmc.Close(context.WithoutCancel(ctx)) }()
	sysID := strings.TrimSpace(j.SystemID)
	if sysID == "" {
		if systems, serr := bmc.ListSystems(ctx); serr == nil && len(systems) > 0 {
			sysID = systems[0].ID
		}
	}
	if sysID == "" {
		return RedfishPowerResult{}, fmt.Errorf("%w: unable to determine target system_id", ErrHardware)
	}
	if err := bmc.Power(ctx, sysID, resetType); err != nil {
		return RedfishPowerResult{}, fmt.Errorf("%w: power %s on %s: %w", ErrHardware, resetType, sysID, err)
	}
	powerState := ""
	if sysInfo, serr := bmc.GetSystem(ctx, sysID); serr == nil {
		powerState = sysInfo.PowerState
	}
	ev, _ := k.events.Append(ctx, eventlog.Event{
		DeviceID: j.DeviceID,
		JobID:    jobID,
		Source:   "redfish",
		Type:     "redfish.power",
		Severity: eventlog.SeverityInfo,
		Summary:  fmt.Sprintf("executed %s on system %s", resetType, sysID),
		Data: map[string]any{
			"system_id":   sysID,
			"reset_type":  resetType,
			"power_state": powerState,
		},
	})
	return RedfishPowerResult{
		SystemID:   sysID,
		ResetType:  resetType,
		PowerState: powerState,
		LatestSeq:  ev.Seq,
	}, nil
}

func (k *Kernel) RedfishBootOverride(ctx context.Context, jobID string, req RedfishBootOverrideRequest) (_ RedfishBootOverrideResult, retErr error) {
	started := time.Now()
	j, err := k.getActiveOrPausedJob(ctx, jobID)
	if err != nil {
		return RedfishBootOverrideResult{}, err
	}
	vendor := jobVendorID(j)
	sp := k.startSpan(jobID, "redfish.boot-override", "CLIENT", map[string]string{"shoal.vendor": vendor})
	defer func() {
		outcome := "ok"
		if retErr != nil {
			outcome = "error"
		}
		observability.ObserveRedfishRequest("boot_override", vendor, outcome, time.Since(started))
		sp.End(retErr)
	}()
	if j.FlashLock {
		return RedfishBootOverrideResult{}, fmt.Errorf("%w: boot override blocked while flash_lock is active (%s)", ErrFlashLocked, j.FlashTaskURI)
	}
	if !j.AllowDisruptive {
		return RedfishBootOverrideResult{}, fmt.Errorf("%w: redfish.boot-override requires allow_disruptive", ErrPolicyBlocked)
	}
	var rfTarget string
	switch strings.ToLower(strings.TrimSpace(req.Target)) {
	case "cd", "dvd":
		rfTarget = "Cd"
	case "pxe":
		rfTarget = "Pxe"
	case "hdd", "disk":
		rfTarget = "Hdd"
	case "bios-setup", "biossetup", "bios":
		rfTarget = "BiosSetup"
	case "none", "clear", "":
		rfTarget = "None"
	default:
		return RedfishBootOverrideResult{}, fmt.Errorf("%w: unsupported boot target %q (want cd, pxe, hdd, bios-setup, or none)", ErrValidation, req.Target)
	}
	enabled := strings.TrimSpace(req.Enabled)
	if rfTarget == "None" {
		if enabled == "" {
			enabled = "Disabled"
		}
	} else if enabled == "" {
		enabled = "Once"
	}
	switch enabled {
	case "Once", "Continuous", "Disabled":
	default:
		return RedfishBootOverrideResult{}, fmt.Errorf("%w: unsupported boot override enabled value %q (want Once, Continuous, or Disabled)", ErrValidation, enabled)
	}
	if enabled == "Disabled" {
		rfTarget = "None"
	}

	bmc, err := k.openJobBMC(ctx, j)
	if err != nil {
		return RedfishBootOverrideResult{}, fmt.Errorf("%w: %w", ErrHardware, err)
	}
	defer func() { _ = bmc.Close(context.WithoutCancel(ctx)) }()
	sysID := strings.TrimSpace(j.SystemID)
	if sysID == "" {
		if systems, serr := bmc.ListSystems(ctx); serr == nil && len(systems) > 0 {
			sysID = systems[0].ID
		}
	}
	if sysID == "" {
		return RedfishBootOverrideResult{}, fmt.Errorf("%w: unable to determine target system_id", ErrHardware)
	}

	switch {
	case rfTarget == "None":
		err = bmc.ClearBootOverride(ctx, sysID)
	case rfTarget == "Cd" && enabled == "Once":
		err = bmc.SetBootOverrideOnceCD(ctx, sysID)
	case rfTarget == "Pxe" && enabled == "Once":
		err = bmc.SetBootOverrideOncePXE(ctx, sysID)
	default:
		rc, ok := bmc.(redfish.RawClient)
		if !ok {
			return RedfishBootOverrideResult{}, fmt.Errorf("%w: BMC client lacks RawClient for boot override %s/%s", ErrHardware, enabled, rfTarget)
		}
		body, _ := json.Marshal(map[string]any{
			"Boot": map[string]any{
				"BootSourceOverrideEnabled": enabled,
				"BootSourceOverrideTarget":  rfTarget,
			},
		})
		resp, rerr := rc.RawRequest(ctx, redfish.RawHTTPRequest{
			Method: http.MethodPatch,
			Path:   "/redfish/v1/Systems/" + sysID,
			Body:   body,
		})
		if rerr != nil {
			err = rerr
		} else if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			err = fmt.Errorf("patch boot override returned HTTP %d", resp.StatusCode)
		}
	}
	if err != nil {
		return RedfishBootOverrideResult{}, fmt.Errorf("%w: boot override %s/%s on %s: %w", ErrHardware, enabled, rfTarget, sysID, err)
	}
	ev, _ := k.events.Append(ctx, eventlog.Event{
		DeviceID: j.DeviceID,
		JobID:    jobID,
		Source:   "redfish",
		Type:     "redfish.boot_override",
		Severity: eventlog.SeverityInfo,
		Summary:  fmt.Sprintf("set boot override to %s (%s) on system %s", rfTarget, enabled, sysID),
		Data: map[string]any{
			"system_id": sysID,
			"target":    rfTarget,
			"enabled":   enabled,
		},
	})
	if rfTarget != "None" {
		k.mu.Lock()
		if live, ok := k.jobs[jobID]; ok {
			live.LastMediaBootMutSeq = ev.Seq
			live.LatestSeq = ev.Seq
			live.UpdatedAt = time.Now().UTC()
			_ = k.persistJobLocked(live)
		}
		k.mu.Unlock()
	}
	return RedfishBootOverrideResult{
		SystemID:  sysID,
		Target:    rfTarget,
		Enabled:   enabled,
		LatestSeq: ev.Seq,
	}, nil
}

var rotatedRefSuffixRe = regexp.MustCompile(`\.r\d{14}-[0-9a-f]{4}$`)

func nextCredentialRef(base string, now time.Time) string {
	stem := rotatedRefSuffixRe.ReplaceAllString(strings.TrimSpace(base), "")
	if stem == "" {
		stem = "bmc"
	}
	return fmt.Sprintf("%s.r%s-%s", stem, now.UTC().Format("20060102150405"), randToken(2))
}

func (k *Kernel) RedfishRotatePassword(ctx context.Context, jobID string, req RedfishRotatePasswordRequest) (_ RedfishRotatePasswordResult, retErr error) {
	started := time.Now()
	j, err := k.getActiveOrPausedJob(ctx, jobID)
	if err != nil {
		return RedfishRotatePasswordResult{}, err
	}
	vendor := jobVendorID(j)
	sp := k.startSpan(jobID, "redfish.rotate-password", "CLIENT", map[string]string{"shoal.vendor": vendor})
	defer func() {
		outcome := "ok"
		if retErr != nil {
			outcome = "error"
		}
		observability.ObserveRedfishRequest("rotate_password", vendor, outcome, time.Since(started))
		sp.End(retErr)
	}()
	if !j.AllowCredentialMutation {
		return RedfishRotatePasswordResult{}, fmt.Errorf("%w: password rotation requires allow_credential_mutation", ErrPolicyBlocked)
	}
	if k.secrets == nil {
		return RedfishRotatePasswordResult{}, fmt.Errorf("%w: secrets backend not configured", ErrValidation)
	}
	credRef := strings.TrimSpace(j.CredentialRef)
	if credRef == "" {
		return RedfishRotatePasswordResult{}, fmt.Errorf("%w: job has no credential_ref", ErrValidation)
	}
	if err := secrets.ValidateRef(credRef); err != nil {
		return RedfishRotatePasswordResult{}, fmt.Errorf("%w: %w", ErrValidation, err)
	}

	blobID := strings.TrimSpace(req.FromSecretBlob)
	fromCredRef := strings.TrimSpace(req.FromCredentialRef)
	srcCount := 0
	if req.Generate {
		srcCount++
	}
	if blobID != "" {
		srcCount++
	}
	if fromCredRef != "" {
		srcCount++
	}
	if srcCount != 1 {
		return RedfishRotatePasswordResult{}, fmt.Errorf("%w: specify exactly one of generate, from_secret_blob, or from_credential_ref", ErrValidation)
	}

	var newPass string
	var fromCredUser string
	switch {
	case req.Generate:
		newPass, err = generateBMCPassword(req.Length)
		if err != nil {
			return RedfishRotatePasswordResult{}, err
		}
	case fromCredRef != "":
		if err := secrets.ValidateRef(fromCredRef); err != nil {
			return RedfishRotatePasswordResult{}, fmt.Errorf("%w: from_credential_ref: %w", ErrValidation, err)
		}
		prev, gerr := k.secrets.Get(ctx, fromCredRef)
		if gerr != nil {
			if errors.Is(gerr, secrets.ErrNotFound) {
				return RedfishRotatePasswordResult{}, fmt.Errorf("%w: from_credential_ref %q: %w", ErrNotFound, fromCredRef, gerr)
			}
			return RedfishRotatePasswordResult{}, fmt.Errorf("read from_credential_ref %q: %w", fromCredRef, gerr)
		}
		if prev.Password == "" {
			return RedfishRotatePasswordResult{}, fmt.Errorf("%w: from_credential_ref %q has empty password", ErrValidation, fromCredRef)
		}
		newPass = prev.Password
		fromCredUser = strings.TrimSpace(prev.Username)
	default:
		res, rerr := k.blobs.Resolve(blobID)
		if rerr != nil {
			return RedfishRotatePasswordResult{}, fmt.Errorf("%w: secret blob %q: %w", ErrNotFound, blobID, rerr)
		}
		var data []byte
		if len(res.RAMData) > 0 {
			data = res.RAMData
		} else if res.DiskPath != "" {
			root, oerr := os.OpenRoot(filepath.Dir(res.DiskPath))
			if oerr != nil {
				return RedfishRotatePasswordResult{}, fmt.Errorf("%w: open secret blob dir: %w", ErrValidation, oerr)
			}
			data, rerr = root.ReadFile(filepath.Base(res.DiskPath))
			_ = root.Close()
			if rerr != nil {
				return RedfishRotatePasswordResult{}, fmt.Errorf("%w: read secret blob: %w", ErrValidation, rerr)
			}
		}
		newPass = strings.TrimRight(string(data), "\r\n")
		if newPass == "" {
			return RedfishRotatePasswordResult{}, fmt.Errorf("%w: secret blob %q is empty", ErrValidation, blobID)
		}
	}

	targetUser := strings.TrimSpace(req.Username)
	if targetUser == "" && fromCredUser != "" {
		targetUser = fromCredUser
	}
	var existingCredUser string
	if existing, gerr := k.secrets.Get(ctx, credRef); gerr == nil {
		existingCredUser = strings.TrimSpace(existing.Username)
		if targetUser == "" {
			targetUser = existingCredUser
		}
	}
	if targetUser == "" {
		targetUser = strings.TrimSpace(k.defBMCUser)
	}
	if targetUser == "" {
		return RedfishRotatePasswordResult{}, fmt.Errorf("%w: unable to determine BMC username to rotate", ErrValidation)
	}

	bmc, err := k.openJobBMC(ctx, j)
	if err != nil {
		return RedfishRotatePasswordResult{}, fmt.Errorf("%w: %w", ErrHardware, err)
	}
	defer func() { _ = bmc.Close(context.WithoutCancel(ctx)) }()

	rc, ok := bmc.(redfish.RawClient)
	if !ok {
		return RedfishRotatePasswordResult{}, fmt.Errorf("%w: BMC client lacks RawClient", ErrHardware)
	}

	accountURI, etag, err := resolveAccountURI(ctx, rc, req.AccountURI, targetUser)
	if err != nil {
		return RedfishRotatePasswordResult{}, err
	}

	now := time.Now().UTC()
	var finalRef string
	switch {
	case strings.TrimSpace(req.NewCredentialRef) != "":
		finalRef = strings.TrimSpace(req.NewCredentialRef)
		if err := secrets.ValidateRef(finalRef); err != nil {
			return RedfishRotatePasswordResult{}, fmt.Errorf("%w: new_credential_ref: %w", ErrValidation, err)
		}
	case fromCredRef != "":
		finalRef = fromCredRef
	default:
		finalRef = nextCredentialRef(credRef, now)
	}
	skipPersistFinal := fromCredRef != "" && finalRef == fromCredRef

	suffix := strings.TrimSpace(req.RunID)
	if suffix == "" {
		suffix = jobID
	}
	pendingRef := finalRef + ".pending." + suffix
	if err := secrets.ValidateRef(pendingRef); err != nil {
		return RedfishRotatePasswordResult{}, fmt.Errorf("%w: pending credential ref: %w", ErrValidation, err)
	}

	if !skipPersistFinal {
		if err := k.secrets.Put(ctx, pendingRef, secrets.Credential{Username: targetUser, Password: newPass}); err != nil {
			return RedfishRotatePasswordResult{}, fmt.Errorf("stage rotated credential: %w", err)
		}
	}

	payload, err := json.Marshal(map[string]string{"Password": newPass})
	if err != nil {
		if !skipPersistFinal {
			_ = k.secrets.Delete(context.WithoutCancel(ctx), pendingRef)
		}
		return RedfishRotatePasswordResult{}, fmt.Errorf("marshal password payload: %w", err)
	}
	patchReq := redfish.RawHTTPRequest{
		Method: http.MethodPatch,
		Path:   accountURI,
		Body:   payload,
	}
	if etag != "" {
		patchReq.Headers = map[string]string{"If-Match": etag}
	}
	resp, err := rc.RawRequest(ctx, patchReq)
	if err != nil {
		if !skipPersistFinal {
			_ = k.secrets.Delete(context.WithoutCancel(ctx), pendingRef)
		}
		return RedfishRotatePasswordResult{}, fmt.Errorf("%w: patch account %s: %w", ErrHardware, accountURI, err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		if !skipPersistFinal {
			_ = k.secrets.Delete(context.WithoutCancel(ctx), pendingRef)
		}
		return RedfishRotatePasswordResult{}, fmt.Errorf("%w: patch account %s returned HTTP %d", ErrHardware, accountURI, resp.StatusCode)
	}

	verifyLogin := true
	if req.VerifyLogin != nil {
		verifyLogin = *req.VerifyLogin
	}
	verifiedLogin := false
	if verifyLogin && k.newBMC != nil && strings.TrimSpace(j.BMCEndpoint) != "" {
		vBMC, verr := k.openBMCOnce(ctx, j.BMCEndpoint, targetUser, newPass)
		if verr != nil {
			return RedfishRotatePasswordResult{}, fmt.Errorf("%w: verify login with rotated password failed (recovery ref %s preserved): %w", ErrHardware, pendingRef, verr)
		}
		_ = vBMC.Close(context.WithoutCancel(ctx))
		verifiedLogin = true
	}

	if !skipPersistFinal {
		if err := k.secrets.Put(ctx, finalRef, secrets.Credential{Username: targetUser, Password: newPass}); err != nil {
			return RedfishRotatePasswordResult{}, fmt.Errorf("persist rotated credential (recovery ref %s preserved): %w", pendingRef, err)
		}
	}
	if inv, ok := k.secrets.(secrets.Invalidator); ok {
		inv.Invalidate(credRef)
		if finalRef != credRef {
			inv.Invalidate(finalRef)
		}
	}
	if k.dir != nil {
		if dev, found, derr := k.lookupDevice(ctx, j.DeviceID); derr == nil && found {
			changed := false
			if finalRef != credRef {
				dev.PreviousCredentials = models.PushCredentialHistory(dev.PreviousCredentials, models.CredentialHistoryEntry{
					CredentialRef: credRef,
					Username:      existingCredUser,
					RotatedAt:     now,
				})
				dev.CredentialRef = finalRef
				changed = true
			}
			if _, hasComp := dev.Labels["credential_compromised"]; hasComp {
				delete(dev.Labels, "credential_compromised")
				changed = true
			}
			if changed {
				if _, uerr := k.dir.UpsertDevice(ctx, dev); uerr != nil {
					observability.IncPersistenceError("device_cred_ref_update")
					slog.Warn("update device credential_ref after rotation failed", "device_id", j.DeviceID, "err", uerr)
				}
			}
		}
	}
	if finalRef != credRef {
		k.mu.Lock()
		if live, ok := k.jobs[jobID]; ok {
			live.CredentialRef = finalRef
			_ = k.persistJobLocked(live)
		}
		k.mu.Unlock()
	}
	if !skipPersistFinal {
		_ = k.secrets.Delete(context.WithoutCancel(ctx), pendingRef)
	}

	prevRef := ""
	if finalRef != credRef {
		prevRef = credRef
	}
	ev, _ := k.events.Append(ctx, eventlog.Event{
		DeviceID: j.DeviceID,
		JobID:    jobID,
		Source:   "redfish",
		Type:     "redfish.password_rotated",
		Severity: eventlog.SeverityInfo,
		Summary:  fmt.Sprintf("rotated BMC password for account %s", targetUser),
		Data: map[string]any{
			"account_uri":             accountURI,
			"username":                targetUser,
			"credential_ref":          finalRef,
			"previous_credential_ref": prevRef,
			"verified_login":          verifiedLogin,
		},
	})
	return RedfishRotatePasswordResult{
		AccountURI:            accountURI,
		Username:              targetUser,
		CredentialRef:         finalRef,
		PreviousCredentialRef: prevRef,
		VerifiedLogin:         verifiedLogin,
		StatusCode:            resp.StatusCode,
		RotatedAt:             now,
		LatestSeq:             ev.Seq,
	}, nil
}

func resolveAccountURI(ctx context.Context, rc redfish.RawClient, explicitURI, targetUser string) (accountURI, etag string, err error) {
	if uri := strings.TrimSpace(explicitURI); uri != "" {
		if !strings.HasPrefix(uri, "/redfish/") || !strings.Contains(strings.ToLower(uri), "/accountservice") {
			return "", "", fmt.Errorf("%w: account_uri %q must start with /redfish/ and target /AccountService", ErrValidation, uri)
		}
		getResp, err := rc.RawRequest(ctx, redfish.RawHTTPRequest{Method: http.MethodGet, Path: uri})
		if err != nil {
			return "", "", fmt.Errorf("%w: get account %s: %w", ErrHardware, uri, err)
		}
		if getResp.StatusCode == http.StatusNotFound {
			return "", "", fmt.Errorf("%w: account %s not found", ErrNotFound, uri)
		}
		return uri, getResp.ETag, nil
	}

	listResp, err := rc.RawRequest(ctx, redfish.RawHTTPRequest{
		Method: http.MethodGet,
		Path:   "/redfish/v1/AccountService/Accounts",
	})
	if err != nil {
		return "", "", fmt.Errorf("%w: list accounts: %w", ErrHardware, err)
	}
	if listResp.StatusCode < 200 || listResp.StatusCode >= 300 {
		return "", "", fmt.Errorf("%w: list accounts returned HTTP %d", ErrHardware, listResp.StatusCode)
	}
	bodyMap, ok := listResp.BodyJSON.(map[string]any)
	if !ok {
		return "", "", fmt.Errorf("%w: invalid accounts collection response", ErrHardware)
	}
	members, _ := bodyMap["Members"].([]any)
	for _, raw := range members {
		m, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		uri, _ := m["@odata.id"].(string)
		if !strings.HasPrefix(uri, "/redfish/") {
			continue
		}
		acctResp, err := rc.RawRequest(ctx, redfish.RawHTTPRequest{Method: http.MethodGet, Path: uri})
		if err != nil || acctResp.StatusCode < 200 || acctResp.StatusCode >= 300 {
			continue
		}
		acctMap, ok := acctResp.BodyJSON.(map[string]any)
		if !ok {
			continue
		}
		un, _ := acctMap["UserName"].(string)
		if strings.EqualFold(strings.TrimSpace(un), targetUser) {
			return uri, acctResp.ETag, nil
		}
	}
	return "", "", fmt.Errorf("%w: Redfish account for user %q not found", ErrNotFound, targetUser)
}

func generateBMCPassword(length int) (string, error) {
	if length <= 0 {
		length = 24
	}
	if length < 16 || length > 64 {
		return "", fmt.Errorf("%w: password length must be between 16 and 64", ErrValidation)
	}
	const (
		upper   = "ABCDEFGHIJKLMNOPQRSTUVWXYZ"
		lower   = "abcdefghijklmnopqrstuvwxyz"
		digits  = "0123456789"
		symbols = "!@#%^-_=+"
		all     = upper + lower + digits + symbols
	)
	classes := []string{upper, lower, digits, symbols}
	buf := make([]byte, length)
	for i, cls := range classes {
		ch, err := randChar(cls)
		if err != nil {
			return "", err
		}
		buf[i] = ch
	}
	for i := len(classes); i < length; i++ {
		ch, err := randChar(all)
		if err != nil {
			return "", err
		}
		buf[i] = ch
	}
	for i := len(buf) - 1; i > 0; i-- {
		j, err := rand.Int(rand.Reader, big.NewInt(int64(i+1)))
		if err != nil {
			return "", fmt.Errorf("generate password: %w", err)
		}
		buf[i], buf[j.Int64()] = buf[j.Int64()], buf[i]
	}
	return string(buf), nil
}

func randChar(alphabet string) (byte, error) {
	n, err := rand.Int(rand.Reader, big.NewInt(int64(len(alphabet))))
	if err != nil {
		return 0, fmt.Errorf("generate password: %w", err)
	}
	return alphabet[n.Int64()], nil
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

func (k *Kernel) BlobPut(ctx context.Context, jobID, filename string, data []byte, secret bool) (blobstore.Meta, error) {
	if jobID != "" {
		j, err := k.getActiveOrPausedJob(ctx, jobID)
		if err != nil {
			return blobstore.Meta{}, err
		}
		if (secret || bytes.Contains(data, []byte("{{secret:"))) && j.RequireAttestation && !j.Attested {
			return blobstore.Meta{}, fmt.Errorf("%w: job requires attestation before storing secret blobs", ErrPolicyBlocked)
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
		return blobstore.Meta{}, fmt.Errorf("%w: %w", ErrValidation, err)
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

func (k *Kernel) BlobFetch(ctx context.Context, jobID, source, expectedSHA256, filename string) (blobstore.Meta, error) {
	return k.BlobFetchWithOptions(ctx, blobstore.FetchRequest{
		JobID:          jobID,
		Source:         source,
		ExpectedSHA256: expectedSHA256,
		Filename:       filename,
	})
}

func (k *Kernel) BlobFetchWithOptions(ctx context.Context, req blobstore.FetchRequest) (_ blobstore.Meta, retErr error) {
	sp := k.startSpan(req.JobID, "blob.fetch", "CLIENT", map[string]string{"shoal.blob_source": redact.URL(req.Source)})
	defer func() { sp.End(retErr) }()
	var devID string
	if req.JobID != "" {
		j, err := k.getActiveOrPausedJob(ctx, req.JobID)
		if err != nil {
			return blobstore.Meta{}, err
		}
		devID = j.DeviceID
	}
	m, err := k.blobs.Fetch(ctx, req)
	if err != nil {
		observability.IncBlobPull("error")
		if errors.Is(err, blobstore.ErrSwitchStorageForbidden) {
			return blobstore.Meta{}, fmt.Errorf("%w: %w", ErrPolicyBlocked, err)
		}
		return blobstore.Meta{}, fmt.Errorf("%w: %w", ErrValidation, err)
	}
	observability.IncBlobPull("ok")
	if req.JobID != "" {
		_, _ = k.events.Append(ctx, eventlog.Event{
			DeviceID: devID,
			JobID:    req.JobID,
			Source:   "blob",
			Type:     "blob.fetched",
			Summary:  fmt.Sprintf("resolved artifact %s (%d bytes)", m.Filename, m.SizeBytes),
			Data:     map[string]any{"blob_id": m.ID, "filename": m.Filename, "size_bytes": m.SizeBytes, "source": m.Source, "passthrough": m.Passthrough},
		})
	}
	return m, nil
}

func (k *Kernel) BlobPullOCI(ctx context.Context, jobID, imageRef string) (_ blobstore.Meta, retErr error) {
	sp := k.startSpan(jobID, "blob.pull_oci", "CLIENT", map[string]string{"shoal.image_ref": imageRef})
	defer func() { sp.End(retErr) }()
	if k.imagePuller == nil {
		return blobstore.Meta{}, fmt.Errorf("%w: OCI image puller not configured", ErrValidation)
	}
	tarPath, err := k.imagePuller.PullToCache(ctx, strings.TrimSpace(imageRef))
	if err != nil {
		observability.IncOCIPull("error")
		return blobstore.Meta{}, fmt.Errorf("%w: oci pull %q: %w", ErrHardware, imageRef, err)
	}
	observability.IncOCIPull("ok")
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

func (k *Kernel) BlobEvict(blobID string) error {
	if err := k.blobs.Evict(blobID); err != nil {
		if errors.Is(err, blobstore.ErrBlobPinned) {
			return fmt.Errorf("%w: %w", ErrLeaseConflict, err)
		}
		if errors.Is(err, blobstore.ErrNotEvictable) {
			return fmt.Errorf("%w: %w", ErrPolicyBlocked, err)
		}
		return fmt.Errorf("%w: %w", ErrNotFound, err)
	}
	return nil
}

func (k *Kernel) BlobInspectISO(blobID, readPath string) (*seediso.BaseISOIndex, string, error) {
	res, err := k.blobs.Resolve(blobID)
	if err != nil {
		return nil, "", fmt.Errorf("%w: %w", ErrNotFound, err)
	}
	var idx *seediso.BaseISOIndex
	switch {
	case res.ReaderAt != nil:
		idx, err = seediso.IndexReaderAt(res.ReaderAt, res.Meta.SizeBytes, "")
	case res.DiskPath == "":
		idx, err = seediso.IndexReaderAt(bytes.NewReader(res.RAMData), int64(len(res.RAMData)), "")
	default:
		idx, err = seediso.IndexISO(res.DiskPath)
	}
	if err != nil {
		return nil, "", fmt.Errorf("%w: %w", ErrValidation, err)
	}
	content := ""
	if strings.TrimSpace(readPath) != "" && (idx.Path != "" || idx.ReaderAt != nil) {
		raw, err := seediso.ReadIndexedFile(idx, readPath, 256<<10)
		if err != nil {
			return nil, "", fmt.Errorf("%w: %w", ErrNotFound, err)
		}
		content = string(raw)
	}
	return idx, content, nil
}

func (k *Kernel) BlobExpose(ctx context.Context, jobID, blobID, filename string) (string, blobstore.Exposure, error) {
	if _, err := k.getActiveOrPausedJob(ctx, jobID); err != nil {
		return "", blobstore.Exposure{}, err
	}
	exp, err := k.blobs.Expose(jobID, blobID, filename)
	if err != nil {
		return "", blobstore.Exposure{}, fmt.Errorf("%w: %w", ErrNotFound, err)
	}
	return k.buildISOURL(exp.RelPath), exp, nil
}

func (k *Kernel) ComposeISO(ctx context.Context, req ComposeISORequest) (_ ComposeISOResult, retErr error) {
	sp := k.startSpan(req.JobID, "media.compose_iso", "INTERNAL", map[string]string{"shoal.base": req.Base})
	defer func() { sp.End(retErr) }()
	if k.virtualISOs == nil {
		return ComposeISOResult{}, fmt.Errorf("%w: VirtualISO HTTP registry is not configured", ErrValidation)
	}
	if err := k.AuthorizeJob(ctx, req.JobID); err != nil {
		return ComposeISOResult{}, err
	}
	k.mu.Lock()
	j, err := k.requireActiveJobLocked(req.JobID)
	if err != nil {
		k.mu.Unlock()
		return ComposeISOResult{}, err
	}
	if k.maxConcurrentBoots > 0 && len(j.Mounts) == 0 && strings.TrimSpace(j.GuestTransport) == "" && k.activeBootCountLocked() >= k.maxConcurrentBoots {
		k.mu.Unlock()
		return ComposeISOResult{}, fmt.Errorf("%w: concurrent boot limit %d reached", ErrAdmissionLimited, k.maxConcurrentBoots)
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
		if strings.HasPrefix(k.liveImgDir, "http://") || strings.HasPrefix(k.liveImgDir, "https://") {
			meta, ferr := k.blobs.Fetch(ctx, blobstore.FetchRequest{
				JobID:       req.JobID,
				Source:      k.liveImgDir,
				Passthrough: true,
			})
			if ferr != nil {
				return ComposeISOResult{}, fmt.Errorf("%w: fetch remote shoal-live ISO: %w", ErrValidation, ferr)
			}
			res, rerr := k.blobs.Resolve(meta.ID)
			if rerr != nil || res.ReaderAt == nil {
				return ComposeISOResult{}, fmt.Errorf("%w: resolve remote shoal-live ISO: %w", ErrValidation, rerr)
			}
			idx, ierr := seediso.IndexReaderAt(res.ReaderAt, res.Meta.SizeBytes, "")
			if ierr != nil {
				return ComposeISOResult{}, fmt.Errorf("%w: index remote shoal-live ISO: %w", ErrValidation, ierr)
			}
			compOpts.BaseISO = idx
		} else {
			liveDir := k.liveImgDir
			if resolved, rerr := filepath.EvalSymlinks(liveDir); rerr == nil && resolved != "" {
				liveDir = resolved
			}
			compOpts.LiveImage = &seediso.LiveImageConfig{Dir: liveDir}
		}
	default:
		res, err := k.blobs.Resolve(base)
		if err != nil {
			return ComposeISOResult{}, fmt.Errorf("%w: resolve base blob %q: %w", ErrNotFound, base, err)
		}
		var idx *seediso.BaseISOIndex
		switch {
		case res.ReaderAt != nil:
			idx, err = seediso.IndexReaderAt(res.ReaderAt, res.Meta.SizeBytes, "")
		case res.DiskPath != "":
			idx, err = seediso.IndexISO(res.DiskPath)
		default:
			return ComposeISOResult{}, fmt.Errorf("%w: base ISO %q must be a file-backed or pass-through blob", ErrValidation, base)
		}
		if err != nil {
			return ComposeISOResult{}, fmt.Errorf("%w: index base ISO %q: %w", ErrValidation, base, err)
		}
		compOpts.BaseISO = idx
	}

	usedSecretTemplate := false
	for _, ov := range req.Overlays {
		isoPath := strings.TrimSpace(ov.ISOPath)
		if isoPath == "" {
			return ComposeISOResult{}, fmt.Errorf("%w: overlay iso_path is required", ErrValidation)
		}
		if strings.Contains(ov.InlineText, "{{secret:") {
			usedSecretTemplate = true
		}
		if strings.TrimSpace(ov.BlobID) != "" {
			res, err := k.blobs.Resolve(ov.BlobID)
			if err != nil {
				return ComposeISOResult{}, fmt.Errorf("%w: resolve overlay blob %q: %w", ErrNotFound, ov.BlobID, err)
			}
			compOpts.Overlays = append(compOpts.Overlays, seediso.OverlayFile{
				ISOPath:  isoPath,
				Data:     res.RAMData,
				DiskPath: res.DiskPath,
				ReaderAt: res.ReaderAt,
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
		return ComposeISOResult{}, fmt.Errorf("%w: %w", ErrValidation, err)
	}

	mountID := "mnt_" + randToken(8)
	relPath := "mounts/" + mountID + ".iso"
	bmcURL := k.buildISOURL(relPath)

	if k.isoDebugDir != "" {
		k.writeISODebugDump(req.JobID, mountID, base, req.Overlays, viso, usedSecretTemplate)
	}

	tracker := &mountTracker{
		jobID:      req.JobID,
		deviceID:   devID,
		mountID:    mountID,
		totalBytes: viso.Size(),
	}
	mountCtx := context.WithoutCancel(ctx)
	k.virtualISOs.RegisterObserved(relPath, viso, func(offset int64, n int) {
		k.onMountBytesRead(mountCtx, tracker, offset, n)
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
	live, ok := k.jobs[req.JobID]
	if !ok || !isLeaseHoldingState(live.State) {
		k.mu.Unlock()
		k.virtualISOs.Unregister(relPath)
		if !ok {
			return ComposeISOResult{}, fmt.Errorf("%w: job %q not found", ErrNotFound, req.JobID)
		}
		return ComposeISOResult{}, fmt.Errorf("%w: job %q is no longer active", ErrPolicyBlocked, req.JobID)
	}
	if k.mountTrackers == nil {
		k.mountTrackers = make(map[string]*mountTracker)
	}
	k.mountTrackers[mountID] = tracker
	live.Mounts = append(live.Mounts, mount)
	live.LatestSeq = ev.Seq
	live.UpdatedAt = time.Now().UTC()
	_ = k.persistJobLocked(live)
	k.mu.Unlock()

	return ComposeISOResult{
		Mount:         mount,
		LayoutSummary: viso.LayoutSummary(),
		LatestSeq:     k.events.LatestSeq(),
	}, nil
}

func (k *Kernel) onMountBytesRead(ctx context.Context, tr *mountTracker, offset int64, n int) {
	if n <= 0 {
		return
	}
	totalServed := tr.served.Add(int64(n))
	if tr.firstSeen.CompareAndSwap(false, true) {
		_, _ = k.events.Append(ctx, eventlog.Event{
			DeviceID: tr.deviceID,
			JobID:    tr.jobID,
			Source:   "media",
			Type:     "media.first_byte_read",
			Summary:  fmt.Sprintf("BMC read first bytes from VirtualISO %s (offset=%d, bytes=%d)", tr.mountID, offset, n),
			Data:     map[string]any{"mount_id": tr.mountID, "first_offset": offset, "bytes": n},
		})
	}
	if tr.totalBytes > 0 {
		pct := min(int((totalServed*100)/tr.totalBytes), 100)
		bucket := int32(((pct / 25) * 25) & 0x7fffffff)
		if bucket >= 25 {
			for {
				prev := tr.lastBucket.Load()
				if bucket <= prev {
					break
				}
				if tr.lastBucket.CompareAndSwap(prev, bucket) {
					_, _ = k.events.Append(ctx, eventlog.Event{
						DeviceID: tr.deviceID,
						JobID:    tr.jobID,
						Source:   "media",
						Type:     "media.progress",
						Summary:  fmt.Sprintf("VirtualISO %s streamed %d%% (%d bytes)", tr.mountID, bucket, totalServed),
						Data:     map[string]any{"mount_id": tr.mountID, "milestone_pct": bucket, "bytes_served": totalServed},
					})
					k.mu.Lock()
					if j, ok := k.jobs[tr.jobID]; ok {
						_ = k.persistJobLocked(j)
					}
					k.mu.Unlock()
					break
				}
			}
		}
	}
}

func (k *Kernel) MediaInsert(ctx context.Context, jobID, imageURL string, bootOnce bool) (_ uint64, retErr error) {
	sp := k.startSpan(jobID, "media.insert", "CLIENT", map[string]string{"shoal.boot_once": fmt.Sprintf("%v", bootOnce)})
	defer func() { sp.End(retErr) }()
	imageURL = strings.TrimSpace(imageURL)
	if imageURL == "" {
		return 0, fmt.Errorf("%w: url is required", ErrValidation)
	}
	if err := k.AuthorizeJob(ctx, jobID); err != nil {
		return 0, err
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
		return 0, fmt.Errorf("%w: %w", ErrHardware, err)
	}
	defer func() { _ = bmc.Close(context.WithoutCancel(ctx)) }()

	sys, err := bmc.GetSystem(ctx, jobCopy.SystemID)
	if err != nil {
		return 0, fmt.Errorf("%w: get system: %w", ErrHardware, err)
	}
	vms, err := bmc.ListVirtualMedia(ctx, sys.ID)
	if err != nil {
		return 0, fmt.Errorf("%w: list virtual media: %w", ErrHardware, err)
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
		return 0, fmt.Errorf("%w: insert media: %w", ErrHardware, err)
	}
	for _, extra := range cdURIs[1:] {
		_ = bmc.InsertVirtualMedia(ctx, extra, imageURL)
	}
	if bootOnce {
		if err := bmc.SetBootOverrideOnceCD(ctx, sys.ID); err != nil {
			return 0, fmt.Errorf("%w: set one-time CD boot override: %w", ErrHardware, err)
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

func (k *Kernel) MediaEject(ctx context.Context, jobID string) (_ uint64, retErr error) {
	sp := k.startSpan(jobID, "media.eject", "CLIENT", nil)
	defer func() { sp.End(retErr) }()
	j, err := k.getActiveOrPausedJob(ctx, jobID)
	if err != nil {
		return 0, err
	}
	bmc, err := k.openJobBMC(ctx, j)
	if err != nil {
		return 0, fmt.Errorf("%w: %w", ErrHardware, err)
	}
	defer func() { _ = bmc.Close(context.WithoutCancel(ctx)) }()

	sys, err := bmc.GetSystem(ctx, j.SystemID)
	if err != nil {
		return 0, fmt.Errorf("%w: get system: %w", ErrHardware, err)
	}
	if err := bmc.CleanupMediaAndBoot(ctx, sys.ID); err != nil {
		return 0, fmt.Errorf("%w: cleanup media and boot: %w", ErrHardware, err)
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

func (k *Kernel) VerifyBMCHygiene(ctx context.Context, jobID string) (_ VerificationAssertion, retErr error) {
	sp := k.startSpan(jobID, "verify.bmc_hygiene", "CLIENT", nil)
	defer func() { sp.End(retErr) }()
	j, err := k.getActiveOrPausedJob(ctx, jobID)
	if err != nil {
		return VerificationAssertion{}, err
	}
	bmc, err := k.openJobBMC(ctx, j)
	if err != nil {
		return VerificationAssertion{}, fmt.Errorf("%w: %w", ErrHardware, err)
	}
	defer func() { _ = bmc.Close(context.WithoutCancel(ctx)) }()

	sys, err := bmc.GetSystem(ctx, j.SystemID)
	if err != nil {
		return VerificationAssertion{}, fmt.Errorf("%w: get system: %w", ErrHardware, err)
	}
	vms, err := bmc.ListVirtualMedia(ctx, sys.ID)
	if err != nil {
		return VerificationAssertion{}, fmt.Errorf("%w: list virtual media: %w", ErrHardware, err)
	}
	var stillInserted []string
	for _, vm := range vms {
		if vm.Inserted {
			stillInserted = append(stillInserted, vm.URI)
		}
	}
	boot, err := bmc.GetBoot(ctx, sys.ID)
	if err != nil {
		return VerificationAssertion{}, fmt.Errorf("%w: get boot: %w", ErrHardware, err)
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

func (k *Kernel) VerifyRedfish(ctx context.Context, jobID, path string, expectations map[string]string) (_ VerificationAssertion, retErr error) {
	sp := k.startSpan(jobID, "verify.redfish", "CLIENT", map[string]string{"redfish.path": path})
	defer func() { sp.End(retErr) }()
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
	j, _ := k.getActiveOrPausedJob(ctx, jobID)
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

func (k *Kernel) VerifyBootEvidence(ctx context.Context, jobID, scheme, solPattern string, params map[string]any) (_ VerificationAssertion, retErr error) {
	sp := k.startSpan(jobID, "verify.boot-evidence", "CLIENT", map[string]string{"shoal.scheme": scheme})
	defer func() { sp.End(retErr) }()
	j, err := k.getActiveOrPausedJob(ctx, jobID)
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
		return VerificationAssertion{}, fmt.Errorf("%w: invalid sol_pattern regex: %w", ErrValidation, err)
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

func (k *Kernel) CompleteJob(ctx context.Context, jobID, summary string, holdRescue bool) (_ AgentJob, retErr error) {
	if err := k.AuthorizeJob(ctx, jobID); err != nil {
		return AgentJob{}, err
	}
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
	if !holdRescue && j.LastMediaBootMutSeq > 0 {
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
	jobSnap := cloneJob(j)
	_ = k.persistJobLocked(j)
	k.mu.Unlock()

	if !holdRescue {
		k.teardownJobEphemeral(jobID, mounts)
	}
	k.recordJobRootSpan(&jobSnap, now, "completed", "")
	observability.IncAgentJob("completed")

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
	return k.GetJob(jobID)
}

func (k *Kernel) finishInternalJob(ctx context.Context, jobID, state, summary string) {
	now := time.Now().UTC()
	k.mu.Lock()
	j := k.jobs[jobID]
	if j == nil || !isLeaseHoldingState(j.State) {
		k.mu.Unlock()
		return
	}
	j.State = state
	j.CompletedAt = &now
	j.UpdatedAt = now
	devID := j.DeviceID
	delete(k.deviceLeases, devID)
	_ = k.persistJobLocked(j)
	k.mu.Unlock()

	k.teardownJobEphemeral(jobID, nil)
	evType := "job.completed"
	sev := eventlog.SeverityInfo
	if state == JobStateFailed {
		evType = "job.failed"
		sev = eventlog.SeverityWarn
	}
	_, _ = k.events.Append(ctx, eventlog.Event{
		DeviceID: devID,
		JobID:    jobID,
		Source:   "rotation",
		Type:     evType,
		Severity: sev,
		Summary:  summary,
	})
	k.events.UnpinJob(jobID)
}

func (k *Kernel) MarkDeviceFailed(ctx context.Context, deviceID string) {
	k.setDeviceRestingState(ctx, deviceID, models.StateFailed)
}

func (k *Kernel) writeISODebugDump(jobID, mountID, base string, overlays []OverlaySpec, viso *seediso.VirtualISO, hasSecrets bool) {
	if hasSecrets {
		k.log.Warn("SHOAL_ISO_DEBUG_DIR enabled on job with interpolated secrets; debug dump contains rendered credentials",
			"job_id", jobID, "mount_id", mountID, "debug_dir", k.isoDebugDir)
	}
	if err := os.MkdirAll(k.isoDebugDir, 0o700); err != nil {
		k.log.Warn("iso debug dump mkdir failed", "dir", k.isoDebugDir, "err", err.Error())
		return
	}
	isoPath := filepath.Join(k.isoDebugDir, mountID+".iso")
	f, err := os.OpenFile(isoPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		k.log.Warn("iso debug dump create failed", "path", isoPath, "err", err.Error())
		return
	}
	rdr := viso.NewReader()
	_, copyErr := io.Copy(f, rdr)
	_ = rdr.Close()
	_ = f.Close()
	if copyErr != nil {
		k.log.Warn("iso debug dump write failed", "path", isoPath, "err", copyErr.Error())
	}
	paths := make([]string, 0, len(overlays))
	for _, ov := range overlays {
		paths = append(paths, ov.ISOPath)
	}
	metaRaw, _ := json.MarshalIndent(map[string]any{
		"job_id":      jobID,
		"mount_id":    mountID,
		"base":        base,
		"size_bytes":  viso.Size(),
		"overlays":    paths,
		"has_secrets": hasSecrets,
		"layout":      viso.LayoutSummary(),
	}, "", "  ")
	_ = os.WriteFile(filepath.Join(k.isoDebugDir, mountID+".map.json"), append(metaRaw, '\n'), 0o600)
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

func (k *Kernel) CancelJob(ctx context.Context, jobID, reason string) (_ AgentJob, retErr error) {
	if err := k.AuthorizeJob(ctx, jobID); err != nil {
		return AgentJob{}, err
	}
	sp := k.startSpan(jobID, "job.cancel", "SERVER", map[string]string{"shoal.reason": reason})
	defer func() { sp.End(retErr) }()
	if _, err := k.lookupJob(jobID); err != nil {
		return AgentJob{}, err
	}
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
	bgCancel := k.bgCancels[j.ID]
	delete(k.bgCancels, j.ID)
	_ = k.persistJobLocked(j)
	k.mu.Unlock()
	if bgCancel != nil {
		bgCancel()
	}

	if !flashLocked {
		if cerr := k.cleanupJobBMC(ctx, jobCopy); cerr != nil {
			k.markCleanupPending(ctx, jobCopy.DeviceID, cerr.Error())
		} else {
			k.clearCleanupPending(ctx, jobCopy.DeviceID)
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
	k.recordJobRootSpan(&jobCopy, now, "canceled", reason)
	observability.IncAgentJob("canceled")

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
		return guidance.Entry{}, fmt.Errorf("%w: %w", ErrValidation, err)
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
	k.teardownGuestHTTPSLocked(jobID)
	k.mu.Unlock()
	if sess != nil {
		sess.close()
	}
	if k.virtualISOs != nil {
		for _, m := range mounts {
			k.virtualISOs.Unregister(m.RelPath)
		}
	}
	k.mu.Lock()
	for _, m := range mounts {
		delete(k.mountTrackers, m.MountID)
	}
	k.mu.Unlock()
	k.blobs.ReleaseJob(jobID)
}

func (k *Kernel) probeFingerprint(ctx context.Context, bmcURL, credRef, wantSysID string) (tags []string, detectedSys string, matchedVendor *profiles.MatchSummary, sysUUID string, sysMACs []string) {
	pctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	bmc, err := k.openBMCWith(pctx, bmcURL, credRef)
	if err != nil {
		return nil, wantSysID, nil, "", nil
	}
	defer func() { _ = bmc.Close(context.WithoutCancel(ctx)) }()

	detectedSys = wantSysID
	if rc, ok := bmc.(redfish.RawClient); ok {
		if rm, err := rc.DiscoverMap(pctx); err == nil {
			if rm.VendorHint != "" && rm.VendorHint != "unknown" {
				tags = append(tags, "vendor:"+strings.ToLower(rm.VendorHint))
			}
			var fp profiles.Fingerprint
			oemSet := make(map[string]bool)
			for _, s := range rm.Systems {
				for _, k := range s.OEMVendors {
					oemSet[k] = true
				}
				if detectedSys == "" || s.ID == detectedSys || strings.EqualFold(s.Name, detectedSys) {
					detectedSys = s.ID
					fp.Manufacturer = s.Manufacturer
					fp.Model = s.Model
					if sysUUID == "" {
						sysUUID = normalizeUUID(s.UUID)
					}
					for _, m := range s.MACAddresses {
						if nm := normalizeMAC(m); nm != "" {
							sysMACs = append(sysMACs, nm)
						}
					}
					if s.Manufacturer != "" {
						tags = append(tags, "manufacturer:"+strings.ToLower(strings.TrimSpace(s.Manufacturer)))
					}
					if s.Model != "" {
						tags = append(tags, "model:"+strings.ToLower(strings.TrimSpace(s.Model)))
					}
				}
			}
			for _, m := range rm.Managers {
				if m.Name != "" {
					fp.ManagerNames = append(fp.ManagerNames, m.Name)
				}
				if m.Model != "" {
					fp.ManagerModels = append(fp.ManagerModels, m.Model)
				}
				if m.ID != "" {
					fp.ManagerIDs = append(fp.ManagerIDs, m.ID)
				}
				for _, k := range m.OEMVendors {
					oemSet[k] = true
				}
				if m.FirmwareVersion != "" {
					tags = append(tags, "bmc_fw:"+strings.ToLower(strings.TrimSpace(m.FirmwareVersion)))
				}
			}
			for k := range oemSet {
				fp.OEMKeys = append(fp.OEMKeys, k)
			}
			sort.Strings(fp.OEMKeys)
			res := k.vendorProfiles.Match(fp)
			ms := res.Matched
			return tags, detectedSys, &ms, sysUUID, sysMACs
		}
	}
	if sys, err := bmc.GetSystem(pctx, wantSysID); err == nil {
		detectedSys = sys.ID
		sysUUID = normalizeUUID(sys.UUID)
		if sys.Manufacturer != "" {
			tags = append(tags, "manufacturer:"+strings.ToLower(strings.TrimSpace(sys.Manufacturer)))
		}
		if sys.Model != "" {
			tags = append(tags, "model:"+strings.ToLower(strings.TrimSpace(sys.Model)))
		}
		res := k.vendorProfiles.Match(profiles.Fingerprint{
			Manufacturer: sys.Manufacturer,
			Model:        sys.Model,
		})
		ms := res.Matched
		return tags, detectedSys, &ms, sysUUID, sysMACs
	}
	return tags, detectedSys, nil, sysUUID, sysMACs
}

func (k *Kernel) openJobBMC(ctx context.Context, j AgentJob) (redfish.BMC, error) {
	return k.openBMCWith(ctx, j.BMCEndpoint, j.CredentialRef)
}

func (k *Kernel) openBMCWith(ctx context.Context, bmcURL, credRef string) (redfish.BMC, error) {
	user, pass := k.defBMCUser, k.defBMCPass
	if credRef != "" && k.secrets != nil {
		if c, err := k.secrets.Get(ctx, credRef); err == nil {
			user, pass = c.Username, c.Password
		}
	}
	bmc, err := k.openBMCOnce(ctx, bmcURL, user, pass)
	if err != nil && credRef != "" && k.secrets != nil && redfish.IsUnauthorized(err) {
		if inv, ok := k.secrets.(secrets.Invalidator); ok {
			inv.Invalidate(credRef)
			if c, gerr := k.secrets.Get(ctx, credRef); gerr == nil {
				return k.openBMCOnce(ctx, bmcURL, c.Username, c.Password)
			}
		}
	}
	return bmc, err
}

func (k *Kernel) openBMCOnce(ctx context.Context, bmcURL, user, pass string) (redfish.BMC, error) {
	bmc, err := k.newBMC(redfish.Config{
		BaseURL:               bmcURL,
		Username:              user,
		Password:              pass,
		AuthMode:              k.authMode,
		InsecureSkipVerify:    k.redfishInsecure,
		TLSPQCMode:            k.tlsPQCMode,
		CAFile:                k.caFile,
		CADir:                 k.caDir,
		SSHHostKeyFingerprint: k.sshHostKeyFP,
		SSHStrictHostKey:      k.sshStrictKey,
		SSHRequirePQKEX:       k.sshRequirePQKEX,
		VRF:                   k.bmcVRF,
		MaxConcurrent:         1,
		VendorProfiles:        k.vendorProfiles,
	})
	if err != nil {
		return nil, err
	}
	if err := bmc.Open(ctx); err != nil {
		return nil, err
	}
	return bmc, nil
}

func (k *Kernel) lookupDevice(ctx context.Context, ref string) (models.DeviceIdentity, bool, error) {
	id, err := k.dir.ResolveDeviceID(ctx, ref)
	if err != nil {
		if errors.Is(err, directory.ErrNotFound) {
			return models.DeviceIdentity{}, false, nil
		}
		return models.DeviceIdentity{}, false, err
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

func (k *Kernel) getActiveOrPausedJob(ctx context.Context, jobID string) (AgentJob, error) {
	k.mu.Lock()
	j, ok := k.jobs[strings.TrimSpace(jobID)]
	if !ok {
		k.mu.Unlock()
		return AgentJob{}, fmt.Errorf("%w: job %q not found", ErrNotFound, jobID)
	}
	if !isLeaseHoldingState(j.State) {
		state := j.State
		k.mu.Unlock()
		return AgentJob{}, fmt.Errorf("%w: job %q is already terminal (%s)", ErrPolicyBlocked, jobID, state)
	}
	k.foldMountStatsLocked(j)
	cp := cloneJob(j)
	k.mu.Unlock()
	if err := k.AuthorizeDevice(ctx, cp.DeviceID); err != nil {
		return AgentJob{}, err
	}
	return cp, nil
}

func (k *Kernel) persistJobLocked(j *AgentJob) error {
	k.foldMountStatsLocked(j)
	k.touchHotLocked(j.ID)
	if k.jobStore != nil {
		if err := k.jobStore.SaveJob(cloneJob(j)); err != nil {
			observability.IncPersistenceError("job_persist")
			slog.Warn("persist job state failed", "job_id", j.ID, "err", err)
			return err
		}
	}
	k.evictColdLocked()
	return nil
}

func (k *Kernel) buildISOURL(relPath string) string {
	relPath = strings.TrimLeft(relPath, "/")
	if k.isoBaseURL != "" {
		return k.isoBaseURL + "/" + relPath
	}
	addr := k.isoListenAddr
	if addr == "" {
		addr = k.httpAddr
	}
	if addr == "" {
		addr = "localhost:8088"
	} else if strings.HasPrefix(addr, ":") {
		addr = "localhost" + addr
	}
	return "http://" + addr + "/iso/" + relPath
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
