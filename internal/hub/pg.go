// SPDX-License-Identifier: AGPL-3.0-or-later

package hub

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib"
	"github.com/mattcburns/shoal/internal/federation"
)

// PG is the Postgres read model. Site kernels do not use it.
type PG struct {
	db *sql.DB
}

// OpenPostgres opens a Postgres database and creates tables if needed.
func OpenPostgres(ctx context.Context, dsn string) (*PG, error) {
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(8)
	db.SetConnMaxLifetime(30 * time.Minute)
	if err := db.PingContext(ctx); err != nil {
		_ = db.Close()
		return nil, err
	}
	p := &PG{db: db}
	if err := p.migrate(ctx); err != nil {
		_ = db.Close()
		return nil, err
	}
	return p, nil
}

// Close releases the pool.
func (p *PG) Close() error { return p.db.Close() }

func (p *PG) migrate(ctx context.Context) error {
	const schema = `
CREATE TABLE IF NOT EXISTS sites (
  site_id TEXT PRIMARY KEY,
  region_id TEXT NOT NULL DEFAULT '',
  tenant_id TEXT NOT NULL DEFAULT 'default',
  shoal_version TEXT NOT NULL DEFAULT '',
  draining BOOLEAN NOT NULL DEFAULT FALSE,
  active_jobs INTEGER NOT NULL DEFAULT 0,
  latest_seq BIGINT NOT NULL DEFAULT 0,
  acked_seq BIGINT NOT NULL DEFAULT 0,
  connected BOOLEAN NOT NULL DEFAULT FALSE,
  updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
  allowed_tenants TEXT NOT NULL DEFAULT '["default"]'
);
ALTER TABLE sites ADD COLUMN IF NOT EXISTS allowed_tenants TEXT NOT NULL DEFAULT '["default"]';
CREATE TABLE IF NOT EXISTS catalog (
  id TEXT NOT NULL,
  version TEXT NOT NULL,
  url TEXT NOT NULL,
  sha256 TEXT NOT NULL,
  signature TEXT NOT NULL,
  tenant_id TEXT NOT NULL DEFAULT '',
  created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
  PRIMARY KEY (id, version)
);
CREATE TABLE IF NOT EXISTS devices (
  device_id TEXT PRIMARY KEY,
  site_id TEXT NOT NULL,
  tenant_id TEXT NOT NULL DEFAULT 'default',
  name TEXT NOT NULL DEFAULT '',
  serial TEXT NOT NULL DEFAULT '',
  vendor TEXT NOT NULL DEFAULT '',
  model TEXT NOT NULL DEFAULT '',
  lifecycle_state TEXT NOT NULL DEFAULT '',
  maintenance_mode BOOLEAN NOT NULL DEFAULT FALSE,
  cleanup_pending BOOLEAN NOT NULL DEFAULT FALSE,
  credential_ref TEXT NOT NULL DEFAULT '',
  bmc_ip TEXT NOT NULL DEFAULT '',
  hardware_tags TEXT NOT NULL DEFAULT '[]',
  region_id TEXT NOT NULL DEFAULT '',
  updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE TABLE IF NOT EXISTS jobs (
  job_id TEXT PRIMARY KEY,
  device_id TEXT NOT NULL DEFAULT '',
  site_id TEXT NOT NULL,
  tenant_id TEXT NOT NULL DEFAULT 'default',
  state TEXT NOT NULL DEFAULT '',
  intent TEXT NOT NULL DEFAULT '',
  summary TEXT NOT NULL DEFAULT '',
  updated_seq BIGINT NOT NULL DEFAULT 0,
  updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);`
	_, err := p.db.ExecContext(ctx, schema)
	return err
}

func (p *PG) UpsertSite(ctx context.Context, s Site) error {
	if s.UpdatedAt.IsZero() {
		s.UpdatedAt = time.Now().UTC()
	}
	var tenants any
	if s.AllowedTenants != nil {
		b, err := json.Marshal(s.AllowedTenants)
		if err != nil {
			return err
		}
		tenants = string(b)
	}
	_, err := p.db.ExecContext(ctx, `
INSERT INTO sites (
  site_id, region_id, tenant_id, shoal_version, draining, active_jobs,
  latest_seq, acked_seq, connected, updated_at, allowed_tenants
) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10, COALESCE($11::text, '["default"]'))
ON CONFLICT (site_id) DO UPDATE SET
  region_id = EXCLUDED.region_id,
  tenant_id = EXCLUDED.tenant_id,
  shoal_version = EXCLUDED.shoal_version,
  draining = EXCLUDED.draining,
  active_jobs = EXCLUDED.active_jobs,
  latest_seq = GREATEST(sites.latest_seq, EXCLUDED.latest_seq),
  connected = EXCLUDED.connected,
  updated_at = EXCLUDED.updated_at,
  allowed_tenants = CASE WHEN $11::text IS NULL THEN sites.allowed_tenants ELSE $11::text END`,
		s.ID, s.RegionID, s.TenantID, s.Version, s.Draining, s.ActiveJobs,
		int64(s.LatestSeq), int64(s.AckedSeq), s.Connected, s.UpdatedAt.UTC(), tenants)
	return err
}

