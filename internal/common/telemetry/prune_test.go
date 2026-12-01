// SPDX-License-Identifier: AGPL-3.0-or-later

package telemetry

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/mattcburns/shoal/internal/common/models"
)

func TestFileStorePruneOlderThan(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	fs, err := NewFileStore(dir)
	if err != nil {
		t.Fatalf("NewFileStore: %v", err)
	}

	now := time.Now().UTC().Truncate(time.Second)
	old1 := now.Add(-30 * 24 * time.Hour)
	old2 := now.Add(-20 * 24 * time.Hour)
	recent := now.Add(-2 * 24 * time.Hour)
	cutoff := now.Add(-14 * 24 * time.Hour)

	// Events: 2 old (should drop), 1 recent (should keep).
	for _, ev := range []models.NormalizedEvent{
		{DeviceID: "dev-1", EventType: "sel", Component: "system", Severity: "info", Message: "old-1", Timestamp: old1},
		{DeviceID: "dev-1", EventType: "sel", Component: "system", Severity: "info", Message: "old-2", Timestamp: old2},
		{DeviceID: "dev-1", EventType: "sel", Component: "system", Severity: "info", Message: "recent", Timestamp: recent},
	} {
		if err := fs.WriteEvent(ctx, ev); err != nil {
			t.Fatalf("WriteEvent: %v", err)
		}
	}

	// Sensors:
	// - dev-1/temp-inlet: old1, old2, recent -> keep recent only
	// - dev-1/fan-1: old1, old2 (both older than cutoff) -> keep newest (old2)
	// - dev-2/temp-inlet: old1 only (older than cutoff) -> keep old1
	for _, s := range []SensorReading{
		{DeviceID: "dev-1", Sensor: "temp-inlet", Value: SensorValue(21), Unit: "C", TS: old1},
		{DeviceID: "dev-1", Sensor: "temp-inlet", Value: SensorValue(22), Unit: "C", TS: old2},
		{DeviceID: "dev-1", Sensor: "temp-inlet", Value: SensorValue(23), Unit: "C", TS: recent},
		{DeviceID: "dev-1", Sensor: "fan-1", Value: SensorValue(3000), Unit: "RPM", TS: old1},
		{DeviceID: "dev-1", Sensor: "fan-1", Value: SensorValue(3200), Unit: "RPM", TS: old2},
		{DeviceID: "dev-2", Sensor: "temp-inlet", Value: SensorValue(25), Unit: "C", TS: old1},
	} {
		if err := fs.WriteSensor(ctx, s); err != nil {
			t.Fatalf("WriteSensor: %v", err)
		}
	}

	// Firmware:
	// - dev-1: old1 snapshot (2 rows), old2 snapshot (2 rows, newest for dev-1, both older than cutoff)
	//   -> keep all rows sharing old2; drop old1 rows.
	// - dev-2: old1 snapshot (1 row), recent snapshot (2 rows)
	//   -> drop old1, keep recent rows.
	for _, fw := range []FirmwareComponent{
		{DeviceID: "dev-1", ID: "BIOS", Name: "BIOS", Version: "1.0", TS: old1},
		{DeviceID: "dev-1", ID: "BMC", Name: "BMC", Version: "1.0", TS: old1},
		{DeviceID: "dev-1", ID: "BIOS", Name: "BIOS", Version: "1.1", TS: old2},
		{DeviceID: "dev-1", ID: "BMC", Name: "BMC", Version: "1.1", TS: old2},
		{DeviceID: "dev-2", ID: "BIOS", Name: "BIOS", Version: "2.0", TS: old1},
		{DeviceID: "dev-2", ID: "BIOS", Name: "BIOS", Version: "2.1", TS: recent},
		{DeviceID: "dev-2", ID: "BMC", Name: "BMC", Version: "2.1", TS: recent},
	} {
		if err := fs.WriteFirmware(ctx, fw); err != nil {
			t.Fatalf("WriteFirmware: %v", err)
		}
	}

	// Power: old timestamp -> must remain untouched.
	if err := fs.WritePower(ctx, PowerReading{DeviceID: "dev-1", PowerState: "On", TS: old1}); err != nil {
		t.Fatalf("WritePower: %v", err)
	}
	powerBefore, err := os.ReadFile(filepath.Join(dir, "power.json"))
	if err != nil {
		t.Fatalf("ReadFile power.json: %v", err)
	}

	if err := fs.PruneOlderThan(cutoff); err != nil {
		t.Fatalf("PruneOlderThan: %v", err)
	}

	// Verify power.json untouched.
	powerAfter, err := os.ReadFile(filepath.Join(dir, "power.json"))
	if err != nil {
		t.Fatalf("ReadFile power.json after: %v", err)
	}
	if string(powerBefore) != string(powerAfter) {
		t.Fatalf("power.json modified during prune")
	}

	// Verify RAM and disk after reload both match expectations.
	reloaded, err := NewFileStore(dir)
	if err != nil {
		t.Fatalf("NewFileStore reload: %v", err)
	}

	for name, st := range map[string]*FileStore{"live": fs, "reloaded": reloaded} {
		evts, err := st.ListEvents(ctx, "dev-1", time.Time{}, 100)
		if err != nil {
			t.Fatalf("%s ListEvents: %v", name, err)
		}
		if len(evts) != 1 || evts[0].Message != "recent" {
			t.Fatalf("%s events = %+v, want [recent]", name, evts)
		}

		// All sensors for dev-1 since epoch: temp-inlet@recent + fan-1@old2 (2 rows total).
		s1, err := st.ListSensors(ctx, "dev-1", old1.Add(-time.Hour), 100)
		if err != nil {
			t.Fatalf("%s ListSensors dev-1: %v", name, err)
		}
		if len(s1) != 2 {
			t.Fatalf("%s dev-1 sensors = %+v, want 2 rows (temp-inlet@recent, fan-1@old2)", name, s1)
		}
		gotBySensor := map[string]SensorReading{}
		for _, r := range s1 {
			gotBySensor[r.Sensor] = r
		}
		if gotBySensor["temp-inlet"].Value == nil || *gotBySensor["temp-inlet"].Value != 23 || !gotBySensor["temp-inlet"].TS.Equal(recent) {
			t.Fatalf("%s temp-inlet = %+v, want 23@recent", name, gotBySensor["temp-inlet"])
		}
		if gotBySensor["fan-1"].Value == nil || *gotBySensor["fan-1"].Value != 3200 || !gotBySensor["fan-1"].TS.Equal(old2) {
			t.Fatalf("%s fan-1 = %+v, want 3200@old2", name, gotBySensor["fan-1"])
		}

		// dev-2 sensor survives even though older than cutoff.
		s2, err := st.ListSensors(ctx, "dev-2", time.Time{}, 100)
		if err != nil {
			t.Fatalf("%s ListSensors dev-2: %v", name, err)
		}
		if len(s2) != 1 || s2[0].Value == nil || *s2[0].Value != 25 {
			t.Fatalf("%s dev-2 sensors = %+v, want [25]", name, s2)
		}

		// dev-1 firmware keeps both rows at old2 (newest for dev-1).
		fw1, err := st.ListFirmware(ctx, "dev-1", 100)
		if err != nil {
			t.Fatalf("%s ListFirmware dev-1: %v", name, err)
		}
		if len(fw1) != 2 || fw1[0].Version != "1.1" || fw1[1].Version != "1.1" {
			t.Fatalf("%s dev-1 firmware = %+v, want 2 rows at v1.1", name, fw1)
		}

		// dev-2 firmware keeps both rows at recent.
		fw2, err := st.ListFirmware(ctx, "dev-2", 100)
		if err != nil {
			t.Fatalf("%s ListFirmware dev-2: %v", name, err)
		}
		if len(fw2) != 2 || fw2[0].Version != "2.1" || fw2[1].Version != "2.1" {
			t.Fatalf("%s dev-2 firmware = %+v, want 2 rows at v2.1", name, fw2)
		}

		// Raw firmware count in memory should be 4 (2 for dev-1 + 2 for dev-2).
		st.mem.mu.RLock()
		fwTotal := len(st.mem.firmware)
		st.mem.mu.RUnlock()
		if fwTotal != 4 {
			t.Fatalf("%s total firmware rows = %d, want 4", name, fwTotal)
		}
	}
}

