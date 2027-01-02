// SPDX-License-Identifier: AGPL-3.0-or-later

package primitives

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/mattcburns/shoal/internal/common/auth"
	"github.com/mattcburns/shoal/internal/common/eventlog"
	"github.com/mattcburns/shoal/internal/common/models"
	"github.com/mattcburns/shoal/internal/common/observability"
	"github.com/mattcburns/shoal/internal/common/secrets"
	"github.com/mattcburns/shoal/internal/common/sqlite"
)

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
			return StartJobResult{
				Job:                  snap,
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
			return StartJobResult{
				Job:                  snap,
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

	return StartJobResult{
		Job:                  snap,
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

func (k *Kernel) MarkDeviceFailed(ctx context.Context, deviceID string) {
	k.setDeviceRestingState(ctx, deviceID, models.StateFailed)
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

func (k *Kernel) teardownJobEphemeral(jobID string, mounts []MountedVirtualISO) {
	k.mu.Lock()
	sess := k.solSessions[jobID]
	delete(k.solSessions, jobID)
	delete(k.lastCapabilities, jobID)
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
