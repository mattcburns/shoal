// SPDX-License-Identifier: AGPL-3.0-or-later

package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"time"

	"github.com/mattcburns/shoal/internal/common/config"
	"github.com/mattcburns/shoal/internal/common/eventlog"
	"github.com/mattcburns/shoal/internal/common/state"
	"github.com/mattcburns/shoal/internal/common/telemetry"
	"github.com/mattcburns/shoal/internal/primitives"
	bolt "go.etcd.io/bbolt"
)

func statePath(cfg config.Config) string {
	if cfg.StatePath != "" {
		return cfg.StatePath
	}
	return defaultDataSubdir("state.db")
}

// openStateDB opens the single process database. A second process gets ErrLocked.
func openStateDB(cfg config.Config) (*state.DB, error) {
	db, err := state.Open(statePath(cfg), state.Options{
		Timeout:  time.Second,
		SiteID:   cfg.SiteID,
		TenantID: cfg.TenantID,
	})
	if err != nil {
		if errors.Is(err, state.ErrLocked) {
			return nil, fmt.Errorf("%w; live reads use GET /v1/devices/{id}/status", err)
		}
		return nil, err
	}
	return db, nil
}

func warnIgnoredStateEnv(log *slog.Logger) {
	if log == nil {
		return
	}
	for _, key := range []string{"SHOAL_DEVICE_STORE_DIR", "SHOAL_EVENTS_DIR", "SHOAL_TELEMETRY_DIR", "SHOAL_SECRETS_DIR"} {
		if os.Getenv(key) != "" {
			log.Warn("environment variable ignored; operational state is state.db", "env", key)
		}
	}
}

// boltJobs stores AgentJob snapshots in the jobs bucket.
type boltJobs struct {
	db *state.DB
}

func (s *boltJobs) LoadJobs() ([]primitives.AgentJob, error) {
	if s == nil || s.db == nil {
		return nil, fmt.Errorf("jobs: state database is closed")
	}
	var out []primitives.AgentJob
	err := s.db.View(func(tx *bolt.Tx) error {
		b := tx.Bucket([]byte(state.BucketJobs))
		if b == nil {
			return nil
		}
		return b.ForEach(func(_, v []byte) error {
			var j primitives.AgentJob
			if json.Unmarshal(v, &j) != nil || j.ID == "" {
				return nil
			}
			out = append(out, j)
			return nil
		})
	})
	return out, err
}

func (s *boltJobs) SaveJob(j primitives.AgentJob) error {
	if s == nil || s.db == nil {
		return fmt.Errorf("jobs: state database is closed")
	}
	if j.ID == "" {
		return fmt.Errorf("jobs: id is required")
	}
	raw, err := json.Marshal(j)
	if err != nil {
		return err
	}
	return s.db.Update(func(tx *bolt.Tx) error {
		return tx.Bucket([]byte(state.BucketJobs)).Put([]byte(j.ID), raw)
	})
}

func activeJobIDs(k *primitives.Kernel) map[string]struct{} {
	out := map[string]struct{}{}
	if k == nil {
		return out
	}
	for _, j := range k.ListJobs("") {
		if j.State == primitives.JobStateActive || j.State == primitives.JobStateAwaitingApproval {
			out[j.ID] = struct{}{}
		}
	}
	return out
}

// runStateRetention prunes events and telemetry on startup and then hourly.
// A day count of 0 disables that store. Events at or above an export cursor,
// and events for a lease-holding job, stay.
func runStateRetention(ctx context.Context, log *slog.Logger, cfg config.Config, ev *eventlog.BoltStore, telem *telemetry.BoltStore, k *primitives.Kernel) {
	if log == nil {
		log = slog.Default()
	}
	prune := func() {
		if cfg.EventRetentionDays > 0 && ev != nil {
			cutoff := time.Now().UTC().Add(-time.Duration(cfg.EventRetentionDays) * 24 * time.Hour)
			n, err := ev.Prune(cutoff, activeJobIDs(k))
			if err != nil {
				log.Warn("event retention", "err", err.Error())
			} else if n > 0 {
				log.Info("event retention", "removed", n, "older_than", cutoff.Format(time.RFC3339))
			}
		}
		if cfg.TelemetryRetentionDays > 0 && telem != nil {
			cutoff := time.Now().UTC().Add(-time.Duration(cfg.TelemetryRetentionDays) * 24 * time.Hour)
			n, err := telem.Prune(cutoff)
			if err != nil {
				log.Warn("telemetry retention", "err", err.Error())
			} else if n > 0 {
				log.Info("telemetry retention", "removed", n, "older_than", cutoff.Format(time.RFC3339))
			}
		}
	}
	prune()
	ticker := time.NewTicker(time.Hour)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			prune()
		}
	}
}
