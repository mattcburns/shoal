// SPDX-License-Identifier: AGPL-3.0-or-later

package primitives

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"os"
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
	"github.com/mattcburns/shoal/internal/common/redfish"
	"github.com/mattcburns/shoal/internal/common/redfish/profiles"
	"github.com/mattcburns/shoal/internal/common/secrets"
	"github.com/mattcburns/shoal/internal/common/security"
	"github.com/mattcburns/shoal/internal/common/seediso"
	"github.com/mattcburns/shoal/internal/observe/sol"
	"github.com/mattcburns/shoal/internal/primitives/attest"
	"github.com/mattcburns/shoal/internal/primitives/sanitize"
	"github.com/mattcburns/shoal/internal/primitives/trustdir"
)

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
	VendorProfiles        *profiles.Registry
	Secrets               secrets.Backend
	Directory             directory.Store
	NewBMC                redfish.Factory
	NewSOLTransport       func(models.WatchSession) sol.Transport
	VirtualISOs           ReadObservedVirtualISORegistrar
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
	TrustDir              *trustdir.Store
	AttestStore           *attest.Store
	AttestVerifier        *attest.Verifier
	SanitizeStore         *sanitize.Store
	AuditStore            audit.Store
	HotTerminalJobs       int
	MaxConcurrentJobs     int
	MaxConcurrentBoots    int
	ConsoleTraceStore     ConsoleTraceStore
	ConsoleTraceMaxSteps  int
	MenuFallbackPolicy    string
	StorageProfile        string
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
	vendorProfiles           *profiles.Registry
	secrets                  secrets.Backend
	dir                      directory.Store
	newBMC                   redfish.Factory
	newSOLTransport          func(models.WatchSession) sol.Transport
	virtualISOs              ReadObservedVirtualISORegistrar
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
	trustDir                 *trustdir.Store
	attestStore              *attest.Store
	attestVerifier           *attest.Verifier
	sanitizeStore            *sanitize.Store
	auditStore               audit.Store

	mu                   sync.Mutex
	draining             bool
	hotTerminalJobs      int
	maxConcurrentJobs    int
	maxConcurrentBoots   int
	consoleTraceStore    ConsoleTraceStore
	consoleTraceMaxSteps int
	menuFallbackPolicy   string
	storageProfile       string
	consoleTraces        map[string]*consoleTraceRing
	lastCapabilities     map[string]RedfishCapabilitiesResult
	bgCancels            map[string]context.CancelFunc
	hotSeq               uint64
	hotAccess            map[string]uint64
	jobs                 map[string]*AgentJob
	mountTrackers        map[string]*mountTracker
	deviceLeases         map[string]string
	solSessions          map[string]*jobSOLSession
	guestTokens          map[string]*guestBootstrapToken
	httpSessions         map[string]*jobHTTPSession
	httpSessionByID      map[string]*jobHTTPSession
	ipxeBindings         map[string]*ipxeBootBinding
	httpsWaiters         map[string]chan struct{}
	verifiers            map[string]VerifierProvider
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
	tbStore := opts.TrustDir
	if tbStore == nil {
		tbStore, _ = trustdir.Load("")
	}
	attStore := opts.AttestStore
	if attStore == nil {
		attStore = attest.NewStore()
	}
	attVer := opts.AttestVerifier
	if attVer == nil {
		attVer, _ = attest.NewVerifier(attest.VerifierOptions{Mode: "builtin"})
	}
	sanStore := opts.SanitizeStore
	if sanStore == nil {
		sanStore = sanitize.NewStore()
	}
	k := &Kernel{
		log:                      log,
		jobsDir:                  jobsDir,
		jobStore:                 opts.JobStore,
		events:                   ev,
		blobs:                    blobs,
		vendorProfiles:           vp,
		secrets:                  sec,
		dir:                      opts.Directory,
		newBMC:                   newBMC,
		newSOLTransport:          opts.NewSOLTransport,
		virtualISOs:              opts.VirtualISOs,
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
		trustDir:                 tbStore,
		attestStore:              attStore,
		attestVerifier:           attVer,
		sanitizeStore:            sanStore,
		auditStore:               opts.AuditStore,
		hotTerminalJobs:          opts.HotTerminalJobs,
		maxConcurrentJobs:        opts.MaxConcurrentJobs,
		maxConcurrentBoots:       opts.MaxConcurrentBoots,
		consoleTraceStore:        opts.ConsoleTraceStore,
		consoleTraceMaxSteps:     opts.ConsoleTraceMaxSteps,
		menuFallbackPolicy:       strings.ToLower(strings.TrimSpace(opts.MenuFallbackPolicy)),
		storageProfile:           strings.ToLower(strings.TrimSpace(opts.StorageProfile)),
		consoleTraces:            make(map[string]*consoleTraceRing),
		lastCapabilities:         make(map[string]RedfishCapabilitiesResult),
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

func (k *Kernel) VendorProfiles() *profiles.Registry { return k.vendorProfiles }

func (k *Kernel) ReceiptSigner() *security.ReceiptSigner { return k.receiptSigner }

func (k *Kernel) TrustDir() *trustdir.Store { return k.trustDir }

func (k *Kernel) AttestVerifier() *attest.Verifier { return k.attestVerifier }

func (k *Kernel) trustMaterial() trustdir.Material {
	if k == nil || k.trustDir == nil {
		st, _ := trustdir.Load("")
		return st.Material()
	}
	return k.trustDir.Material()
}

func (k *Kernel) resolveAttestPolicy(id string, inline *attest.Policy) (attest.Policy, error) {
	if inline != nil {
		return *inline, nil
	}
	id = strings.TrimSpace(id)
	if id == "" {
		return attest.Policy{}, nil
	}
	if k == nil || k.trustDir == nil {
		return attest.Policy{}, fmt.Errorf("%w: policy %q", ErrNotFound, id)
	}
	raw, err := k.trustDir.GetPolicy(id)
	if err != nil {
		return attest.Policy{}, fmt.Errorf("%w: %w", ErrNotFound, err)
	}
	return attest.Policy{
		ID:                 raw.ID,
		Description:        raw.Description,
		PCRBank:            raw.PCRBank,
		ExpectedPCRs:       raw.ExpectedPCRs,
		RequireSecureBoot:  raw.RequireSecureBoot,
		RequireEKCert:      raw.RequireEKCert,
		MinFirmwareVersion: raw.MinFirmwareVersion,
		AllowedEKVendors:   raw.AllowedEKVendors,
		UpdatedAt:          raw.UpdatedAt,
	}, nil
}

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
