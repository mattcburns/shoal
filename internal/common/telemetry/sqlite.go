// SPDX-License-Identifier: AGPL-3.0-or-later

package telemetry

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"sort"
	"time"

	"github.com/mattcburns/shoal/internal/common/models"
	"github.com/mattcburns/shoal/internal/common/sqlite"
	"github.com/mattcburns/shoal/internal/common/validate"
)

type SQLiteStore struct {
	db *sqlite.DB
}

func NewSQLiteStore(db *sqlite.DB) (*SQLiteStore, error) {
	if db == nil || db.Writer() == nil || db.Reader() == nil {
		return nil, fmt.Errorf("telemetry: sqlite database is required")
	}
	return &SQLiteStore{db: db}, nil
}

func (s *SQLiteStore) WriteEvent(ctx context.Context, e models.NormalizedEvent) error {
	if err := validate.NormalizedEvent(e); err != nil {
		return err
	}
	if e.Timestamp.IsZero() {
		e.Timestamp = time.Now().UTC()
	} else {
		e.Timestamp = e.Timestamp.UTC()
	}
	if e.ID == "" {
		e.ID = newID()
	}
	e.Raw = nil
	raw, err := json.Marshal(e)
	if err != nil {
		return fmt.Errorf("telemetry: encode event: %w", err)
	}
	_, err = s.db.Writer().ExecContext(ctx, `
		INSERT INTO telemetry_sel (device_id, entry_key, ts, data_json) VALUES (?, ?, ?, ?)
		ON CONFLICT(device_id, entry_key) DO UPDATE SET ts = excluded.ts, data_json = excluded.data_json
	`, e.DeviceID, e.ID, sqlite.FormatTimestamp(e.Timestamp), string(raw))
	if err != nil {
		return fmt.Errorf("telemetry: write event: %w", err)
	}
	return nil
}

