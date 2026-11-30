// SPDX-License-Identifier: AGPL-3.0-or-later

package hub

import (
	"context"
	"testing"

	"github.com/mattcburns/shoal/internal/federation"
)

func TestApplyProjectsTagsAndDoesNotRegress(t *testing.T) {
	st := NewMem()
	ctx := context.Background()
	connected := true
	err := Apply(ctx, st, Update{
		SiteID:    "iad1",
		RegionID:  "us-east",
		Version:   "0.8.0",
		Connected: &connected,
		Devices: []federation.Device{{
			ID:             "dev-1",
			Name:           "node-e1",
			CredentialRef:  "cred-ref-hub-e4b1",
			BMCIP:          "10.44.44.44",
			TenantID:       "other",
			LifecycleState: "discovered",
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	dev, ok, err := st.GetDevice(ctx, "dev-1")
	if err != nil || !ok {
		t.Fatal(err, ok)
	}
	if dev.TenantID != "other" || dev.SiteID != "iad1" || dev.RegionID != "us-east" {
		t.Fatalf("%+v", dev)
	}
	if dev.CredentialRef != "cred-ref-hub-e4b1" || dev.BMCIP != "10.44.44.44" {
		t.Fatalf("%+v", dev)
	}

	err = Apply(ctx, st, Update{
		SiteID:   "iad1",
		RegionID: "us-east",
		Events: []federation.Event{
			{
				Seq: 2, DeviceID: "dev-1", JobID: "job-1", Type: "lease.acquired",
				Summary: "acquired exclusive lease on dev-1 (federation probe)",
				Data:    map[string]any{"fingerprint_tags": []any{"pci:10de:abcd", "vendor:dell"}},
			},
			{
				Seq: 3, DeviceID: "dev-2", JobID: "job-2", Type: "lease.acquired",
				Summary: "sparse",
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	dev, _, _ = st.GetDevice(ctx, "dev-1")
	if len(dev.HardwareTags) != 2 || dev.Name != "node-e1" {
		t.Fatalf("tags %+v", dev)
	}
	sparse, ok, _ := st.GetDevice(ctx, "dev-2")
	if !ok || sparse.SiteID != "iad1" || sparse.TenantID != federation.TenantDefault {
		t.Fatalf("sparse %+v", sparse)
	}
	job, ok, _ := st.GetJob(ctx, "job-1")
	if !ok || job.State != "active" || job.UpdatedSeq != 2 {
		t.Fatalf("%+v", job)
	}

	err = Apply(ctx, st, Update{
		SiteID: "iad1",
		Events: []federation.Event{{
			Seq: 4, DeviceID: "dev-1", JobID: "job-1", Type: "job.completed", Summary: "done",
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	// Replay an older lease.acquired. State stays completed.
	err = Apply(ctx, st, Update{
		SiteID: "iad1",
		Events: []federation.Event{{
			Seq: 2, DeviceID: "dev-1", JobID: "job-1", Type: "lease.acquired", Summary: "old",
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	job, _, _ = st.GetJob(ctx, "job-1")
	if job.State != "completed" || job.UpdatedSeq != 4 {
		t.Fatalf("regressed %+v", job)
	}

	if err := st.AckSite(ctx, "iad1", 4); err != nil {
		t.Fatal(err)
	}
	if err := st.AckSite(ctx, "iad1", 1); err != nil {
		t.Fatal(err)
	}
	site, ok, err := st.GetSite(ctx, "iad1")
	if err != nil || !ok || site.AckedSeq != 4 {
		t.Fatalf("%+v ok=%v err=%v", site, ok, err)
	}

	tagged, err := st.ListDevices(ctx, DeviceFilter{Tag: "pci:10de", RegionID: "us-east"})
	if err != nil || len(tagged) != 1 || tagged[0].ID != "dev-1" {
		t.Fatalf("%v %+v", err, tagged)
	}
	if site.Version != "0.8.0" || !site.Connected {
		t.Fatalf("%+v", site)
	}
	job, _, _ = st.GetJob(ctx, "job-1")
	if job.TenantID != "other" {
		t.Fatalf("job tenant %+v", job)
	}
}

func TestApplySkipsTenantOutsideAllowedSet(t *testing.T) {
	st := NewMem()
	ctx := context.Background()
	err := Apply(ctx, st, Update{
		SiteID:         "iad1",
		SetTenants:     true,
		AllowedTenants: []string{federation.TenantDefault},
		Devices: []federation.Device{
			{ID: "keep", TenantID: federation.TenantDefault},
			{ID: "drop", TenantID: "other"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := st.GetDevice(ctx, "keep"); !ok {
		t.Fatal("default tenant device missing")
	}
	if _, ok, _ := st.GetDevice(ctx, "drop"); ok {
		t.Fatal("disallowed tenant was stored")
	}
	site, ok, err := st.GetSite(ctx, "iad1")
	if err != nil || !ok || len(site.AllowedTenants) != 1 {
		t.Fatalf("%+v", site)
	}
	draining := false
	jobs := 1
	if err := Apply(ctx, st, Update{SiteID: "iad1", Draining: &draining, ActiveJobs: &jobs}); err != nil {
		t.Fatal(err)
	}
	site, _, _ = st.GetSite(ctx, "iad1")
	if len(site.AllowedTenants) != 1 || site.AllowedTenants[0] != federation.TenantDefault || site.ActiveJobs != 1 {
		t.Fatalf("heartbeat wiped tenants %+v", site)
	}
}
