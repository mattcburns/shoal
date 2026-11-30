// SPDX-License-Identifier: AGPL-3.0-or-later

package telemetry

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/mattcburns/shoal/internal/common/models"
	"github.com/mattcburns/shoal/internal/common/state"
	"github.com/mattcburns/shoal/internal/common/validate"
	bolt "go.etcd.io/bbolt"
)

// BoltStore is the telemetry store on the shared state database.
type BoltStore struct {
	db *state.DB
}

// NewBolt returns a telemetry store. db must stay open.
func NewBolt(db *state.DB) *BoltStore { return &BoltStore{db: db} }

func tsKey(ts time.Time) string { return fmt.Sprintf("%020d", ts.UTC().UnixNano()) }

// WriteEvent validates and stores a normalized event.
func (s *BoltStore) WriteEvent(_ context.Context, e models.NormalizedEvent) error {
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
		return err
	}
	key := e.DeviceID + "\x00" + tsKey(e.Timestamp) + "\x00" + e.ID
	return s.db.Update(func(tx *bolt.Tx) error {
		return tx.Bucket([]byte(state.BucketTelemetryEvents)).Put([]byte(key), raw)
	})
}

// WriteSensor stores one sensor sample.
func (s *BoltStore) WriteSensor(_ context.Context, r SensorReading) error {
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
		return err
	}
	key := r.DeviceID + "\x00" + tsKey(r.TS) + "\x00" + r.Sensor + "\x00" + newID()
	return s.db.Update(func(tx *bolt.Tx) error {
		return tx.Bucket([]byte(state.BucketTelemetrySensors)).Put([]byte(key), raw)
	})
}

// WritePower upserts the latest power state for a device.
func (s *BoltStore) WritePower(_ context.Context, r PowerReading) error {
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
		return err
	}
	return s.db.Update(func(tx *bolt.Tx) error {
		return tx.Bucket([]byte(state.BucketTelemetryPower)).Put([]byte(r.DeviceID), raw)
	})
}

// WriteFirmware appends one firmware inventory row.
func (s *BoltStore) WriteFirmware(_ context.Context, c FirmwareComponent) error {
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
	raw, err := json.Marshal(c)
	if err != nil {
		return err
	}
	id := c.ID
	if id == "" {
		id = c.Name
	}
	key := c.DeviceID + "\x00" + tsKey(c.TS) + "\x00" + id
	return s.db.Update(func(tx *bolt.Tx) error {
		return tx.Bucket([]byte(state.BucketTelemetryFirmware)).Put([]byte(key), raw)
	})
}

// LatestPower returns the last written power state.
func (s *BoltStore) LatestPower(_ context.Context, deviceID string) (PowerReading, error) {
	if deviceID == "" {
		return PowerReading{}, fmt.Errorf("telemetry: device_id required")
	}
	var out PowerReading
	err := s.db.View(func(tx *bolt.Tx) error {
		raw := tx.Bucket([]byte(state.BucketTelemetryPower)).Get([]byte(deviceID))
		if raw == nil {
			return nil
		}
		return json.Unmarshal(raw, &out)
	})
	return out, err
}

