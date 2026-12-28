// SPDX-License-Identifier: AGPL-3.0-or-later

package primitives

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/mattcburns/shoal/internal/common/sqlite"
)

const defaultHotTerminalJobs = 500

func pageJobs(all []AgentJob, q JobListQuery) (JobPage, error) {
	limit := sqlite.ClampPageLimit(q.Limit, sqlite.DefaultPageLimit)
	createdAt, id := "", ""
	if strings.TrimSpace(q.Cursor) != "" {
		cur, err := sqlite.DecodeCursor(q.Cursor)
		if err != nil {
			return JobPage{}, fmt.Errorf("primitives: invalid cursor: %w", err)
		}
		if len(cur.Keys) != 2 {
			return JobPage{}, fmt.Errorf("primitives: invalid cursor")
		}
		createdAt, id = cur.Keys[0], cur.Keys[1]
	}
	filtered := make([]AgentJob, 0, len(all))
	deviceID := strings.TrimSpace(q.DeviceID)
	state := strings.TrimSpace(q.State)
	for _, j := range all {
		if deviceID != "" && j.DeviceID != deviceID {
			continue
		}
		if state != "" && !strings.EqualFold(j.State, state) {
			continue
		}
		filtered = append(filtered, j)
	}
	sort.Slice(filtered, func(i, j int) bool {
		if filtered[i].CreatedAt.Equal(filtered[j].CreatedAt) {
			return filtered[i].ID > filtered[j].ID
		}
		return filtered[i].CreatedAt.After(filtered[j].CreatedAt)
	})
	if createdAt != "" {
		cut, err := time.Parse(time.RFC3339Nano, createdAt)
		if err != nil {
			cut, err = time.Parse(time.RFC3339, createdAt)
			if err != nil {
				return JobPage{}, fmt.Errorf("primitives: invalid cursor")
			}
		}
		kept := filtered[:0]
		for _, j := range filtered {
			ts := j.CreatedAt.UTC()
			if ts.Before(cut) || (ts.Equal(cut) && j.ID < id) {
				kept = append(kept, j)
			}
		}
		filtered = kept
	}
	page := JobPage{Jobs: filtered}
	if len(filtered) > limit {
		page.Jobs = filtered[:limit]
		last := page.Jobs[len(page.Jobs)-1]
		next, err := sqlite.NextCursor(true, last.CreatedAt.UTC().Format(time.RFC3339Nano), last.ID)
		if err != nil {
			return JobPage{}, err
		}
		page.NextCursor = next
	}
	if page.Jobs == nil {
		page.Jobs = []AgentJob{}
	}
	return page, nil
}

func hotJobs(all []AgentJob, terminalLimit int) []AgentJob {
	if terminalLimit <= 0 {
		terminalLimit = defaultHotTerminalJobs
	}
	hot := make([]AgentJob, 0, len(all))
	terminal := make([]AgentJob, 0)
	for _, j := range all {
		if isLeaseHoldingState(j.State) {
			hot = append(hot, j)
			continue
		}
		terminal = append(terminal, j)
	}
	sort.Slice(terminal, func(i, j int) bool {
		if terminal[i].CreatedAt.Equal(terminal[j].CreatedAt) {
			return terminal[i].ID > terminal[j].ID
		}
		return terminal[i].CreatedAt.After(terminal[j].CreatedAt)
	})
	if len(terminal) > terminalLimit {
		terminal = terminal[:terminalLimit]
	}
	return append(hot, terminal...)
}
