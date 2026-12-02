// SPDX-License-Identifier: AGPL-3.0-or-later

package primitives

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/mattcburns/shoal/internal/agent"
	"github.com/mattcburns/shoal/internal/common/eventlog"
)

// GuestTransport abstracts how Shoal communicates with in-band shoal-guestd
// ("sol" over Serial-over-LAN vs. "http" over in-band HTTPS long-poll),
// carrying the exact same GuestHello / GuestRPCRequest / GuestRPCResponse payloads.
type GuestTransport interface {
	Name() string // "sol" | "http"
	WaitReady(ctx context.Context) (agent.GuestHello, error)
	CallRPC(ctx context.Context, req agent.GuestRPCRequest) (agent.GuestRPCResponse, error)
	Close() error
}

// solGuestTransport adapts an existing jobSOLSession to GuestTransport with
// zero behavior change for SOL sessions.
type solGuestTransport struct {
	k            *Kernel
	job          AgentJob
	serialTarget string
	sess         *jobSOLSession
}

func (t *solGuestTransport) Name() string { return GuestTransportSOL }

func (t *solGuestTransport) WaitReady(ctx context.Context) (agent.GuestHello, error) {
	return t.k.waitForGuestReady(ctx, t.sess, t.job, t.serialTarget)
}

func (t *solGuestTransport) CallRPC(ctx context.Context, req agent.GuestRPCRequest) (agent.GuestRPCResponse, error) {
	return t.k.sendGuestRPCOnSession(ctx, t.sess, req)
}

func (t *solGuestTransport) Close() error {
	if t.sess != nil {
		t.sess.close()
	}
	return nil
}

// guestTransportForJob resolves the active GuestTransport for a job based on
// j.GuestTransport (defaulting to SOL when empty).
func (k *Kernel) guestTransportForJob(ctx context.Context, j AgentJob, serialTarget string) (GuestTransport, error) {
	switch strings.ToLower(strings.TrimSpace(j.GuestTransport)) {
	case "", GuestTransportSOL:
		sess, err := k.ensureSOLSession(ctx, j, serialTarget)
		if err != nil {
			return nil, err
		}
		return &solGuestTransport{
			k:            k,
			job:          j,
			serialTarget: serialTarget,
			sess:         sess,
		}, nil
	case GuestTransportHTTP:
		if k.guestBroker == nil {
			return nil, fmt.Errorf("%w: HTTP guest broker unavailable", ErrHardware)
		}
		return &httpGuestTransport{
			broker: k.guestBroker,
			jobID:  j.ID,
		}, nil
	default:
		return nil, fmt.Errorf("%w: unsupported guest_transport %q", ErrValidation, j.GuestTransport)
	}
}

// recordGuestReady emits the guest.ready event and merges discovered
// hardware_tags onto the live AgentJob (shared by SOL and HTTP transports).
func (k *Kernel) recordGuestReady(ctx context.Context, jobID, deviceID, transportName string, hello agent.GuestHello) {
	if ctx == nil {
		ctx = context.Background()
	}
	if transportName == "" {
		transportName = GuestTransportSOL
	}
	_, _ = k.events.Append(ctx, eventlog.Event{
		DeviceID: deviceID,
		JobID:    jobID,
		Source:   "guest",
		Type:     "guest.ready",
		Summary:  fmt.Sprintf("shoal-guestd ready (%s/%s, ro_disks=%v)", hello.OS, hello.Arch, hello.ReadOnlyDisks),
		Data: map[string]any{
			"hostname":        hello.Hostname,
			"os":              hello.OS,
			"arch":            hello.Arch,
			"cdrom_mount":     hello.CDROMMount,
			"cdrom_files":     hello.CDROMFiles,
			"read_only_disks": hello.ReadOnlyDisks,
			"hardware_tags":   hello.HardwareTags,
			"transport":       transportName,
		},
	})
	k.mergeJobHardwareTags(jobID, hello.HardwareTags)
}

func (k *Kernel) mergeJobHardwareTags(jobID string, tags []string) {
	if len(tags) == 0 {
		return
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	live, ok := k.jobs[jobID]
	if !ok {
		return
	}
	existing := make(map[string]bool, len(live.FingerprintTags))
	for _, t := range live.FingerprintTags {
		existing[strings.ToLower(t)] = true
	}
	added := false
	for _, t := range tags {
		lt := strings.ToLower(strings.TrimSpace(t))
		if lt != "" && !existing[lt] {
			live.FingerprintTags = append(live.FingerprintTags, lt)
			existing[lt] = true
			added = true
		}
	}
	if added {
		live.UpdatedAt = time.Now().UTC()
		_ = k.persistJobLocked(live)
	}
}