func (p *PG) SetConnected(ctx context.Context, siteID string, connected bool) error {
	_, err := p.db.ExecContext(ctx, `UPDATE sites SET connected=$2, updated_at=$3 WHERE site_id=$1`,
		siteID, connected, time.Now().UTC())
	return err
}

func (p *PG) GetSite(ctx context.Context, siteID string) (Site, bool, error) {
	row := p.db.QueryRowContext(ctx, `
SELECT site_id, region_id, tenant_id, shoal_version, draining, active_jobs,
       latest_seq, acked_seq, connected, updated_at, allowed_tenants
FROM sites WHERE site_id=$1`, siteID)
	var s Site
	var latest, acked int64
	var allowed string
	err := row.Scan(&s.ID, &s.RegionID, &s.TenantID, &s.Version, &s.Draining, &s.ActiveJobs,
		&latest, &acked, &s.Connected, &s.UpdatedAt, &allowed)
	if errors.Is(err, sql.ErrNoRows) {
		return Site{}, false, nil
	}
	if err != nil {
		return Site{}, false, err
	}
	s.LatestSeq = uint64(latest)
	s.AckedSeq = uint64(acked)
	if allowed != "" {
		if err := json.Unmarshal([]byte(allowed), &s.AllowedTenants); err != nil {
			return Site{}, false, fmt.Errorf("hub: allowed_tenants: %w", err)
		}
	}
	return s, true, nil
}

func (p *PG) AckSite(ctx context.Context, siteID string, seq uint64) error {
	res, err := p.db.ExecContext(ctx, `
UPDATE sites SET acked_seq = GREATEST(acked_seq, $2), updated_at=$3 WHERE site_id=$1`,
		siteID, int64(seq), time.Now().UTC())
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return errNotFound
	}
	return nil
}

func (p *PG) UpsertDevice(ctx context.Context, d federation.Device) error {
	tags, err := json.Marshal(d.HardwareTags)
	if err != nil {
		return err
	}
	if d.HardwareTags == nil {
		tags = []byte("[]")
	}
	_, err = p.db.ExecContext(ctx, `
INSERT INTO devices (
  device_id, site_id, tenant_id, name, serial, vendor, model, lifecycle_state,
  maintenance_mode, cleanup_pending, credential_ref, bmc_ip, hardware_tags, region_id, updated_at
) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15)
ON CONFLICT (device_id) DO UPDATE SET
  site_id=EXCLUDED.site_id,
  tenant_id=EXCLUDED.tenant_id,
  name=EXCLUDED.name,
  serial=EXCLUDED.serial,
  vendor=EXCLUDED.vendor,
  model=EXCLUDED.model,
  lifecycle_state=EXCLUDED.lifecycle_state,
  maintenance_mode=EXCLUDED.maintenance_mode,
  cleanup_pending=EXCLUDED.cleanup_pending,
  credential_ref=EXCLUDED.credential_ref,
  bmc_ip=EXCLUDED.bmc_ip,
  hardware_tags=EXCLUDED.hardware_tags,
  region_id=EXCLUDED.region_id,
  updated_at=EXCLUDED.updated_at`,
		d.ID, d.SiteID, d.TenantID, d.Name, d.Serial, d.Vendor, d.Model, d.LifecycleState,
		d.MaintenanceMode, d.CleanupPending, d.CredentialRef, d.BMCIP, string(tags), d.RegionID, time.Now().UTC())
	return err
}

func (p *PG) GetDevice(ctx context.Context, id string) (federation.Device, bool, error) {
	row := p.db.QueryRowContext(ctx, `
SELECT device_id, site_id, tenant_id, name, serial, vendor, model, lifecycle_state,
       maintenance_mode, cleanup_pending, credential_ref, bmc_ip, hardware_tags, region_id
FROM devices WHERE device_id=$1`, id)
	d, err := scanDevice(row)
	if errors.Is(err, sql.ErrNoRows) {
		return federation.Device{}, false, nil
	}
	if err != nil {
		return federation.Device{}, false, err
	}
	return d, true, nil
}