// ListFirmware returns the latest firmware snapshot for a device.
func (s *BoltStore) ListFirmware(_ context.Context, deviceID string, limit int) ([]FirmwareComponent, error) {
	if deviceID == "" {
		return nil, fmt.Errorf("telemetry: device_id required")
	}
	if limit <= 0 {
		limit = 200
	}
	rows, err := s.scanBucket(state.BucketTelemetryFirmware, deviceID, time.Time{}, 0)
	if err != nil {
		return nil, err
	}
	var latest string
	parsed := make([]FirmwareComponent, 0, len(rows))
	for _, raw := range rows {
		var c FirmwareComponent
		if err := json.Unmarshal(raw.val, &c); err != nil {
			return nil, err
		}
		if raw.ts > latest {
			latest = raw.ts
		}
		parsed = append(parsed, c)
	}
	var out []FirmwareComponent
	for i, c := range parsed {
		if rows[i].ts == latest {
			out = append(out, c)
		}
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

// ListEvents returns events for deviceID at or after since, newest first.
func (s *BoltStore) ListEvents(_ context.Context, deviceID string, since time.Time, limit int) ([]models.NormalizedEvent, error) {
	if deviceID == "" {
		return nil, fmt.Errorf("telemetry: device_id required")
	}
	if limit <= 0 {
		limit = 100
	}
	rows, err := s.scanBucket(state.BucketTelemetryEvents, deviceID, since, limit)
	if err != nil {
		return nil, err
	}
	out := make([]models.NormalizedEvent, 0, len(rows))
	for i := len(rows) - 1; i >= 0 && len(out) < limit; i-- {
		var e models.NormalizedEvent
		if err := json.Unmarshal(rows[i].val, &e); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, nil
}

// ListSensors returns sensor rows. A zero since returns the latest poll snapshot.
func (s *BoltStore) ListSensors(_ context.Context, deviceID string, since time.Time, limit int) ([]SensorReading, error) {
	if deviceID == "" {
		return nil, fmt.Errorf("telemetry: device_id required")
	}
	if limit <= 0 {
		limit = 100
	}
	rows, err := s.scanBucket(state.BucketTelemetrySensors, deviceID, since, 0)
	if err != nil {
		return nil, err
	}
	if since.IsZero() && len(rows) > 0 {
		latest := rows[len(rows)-1].ts
		filtered := rows[:0]
		for _, row := range rows {
			if row.ts == latest {
				filtered = append(filtered, row)
			}
		}
		rows = filtered
	}
	out := make([]SensorReading, 0, len(rows))
	if since.IsZero() {
		for _, row := range rows {
			var r SensorReading
			if err := json.Unmarshal(row.val, &r); err != nil {
				return nil, err
			}
			out = append(out, r)
		}
		sort.Slice(out, func(i, j int) bool { return out[i].Sensor < out[j].Sensor })
	} else {
		for i := len(rows) - 1; i >= 0 && len(out) < limit; i-- {
			var r SensorReading
			if err := json.Unmarshal(rows[i].val, &r); err != nil {
				return nil, err
			}
			out = append(out, r)
		}
		return out, nil
	}
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

// Prune removes sensor samples and normalized events older than olderThan.
// The latest firmware snapshot and the power row are kept.
func (s *BoltStore) Prune(olderThan time.Time) (int, error) {
	cutoff := tsKey(olderThan)
	var removed int
	err := s.db.Update(func(tx *bolt.Tx) error {
		n, err := pruneBucketBefore(tx.Bucket([]byte(state.BucketTelemetryEvents)), cutoff)
		removed += n
		if err != nil {
			return err
		}
		n, err = pruneBucketBefore(tx.Bucket([]byte(state.BucketTelemetrySensors)), cutoff)
		removed += n
		return err
	})
	return removed, err
}

type kv struct {
	ts  string
	val []byte
}

func (s *BoltStore) scanBucket(bucket, deviceID string, since time.Time, _ int) ([]kv, error) {
	prefix := []byte(deviceID + "\x00")
	var sinceKey string
	if !since.IsZero() {
		sinceKey = tsKey(since)
	}
	var rows []kv
	err := s.db.View(func(tx *bolt.Tx) error {
		c := tx.Bucket([]byte(bucket)).Cursor()
		for k, v := c.Seek(prefix); k != nil && strings.HasPrefix(string(k), string(prefix)); k, v = c.Next() {
			rest := string(k[len(prefix):])
			ts, _, _ := strings.Cut(rest, "\x00")
			if sinceKey != "" && ts < sinceKey {
				continue
			}
			rows = append(rows, kv{ts: ts, val: append([]byte(nil), v...)})
		}
		return nil
	})
	return rows, err
}

func pruneBucketBefore(b *bolt.Bucket, cutoff string) (int, error) {
	if b == nil {
		return 0, nil
	}
	var keys [][]byte
	c := b.Cursor()
	for k, _ := c.First(); k != nil; k, _ = c.Next() {
		parts := strings.Split(string(k), "\x00")
		if len(parts) < 2 {
			continue
		}
		if parts[1] < cutoff {
			keys = append(keys, append([]byte(nil), k...))
		}
	}
	for _, k := range keys {
		if err := b.Delete(k); err != nil {
			return 0, err
		}
	}
	return len(keys), nil
}

var _ Store = (*BoltStore)(nil)
