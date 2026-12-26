// SPDX-License-Identifier: AGPL-3.0-or-later

package directory

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/mattcburns/shoal/internal/common/models"
)

var ErrNotFound = errors.New("directory: device not found")

type Store interface {
	ListDevices(ctx context.Context) ([]models.DeviceIdentity, error)

	GetDevice(ctx context.Context, id string) (models.DeviceIdentity, error)

	UpsertDevice(ctx context.Context, d models.DeviceIdentity) (string, error)

	SetLifecycle(ctx context.Context, deviceKey string, state models.LifecycleState) error

	ResolveDeviceID(ctx context.Context, key string) (string, error)

	DeleteDevice(ctx context.Context, id string) error
}

type FileStore struct {
	path    string
	mu      sync.RWMutex
	devices map[string]models.DeviceIdentity
}

func NewFileStore(dir string) (*FileStore, error) {
	if strings.TrimSpace(dir) == "" {
		return nil, fmt.Errorf("directory: empty store directory")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("directory: mkdir: %w", err)
	}
	fs := &FileStore{
		path:    filepath.Join(dir, "devices.json"),
		devices: map[string]models.DeviceIdentity{},
	}
	if err := fs.load(); err != nil {
		return nil, err
	}
	return fs, nil
}

func (f *FileStore) load() error {
	b, err := os.ReadFile(f.path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("directory: read: %w", err)
	}
	if len(b) == 0 {
		return nil
	}
	var m map[string]models.DeviceIdentity
	if err := json.Unmarshal(b, &m); err != nil {
		return fmt.Errorf("directory: decode: %w", err)
	}
	if m == nil {
		m = map[string]models.DeviceIdentity{}
	}
	f.devices = m
	return nil
}

func (f *FileStore) persist() error {
	b, err := json.MarshalIndent(f.devices, "", "  ")
	if err != nil {
		return fmt.Errorf("directory: encode: %w", err)
	}
	tmp := f.path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return fmt.Errorf("directory: write: %w", err)
	}
	if err := os.Rename(tmp, f.path); err != nil {
		return fmt.Errorf("directory: rename: %w", err)
	}
	return nil
}

func (f *FileStore) ListDevices(_ context.Context) ([]models.DeviceIdentity, error) {
	f.mu.RLock()
	defer f.mu.RUnlock()
	out := make([]models.DeviceIdentity, 0, len(f.devices))
	for _, d := range f.devices {
		out = append(out, cloneDevice(d))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

func (f *FileStore) GetDevice(_ context.Context, id string) (models.DeviceIdentity, error) {
	id = strings.TrimSpace(id)
	f.mu.RLock()
	defer f.mu.RUnlock()
	d, ok := f.devices[id]
	if !ok {
		return models.DeviceIdentity{}, fmt.Errorf("directory: get %q: %w", id, ErrNotFound)
	}
	return cloneDevice(d), nil
}

func (f *FileStore) UpsertDevice(_ context.Context, d models.DeviceIdentity) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	d.Serial = strings.TrimSpace(d.Serial)

	id := strings.TrimSpace(d.ID)
	if id == "" {
		if d.Serial != "" {
			if existingID := f.findIDBySerialLocked(d.Serial); existingID != "" {
				id = existingID
			} else {
				id = d.Serial
			}
		} else {
			id = generateID()
		}
	}
	d.ID = id
	d = cloneDevice(d)

	prev, existed := f.devices[id]
	f.devices[id] = d
	if err := f.persist(); err != nil {
		if existed {
			f.devices[id] = prev
		} else {
			delete(f.devices, id)
		}
		return "", err
	}
	return id, nil
}

func (f *FileStore) SetLifecycle(_ context.Context, deviceKey string, state models.LifecycleState) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	id := f.resolveLocked(deviceKey)
	if id == "" {
		return fmt.Errorf("directory: set lifecycle %q: %w", deviceKey, ErrNotFound)
	}
	prev := f.devices[id]
	d := prev
	d.LifecycleState = state
	f.devices[id] = d
	if err := f.persist(); err != nil {
		f.devices[id] = prev
		return err
	}
	return nil
}

func (f *FileStore) ResolveDeviceID(_ context.Context, key string) (string, error) {
	f.mu.RLock()
	defer f.mu.RUnlock()
	id := f.resolveLocked(key)
	if id == "" {
		return "", fmt.Errorf("directory: resolve %q: %w", key, ErrNotFound)
	}
	return id, nil
}

func (f *FileStore) DeleteDevice(_ context.Context, id string) error {
	id = strings.TrimSpace(id)
	f.mu.Lock()
	defer f.mu.Unlock()
	prev, ok := f.devices[id]
	if !ok {
		return fmt.Errorf("directory: delete %q: %w", id, ErrNotFound)
	}
	delete(f.devices, id)
	if err := f.persist(); err != nil {
		f.devices[id] = prev
		return err
	}
	return nil
}

func (f *FileStore) resolveLocked(key string) string {
	key = strings.TrimSpace(key)
	if key == "" {
		return ""
	}
	if id := f.findIDBySerialLocked(key); id != "" {
		return id
	}
	for _, d := range f.devices {
		if d.Name != "" && d.Name == key {
			return d.ID
		}
	}
	if _, ok := f.devices[key]; ok {
		return key
	}
	return ""
}

func (f *FileStore) findIDBySerialLocked(serial string) string {
	for _, d := range f.devices {
		if d.Serial != "" && d.Serial == serial {
			return d.ID
		}
	}
	return ""
}

var idFallbackCounter atomic.Uint64

func generateID() string {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err == nil {
		return fmt.Sprintf("dev-%x", b)
	}
	n := idFallbackCounter.Add(1)
	return fmt.Sprintf("dev-fallback-%d-%d", time.Now().UnixNano(), n)
}

func cloneDevice(d models.DeviceIdentity) models.DeviceIdentity {
	if d.Labels != nil {
		d.Labels = maps.Clone(d.Labels)
	}
	return d
}

var _ Store = (*FileStore)(nil)
