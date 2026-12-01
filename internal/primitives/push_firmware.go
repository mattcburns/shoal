// SPDX-License-Identifier: AGPL-3.0-or-later

package primitives

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/mattcburns/shoal/internal/common/eventlog"
	"github.com/mattcburns/shoal/internal/common/redfish"
)

const pushPendingFlashURI = "push-pending"

// PushFirmwareResult is returned by Kernel.PushFirmware.
type PushFirmwareResult struct {
	TaskURI   string `json:"task_uri,omitempty"`
	LatestSeq uint64 `json:"latest_seq"`
}

// PushFirmware streams a cached blob to the leased BMC's Redfish UpdateService
// (MultipartHttpPushUri preferred, falling back to HttpPushUri), engaging
// flash_lock before streaming and updating FlashTaskURI to the returned Task URI.
func (k *Kernel) PushFirmware(ctx context.Context, jobID, blobID string, targets []string) (PushFirmwareResult, error) {
	blobID = strings.TrimSpace(blobID)
	if blobID == "" {
		return PushFirmwareResult{}, fmt.Errorf("%w: blob_id is required", ErrValidation)
	}
	if k.blobs == nil {
		return PushFirmwareResult{}, fmt.Errorf("%w: blob store unavailable", ErrHardware)
	}

	const updatePushPath = "/redfish/v1/UpdateService/upload"
	jobCopy, err := k.checkRedfishPolicy(ctx, jobID, http.MethodPost, updatePushPath, nil)
	if err != nil {
		return PushFirmwareResult{LatestSeq: k.events.LatestSeq()}, err
	}

	// Pin the blob so LRU eviction cannot remove it mid-stream, then resolve.
	k.blobs.Pin(jobID, blobID)
	res, err := k.blobs.Resolve(blobID)
	if err != nil {
		return PushFirmwareResult{LatestSeq: k.events.LatestSeq()}, fmt.Errorf("%w: blob %q: %v", ErrNotFound, blobID, err)
	}

	var (
		reader io.Reader
		size   int64
		closer io.Closer
	)
	if res.DiskPath != "" {
		fh, oerr := os.Open(res.DiskPath)
		if oerr != nil {
			return PushFirmwareResult{LatestSeq: k.events.LatestSeq()}, fmt.Errorf("%w: open blob %q: %v", ErrHardware, blobID, oerr)
		}
		closer = fh
		reader = fh
		if fi, serr := fh.Stat(); serr == nil {
			size = fi.Size()
		} else {
			size = res.Meta.SizeBytes
		}
	} else {
		reader = bytes.NewReader(res.RAMData)
		size = int64(len(res.RAMData))
	}
	if closer != nil {
		defer func() { _ = closer.Close() }()
	}

	// Engage flash_lock with the "push-pending" sentinel BEFORE streaming so a
	// concurrent RedfishWaitTask for another URI cannot clear the lock mid-upload.
	k.mu.Lock()
	if live, ok := k.jobs[jobID]; ok {
		live.FlashLock = true
		live.FlashTaskURI = pushPendingFlashURI
		live.UpdatedAt = time.Now().UTC()
		_ = k.persistJobLocked(live)
	}
	k.mu.Unlock()
	_, _ = k.events.Append(ctx, eventlog.Event{
		DeviceID: jobCopy.DeviceID,
		JobID:    jobID,
		Source:   "lease",
		Type:     "lease.flash_lock_changed",
		Severity: eventlog.SeverityWarn,
		Summary:  "engaged anti-bricking flash_lock before firmware push",
		Data:     map[string]any{"flash_lock": true, "task_uri": pushPendingFlashURI, "blob_id": blobID},
	})

	releasePendingLock := func() {
		k.mu.Lock()
		if live, ok := k.jobs[jobID]; ok && live.FlashLock && live.FlashTaskURI == pushPendingFlashURI {
			live.FlashLock = false
			live.FlashTaskURI = ""
			live.UpdatedAt = time.Now().UTC()
			_ = k.persistJobLocked(live)
		}
		k.mu.Unlock()
		_, _ = k.events.Append(ctx, eventlog.Event{
			DeviceID: jobCopy.DeviceID,
			JobID:    jobID,
			Source:   "lease",
			Type:     "lease.flash_lock_changed",
			Severity: eventlog.SeverityInfo,
			Summary:  "released flash_lock after firmware push failure",
			Data:     map[string]any{"flash_lock": false, "reason": "push_failed"},
		})
	}

	bmc, err := k.dialBMC(ctx, jobCopy.BMCEndpoint, jobCopy.CredentialRef)
	if err != nil {
		releasePendingLock()
		return PushFirmwareResult{LatestSeq: k.events.LatestSeq()}, fmt.Errorf("%w: %v", ErrHardware, err)
	}
	defer func() { _ = bmc.Close(context.Background()) }()

	pusher, ok := bmc.(redfish.FirmwarePusher)
	if !ok {
		releasePendingLock()
		return PushFirmwareResult{LatestSeq: k.events.LatestSeq()}, fmt.Errorf("%w: BMC client does not implement FirmwarePusher", ErrHardware)
	}

	taskURI, err := pusher.PushFirmware(ctx, reader, size, targets)
	if err != nil {
		releasePendingLock()
		return PushFirmwareResult{LatestSeq: k.events.LatestSeq()}, fmt.Errorf("%w: %v", ErrHardware, err)
	}

	// Replace sentinel with the real task URI (or "" if the BMC returned none,
	// only after PushFirmware has returned), emit mutation + flash_lock events,
	// and record a PlanLedger note.
	k.recordRedfishMutation(ctx, jobID, jobCopy.DeviceID, http.MethodPost, updatePushPath, nil, http.StatusAccepted, taskURI)
	k.mu.Lock()
	if live, ok := k.jobs[jobID]; ok {
		note := fmt.Sprintf("redfish.push-firmware blob=%s", blobID)
		if taskURI != "" {
			note += " task_uri=" + taskURI
		}
		live.Plan.ReplanLog = append(live.Plan.ReplanLog, ReplanEntry{
			Revision:  live.Plan.Revision,
			At:        time.Now().UTC(),
			Rationale: note,
		})
		live.UpdatedAt = time.Now().UTC()
		_ = k.persistJobLocked(live)
	}
	k.mu.Unlock()

	return PushFirmwareResult{
		TaskURI:   taskURI,
		LatestSeq: k.events.LatestSeq(),
	}, nil
}
