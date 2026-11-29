// SPDX-License-Identifier: AGPL-3.0-or-later

// Package observe aggregates device status and owns poll/OCR surfaces.
package observe

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/mattcburns/shoal/internal/common/models"
	"github.com/mattcburns/shoal/internal/common/redfish"
	"github.com/mattcburns/shoal/internal/common/telemetry"
	"github.com/mattcburns/shoal/internal/primitives"
)

// WatchState reports active lease/console ownership (implemented by *primitives.Kernel).
type WatchState interface {
	HasWatch(deviceID string) bool
}

// JobSource lists AgentJobs correlated to a device (implemented by *primitives.Kernel).
type JobSource interface {
	ListJobs(deviceID string) []primitives.AgentJob
}

// Service builds DeviceStatus and telemetry views for operators.
type Service struct {
	Log       *slog.Logger
	Jobs      JobSource
	Telemetry telemetry.Store
	Watches   WatchState
}

// New constructs an Observe service.
func New(log *slog.Logger, jobs JobSource, store telemetry.Store, watches WatchState) *Service {
	if log == nil {
		log = slog.Default()
	}
	return &Service{Log: log, Jobs: jobs, Telemetry: store, Watches: watches}
}

// Status aggregates active/latest Primitives Kernel job state + telemetry for a device.
func (s *Service) Status(ctx context.Context, deviceID string) (models.DeviceStatus, error) {
	if deviceID == "" {
		return models.DeviceStatus{}, fmt.Errorf("observe: device_id required")
	}
	st := models.DeviceStatus{
		DeviceID:  deviceID,
		UpdatedAt: time.Now().UTC(),
	}

	if job, ok := s.latestJob(deviceID); ok {
		st.LifecycleState = mapJobLifecycleState(job.State)
		st.Phase = activeJobPhase(job)
		if job.State == primitives.JobStateActive || job.State == primitives.JobStateAwaitingApproval {
			st.ActiveJobID = job.ID
		}
		if !job.UpdatedAt.IsZero() {
			st.UpdatedAt = job.UpdatedAt.UTC()
		}
	}

	if s.Telemetry != nil {
		if pw, err := s.Telemetry.LatestPower(ctx, deviceID); err == nil && pw.PowerState != "" {
			st.PowerState = pw.PowerState
			if pw.TS.After(st.UpdatedAt) {
				st.UpdatedAt = pw.TS
			}
		}
		evs, err := s.Telemetry.ListEvents(ctx, deviceID, time.Time{}, 1)
		if err != nil {
			return st, fmt.Errorf("observe: list events: %w", err)
		}
		if len(evs) > 0 {
			st.LastEvent = formatEvent(evs[0])
			if evs[0].Timestamp.After(st.UpdatedAt) {
				st.UpdatedAt = evs[0].Timestamp
			}
		}
	}

	return st, nil
}

// StatusWithPower fills PowerState via Redfish GetSystem.
func (s *Service) StatusWithPower(ctx context.Context, deviceID string, bmc redfish.BMC, systemID string) (models.DeviceStatus, error) {
	st, err := s.Status(ctx, deviceID)
	if err != nil {
		return st, err
	}
	if bmc == nil {
		return st, fmt.Errorf("observe: bmc required for power state")
	}
	sys, err := bmc.GetSystem(ctx, systemID)
	if err != nil {
		return st, fmt.Errorf("observe: power state: %w", err)
	}
	st.PowerState = sys.PowerState
	return st, nil
}

// ListEvents returns recent telemetry events for a device.
func (s *Service) ListEvents(ctx context.Context, deviceID string, since time.Time, limit int) ([]models.NormalizedEvent, error) {
	if s.Telemetry == nil {
		return nil, fmt.Errorf("observe: telemetry store not configured (set SHOAL_TELEMETRY_DIR or SHOAL_DATA_DIR)")
	}
	if deviceID == "" {
		return nil, fmt.Errorf("observe: device_id required")
	}
	return s.Telemetry.ListEvents(ctx, deviceID, since, limit)
}

// ListFirmware returns the latest firmware inventory snapshot for a device.
func (s *Service) ListFirmware(ctx context.Context, deviceID string, limit int) ([]telemetry.FirmwareComponent, error) {
	if s.Telemetry == nil {
		return nil, fmt.Errorf("observe: telemetry store not configured (set SHOAL_TELEMETRY_DIR or SHOAL_DATA_DIR)")
	}
	if deviceID == "" {
		return nil, fmt.Errorf("observe: device_id required")
	}
	return s.Telemetry.ListFirmware(ctx, deviceID, limit)
}

// ListSensors returns recent sensor readings for a device.
func (s *Service) ListSensors(ctx context.Context, deviceID string, since time.Time, limit int) ([]SensorReadingAlias, error) {
	if s.Telemetry == nil {
		return nil, fmt.Errorf("observe: telemetry store not configured (set SHOAL_TELEMETRY_DIR or SHOAL_DATA_DIR)")
	}
	if deviceID == "" {
		return nil, fmt.Errorf("observe: device_id required")
	}
	return s.Telemetry.ListSensors(ctx, deviceID, since, limit)
}

// SensorReadingAlias preserves telemetry.SensorReading signature readability.
type SensorReadingAlias = telemetry.SensorReading

// Watching reports whether an active lease/watch is running on deviceID.
func (s *Service) Watching(deviceID string) bool {
	return s.Watches != nil && s.Watches.HasWatch(deviceID)
}

func (s *Service) latestJob(deviceID string) (primitives.AgentJob, bool) {
	if s.Jobs == nil {
		return primitives.AgentJob{}, false
	}
	list := s.Jobs.ListJobs(deviceID)
	if len(list) == 0 {
		return primitives.AgentJob{}, false
	}
	for _, j := range list {
		if j.State == primitives.JobStateActive || j.State == primitives.JobStateAwaitingApproval {
			return j, true
		}
	}
	best := list[0]
	for _, j := range list[1:] {
		if j.UpdatedAt.After(best.UpdatedAt) {
			best = j
		}
	}
	return best, true
}

func mapJobLifecycleState(state string) models.LifecycleState {
	switch state {
	case primitives.JobStateActive, primitives.JobStateAwaitingApproval:
		return models.StateProvisioning
	case primitives.JobStateCompleted:
		return models.StateProvisioned
	case primitives.JobStateFailed:
		return models.StateFailed
	default:
		return models.LifecycleState(state)
	}
}

func activeJobPhase(j primitives.AgentJob) string {
	for _, t := range j.Plan.Tasks {
		if t.Status == "in_progress" {
			return t.Title
		}
	}
	return j.Intent
}

func formatEvent(e models.NormalizedEvent) string {
	if e.Severity != "" && e.Message != "" {
		return e.Severity + ": " + e.Message
	}
	return e.Message
}

var _ WatchState = (*primitives.Kernel)(nil)
var _ JobSource = (*primitives.Kernel)(nil)
