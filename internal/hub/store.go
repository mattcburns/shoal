// SPDX-License-Identifier: AGPL-3.0-or-later

// Package hub is the single-tenant regional control plane.
// Postgres is the production read model. Tests use the memory store.
// The site stays on bbolt. This package does not open state.db.
package hub

import (
	"context"
	"errors"
	"sort"
	"strings"
	"time"

	"github.com/mattcburns/shoal/internal/federation"
)

var errNotFound = errors.New("not found")

// Site is one connected facility.
type Site struct {
	ID             string
	RegionID       string
	TenantID       string
	Version        string
	Draining       bool
	ActiveJobs     int
	LatestSeq      uint64
	AckedSeq       uint64
	Connected      bool
	UpdatedAt      time.Time
	AllowedTenants []string
}

// CatalogEntry is one signed bundle row. The signature covers id, version,
// sha256, and url. The blob stays at URL; the hub does not fetch it.
type CatalogEntry struct {
	ID        string
	Version   string
	URL       string
	SHA256    string
	Signature string
	TenantID  string
	CreatedAt time.Time
}

// Job is the projected lifecycle of one site job.
type Job struct {
	ID         string
	DeviceID   string
	SiteID     string
	TenantID   string
	State      string
	Intent     string
	Summary    string
	UpdatedSeq uint64
	UpdatedAt  time.Time
}

// DeviceFilter selects hub inventory.
type DeviceFilter struct {
	SiteID          string
	RegionID        string
	TenantID        string
	LifecycleState  string
	Tag             string
	MaintenanceMode *bool
}

// JobFilter selects projected jobs.
type JobFilter struct {
	SiteID   string
	DeviceID string
	TenantID string
}

// Store is the hub read model. Memory and Postgres both implement it.
type Store interface {
	UpsertSite(ctx context.Context, s Site) error
	SetConnected(ctx context.Context, siteID string, connected bool) error
	GetSite(ctx context.Context, siteID string) (Site, bool, error)
	AckSite(ctx context.Context, siteID string, seq uint64) error

	UpsertDevice(ctx context.Context, d federation.Device) error
	GetDevice(ctx context.Context, id string) (federation.Device, bool, error)
	ListDevices(ctx context.Context, f DeviceFilter) ([]federation.Device, error)

	UpsertJob(ctx context.Context, j Job) error
	GetJob(ctx context.Context, id string) (Job, bool, error)
	ListJobs(ctx context.Context, f JobFilter) ([]Job, error)

	PutCatalog(ctx context.Context, e CatalogEntry) error
	ListCatalog(ctx context.Context) ([]CatalogEntry, error)
}

func filterDevices(in []federation.Device, f DeviceFilter) []federation.Device {
	out := make([]federation.Device, 0, len(in))
	for _, d := range in {
		if f.SiteID != "" && d.SiteID != f.SiteID {
			continue
		}
		if f.RegionID != "" && d.RegionID != f.RegionID {
			continue
		}
		if f.TenantID != "" && d.TenantID != f.TenantID {
			continue
		}
		if f.LifecycleState != "" && !strings.EqualFold(d.LifecycleState, f.LifecycleState) {
			continue
		}
		if f.MaintenanceMode != nil && d.MaintenanceMode != *f.MaintenanceMode {
			continue
		}
		if f.Tag != "" && !tagMatch(d.HardwareTags, f.Tag) {
			continue
		}
		out = append(out, d)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

func tagMatch(tags []string, q string) bool {
	for _, t := range tags {
		if strings.Contains(t, q) {
			return true
		}
	}
	return false
}

func filterJobs(in []Job, f JobFilter) []Job {
	out := make([]Job, 0, len(in))
	for _, j := range in {
		if f.SiteID != "" && j.SiteID != f.SiteID {
			continue
		}
		if f.DeviceID != "" && j.DeviceID != f.DeviceID {
			continue
		}
		if f.TenantID != "" && j.TenantID != f.TenantID {
			continue
		}
		out = append(out, j)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

func cloneStrings(in []string) []string {
	if in == nil {
		return nil
	}
	out := make([]string, len(in))
	copy(out, in)
	return out
}

func cloneTags(in []string) []string {
	if in == nil {
		return nil
	}
	out := make([]string, len(in))
	copy(out, in)
	return out
}

func unionTags(a, b []string) []string {
	seen := map[string]struct{}{}
	var out []string
	for _, s := range append(append([]string{}, a...), b...) {
		s = strings.TrimSpace(s)
		if s == "" {
			continue
		}
		if _, ok := seen[s]; ok {
			continue
		}
		seen[s] = struct{}{}
		out = append(out, s)
	}
	sort.Strings(out)
	return out
}