func (p *PG) ListDevices(ctx context.Context, f DeviceFilter) ([]federation.Device, error) {
	rows, err := p.db.QueryContext(ctx, `
SELECT device_id, site_id, tenant_id, name, serial, vendor, model, lifecycle_state,
       maintenance_mode, cleanup_pending, credential_ref, bmc_ip, hardware_tags, region_id
FROM devices`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var all []federation.Device
	for rows.Next() {
		d, err := scanDevice(rows)
		if err != nil {
			return nil, err
		}
		all = append(all, d)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return filterDevices(all, f), nil
}

type scanner interface {
	Scan(dest ...any) error
}

func scanDevice(s scanner) (federation.Device, error) {
	var d federation.Device
	var tags string
	err := s.Scan(&d.ID, &d.SiteID, &d.TenantID, &d.Name, &d.Serial, &d.Vendor, &d.Model, &d.LifecycleState,
		&d.MaintenanceMode, &d.CleanupPending, &d.CredentialRef, &d.BMCIP, &tags, &d.RegionID)
	if err != nil {
		return federation.Device{}, err
	}
	if tags != "" {
		if err := json.Unmarshal([]byte(tags), &d.HardwareTags); err != nil {
			return federation.Device{}, fmt.Errorf("hub: hardware_tags: %w", err)
		}
	}
	return d, nil
}

func (p *PG) UpsertJob(ctx context.Context, j Job) error {
	if j.UpdatedAt.IsZero() {
		j.UpdatedAt = time.Now().UTC()
	}
	_, err := p.db.ExecContext(ctx, `
INSERT INTO jobs (
  job_id, device_id, site_id, tenant_id, state, intent, summary, updated_seq, updated_at
) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9)
ON CONFLICT (job_id) DO UPDATE SET
  device_id=EXCLUDED.device_id,
  site_id=EXCLUDED.site_id,
  tenant_id=EXCLUDED.tenant_id,
  state=EXCLUDED.state,
  intent=EXCLUDED.intent,
  summary=EXCLUDED.summary,
  updated_seq=EXCLUDED.updated_seq,
  updated_at=EXCLUDED.updated_at`,
		j.ID, j.DeviceID, j.SiteID, j.TenantID, j.State, j.Intent, j.Summary, int64(j.UpdatedSeq), j.UpdatedAt.UTC())
	return err
}

func (p *PG) GetJob(ctx context.Context, id string) (Job, bool, error) {
	row := p.db.QueryRowContext(ctx, `
SELECT job_id, device_id, site_id, tenant_id, state, intent, summary, updated_seq, updated_at
FROM jobs WHERE job_id=$1`, id)
	j, err := scanJob(row)
	if errors.Is(err, sql.ErrNoRows) {
		return Job{}, false, nil
	}
	if err != nil {
		return Job{}, false, err
	}
	return j, true, nil
}

func (p *PG) ListJobs(ctx context.Context, f JobFilter) ([]Job, error) {
	rows, err := p.db.QueryContext(ctx, `
SELECT job_id, device_id, site_id, tenant_id, state, intent, summary, updated_seq, updated_at
FROM jobs`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var all []Job
	for rows.Next() {
		j, err := scanJob(rows)
		if err != nil {
			return nil, err
		}
		all = append(all, j)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return filterJobs(all, f), nil
}

func (p *PG) PutCatalog(ctx context.Context, e CatalogEntry) error {
	if e.CreatedAt.IsZero() {
		e.CreatedAt = time.Now().UTC()
	}
	_, err := p.db.ExecContext(ctx, `
INSERT INTO catalog (id, version, url, sha256, signature, tenant_id, created_at)
VALUES ($1,$2,$3,$4,$5,$6,$7)
ON CONFLICT (id, version) DO UPDATE SET
  url = EXCLUDED.url,
  sha256 = EXCLUDED.sha256,
  signature = EXCLUDED.signature,
  tenant_id = EXCLUDED.tenant_id,
  created_at = EXCLUDED.created_at`,
		e.ID, e.Version, e.URL, e.SHA256, e.Signature, e.TenantID, e.CreatedAt.UTC())
	return err
}

func (p *PG) ListCatalog(ctx context.Context) ([]CatalogEntry, error) {
	rows, err := p.db.QueryContext(ctx, `
SELECT id, version, url, sha256, signature, tenant_id, created_at
FROM catalog ORDER BY id, version`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []CatalogEntry
	for rows.Next() {
		var e CatalogEntry
		if err := rows.Scan(&e.ID, &e.Version, &e.URL, &e.SHA256, &e.Signature, &e.TenantID, &e.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

func scanJob(s scanner) (Job, error) {
	var j Job
	var seq int64
	err := s.Scan(&j.ID, &j.DeviceID, &j.SiteID, &j.TenantID, &j.State, &j.Intent, &j.Summary, &seq, &j.UpdatedAt)
	if err != nil {
		return Job{}, err
	}
	j.UpdatedSeq = uint64(seq)
	return j, nil
}
