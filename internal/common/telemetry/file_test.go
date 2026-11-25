package telemetry

import (
	"context"
	"testing"
	"time"

	"github.com/mattcburns/shoal/internal/common/models"
)

func TestFileStoreRoundTrip(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()

	s, err := NewFileStore(dir)
	if err != nil {
		t.Fatalf("NewFileStore: %v", err)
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
		Value:    SensorValue(27.5),
		Unit:     "C",
	}); err != nil {
		t.Fatalf("WriteSensor: %v", err)
	}
	if err := s.WriteJobLog(ctx, "job-1", now, "SHOAL|1|1|...|BOOT|0|OK|started"); err != nil {
		t.Fatalf("WriteJobLog: %v", err)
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

	// Reopen from disk and verify every stream persisted.
	s2, err := NewFileStore(dir)
	if err != nil {
		t.Fatalf("reopen NewFileStore: %v", err)
	}
	evs, err := s2.ListEvents(ctx, "dev-1", time.Time{}, 10)
	if err != nil || len(evs) != 1 || evs[0].Message != "CPU temp high" {
		t.Fatalf("ListEvents after reopen: %v %+v", err, evs)
	}
	sens, err := s2.ListSensors(ctx, "dev-1", time.Time{}, 10)
	if err != nil || len(sens) != 1 || sens[0].Value == nil || *sens[0].Value != 27.5 {
		t.Fatalf("ListSensors after reopen: %v %+v", err, sens)
	}
	logs, err := s2.ListJobLog(ctx, "job-1", time.Time{}, 10)
	if err != nil || len(logs) != 1 {
		t.Fatalf("ListJobLog after reopen: %v %+v", err, logs)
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
