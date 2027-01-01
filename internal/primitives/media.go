// SPDX-License-Identifier: AGPL-3.0-or-later

package primitives

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/mattcburns/shoal/internal/common/blobstore"
	"github.com/mattcburns/shoal/internal/common/eventlog"
	"github.com/mattcburns/shoal/internal/common/seediso"
)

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
