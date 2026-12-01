// SPDX-License-Identifier: AGPL-3.0-or-later

package telemetry

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/mattcburns/shoal/internal/common/models"
	"github.com/mattcburns/shoal/internal/common/validate"
)

// FileStore is a cross-platform, file-backed durable telemetry Store.
// Time-series streams are appended as JSONL under dir (events.jsonl,
// sensors.jsonl, firmware.jsonl), and latest power readings are persisted
// atomically in power.json.
type FileStore struct {
	dir string
	mu  sync.Mutex
	mem *Memory
}

// NewFileStore opens (or initializes) a durable telemetry store in dir.
func NewFileStore(dir string) (*FileStore, error) {
	if strings.TrimSpace(dir) == "" {
		return nil, fmt.Errorf("telemetry: empty store directory")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("telemetry: mkdir: %w", err)
	}
	fs := &FileStore{
		dir: dir,
		mem: NewMemory(),
	}
	if err := fs.load(); err != nil {
		return nil, err
	}
	return fs, nil
}

func (f *FileStore) load() error {
	if _, err := readJSONL(filepath.Join(f.dir, "events.jsonl"), func(b []byte) error {
		var e models.NormalizedEvent
		if err := json.Unmarshal(b, &e); err != nil {
			return err
		}
		f.mem.events = append(f.mem.events, e)
		return nil
	}); err != nil {
		return fmt.Errorf("telemetry: load events: %w", err)
	}
	if _, err := readJSONL(filepath.Join(f.dir, "sensors.jsonl"), func(b []byte) error {
		var r SensorReading
		if err := json.Unmarshal(b, &r); err != nil {
			return err
		}
		f.mem.sensors = append(f.mem.sensors, r)
		return nil
	}); err != nil {
		return fmt.Errorf("telemetry: load sensors: %w", err)
	}
	if _, err := readJSONL(filepath.Join(f.dir, "firmware.jsonl"), func(b []byte) error {
		var c FirmwareComponent
		if err := json.Unmarshal(b, &c); err != nil {
			return err
		}
		f.mem.firmware = append(f.mem.firmware, c)
		return nil
	}); err != nil {
		return fmt.Errorf("telemetry: load firmware: %w", err)
	}
	powerPath := filepath.Join(f.dir, "power.json")
	if b, err := os.ReadFile(powerPath); err == nil && len(b) > 0 {
		var m map[string]PowerReading
		if err := json.Unmarshal(b, &m); err != nil {
			return fmt.Errorf("telemetry: load power: %w", err)
		}
		if m != nil {
			f.mem.power = m
		}
	} else if err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("telemetry: read power: %w", err)
	}
	return nil
}

// readJSONL streams JSONL lines from path, calling fn on each non-empty line.
// A torn or corrupt final line at EOF is tolerated and reported via tornTail=true;
// corrupt lines followed by additional valid lines still return an error.
func readJSONL(path string, fn func([]byte) error) (tornTail bool, err error) {
	fh, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) {
			return false, nil
		}
		return false, err
	}
	defer fh.Close()
	sc := bufio.NewScanner(fh)
	sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	var pendingErr error
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		if pendingErr != nil {
			return false, pendingErr
		}
		if err := fn([]byte(line)); err != nil {
			pendingErr = err
		}
	}
	if err := sc.Err(); err != nil {
		return false, err
	}
	return pendingErr != nil, nil
}

