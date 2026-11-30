// SPDX-License-Identifier: AGPL-3.0-or-later

package hub

import (
	"context"
	"sort"
	"sync"
	"time"

	"github.com/mattcburns/shoal/internal/federation"
)

// Mem is the in-process read model used by tests and by an in-process hub
// that has no Postgres DSN.
type Mem struct {
	mu      sync.Mutex
	sites   map[string]Site
	devices map[string]federation.Device
	jobs    map[string]Job
	catalog map[string]CatalogEntry
}

// NewMem returns an empty memory store.
func NewMem() *Mem {
	return &Mem{
		sites:   map[string]Site{},
		devices: map[string]federation.Device{},
		jobs:    map[string]Job{},
		catalog: map[string]CatalogEntry{},
	}
}

func (m *Mem) UpsertSite(_ context.Context, s Site) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if s.UpdatedAt.IsZero() {
		s.UpdatedAt = time.Now().UTC()
	}
	s.AllowedTenants = cloneStrings(s.AllowedTenants)
	m.sites[s.ID] = s
	return nil
}

func (m *Mem) SetConnected(_ context.Context, siteID string, connected bool) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	s, ok := m.sites[siteID]
	if !ok {
		return nil
	}
	s.Connected = connected
	s.UpdatedAt = time.Now().UTC()
	m.sites[siteID] = s
	return nil
}

func (m *Mem) GetSite(_ context.Context, siteID string) (Site, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s, ok := m.sites[siteID]
	if ok {
		s.AllowedTenants = cloneStrings(s.AllowedTenants)
	}
	return s, ok, nil
}

func (m *Mem) AckSite(_ context.Context, siteID string, seq uint64) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	s, ok := m.sites[siteID]
	if !ok {
		return errNotFound
	}
	if seq > s.AckedSeq {
		s.AckedSeq = seq
		s.UpdatedAt = time.Now().UTC()
		m.sites[siteID] = s
	}
	return nil
}

func (m *Mem) UpsertDevice(_ context.Context, d federation.Device) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	d.HardwareTags = cloneTags(d.HardwareTags)
	m.devices[d.ID] = d
	return nil
}

func (m *Mem) GetDevice(_ context.Context, id string) (federation.Device, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	d, ok := m.devices[id]
	if ok {
		d.HardwareTags = cloneTags(d.HardwareTags)
	}
	return d, ok, nil
}

func (m *Mem) ListDevices(_ context.Context, f DeviceFilter) ([]federation.Device, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	all := make([]federation.Device, 0, len(m.devices))
	for _, d := range m.devices {
		d.HardwareTags = cloneTags(d.HardwareTags)
		all = append(all, d)
	}
	return filterDevices(all, f), nil
}

func (m *Mem) UpsertJob(_ context.Context, j Job) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if j.UpdatedAt.IsZero() {
		j.UpdatedAt = time.Now().UTC()
	}
	m.jobs[j.ID] = j
	return nil
}

func (m *Mem) GetJob(_ context.Context, id string) (Job, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	j, ok := m.jobs[id]
	return j, ok, nil
}

func (m *Mem) ListJobs(_ context.Context, f JobFilter) ([]Job, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	all := make([]Job, 0, len(m.jobs))
	for _, j := range m.jobs {
		all = append(all, j)
	}
	return filterJobs(all, f), nil
}

func catalogKey(id, version string) string { return id + "\x00" + version }

func (m *Mem) PutCatalog(_ context.Context, e CatalogEntry) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if e.CreatedAt.IsZero() {
		e.CreatedAt = time.Now().UTC()
	}
	m.catalog[catalogKey(e.ID, e.Version)] = e
	return nil
}

func (m *Mem) ListCatalog(_ context.Context) ([]CatalogEntry, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]CatalogEntry, 0, len(m.catalog))
	for _, e := range m.catalog {
		out = append(out, e)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].ID == out[j].ID {
			return out[i].Version < out[j].Version
		}
		return out[i].ID < out[j].ID
	})
	return out, nil
}
