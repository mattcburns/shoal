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
// sensors.jsonl, job_logs.jsonl, firmware.jsonl), and latest power readings
// are persisted atomically in power.json.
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
	if err := readJSONL(filepath.Join(f.dir, "events.jsonl"), func(b []byte) error {
		var e models.NormalizedEvent
		if err := json.Unmarshal(b, &e); err != nil {
			return err
		}
		f.mem.events = append(f.mem.events, e)
		return nil
	}); err != nil {
		return fmt.Errorf("telemetry: load events: %w", err)
	}
	if err := readJSONL(filepath.Join(f.dir, "sensors.jsonl"), func(b []byte) error {
		var r SensorReading
		if err := json.Unmarshal(b, &r); err != nil {
			return err
		}
		f.mem.sensors = append(f.mem.sensors, r)
		return nil
	}); err != nil {
		return fmt.Errorf("telemetry: load sensors: %w", err)
	}
	if err := readJSONL(filepath.Join(f.dir, "job_logs.jsonl"), func(b []byte) error {
		var l JobLogLine
		if err := json.Unmarshal(b, &l); err != nil {
			return err
		}
		f.mem.jobLogs = append(f.mem.jobLogs, jobLogLine(l))
		return nil
	}); err != nil {
		return fmt.Errorf("telemetry: load job_logs: %w", err)
	}
	if err := readJSONL(filepath.Join(f.dir, "firmware.jsonl"), func(b []byte) error {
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

func readJSONL(path string, fn func([]byte) error) error {
	fh, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	defer fh.Close()
	sc := bufio.NewScanner(fh)
	sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		if err := fn([]byte(line)); err != nil {
			return err
		}
	}
	return sc.Err()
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

// WriteJobLog persists and caches a job log line.
func (f *FileStore) WriteJobLog(ctx context.Context, jobID string, ts time.Time, line string) error {
	if jobID == "" {
		return fmt.Errorf("telemetry: job_id required")
	}
	if line == "" {
		return fmt.Errorf("telemetry: log line required")
	}
	if ts.IsZero() {
		ts = time.Now().UTC()
	} else {
		ts = ts.UTC()
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.appendJSONL("job_logs.jsonl", JobLogLine{JobID: jobID, TS: ts, Line: line}); err != nil {
		return fmt.Errorf("telemetry: write job_log: %w", err)
	}
	return f.mem.WriteJobLog(ctx, jobID, ts, line)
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

// ListSensors returns sensor readings for a device.
func (f *FileStore) ListSensors(ctx context.Context, deviceID string, since time.Time, limit int) ([]SensorReading, error) {
	return f.mem.ListSensors(ctx, deviceID, since, limit)
}

// ListJobLog returns job log lines oldest-first.
func (f *FileStore) ListJobLog(ctx context.Context, jobID string, since time.Time, limit int) ([]JobLogLine, error) {
	return f.mem.ListJobLog(ctx, jobID, since, limit)
}

var _ Store = (*FileStore)(nil)
