// SPDX-License-Identifier: AGPL-3.0-or-later

package telemetry

import (
	"context"
	"time"

	"github.com/mattcburns/shoal/internal/common/models"
)

type SensorReading struct {
	DeviceID string    `json:"device_id"`
	TS       time.Time `json:"ts"`
	Sensor   string    `json:"sensor"`
	Value    *float64  `json:"value"`
	Unit     string    `json:"unit,omitempty"`
	Note     string    `json:"note,omitempty"`
}

func SensorValue(v float64) *float64 { return new(v) }

type PowerReading struct {
	DeviceID   string    `json:"device_id"`
	TS         time.Time `json:"ts"`
	PowerState string    `json:"power_state"`
}

type FirmwareComponent struct {
	DeviceID     string    `json:"device_id"`
	TS           time.Time `json:"ts"`
	ID           string    `json:"id"`
	Name         string    `json:"name,omitempty"`
	Version      string    `json:"version,omitempty"`
	Manufacturer string    `json:"manufacturer,omitempty"`
	SoftwareID   string    `json:"software_id,omitempty"`
	Health       string    `json:"health,omitempty"`
	Updateable   bool      `json:"updateable"`
	ReleaseDate  string    `json:"release_date,omitempty"`
}

type Store interface {
	WriteEvent(ctx context.Context, e models.NormalizedEvent) error
	WriteSensor(ctx context.Context, r SensorReading) error
	WritePower(ctx context.Context, r PowerReading) error
	WriteFirmware(ctx context.Context, c FirmwareComponent) error
	LatestPower(ctx context.Context, deviceID string) (PowerReading, error)
	ListFirmware(ctx context.Context, deviceID string, limit int) ([]FirmwareComponent, error)
	ListEvents(ctx context.Context, deviceID string, since time.Time, limit int) ([]models.NormalizedEvent, error)
	ListSensors(ctx context.Context, deviceID string, since time.Time, limit int) ([]SensorReading, error)
}
