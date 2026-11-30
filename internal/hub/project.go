// SPDX-License-Identifier: AGPL-3.0-or-later

package hub

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/mattcburns/shoal/internal/federation"
)

// Update is one projection batch from a site control stream.
type Update struct {
	SiteID         string
	RegionID       string
	Version        string
	Connected      *bool
	Draining       *bool
	ActiveJobs     *int
	LatestSeq      uint64
	Events         []federation.Event
	Devices        []federation.Device
	AllowedTenants []string
	SetTenants     bool
}

// Apply merges a control-stream batch into the read model.
// A non-empty device tenant is kept. An empty tenant becomes default.
// When the site has an allowed-tenant list, devices outside it are skipped.
// Job state does not move backward in seq. An empty event list does not
// change the export cursor. Call AckSite with the last event seq after
// Apply returns. A nil AllowedTenants on the loaded site is left alone
// unless SetTenants is true, so a heartbeat does not wipe the cert list.
func Apply(ctx context.Context, st Store, u Update) error {
	if strings.TrimSpace(u.SiteID) == "" {
		return errors.New("hub: site_id is required")
	}
	cur, ok, err := st.GetSite(ctx, u.SiteID)
	if err != nil {
		return err
	}
	if !ok {
		cur = Site{ID: u.SiteID, TenantID: federation.TenantDefault}
	}
	cur.ID = u.SiteID
	if strings.TrimSpace(cur.TenantID) == "" {
		cur.TenantID = federation.TenantDefault
	}
	if u.SetTenants {
		cur.AllowedTenants = cloneStrings(u.AllowedTenants)
	}
	if u.RegionID != "" {
		cur.RegionID = u.RegionID
	}
	if u.Version != "" {
		cur.Version = u.Version
	}
	if u.Connected != nil {
		cur.Connected = *u.Connected
	}
	if u.Draining != nil {
		cur.Draining = *u.Draining
	}
	if u.ActiveJobs != nil {
		cur.ActiveJobs = *u.ActiveJobs
	}
	if u.LatestSeq > cur.LatestSeq {
		cur.LatestSeq = u.LatestSeq
	}
	cur.UpdatedAt = time.Now().UTC()
	if err := st.UpsertSite(ctx, cur); err != nil {
		return err
	}
	for _, d := range u.Devices {
		if strings.TrimSpace(d.ID) == "" {
			continue
		}
		prev, exists, err := st.GetDevice(ctx, d.ID)
		if err != nil {
			return err
		}
		d.SiteID = u.SiteID
		d.TenantID = fillTenant(d.TenantID)
		if !tenantAllowed(cur.AllowedTenants, d.TenantID) {
			continue
		}
		if d.RegionID == "" {
			d.RegionID = cur.RegionID
		}
		if exists {
			d.HardwareTags = unionTags(prev.HardwareTags, d.HardwareTags)
		} else {
			d.HardwareTags = unionTags(nil, d.HardwareTags)
		}
		if err := st.UpsertDevice(ctx, d); err != nil {
			return err
		}
	}
	for _, ev := range u.Events {
		if ev.Seq > cur.LatestSeq {
			cur.LatestSeq = ev.Seq
		}
		if err := applyEvent(ctx, st, u.SiteID, cur.RegionID, cur.AllowedTenants, ev); err != nil {
			return err
		}
	}
	if len(u.Events) > 0 {
		cur.UpdatedAt = time.Now().UTC()
		if err := st.UpsertSite(ctx, cur); err != nil {
			return err
		}
	}
	return nil
}

func applyEvent(ctx context.Context, st Store, siteID, region string, allowed []string, ev federation.Event) error {
	tenant := strings.TrimSpace(ev.TenantID)
	if id := strings.TrimSpace(ev.DeviceID); id != "" {
		prev, exists, err := st.GetDevice(ctx, id)
		if err != nil {
			return err
		}
		if tenant == "" && exists {
			tenant = strings.TrimSpace(prev.TenantID)
		}
		tenant = fillTenant(tenant)
		if !tenantAllowed(allowed, tenant) {
			return nil
		}
		if !exists {
			prev = federation.Device{ID: id, SiteID: siteID, RegionID: region}
		}
		prev.SiteID = siteID
		prev.TenantID = tenant
		if prev.RegionID == "" {
			prev.RegionID = region
		}
		if tags := stringList(ev.Data["fingerprint_tags"]); len(tags) > 0 {
			prev.HardwareTags = unionTags(prev.HardwareTags, tags)
		}
		if err := st.UpsertDevice(ctx, prev); err != nil {
			return err
		}
	}
	state, ok := jobState(ev.Type)
	if !ok || strings.TrimSpace(ev.JobID) == "" {
		return nil
	}
	if tenant == "" && ev.DeviceID != "" {
		if d, ok, err := st.GetDevice(ctx, ev.DeviceID); err != nil {
			return err
		} else if ok {
			tenant = strings.TrimSpace(d.TenantID)
		}
	}
	tenant = fillTenant(tenant)
	if !tenantAllowed(allowed, tenant) {
		return nil
	}
	prev, exists, err := st.GetJob(ctx, ev.JobID)
	if err != nil {
		return err
	}
	if exists && prev.UpdatedSeq > ev.Seq {
		return nil
	}
	if !exists {
		prev = Job{ID: ev.JobID}
	}
	prev.SiteID = siteID
	prev.TenantID = tenant
	if ev.DeviceID != "" {
		prev.DeviceID = ev.DeviceID
	}
	prev.State = state
	if ev.Summary != "" {
		prev.Summary = ev.Summary
	}
	prev.UpdatedSeq = ev.Seq
	prev.UpdatedAt = time.Now().UTC()
	return st.UpsertJob(ctx, prev)
}

func fillTenant(tenant string) string {
	tenant = strings.TrimSpace(tenant)
	if tenant == "" {
		return federation.TenantDefault
	}
	return tenant
}

func tenantAllowed(allowed []string, tenant string) bool {
	if len(allowed) == 0 {
		return true
	}
	for _, a := range allowed {
		if a == tenant {
			return true
		}
	}
	return false
}

func jobState(eventType string) (string, bool) {
	switch eventType {
	case "lease.acquired":
		return "active", true
	case "job.completed":
		return "completed", true
	case "job.canceled":
		return "canceled", true
	case "job.failed":
		return "failed", true
	case "plan.awaiting_approval":
		return "awaiting_approval", true
	default:
		return "", false
	}
}

func stringList(v any) []string {
	switch t := v.(type) {
	case []string:
		return t
	case []any:
		var out []string
		for _, item := range t {
			s, ok := item.(string)
			if ok && strings.TrimSpace(s) != "" {
				out = append(out, s)
			}
		}
		return out
	default:
		return nil
	}
}