func (f *FileStore) appendJSONL(filename string, v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	data = append(data, '\n')
	fh, err := os.OpenFile(filepath.Join(f.dir, filename), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	_, werr := fh.Write(data)
	cerr := fh.Close()
	if werr != nil {
		return werr
	}
	return cerr
}

func (f *FileStore) persistPowerLocked() error {
	data, err := json.MarshalIndent(f.mem.power, "", "  ")
	if err != nil {
		return fmt.Errorf("telemetry: encode power: %w", err)
	}
	tmp, err := os.CreateTemp(f.dir, "power-*.tmp")
	if err != nil {
		return fmt.Errorf("telemetry: temp power: %w", err)
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return fmt.Errorf("telemetry: write power: %w", err)
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return fmt.Errorf("telemetry: close power: %w", err)
	}
	if err := os.Rename(tmpName, filepath.Join(f.dir, "power.json")); err != nil {
		_ = os.Remove(tmpName)
		return fmt.Errorf("telemetry: rename power: %w", err)
	}
	return nil
}

// WriteEvent validates, persists, and caches a normalized event.
func (f *FileStore) WriteEvent(ctx context.Context, e models.NormalizedEvent) error {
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
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.appendJSONL("events.jsonl", e); err != nil {
		return fmt.Errorf("telemetry: write event: %w", err)
	}
	return f.mem.WriteEvent(ctx, e)
}

// WriteSensor persists and caches a sensor reading.
func (f *FileStore) WriteSensor(ctx context.Context, r SensorReading) error {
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
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.appendJSONL("sensors.jsonl", r); err != nil {
		return fmt.Errorf("telemetry: write sensor: %w", err)
	}
	return f.mem.WriteSensor(ctx, r)
}

// WritePower persists and caches the latest power state for a device.
func (f *FileStore) WritePower(ctx context.Context, r PowerReading) error {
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
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.mem.WritePower(ctx, r); err != nil {
		return err
	}
	return f.persistPowerLocked()
}

// WriteFirmware persists and caches one firmware inventory row.
func (f *FileStore) WriteFirmware(ctx context.Context, c FirmwareComponent) error {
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
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.appendJSONL("firmware.jsonl", c); err != nil {
		return fmt.Errorf("telemetry: write firmware: %w", err)
	}
	return f.mem.WriteFirmware(ctx, c)
}

// LatestPower returns the last written power state for a device.
func (f *FileStore) LatestPower(ctx context.Context, deviceID string) (PowerReading, error) {
	return f.mem.LatestPower(ctx, deviceID)
}

// ListFirmware returns the latest firmware snapshot for a device.
func (f *FileStore) ListFirmware(ctx context.Context, deviceID string, limit int) ([]FirmwareComponent, error) {
	return f.mem.ListFirmware(ctx, deviceID, limit)
}

// ListEvents returns recent events for a device.
func (f *FileStore) ListEvents(ctx context.Context, deviceID string, since time.Time, limit int) ([]models.NormalizedEvent, error) {
	return f.mem.ListEvents(ctx, deviceID, since, limit)
}

// ListSensors returns sensor readings for deviceID at or after since, newest first.
func (f *FileStore) ListSensors(ctx context.Context, deviceID string, since time.Time, limit int) ([]SensorReading, error) {
	return f.mem.ListSensors(ctx, deviceID, since, limit)
}

// PruneOlderThan rewrites events.jsonl, sensors.jsonl, and firmware.jsonl
// atomically, dropping records older than cutoff while preserving:
//   - the newest sample per (device_id, sensor) in sensors.jsonl
//   - all rows sharing the newest timestamp per device_id in firmware.jsonl
//
// power.json is untouched. The in-memory cache is updated in place to match disk.
func (f *FileStore) PruneOlderThan(cutoff time.Time) error {
	if cutoff.IsZero() {
		return nil
	}
	cutoff = cutoff.UTC()

	f.mu.Lock()
	defer f.mu.Unlock()

	// 1. events.jsonl
	var allEvents []models.NormalizedEvent
	eventsTorn, err := readJSONL(filepath.Join(f.dir, "events.jsonl"), func(b []byte) error {
		var e models.NormalizedEvent
		if err := json.Unmarshal(b, &e); err != nil {
			return err
		}
		allEvents = append(allEvents, e)
		return nil
	})
	if err != nil {
		return fmt.Errorf("telemetry: prune read events: %w", err)
	}
	keptEvents := make([]models.NormalizedEvent, 0, len(allEvents))
	for _, e := range allEvents {
		if !e.Timestamp.Before(cutoff) {
			keptEvents = append(keptEvents, e)
		}
	}
	eventsChanged := eventsTorn || len(keptEvents) != len(allEvents)

	// 2. sensors.jsonl
	var allSensors []SensorReading
	sensorsTorn, err := readJSONL(filepath.Join(f.dir, "sensors.jsonl"), func(b []byte) error {
		var r SensorReading
		if err := json.Unmarshal(b, &r); err != nil {
			return err
		}
		allSensors = append(allSensors, r)
		return nil
	})
	if err != nil {
		return fmt.Errorf("telemetry: prune read sensors: %w", err)
	}
	type sensorKey struct {
		deviceID string
		sensor   string
	}
	latestSensorTS := make(map[sensorKey]time.Time)
	latestSensorIdx := make(map[sensorKey]int)
	for i, r := range allSensors {
		k := sensorKey{deviceID: r.DeviceID, sensor: r.Sensor}
		if prev, ok := latestSensorTS[k]; !ok || !r.TS.Before(prev) {
			latestSensorTS[k] = r.TS
			latestSensorIdx[k] = i
		}
	}
	keptSensors := make([]SensorReading, 0, len(allSensors))
	for i, r := range allSensors {
		k := sensorKey{deviceID: r.DeviceID, sensor: r.Sensor}
		if !r.TS.Before(cutoff) || latestSensorIdx[k] == i {
			keptSensors = append(keptSensors, r)
		}
	}
	sensorsChanged := sensorsTorn || len(keptSensors) != len(allSensors)

	// 3. firmware.jsonl
	var allFirmware []FirmwareComponent
	firmwareTorn, err := readJSONL(filepath.Join(f.dir, "firmware.jsonl"), func(b []byte) error {
		var c FirmwareComponent
		if err := json.Unmarshal(b, &c); err != nil {
			return err
		}
		allFirmware = append(allFirmware, c)
		return nil
	})
	if err != nil {
		return fmt.Errorf("telemetry: prune read firmware: %w", err)
	}
	latestFirmwareTS := make(map[string]time.Time)
	for _, c := range allFirmware {
		if c.TS.After(latestFirmwareTS[c.DeviceID]) {
			latestFirmwareTS[c.DeviceID] = c.TS
		}
	}
	keptFirmware := make([]FirmwareComponent, 0, len(allFirmware))
	for _, c := range allFirmware {
		if !c.TS.Before(cutoff) || c.TS.Equal(latestFirmwareTS[c.DeviceID]) {
			keptFirmware = append(keptFirmware, c)
		}
	}
	firmwareChanged := firmwareTorn || len(keptFirmware) != len(allFirmware)

	// Atomically rewrite any changed JSONL files.
	if eventsChanged {
		if err := rewriteJSONL(f.dir, "events.jsonl", keptEvents); err != nil {
			return fmt.Errorf("telemetry: prune rewrite events: %w", err)
		}
	}
	if sensorsChanged {
		if err := rewriteJSONL(f.dir, "sensors.jsonl", keptSensors); err != nil {
			return fmt.Errorf("telemetry: prune rewrite sensors: %w", err)
		}
	}
	if firmwareChanged {
		if err := rewriteJSONL(f.dir, "firmware.jsonl", keptFirmware); err != nil {
			return fmt.Errorf("telemetry: prune rewrite firmware: %w", err)
		}
	}

	// Update in-memory cache so RAM matches disk identically.
	if eventsChanged || sensorsChanged || firmwareChanged {
		f.mem.mu.Lock()
		if eventsChanged {
			f.mem.events = keptEvents
		}
		if sensorsChanged {
			f.mem.sensors = keptSensors
		}
		if firmwareChanged {
			f.mem.firmware = keptFirmware
		}
		f.mem.mu.Unlock()
	}

	return nil
}

func rewriteJSONL[T any](dir, filename string, records []T) error {
	tmp, err := os.CreateTemp(dir, filename+"-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := func() {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
	}
	bw := bufio.NewWriter(tmp)
	for _, rec := range records {
		data, err := json.Marshal(rec)
		if err != nil {
			cleanup()
			return err
		}
		if _, err := bw.Write(data); err != nil {
			cleanup()
			return err
		}
		if err := bw.WriteByte('\n'); err != nil {
			cleanup()
			return err
		}
	}
	if err := bw.Flush(); err != nil {
		cleanup()
		return err
	}
	if err := tmp.Sync(); err != nil {
		cleanup()
		return err
	}
	if err := tmp.Chmod(0o600); err != nil {
		cleanup()
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, filepath.Join(dir, filename)); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	return nil
}

var _ Store = (*FileStore)(nil)
