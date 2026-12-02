// SPDX-License-Identifier: AGPL-3.0-or-later

package directory

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"sync"

	"github.com/mattcburns/shoal/internal/common/models"
)

// Memory is an in-process Store implementation for unit tests.
type Memory struct {
	mu      sync.RWMutex
	devices map[string]models.DeviceIdentity
}

// NewMemory returns an empty in-memory directory store.
func NewMemory() *Memory {
	return &Memory{devices: map[string]models.DeviceIdentity{}}
}

// ListDevices implements Store.
func (m *Memory) ListDevices(_ context.Context) ([]models.DeviceIdentity, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]models.DeviceIdentity, 0, len(m.devices))
	for _, d := range m.devices {
		out = append(out, d)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

// GetDevice implements Store.
func (m *Memory) GetDevice(_ context.Context, id string) (models.DeviceIdentity, error) {
	id = strings.TrimSpace(id)
	m.mu.RLock()
	defer m.mu.RUnlock()
	d, ok := m.devices[id]
	if !ok {
		return models.DeviceIdentity{}, fmt.Errorf("directory: get %q: %w", id, ErrNotFound)
	}
	return d, nil
}

// UpsertDevice implements Store.
func (m *Memory) UpsertDevice(_ context.Context, d models.DeviceIdentity) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	d.Serial = strings.TrimSpace(d.Serial)
	normalizeIdentityFields(&d)
	id := strings.TrimSpace(d.ID)
	if id == "" {
		if d.Serial != "" {
			if existingID := m.findIDBySerialLocked(d.Serial); existingID != "" {
				id = existingID
			} else {
				id = d.Serial
			}
		} else {
			id = generateID()
		}
	}
	d.ID = id
	m.devices[id] = d
	return id, nil
}

// SetLifecycle implements Store.
func (m *Memory) SetLifecycle(_ context.Context, deviceKey string, state models.LifecycleState) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	id := m.resolveLocked(deviceKey)
	if id == "" {
		return fmt.Errorf("directory: set lifecycle %q: %w", deviceKey, ErrNotFound)
	}
	d := m.devices[id]
	d.LifecycleState = state
	m.devices[id] = d
	return nil
}

// ResolveDeviceID implements Store.
func (m *Memory) ResolveDeviceID(_ context.Context, key string) (string, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	id := m.resolveLocked(key)
	if id == "" {
		return "", fmt.Errorf("directory: resolve %q: %w", key, ErrNotFound)
	}
	return id, nil
}

// DeleteDevice implements Store.
func (m *Memory) DeleteDevice(_ context.Context, id string) error {
	id = strings.TrimSpace(id)
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.devices[id]; !ok {
		return fmt.Errorf("directory: delete %q: %w", id, ErrNotFound)
	}
	delete(m.devices, id)
	return nil
}

func (m *Memory) resolveLocked(key string) string {
	key = strings.TrimSpace(key)
	if key == "" {
		return ""
	}
	if id := m.findIDBySerialLocked(key); id != "" {
		return id
	}
	for _, d := range m.devices {
		if d.Name != "" && d.Name == key {
			return d.ID
		}
	}
	if _, ok := m.devices[key]; ok {
		return key
	}
	return ""
}

func (m *Memory) findIDBySerialLocked(serial string) string {
	for _, d := range m.devices {
		if d.Serial != "" && d.Serial == serial {
			return d.ID
		}
	}
	return ""
}

var _ Store = (*Memory)(nil)