func (s *SQLiteStore) WriteSensor(ctx context.Context, r SensorReading) error {
	if r.DeviceID == "" {
		return fmt.Errorf("telemetry: sensor device_id required")
	}
	if r.Sensor == "" {
		return fmt.Errorf("telemetry: sensor name required")
	}
	if r.TS.IsZero() {
		r.TS = time.Now().UTC()
	} else {
		r.TS = r.TS.UTC()
	}
	raw, err := json.Marshal(r)
	if err != nil {
		return fmt.Errorf("telemetry: encode sensor: %w", err)
	}
	ts := sqlite.FormatTimestamp(r.TS)
	tx, err := s.db.Writer().BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("telemetry: begin sensor: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO telemetry_sensors_latest (device_id, sensor, ts, data_json) VALUES (?, ?, ?, ?)
		ON CONFLICT(device_id, sensor) DO UPDATE SET ts = excluded.ts, data_json = excluded.data_json
	`, r.DeviceID, r.Sensor, ts, string(raw)); err != nil {
		_ = tx.Rollback()
		return fmt.Errorf("telemetry: write sensor latest: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO telemetry_sensors_history (device_id, ts, data_json) VALUES (?, ?, ?)
	`, r.DeviceID, ts, string(raw)); err != nil {
		_ = tx.Rollback()
		return fmt.Errorf("telemetry: write sensor history: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("telemetry: commit sensor: %w", err)
	}
	return nil
}

func (s *SQLiteStore) WritePower(ctx context.Context, r PowerReading) error {
	if r.DeviceID == "" {
		return fmt.Errorf("telemetry: power device_id required")
	}
	if r.PowerState == "" {
		return fmt.Errorf("telemetry: power_state required")
	}
	if r.TS.IsZero() {
		r.TS = time.Now().UTC()
	} else {
		r.TS = r.TS.UTC()
	}
	raw, err := json.Marshal(r)
	if err != nil {
		return fmt.Errorf("telemetry: encode power: %w", err)
	}
	_, err = s.db.Writer().ExecContext(ctx, `
		INSERT INTO telemetry_power (device_id, ts, data_json) VALUES (?, ?, ?)
		ON CONFLICT(device_id) DO UPDATE SET ts = excluded.ts, data_json = excluded.data_json
	`, r.DeviceID, sqlite.FormatTimestamp(r.TS), string(raw))
	if err != nil {
		return fmt.Errorf("telemetry: write power: %w", err)
	}
	return nil
}

func (s *SQLiteStore) WriteFirmware(ctx context.Context, c FirmwareComponent) error {
	if c.DeviceID == "" {
		return fmt.Errorf("telemetry: firmware device_id required")
	}
	if c.ID == "" && c.Name == "" {
		return fmt.Errorf("telemetry: firmware id or name required")
	}
	if c.TS.IsZero() {
		c.TS = time.Now().UTC()
	} else {
		c.TS = c.TS.UTC()
	}
	id := c.ID
	if id == "" {
		id = c.Name
	}
	raw, err := json.Marshal(c)
	if err != nil {
		return fmt.Errorf("telemetry: encode firmware: %w", err)
	}
	_, err = s.db.Writer().ExecContext(ctx, `
		INSERT INTO telemetry_firmware_latest (device_id, component_id, ts, data_json) VALUES (?, ?, ?, ?)
		ON CONFLICT(device_id, component_id) DO UPDATE SET ts = excluded.ts, data_json = excluded.data_json
	`, c.DeviceID, id, sqlite.FormatTimestamp(c.TS), string(raw))
	if err != nil {
		return fmt.Errorf("telemetry: write firmware: %w", err)
	}
	return nil
}

func (s *SQLiteStore) WriteInventory(ctx context.Context, snap InventorySnapshot) error {
	if snap.DeviceID == "" {
		return fmt.Errorf("telemetry: inventory device_id required")
	}
	if snap.Kind == "" {
		return fmt.Errorf("telemetry: inventory kind required")
	}
	if snap.TS.IsZero() {
		snap.TS = time.Now().UTC()
	} else {
		snap.TS = snap.TS.UTC()
	}
	if snap.Data == nil {
		snap.Data = map[string]any{}
	}
	raw, err := json.Marshal(snap)
	if err != nil {
		return fmt.Errorf("telemetry: encode inventory: %w", err)
	}
	_, err = s.db.Writer().ExecContext(ctx, `
		INSERT INTO telemetry_inventory_latest (device_id, kind, ts, data_json) VALUES (?, ?, ?, ?)
		ON CONFLICT(device_id, kind) DO UPDATE SET ts = excluded.ts, data_json = excluded.data_json
	`, snap.DeviceID, snap.Kind, sqlite.FormatTimestamp(snap.TS), string(raw))
	if err != nil {
		return fmt.Errorf("telemetry: write inventory: %w", err)
	}
	return nil
}

func (s *SQLiteStore) GetInventory(ctx context.Context, deviceID, kind string) (InventorySnapshot, error) {
	if deviceID == "" {
		return InventorySnapshot{}, fmt.Errorf("telemetry: device_id required")
	}
	if kind == "" {
		return InventorySnapshot{}, fmt.Errorf("telemetry: inventory kind required")
	}
	var raw string
	err := s.db.Reader().QueryRowContext(ctx, `SELECT data_json FROM telemetry_inventory_latest WHERE device_id = ? AND kind = ?`, deviceID, kind).Scan(&raw)
	if err == sql.ErrNoRows {
		return InventorySnapshot{DeviceID: deviceID, Kind: kind, Data: map[string]any{}}, nil
	}
	if err != nil {
		return InventorySnapshot{}, fmt.Errorf("telemetry: get inventory: %w", err)
	}
	var snap InventorySnapshot
	if err := json.Unmarshal([]byte(raw), &snap); err != nil {
		return InventorySnapshot{}, fmt.Errorf("telemetry: decode inventory: %w", err)
	}
	if snap.Data == nil {
		snap.Data = map[string]any{}
	}
	return snap, nil
}

func (s *SQLiteStore) LatestPower(ctx context.Context, deviceID string) (PowerReading, error) {
	if deviceID == "" {
		return PowerReading{}, fmt.Errorf("telemetry: device_id required")
	}
	var raw string
	err := s.db.Reader().QueryRowContext(ctx, `SELECT data_json FROM telemetry_power WHERE device_id = ?`, deviceID).Scan(&raw)
	if err == sql.ErrNoRows {
		return PowerReading{}, nil
	}
	if err != nil {
		return PowerReading{}, fmt.Errorf("telemetry: latest power: %w", err)
	}
	var r PowerReading
	if err := json.Unmarshal([]byte(raw), &r); err != nil {
		return PowerReading{}, fmt.Errorf("telemetry: decode power: %w", err)
	}
	return r, nil
}

func (s *SQLiteStore) ListFirmware(ctx context.Context, deviceID string, limit int) ([]FirmwareComponent, error) {
	if deviceID == "" {
		return nil, fmt.Errorf("telemetry: device_id required")
	}
	if limit <= 0 {
		limit = 200
	}
	rows, err := s.db.Reader().QueryContext(ctx, `SELECT data_json FROM telemetry_firmware_latest WHERE device_id = ?`, deviceID)
	if err != nil {
		return nil, fmt.Errorf("telemetry: list firmware: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []FirmwareComponent
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		var c FirmwareComponent
		if err := json.Unmarshal([]byte(raw), &c); err != nil {
			return nil, fmt.Errorf("telemetry: decode firmware: %w", err)
		}
		out = append(out, c)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Name == out[j].Name {
			return out[i].ID < out[j].ID
		}
		return out[i].Name < out[j].Name
	})
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (s *SQLiteStore) ListEvents(ctx context.Context, deviceID string, since time.Time, limit int) ([]models.NormalizedEvent, error) {
	if deviceID == "" {
		return nil, fmt.Errorf("telemetry: device_id required")
	}
	if limit <= 0 {
		limit = 100
	}
	q := `SELECT data_json FROM telemetry_sel WHERE device_id = ?`
	args := []any{deviceID}
	if !since.IsZero() {
		q += ` AND ts >= ?`
		args = append(args, sqlite.FormatTimestamp(since))
	}
	q += ` ORDER BY ts DESC LIMIT ?`
	args = append(args, limit)
	rows, err := s.db.Reader().QueryContext(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("telemetry: list events: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []models.NormalizedEvent
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		var e models.NormalizedEvent
		if err := json.Unmarshal([]byte(raw), &e); err != nil {
			return nil, fmt.Errorf("telemetry: decode event: %w", err)
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

func (s *SQLiteStore) ListSensors(ctx context.Context, deviceID string, since time.Time, limit int) ([]SensorReading, error) {
	if deviceID == "" {
		return nil, fmt.Errorf("telemetry: device_id required")
	}
	if limit <= 0 {
		limit = 100
	}
	if since.IsZero() {
		rows, err := s.db.Reader().QueryContext(ctx, `SELECT data_json FROM telemetry_sensors_latest WHERE device_id = ? ORDER BY sensor ASC LIMIT ?`, deviceID, limit)
		if err != nil {
			return nil, fmt.Errorf("telemetry: list latest sensors: %w", err)
		}
		defer func() { _ = rows.Close() }()
		var out []SensorReading
		for rows.Next() {
			var raw string
			if err := rows.Scan(&raw); err != nil {
				return nil, err
			}
			var r SensorReading
			if err := json.Unmarshal([]byte(raw), &r); err != nil {
				return nil, fmt.Errorf("telemetry: decode sensor: %w", err)
			}
			out = append(out, r)
		}
		if err := rows.Err(); err != nil {
			return nil, err
		}
		sort.Slice(out, func(i, j int) bool { return out[i].Sensor < out[j].Sensor })
		return out, nil
	}
	rows, err := s.db.Reader().QueryContext(ctx, `
		SELECT data_json FROM telemetry_sensors_history WHERE device_id = ? AND ts >= ? ORDER BY ts DESC LIMIT ?
	`, deviceID, sqlite.FormatTimestamp(since), limit)
	if err != nil {
		return nil, fmt.Errorf("telemetry: list sensor history: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []SensorReading
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		var r SensorReading
		if err := json.Unmarshal([]byte(raw), &r); err != nil {
			return nil, fmt.Errorf("telemetry: decode sensor: %w", err)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *SQLiteStore) PruneOlderThan(ctx context.Context, cutoff time.Time) (int, error) {
	ts := sqlite.FormatTimestamp(cutoff)
	total := 0
	for _, q := range []string{
		`DELETE FROM telemetry_sel WHERE rowid IN (SELECT rowid FROM telemetry_sel WHERE ts < ? LIMIT 5000)`,
		`DELETE FROM telemetry_sensors_history WHERE rowid IN (SELECT rowid FROM telemetry_sensors_history WHERE ts < ? LIMIT 5000)`,
	} {
		for {
			res, err := s.db.Writer().ExecContext(ctx, q, ts)
			if err != nil {
				return total, fmt.Errorf("telemetry: prune: %w", err)
			}
			n, err := res.RowsAffected()
			if err != nil {
				return total, fmt.Errorf("telemetry: prune rows: %w", err)
			}
			total += int(n)
			if n < 5000 {
				break
			}
		}
	}
	if err := s.db.Compact(ctx); err != nil {
		return total, err
	}
	return total, nil
}

var _ Store = (*SQLiteStore)(nil)
