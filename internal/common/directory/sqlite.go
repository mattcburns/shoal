// SPDX-License-Identifier: AGPL-3.0-or-later

package directory

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/mattcburns/shoal/internal/common/models"
	"github.com/mattcburns/shoal/internal/common/sqlite"
)

type SQLiteStore struct {
	db *sqlite.DB
	mu sync.Mutex
}

func NewSQLiteStore(db *sqlite.DB) (*SQLiteStore, error) {
	if db == nil || db.Writer() == nil || db.Reader() == nil {
		return nil, fmt.Errorf("directory: sqlite database is required")
	}
	return &SQLiteStore{db: db}, nil
}

func (s *SQLiteStore) ListDevices(ctx context.Context) ([]models.DeviceIdentity, error) {
	rows, err := s.db.Reader().QueryContext(ctx, `SELECT data_json FROM devices ORDER BY id`)
	if err != nil {
		return nil, fmt.Errorf("directory: list: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []models.DeviceIdentity
	for rows.Next() {
		d, err := scanDevice(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

func (s *SQLiteStore) ListDevicesPage(ctx context.Context, q ListPageQuery) (DevicePage, error) {
	limit := sqlite.ClampPageLimit(q.Limit, sqlite.DefaultPageLimit)
	after := ""
	if strings.TrimSpace(q.Cursor) != "" {
		cur, err := sqlite.DecodeCursor(q.Cursor)
		if err != nil {
			return DevicePage{}, fmt.Errorf("directory: invalid cursor: %w", err)
		}
		if len(cur.Keys) != 1 {
			return DevicePage{}, fmt.Errorf("directory: %w", sqlite.ErrInvalidCursor)
		}
		after = cur.Keys[0]
	}
	var b strings.Builder
	b.WriteString(`SELECT d.id, d.data_json FROM devices d WHERE 1=1`)
	args := make([]any, 0, 4+len(q.Labels)*2)
	if after != "" {
		b.WriteString(` AND d.id > ?`)
		args = append(args, after)
	}
	for k, v := range q.Labels {
		b.WriteString(` AND EXISTS (SELECT 1 FROM device_labels l WHERE l.device_id = d.id AND l.key = ? AND l.value = ?)`)
		args = append(args, k, v)
	}
	b.WriteString(` ORDER BY d.id ASC LIMIT ?`)
	query := b.String()
	args = append(args, limit+1)
	rows, err := s.db.Reader().QueryContext(ctx, query, args...)
	if err != nil {
		return DevicePage{}, fmt.Errorf("directory: list page: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := make([]models.DeviceIdentity, 0, limit)
	ids := make([]string, 0, limit+1)
	for rows.Next() {
		var id, raw string
		if err := rows.Scan(&id, &raw); err != nil {
			return DevicePage{}, err
		}
		var d models.DeviceIdentity
		if err := json.Unmarshal([]byte(raw), &d); err != nil {
			return DevicePage{}, fmt.Errorf("directory: decode: %w", err)
		}
		ids = append(ids, id)
		out = append(out, cloneDevice(d))
	}
	if err := rows.Err(); err != nil {
		return DevicePage{}, err
	}
	page := DevicePage{Devices: out}
	if len(out) > limit {
		page.Devices = out[:limit]
		next, err := sqlite.NextCursor(true, ids[limit-1])
		if err != nil {
			return DevicePage{}, err
		}
		page.NextCursor = next
	}
	return page, nil
}

func (s *SQLiteStore) GetDevice(ctx context.Context, id string) (models.DeviceIdentity, error) {
	id = strings.TrimSpace(id)
	row := s.db.Reader().QueryRowContext(ctx, `SELECT data_json FROM devices WHERE id = ?`, id)
	d, err := scanDevice(row)
	if errors.Is(err, sql.ErrNoRows) {
		return models.DeviceIdentity{}, fmt.Errorf("directory: get %q: %w", id, ErrNotFound)
	}
	if err != nil {
		return models.DeviceIdentity{}, fmt.Errorf("directory: get %q: %w", id, err)
	}
	return d, nil
}

func (s *SQLiteStore) UpsertDevice(ctx context.Context, d models.DeviceIdentity) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	d.Serial = strings.TrimSpace(d.Serial)
	id := strings.TrimSpace(d.ID)
	if id == "" {
		if d.Serial != "" {
			existingID, err := s.findIDBySerial(ctx, d.Serial)
			if err != nil {
				return "", err
			}
			if existingID != "" {
				id = existingID
			} else {
				id = d.Serial
			}
		} else {
			id = generateID()
		}
	}
	d.ID = id
	d = cloneDevice(d)
	if err := s.persistLocked(ctx, d); err != nil {
		return "", err
	}
	return id, nil
}

func (s *SQLiteStore) SetLifecycle(ctx context.Context, deviceKey string, state models.LifecycleState) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	id, err := s.resolveLocked(ctx, deviceKey)
	if err != nil {
		return err
	}
	if id == "" {
		return fmt.Errorf("directory: set lifecycle %q: %w", deviceKey, ErrNotFound)
	}
	d, err := s.GetDevice(ctx, id)
	if err != nil {
		return err
	}
	d.LifecycleState = state
	return s.persistLocked(ctx, d)
}

func (s *SQLiteStore) ResolveDeviceID(ctx context.Context, key string) (string, error) {
	id, err := s.resolveLocked(ctx, key)
	if err != nil {
		return "", err
	}
	if id == "" {
		return "", fmt.Errorf("directory: resolve %q: %w", key, ErrNotFound)
	}
	return id, nil
}

func (s *SQLiteStore) DeleteDevice(ctx context.Context, id string) error {
	id = strings.TrimSpace(id)
	s.mu.Lock()
	defer s.mu.Unlock()
	res, err := s.db.Writer().ExecContext(ctx, `DELETE FROM devices WHERE id = ?`, id)
	if err != nil {
		return fmt.Errorf("directory: delete %q: %w", id, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("directory: delete %q: %w", id, err)
	}
	if n == 0 {
		return fmt.Errorf("directory: delete %q: %w", id, ErrNotFound)
	}
	return nil
}

func (s *SQLiteStore) persistLocked(ctx context.Context, d models.DeviceIdentity) error {
	if d.Labels != nil {
		norm := make(map[string]string, len(d.Labels))
		for k, v := range d.Labels {
			k = strings.TrimSpace(k)
			if k == "" {
				continue
			}
			norm[k] = v
		}
		if len(norm) == 0 {
			d.Labels = nil
		} else {
			d.Labels = norm
		}
	}
	raw, err := json.Marshal(d)
	if err != nil {
		return fmt.Errorf("directory: encode: %w", err)
	}
	updated := sqlite.FormatTimestamp(time.Now())
	var serial any
	if d.Serial != "" {
		serial = d.Serial
	}
	tx, err := s.db.Writer().BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("directory: begin: %w", err)
	}
	_, err = tx.ExecContext(ctx, `
		INSERT INTO devices (id, serial, lifecycle_state, maintenance_mode, cleanup_pending, updated_at, data_json)
		VALUES (?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			serial = excluded.serial,
			lifecycle_state = excluded.lifecycle_state,
			maintenance_mode = excluded.maintenance_mode,
			cleanup_pending = excluded.cleanup_pending,
			updated_at = excluded.updated_at,
			data_json = excluded.data_json
	`, d.ID, serial, string(d.LifecycleState), boolToInt(d.MaintenanceMode), boolToInt(d.CleanupPending), updated, string(raw))
	if err != nil {
		_ = tx.Rollback()
		return fmt.Errorf("directory: upsert: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM device_labels WHERE device_id = ?`, d.ID); err != nil {
		_ = tx.Rollback()
		return fmt.Errorf("directory: clear labels: %w", err)
	}
	for k, v := range d.Labels {
		k = strings.TrimSpace(k)
		if k == "" {
			continue
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO device_labels (device_id, key, value) VALUES (?, ?, ?)`, d.ID, k, v); err != nil {
			_ = tx.Rollback()
			return fmt.Errorf("directory: write label: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("directory: commit: %w", err)
	}
	return nil
}

func (s *SQLiteStore) resolveLocked(ctx context.Context, key string) (string, error) {
	key = strings.TrimSpace(key)
	if key == "" {
		return "", nil
	}
	var id string
	err := s.db.Reader().QueryRowContext(ctx, `SELECT id FROM devices WHERE id = ?`, key).Scan(&id)
	if err == nil {
		return id, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return "", fmt.Errorf("directory: resolve id: %w", err)
	}
	if found, err := s.findIDBySerial(ctx, key); err != nil {
		return "", err
	} else if found != "" {
		return found, nil
	}
	err = s.db.Reader().QueryRowContext(ctx, `SELECT id FROM devices WHERE json_extract(data_json, '$.name') = ? ORDER BY id ASC LIMIT 1`, key).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("directory: resolve name: %w", err)
	}
	return id, nil
}

func (s *SQLiteStore) findIDBySerial(ctx context.Context, serial string) (string, error) {
	serial = strings.TrimSpace(serial)
	if serial == "" {
		return "", nil
	}
	var id string
	err := s.db.Reader().QueryRowContext(ctx, `SELECT id FROM devices WHERE serial = ?`, serial).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("directory: serial lookup: %w", err)
	}
	return id, nil
}

type deviceScanner interface {
	Scan(dest ...any) error
}

func scanDevice(sc deviceScanner) (models.DeviceIdentity, error) {
	var raw string
	if err := sc.Scan(&raw); err != nil {
		return models.DeviceIdentity{}, err
	}
	var d models.DeviceIdentity
	if err := json.Unmarshal([]byte(raw), &d); err != nil {
		return models.DeviceIdentity{}, fmt.Errorf("directory: decode: %w", err)
	}
	return cloneDevice(d), nil
}

func boolToInt(v bool) int {
	if v {
		return 1
	}
	return 0
}

var _ Store = (*SQLiteStore)(nil)
