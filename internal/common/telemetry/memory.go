// SPDX-License-Identifier: AGPL-3.0-or-later

package telemetry

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"maps"
	"sort"
	"sync"
	"time"

	"github.com/mattcburns/shoal/internal/common/models"
	"github.com/mattcburns/shoal/internal/common/validate"
)

const (
	defaultMemMaxEvents   = 2000
	defaultMemMaxSensors  = 4000
	defaultMemMaxFirmware = 2000
)

type Memory struct {
	mu          sync.RWMutex
	maxEvents   int
	maxSensors  int
	maxFirmware int
	events      []models.NormalizedEvent
	sensors     []SensorReading
	power       map[string]PowerReading
	firmware    []FirmwareComponent
	inventory   map[string]InventorySnapshot
}

func NewMemory() *Memory {
	return NewMemoryRing(defaultMemMaxEvents, defaultMemMaxSensors, defaultMemMaxFirmware)
}

func NewMemoryRing(maxEvents, maxSensors, maxFirmware int) *Memory {
	if maxEvents <= 0 {
		maxEvents = defaultMemMaxEvents
	}
	if maxSensors <= 0 {
		maxSensors = defaultMemMaxSensors
	}
	if maxFirmware <= 0 {
		maxFirmware = defaultMemMaxFirmware
	}
	return &Memory{
		maxEvents:   maxEvents,
		maxSensors:  maxSensors,
		maxFirmware: maxFirmware,
	}
}

func trimRing[T any](items []T, maxLen int) []T {
	if maxLen <= 0 || len(items) <= maxLen {
		return items
	}
	drop := len(items) - maxLen
	out := make([]T, maxLen)
	copy(out, items[drop:])
	return out
}

func (m *Memory) WriteEvent(_ context.Context, e models.NormalizedEvent) error {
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
	m.mu.Lock()
	defer m.mu.Unlock()
	m.events = append(m.events, e)
	m.events = trimRing(m.events, m.maxEvents)
	return nil
}

func (m *Memory) WriteSensor(_ context.Context, r SensorReading) error {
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
	m.mu.Lock()
	defer m.mu.Unlock()
	m.sensors = append(m.sensors, r)
	m.sensors = trimRing(m.sensors, m.maxSensors)
	return nil
}

func (m *Memory) WritePower(_ context.Context, r PowerReading) error {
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
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.power == nil {
		m.power = map[string]PowerReading{}
	}
	m.power[r.DeviceID] = r
	return nil
}

func (m *Memory) WriteFirmware(_ context.Context, c FirmwareComponent) error {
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
	m.mu.Lock()
	defer m.mu.Unlock()
	m.firmware = append(m.firmware, c)
	m.firmware = trimRing(m.firmware, m.maxFirmware)
	return nil
}

func (m *Memory) LatestPower(_ context.Context, deviceID string) (PowerReading, error) {
	if deviceID == "" {
		return PowerReading{}, fmt.Errorf("telemetry: device_id required")
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.power == nil {
		return PowerReading{}, nil
	}
	return m.power[deviceID], nil
}

func (m *Memory) ListFirmware(_ context.Context, deviceID string, limit int) ([]FirmwareComponent, error) {
	if deviceID == "" {
		return nil, fmt.Errorf("telemetry: device_id required")
	}
	if limit <= 0 {
		limit = 200
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	var latest time.Time
	for _, c := range m.firmware {
		if c.DeviceID == deviceID && c.TS.After(latest) {
			latest = c.TS
		}
	}
	var out []FirmwareComponent
	for _, c := range m.firmware {
		if c.DeviceID == deviceID && c.TS.Equal(latest) {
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

func (m *Memory) ListEvents(_ context.Context, deviceID string, since time.Time, limit int) ([]models.NormalizedEvent, error) {
	if deviceID == "" {
		return nil, fmt.Errorf("telemetry: device_id required")
	}
	if limit <= 0 {
		limit = 100
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	var out []models.NormalizedEvent
	for _, e := range m.events {
		if e.DeviceID != deviceID {
			continue
		}
		if !since.IsZero() && e.Timestamp.Before(since) {
			continue
		}
		out = append(out, e)
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].Timestamp.After(out[j].Timestamp)
	})
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (m *Memory) ListSensors(_ context.Context, deviceID string, since time.Time, limit int) ([]SensorReading, error) {
	if deviceID == "" {
		return nil, fmt.Errorf("telemetry: device_id required")
	}
	if limit <= 0 {
		limit = 100
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	var out []SensorReading
	if since.IsZero() {
		var latest time.Time
		for _, r := range m.sensors {
			if r.DeviceID == deviceID && r.TS.After(latest) {
				latest = r.TS
			}
		}
		for _, r := range m.sensors {
			if r.DeviceID == deviceID && r.TS.Equal(latest) {
				out = append(out, r)
			}
		}
		sort.Slice(out, func(i, j int) bool {
			return out[i].Sensor < out[j].Sensor
		})
	} else {
		for _, r := range m.sensors {
			if r.DeviceID != deviceID {
				continue
			}
			if r.TS.Before(since) {
				continue
			}
			out = append(out, r)
		}
		sort.Slice(out, func(i, j int) bool {
			return out[i].TS.After(out[j].TS)
		})
	}
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (m *Memory) WriteInventory(_ context.Context, snap InventorySnapshot) error {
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
	cp := InventorySnapshot{
		DeviceID: snap.DeviceID,
		Kind:     snap.Kind,
		TS:       snap.TS,
		Data:     make(map[string]any, len(snap.Data)),
	}
	maps.Copy(cp.Data, snap.Data)
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.inventory == nil {
		m.inventory = map[string]InventorySnapshot{}
	}
	m.inventory[snap.DeviceID+"\x00"+snap.Kind] = cp
	return nil
}

func (m *Memory) GetInventory(_ context.Context, deviceID, kind string) (InventorySnapshot, error) {
	if deviceID == "" {
		return InventorySnapshot{}, fmt.Errorf("telemetry: device_id required")
	}
	if kind == "" {
		return InventorySnapshot{}, fmt.Errorf("telemetry: inventory kind required")
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.inventory != nil {
		if snap, ok := m.inventory[deviceID+"\x00"+kind]; ok {
			cp := InventorySnapshot{
				DeviceID: snap.DeviceID,
				Kind:     snap.Kind,
				TS:       snap.TS,
				Data:     make(map[string]any, len(snap.Data)),
			}
			maps.Copy(cp.Data, snap.Data)
			return cp, nil
		}
	}
	return InventorySnapshot{DeviceID: deviceID, Kind: kind, Data: map[string]any{}}, nil
}

func newID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("evt-%d", time.Now().UnixNano())
	}
	return hex.EncodeToString(b[:])
}

var _ Store = (*Memory)(nil)
