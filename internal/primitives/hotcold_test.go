// SPDX-License-Identifier: AGPL-3.0-or-later

package primitives

import (
	"fmt"
	"testing"
	"time"

	"github.com/mattcburns/shoal/internal/common/redfish"
)

func TestHotColdJobCacheLoadsTerminalJobsOnDemand(t *testing.T) {
	st := NewMemoryJobStore()
	now := time.Now().UTC()
	for i := range 4 {
		job := AgentJob{
			ID:        fmt.Sprintf("job-%d", i),
			DeviceID:  fmt.Sprintf("dev-%d", i),
			State:     JobStateCompleted,
			CreatedAt: now.Add(time.Duration(i) * time.Second),
		}
		if err := st.SaveJob(job); err != nil {
			t.Fatal(err)
		}
	}
	k, err := NewKernel(KernelOptions{JobStore: st, HotTerminalJobs: 2})
	if err != nil {
		t.Fatal(err)
	}
	if got := k.HotJobCount(); got != 2 {
		t.Fatalf("hot jobs=%d, want 2", got)
	}
	got, err := k.GetJob("job-0")
	if err != nil || got.ID != "job-0" {
		t.Fatalf("cold GetJob: %v %+v", err, got)
	}
	page, err := k.ListJobsPage(JobListQuery{Limit: 10})
	if err != nil || len(page.Jobs) != 4 {
		t.Fatalf("ListJobsPage: %v %+v", err, page)
	}
}

func TestAdmissionLimitRejectsExcessJobs(t *testing.T) {
	k, err := NewKernel(KernelOptions{
		MaxConcurrentJobs: 1,
		NewBMC:            func(redfish.Config) (redfish.BMC, error) { return redfish.NewFake(), nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := k.StartJob(t.Context(), StartJobInput{DeviceID: "dev-a", Intent: "inspect", BMCEndpoint: "http://127.0.0.1"}); err != nil {
		t.Fatal(err)
	}
	_, err = k.StartJob(t.Context(), StartJobInput{DeviceID: "dev-b", Intent: "inspect", BMCEndpoint: "http://127.0.0.1"})
	if err == nil {
		t.Fatal("expected admission limit")
	}
}
