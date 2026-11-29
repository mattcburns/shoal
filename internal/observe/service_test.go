// SPDX-License-Identifier: AGPL-3.0-or-later

package observe_test

import (
	"context"
	"testing"
	"time"

	"github.com/mattcburns/shoal/internal/common/models"
	"github.com/mattcburns/shoal/internal/common/telemetry"
	"github.com/mattcburns/shoal/internal/observe"
	"github.com/mattcburns/shoal/internal/primitives"
)

type fakeWatch struct{ ids map[string]bool }

func (f fakeWatch) HasWatch(id string) bool { return f.ids[id] }

type fakeJobs struct{ list []primitives.AgentJob }

func (f fakeJobs) ListJobs(deviceID string) []primitives.AgentJob {
	var out []primitives.AgentJob
	for _, j := range f.list {
		if deviceID == "" || j.DeviceID == deviceID {
			out = append(out, j)
		}
	}
	return out
}

func TestStatusAggregatesJobAndEvents(t *testing.T) {
	store := telemetry.NewMemory()
	ctx := context.Background()
	now := time.Now().UTC()
	jobs := fakeJobs{list: []primitives.AgentJob{{
		ID:        "agjob_1",
		DeviceID:  "node-1",
		State:     primitives.JobStateActive,
		Intent:    "Deploy Ubuntu 24.04",
		UpdatedAt: now,
		Plan: primitives.PlanLedger{
			Tasks: []primitives.PlanTask{{ID: "t1", Title: "IMAGE_WRITE", Status: "in_progress"}},
		},
	}}}
	_ = store.WriteEvent(ctx, models.NormalizedEvent{
		DeviceID: "node-1", Message: "fan degraded", Severity: "warning", Timestamp: now,
	})

	svc := observe.New(nil, jobs, store, fakeWatch{ids: map[string]bool{"node-1": true}})
	st, err := svc.Status(ctx, "node-1")
	if err != nil {
		t.Fatal(err)
	}
	if st.ActiveJobID != "agjob_1" || st.Phase != "IMAGE_WRITE" {
		t.Fatalf("%+v", st)
	}
	if st.LifecycleState != models.StateProvisioning {
		t.Fatalf("state=%s", st.LifecycleState)
	}
	if st.LastEvent == "" {
		t.Fatalf("%+v", st)
	}
}

func TestStatusFailedJobNoActiveID(t *testing.T) {
	ctx := context.Background()
	now := time.Now().UTC()
	jobs := fakeJobs{list: []primitives.AgentJob{{
		ID:        "agjob_fail",
		DeviceID:  "n2",
		State:     primitives.JobStateFailed,
		Intent:    "Flash NIC",
		UpdatedAt: now,
	}}}
	svc := observe.New(nil, jobs, nil, nil)
	st, err := svc.Status(ctx, "n2")
	if err != nil {
		t.Fatal(err)
	}
	if st.ActiveJobID != "" {
		t.Fatalf("failed job must not set ActiveJobID: %+v", st)
	}
	if st.LifecycleState != models.StateFailed {
		t.Fatalf("%+v", st)
	}
}

func TestStatusEmptyDevice(t *testing.T) {
	svc := observe.New(nil, fakeJobs{}, telemetry.NewMemory(), nil)
	_, err := svc.Status(context.Background(), "")
	if err == nil {
		t.Fatal("expected error")
	}
}

func TestListEventsRequiresStore(t *testing.T) {
	svc := observe.New(nil, nil, nil, nil)
	_, err := svc.ListEvents(context.Background(), "d", time.Time{}, 5)
	if err == nil {
		t.Fatal("expected error without telemetry")
	}
}
