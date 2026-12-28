// SPDX-License-Identifier: AGPL-3.0-or-later

package telemetry

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/mattcburns/shoal/internal/common/models"
	"github.com/mattcburns/shoal/internal/common/sqlite"
)

func TestSQLiteStoreRoundTrip(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	path := filepath.Join(dir, "telemetry.db")
	db, err := sqlite.Open(t.Context(), sqlite.Options{Path: path, Kind: sqlite.KindTelemetry})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer db.Close()
	s, err := NewSQLiteStore(db)
	if err != nil {
		t.Fatalf("NewSQLiteStore: %v", err)
	}

	now := time.Now().UTC().Truncate(time.Second)
	if err := s.WriteEvent(ctx, models.NormalizedEvent{
		DeviceID:  "dev-1",
		Timestamp: now,
		EventType: "sel",
		Severity:  "warning",
		Component: "thermal",
		Message:   "CPU temp high",
	}); err != nil {
		t.Fatalf("WriteEvent: %v", err)
	}
	if err := s.WriteSensor(ctx, SensorReading{
		DeviceID: "dev-1",
		TS:       now,
		Sensor:   "Inlet Temp",
		Value:    new(27.5),
		Unit:     "C",
	}); err != nil {
		t.Fatalf("WriteSensor: %v", err)
	}
	if err := s.WritePower(ctx, PowerReading{
		DeviceID:   "dev-1",
		TS:         now,
		PowerState: "On",
	}); err != nil {
		t.Fatalf("WritePower: %v", err)
	}
	if err := s.WriteFirmware(ctx, FirmwareComponent{
		DeviceID: "dev-1",
		TS:       now,
		ID:       "BIOS",
		Name:     "BIOS",
		Version:  "2.1.0",
	}); err != nil {
		t.Fatalf("WriteFirmware: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	db2, err := sqlite.Open(t.Context(), sqlite.Options{Path: path, Kind: sqlite.KindTelemetry})
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer db2.Close()
	s2, err := NewSQLiteStore(db2)
	if err != nil {
		t.Fatalf("reopen store: %v", err)
	}
	evs, err := s2.ListEvents(ctx, "dev-1", time.Time{}, 10)
	if err != nil || len(evs) != 1 || evs[0].Message != "CPU temp high" {
		t.Fatalf("ListEvents after reopen: %v %+v", err, evs)
	}
	sens, err := s2.ListSensors(ctx, "dev-1", time.Time{}, 10)
	if err != nil || len(sens) != 1 || sens[0].Value == nil || *sens[0].Value != 27.5 {
		t.Fatalf("ListSensors after reopen: %v %+v", err, sens)
	}
	pw, err := s2.LatestPower(ctx, "dev-1")
	if err != nil || pw.PowerState != "On" {
		t.Fatalf("LatestPower after reopen: %v %+v", err, pw)
	}
	fw, err := s2.ListFirmware(ctx, "dev-1", 10)
	if err != nil || len(fw) != 1 || fw[0].Version != "2.1.0" {
		t.Fatalf("ListFirmware after reopen: %v %+v", err, fw)
	}
}

func TestSQLiteStorePruneOlderThan(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	db, err := sqlite.Open(t.Context(), sqlite.Options{Path: filepath.Join(dir, "telemetry.db"), Kind: sqlite.KindTelemetry})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	s, err := NewSQLiteStore(db)
	if err != nil {
		t.Fatal(err)
	}
	oldTS := time.Now().UTC().Add(-20 * 24 * time.Hour)
	newTS := time.Now().UTC().Add(-2 * time.Hour)
	_ = s.WriteEvent(ctx, models.NormalizedEvent{DeviceID: "d", Timestamp: oldTS, EventType: "sel", Severity: "info", Message: "old"})
	_ = s.WriteEvent(ctx, models.NormalizedEvent{DeviceID: "d", Timestamp: newTS, EventType: "sel", Severity: "info", Message: "new"})
	_ = s.WriteSensor(ctx, SensorReading{DeviceID: "d", TS: oldTS, Sensor: "T", Value: new(30.0), Unit: "C"})
	_ = s.WriteSensor(ctx, SensorReading{DeviceID: "d", TS: newTS, Sensor: "T", Value: new(25.0), Unit: "C"})

	dropped, err := s.PruneOlderThan(t.Context(), time.Now().UTC().Add(-7*24*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if dropped != 2 {
		t.Fatalf("dropped=%d want 2", dropped)
	}

	evs, _ := s.ListEvents(ctx, "d", time.Time{}, 10)
	if len(evs) != 1 || evs[0].Message != "new" {
		t.Fatalf("expected only new event after prune, got %+v", evs)
	}
	sens, _ := s.ListSensors(ctx, "d", time.Time{}, 10)
	if len(sens) != 1 || sens[0].Value == nil || *sens[0].Value != 25.0 {
		t.Fatalf("expected only new sensor after prune, got %+v", sens)
	}
}
