// SPDX-License-Identifier: AGPL-3.0-or-later

package cli

import (
	"context"
	"log/slog"
	"math"
	"time"
)

type eventlogPruner interface {
	PruneOlderThan(cutoff time.Time, minKeepSeq uint64) (int, error)
}

type telemetryPruner interface {
	PruneOlderThan(cutoff time.Time) error
}

type retentionPrunerOptions struct {
	Log                    *slog.Logger
	EventStore             eventlogPruner
	TelemetryStore         telemetryPruner
	EventRetentionDays     int
	TelemetryRetentionDays int
	MinActiveSeq           func(context.Context) uint64
	IsDraining             func() bool
	Now                    func() time.Time
	Interval               time.Duration
	Ticks                  <-chan time.Time // optional injectable ticker for tests
}

// runRetentionPruner runs one pruning pass immediately and then on every tick
// until ctx is cancelled or IsDraining reports true.
func runRetentionPruner(ctx context.Context, opts retentionPrunerOptions) {
	if opts.EventRetentionDays <= 0 && opts.TelemetryRetentionDays <= 0 {
		return
	}
	if opts.EventStore == nil && opts.TelemetryStore == nil {
		return
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.Log == nil {
		opts.Log = slog.Default()
	}

	draining := func() bool {
		return opts.IsDraining != nil && opts.IsDraining()
	}

	if ctx.Err() != nil || draining() {
		return
	}
	runRetentionOnce(ctx, opts)

	ticks := opts.Ticks
	var ticker *time.Ticker
	if ticks == nil {
		interval := opts.Interval
		if interval <= 0 {
			interval = 24 * time.Hour
		}
		ticker = time.NewTicker(interval)
		defer ticker.Stop()
		ticks = ticker.C
	}

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticks:
			if ctx.Err() != nil || draining() {
				return
			}
			runRetentionOnce(ctx, opts)
		}
	}
}

func runRetentionOnce(ctx context.Context, opts retentionPrunerOptions) {
	if opts.Log == nil {
		opts.Log = slog.Default()
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	now := opts.Now().UTC()

	if opts.EventRetentionDays > 0 && opts.EventStore != nil {
		cutoff := now.Add(-time.Duration(opts.EventRetentionDays) * 24 * time.Hour)
		minKeepSeq := uint64(math.MaxUint64)
		if opts.MinActiveSeq != nil {
			minKeepSeq = opts.MinActiveSeq(ctx)
		}
		removed, err := opts.EventStore.PruneOlderThan(cutoff, minKeepSeq)
		if err != nil {
			opts.Log.Warn("eventlog retention prune failed", "err", err.Error())
		} else if removed > 0 {
			opts.Log.Info("pruned closed eventlog segments", "removed", removed, "retention_days", opts.EventRetentionDays)
		}
	}

	if opts.TelemetryRetentionDays > 0 && opts.TelemetryStore != nil {
		cutoff := now.Add(-time.Duration(opts.TelemetryRetentionDays) * 24 * time.Hour)
		if err := opts.TelemetryStore.PruneOlderThan(cutoff); err != nil {
			opts.Log.Warn("telemetry retention prune failed", "err", err.Error())
		}
	}
}
