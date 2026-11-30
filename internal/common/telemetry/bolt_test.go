// SPDX-License-Identifier: AGPL-3.0-or-later

package telemetry

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/mattcburns/shoal/internal/common/models"
	"github.com/mattcburns/shoal/internal/common/state"
)

func TestBoltTelemetrySnapshot(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	db, err := state.Open(filepath.Join(dir, "state.db"), state.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	st := NewBolt(db)
	t1 := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	t2 := t1.Add(time.Minute)
	if err := st.WriteSensor(ctx, SensorReading{DeviceID: "d1", TS: t1, Sensor: "fan1", Value: SensorValue(1000)}); err != nil {
		t.Fatal(err)
	}
	if err := st.WriteSensor(ctx, SensorReading{DeviceID: "d1", TS: t2, Sensor: "fan1", Value: SensorValue(1100)}); err != nil {
		t.Fatal(err)
	}
	if err := st.WriteSensor(ctx, SensorReading{DeviceID: "d1", TS: t2, Sensor: "temp", Value: SensorValue(40)}); err != nil {
		t.Fatal(err)
	}
	got, err := st.ListSensors(ctx, "d1", time.Time{}, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("latest snapshot = %d rows, want 2: %+v", len(got), got)
	}
	if err := st.WritePower(ctx, PowerReading{DeviceID: "d1", TS: t2, PowerState: "On"}); err != nil {
		t.Fatal(err)
	}
	pw, err := st.LatestPower(ctx, "d1")
	if err != nil || pw.PowerState != "On" {
		t.Fatalf("power=%+v err=%v", pw, err)
	}
	if err := st.WriteEvent(ctx, models.NormalizedEvent{
		DeviceID: "d1", EventType: "sel", Severity: "info", Message: "boot", Timestamp: t2,
	}); err != nil {
		t.Fatal(err)
	}
	evs, err := st.ListEvents(ctx, "d1", time.Time{}, 10)
	if err != nil || len(evs) != 1 || evs[0].Message != "boot" {
		t.Fatalf("events=%+v err=%v", evs, err)
	}
}
