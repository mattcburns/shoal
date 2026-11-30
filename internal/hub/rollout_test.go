// SPDX-License-Identifier: AGPL-3.0-or-later

package hub

import (
	"context"
	"testing"

	"github.com/mattcburns/shoal/internal/federation"
)

func TestRolloutPausesAtThresholdAndSkipsDrain(t *testing.T) {
	st := NewMem()
	ctx := context.Background()
	if err := st.UpsertSite(ctx, Site{ID: "s1"}); err != nil {
		t.Fatal(err)
	}
	if err := st.UpsertSite(ctx, Site{ID: "s2", Draining: true}); err != nil {
		t.Fatal(err)
	}
	for _, d := range []federation.Device{
		{ID: "a", SiteID: "s1", TenantID: "acme"},
		{ID: "b", SiteID: "s1", TenantID: "acme"},
		{ID: "c", SiteID: "s1", TenantID: "acme"},
		{ID: "d", SiteID: "s2", TenantID: "acme"},
	} {
		if err := st.UpsertDevice(ctx, d); err != nil {
			t.Fatal(err)
		}
	}
	rec := &rolloutRec{body: Rollout{
		ID: "r1", ScriptID: "inspect", TenantID: "acme",
		DeviceIDs:        []string{"a", "b", "c", "d", "missing"},
		WaveSize:         2,
		FailureThreshold: 1,
		Status:           "running",
	}}
	var called []string
	executeRollout(ctx, st, rec, func(_ context.Context, inv ScriptInvocation) (string, error) {
		called = append(called, inv.DeviceID)
		if inv.DeviceID == "a" {
			return "failed", nil
		}
		return "completed", nil
	})
	rec.mu.Lock()
	defer rec.mu.Unlock()
	if rec.body.Status != "paused" || rec.body.Failures != 1 {
		t.Fatalf("%+v", rec.body)
	}
	if len(called) != 1 || called[0] != "a" {
		t.Fatalf("called %v", called)
	}
	if len(rec.body.Failed) != 1 || rec.body.Failed[0] != "a" {
		t.Fatalf("failed %+v", rec.body.Failed)
	}
	skipped := map[string]bool{}
	for _, id := range rec.body.Skipped {
		skipped[id] = true
	}
	for _, id := range []string{"b", "c", "d", "missing"} {
		if !skipped[id] {
			t.Fatalf("skipped %+v missing %s", rec.body.Skipped, id)
		}
	}
}
