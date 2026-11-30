// SPDX-License-Identifier: AGPL-3.0-or-later

package hub

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/mattcburns/shoal/internal/federation"
)

func TestPostgresRoundTrip(t *testing.T) {
	dsn := os.Getenv("SHOAL_TEST_POSTGRES_DSN")
	if dsn == "" {
		t.Skip("SHOAL_TEST_POSTGRES_DSN not set")
	}
	ctx := context.Background()
	st, err := OpenPostgres(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	siteID := "pg" + time.Now().UTC().Format("20060102150405")
	t.Cleanup(func() {
		_, _ = st.db.ExecContext(context.Background(), `DELETE FROM jobs WHERE site_id=$1`, siteID)
		_, _ = st.db.ExecContext(context.Background(), `DELETE FROM devices WHERE site_id=$1`, siteID)
		_, _ = st.db.ExecContext(context.Background(), `DELETE FROM sites WHERE site_id=$1`, siteID)
		_, _ = st.db.ExecContext(context.Background(), `DELETE FROM catalog WHERE id=$1`, siteID+"-cat")
	})
	connected := true
	if err := Apply(ctx, st, Update{
		SiteID:    siteID,
		RegionID:  "us-east",
		Version:   "0.8.0",
		Connected: &connected,
		Devices: []federation.Device{{
			ID:            siteID + "-dev",
			Name:          "pg-node",
			CredentialRef: "cred-ref-pg",
			HardwareTags:  []string{"pci:10de:1"},
		}},
		Events: []federation.Event{{
			Seq: 7, DeviceID: siteID + "-dev", JobID: siteID + "-job",
			Type: "lease.acquired", Summary: "pg lease",
		}},
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.AckSite(ctx, siteID, 7); err != nil {
		t.Fatal(err)
	}
	if err := st.AckSite(ctx, siteID, 3); err != nil {
		t.Fatal(err)
	}
	got, ok, err := st.GetSite(ctx, siteID)
	if err != nil || !ok || got.AckedSeq != 7 || !got.Connected {
		t.Fatalf("%+v ok=%v err=%v", got, ok, err)
	}
	draining := false
	jobs := 0
	if err := Apply(ctx, st, Update{SiteID: siteID, Draining: &draining, ActiveJobs: &jobs}); err != nil {
		t.Fatal(err)
	}
	got, _, err = st.GetSite(ctx, siteID)
	if err != nil || got.AckedSeq != 7 || len(got.AllowedTenants) != 1 || got.AllowedTenants[0] != federation.TenantDefault {
		t.Fatalf("heartbeat %+v err=%v", got, err)
	}
	if err := st.PutCatalog(ctx, CatalogEntry{
		ID: siteID + "-cat", Version: "1", URL: "https://example.com/b.tar.gz",
		SHA256: "ab", Signature: "sig", TenantID: federation.TenantDefault,
	}); err != nil {
		t.Fatal(err)
	}
	cats, err := st.ListCatalog(ctx)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, c := range cats {
		if c.ID == siteID+"-cat" && c.Signature == "sig" {
			found = true
		}
	}
	if !found {
		t.Fatal("catalog row missing")
	}
	dev, ok, err := st.GetDevice(ctx, siteID+"-dev")
	if err != nil || !ok || dev.CredentialRef != "cred-ref-pg" || dev.TenantID != federation.TenantDefault {
		t.Fatalf("%+v", dev)
	}
	list, err := st.ListDevices(ctx, DeviceFilter{SiteID: siteID, Tag: "pci:10de"})
	if err != nil || len(list) != 1 {
		t.Fatalf("%v %+v", err, list)
	}
	job, ok, err := st.GetJob(ctx, siteID+"-job")
	if err != nil || !ok || job.State != "active" {
		t.Fatalf("%+v", job)
	}
}
