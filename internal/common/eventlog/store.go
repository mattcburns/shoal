// SPDX-License-Identifier: AGPL-3.0-or-later

package eventlog

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/mattcburns/shoal/internal/common/redact"
)

const (
	DefaultRingCapacity = 8192
	DefaultSegmentBytes = 16 << 20
	DefaultMaxSegments  = 32
	DefaultQueryLimit   = 200
	MaxQueryLimit       = 1000
	maxInlineDataBytes  = 4096
)

const (
	SeverityInfo     = "info"
	SeverityWarn     = "warn"
	SeverityError    = "error"
	SeverityCritical = "critical"
)

type Event struct {
	Seq      uint64         `json:"seq"`
	TS       time.Time      `json:"ts"`
	DeviceID string         `json:"device_id,omitempty"`
	JobID    string         `json:"job_id,omitempty"`
	Source   string         `json:"source"`
	Type     string         `json:"type"`
	Severity string         `json:"severity"`
	Summary  string         `json:"summary"`
	Data     map[string]any `json:"data,omitempty"`
}

type SinceFilter struct {
	JobID    string
	DeviceID string
	AfterSeq uint64
	Types    []string
	Limit    int
}

type SinceResult struct {
	Events    []Event `json:"events"`
	LatestSeq uint64  `json:"latest_seq"`
	HasMore   bool    `json:"has_more,omitempty"`
}

type WaitFilter struct {
	JobID    string
	DeviceID string
	AfterSeq uint64
	Types    []string
	Until    []string
	Limit    int
}

type WaitResult struct {
	Matched   bool    `json:"matched"`
	TimedOut  bool    `json:"timed_out,omitempty"`
	Trigger   *Event  `json:"trigger,omitempty"`
	Events    []Event `json:"events"`
	LatestSeq uint64  `json:"latest_seq"`
}

type HistoryFilter struct {
	DeviceID string
	JobID    string
	Since    time.Time
	Types    []string
	Limit    int
}

type Store interface {
	Append(ctx context.Context, e Event) (Event, error)
	Since(ctx context.Context, f SinceFilter) (SinceResult, error)
	Wait(ctx context.Context, f WaitFilter) (WaitResult, error)
	History(ctx context.Context, f HistoryFilter) ([]Event, error)
	LatestSeq() uint64
	PinJob(jobID string)
	UnpinJob(jobID string)
	Close() error
}

func normalize(e Event) Event {
	if e.TS.IsZero() {
		e.TS = time.Now().UTC()
	} else {
		e.TS = e.TS.UTC()
	}
	e.Source = strings.TrimSpace(e.Source)
	if e.Source == "" {
		if idx := strings.IndexByte(e.Type, '.'); idx > 0 {
			e.Source = e.Type[:idx]
		} else {
			e.Source = "shoal"
		}
	}
	e.Type = strings.TrimSpace(e.Type)
	if e.Type == "" {
		e.Type = e.Source + ".event"
	}
	e.Severity = strings.ToLower(strings.TrimSpace(e.Severity))
	switch e.Severity {
	case SeverityInfo, SeverityWarn, SeverityError, SeverityCritical:
	default:
		e.Severity = SeverityInfo
	}
	e.DeviceID = strings.TrimSpace(e.DeviceID)
	e.JobID = strings.TrimSpace(e.JobID)
	e.Summary = strings.TrimSpace(e.Summary)
	if e.Data != nil {
		clean := redact.Map(e.Data)
		if raw, err := json.Marshal(clean); err == nil && len(raw) > maxInlineDataBytes {
			e.Data = map[string]any{
				"_truncated":      true,
				"_original_bytes": len(raw),
			}
		} else {
			e.Data = clean
		}
	}
	return e
}

func clampLimit(n int) int {
	if n <= 0 {
		return DefaultQueryLimit
	}
	if n > MaxQueryLimit {
		return MaxQueryLimit
	}
	return n
}

func matchesPatterns(ev Event, patterns []string) bool {
	if len(patterns) == 0 {
		return true
	}
	evType := strings.ToLower(ev.Type)
	evSev := strings.ToLower(ev.Severity)
	for _, raw := range patterns {
		p := strings.ToLower(strings.TrimSpace(raw))
		if p == "" {
			continue
		}
		wantType := p
		wantSev := ""
		if before, after, ok := strings.Cut(p, ":"); ok {
			wantType = before
			wantSev = after
		}
		if wantSev != "" && wantSev != evSev {
			continue
		}
		if wantType == "*" || wantType == "" || wantType == evType {
			return true
		}
		if strings.HasSuffix(wantType, ".*") {
			prefix := strings.TrimSuffix(wantType, "*")
			if strings.HasPrefix(evType, prefix) {
				return true
			}
		}
	}
	return false
}

func matchesScope(ev Event, jobID, deviceID string) bool {
	if jobID != "" && ev.JobID != jobID {
		return false
	}
	if deviceID != "" && ev.DeviceID != deviceID {
		return false
	}
	return true
}

func isCriticalSyncEvent(ev Event) bool {
	switch ev.Source {
	case "lease", "verify":
		return true
	}
	return strings.HasPrefix(ev.Type, "job.") || ev.Severity == SeverityCritical
}