func TestFileStorePruneToleratesTornTrailingLine(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	fs, err := NewFileStore(dir)
	if err != nil {
		t.Fatalf("NewFileStore: %v", err)
	}

	now := time.Now().UTC().Truncate(time.Second)
	if err := fs.WriteEvent(ctx, models.NormalizedEvent{
		DeviceID: "dev-1", EventType: "sel", Component: "system", Severity: "info", Message: "good", Timestamp: now,
	}); err != nil {
		t.Fatalf("WriteEvent: %v", err)
	}

	// Simulate a crash mid-append leaving a torn JSON line at EOF.
	fh, err := os.OpenFile(filepath.Join(dir, "events.jsonl"), os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatalf("open events.jsonl: %v", err)
	}
	if _, err := fh.WriteString(`{"device_id":"dev-1","message":"trun`); err != nil {
		_ = fh.Close()
		t.Fatalf("write torn line: %v", err)
	}
	_ = fh.Close()

	// PruneOlderThan should succeed and strip the torn line.
	if err := fs.PruneOlderThan(now.Add(-time.Hour)); err != nil {
		t.Fatalf("PruneOlderThan with torn tail: %v", err)
	}

	reloaded, err := NewFileStore(dir)
	if err != nil {
		t.Fatalf("NewFileStore after prune: %v", err)
	}
	evts, err := reloaded.ListEvents(ctx, "dev-1", time.Time{}, 10)
	if err != nil {
		t.Fatalf("ListEvents: %v", err)
	}
	if len(evts) != 1 || evts[0].Message != "good" {
		t.Fatalf("events = %+v, want [good]", evts)
	}
}

func TestFileStorePruneConcurrentWrites(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	fs, err := NewFileStore(dir)
	if err != nil {
		t.Fatalf("NewFileStore: %v", err)
	}

	now := time.Now().UTC()
	var wg sync.WaitGroup
	wg.Add(3)
	go func() {
		defer wg.Done()
		for i := 0; i < 30; i++ {
			ts := now.Add(-time.Duration(i) * 24 * time.Hour)
			_ = fs.WriteEvent(ctx, models.NormalizedEvent{
				DeviceID: "dev-1", EventType: "sel", Component: "system", Severity: "info", Message: "evt", Timestamp: ts,
			})
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 30; i++ {
			ts := now.Add(-time.Duration(i) * 24 * time.Hour)
			_ = fs.WriteSensor(ctx, SensorReading{
				DeviceID: "dev-1", Sensor: "temp", Value: SensorValue(float64(i)), Unit: "C", TS: ts,
			})
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 10; i++ {
			if err := fs.PruneOlderThan(now.Add(-14 * 24 * time.Hour)); err != nil {
				t.Errorf("PruneOlderThan: %v", err)
			}
		}
	}()
	wg.Wait()
}
