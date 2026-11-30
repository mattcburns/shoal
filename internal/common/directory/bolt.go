// SPDX-License-Identifier: AGPL-3.0-or-later

package directory

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/mattcburns/shoal/internal/common/models"
	"github.com/mattcburns/shoal/internal/common/state"
	bolt "go.etcd.io/bbolt"
)

// BoltStore is the device directory backed by the shared state database.
type BoltStore struct {
	db *state.DB
}

// NewBolt returns a directory store on db. db must stay open for the store's lifetime.
func NewBolt(db *state.DB) *BoltStore {
	return &BoltStore{db: db}
}

// ListDevices implements Store.
func (s *BoltStore) ListDevices(context.Context) ([]models.DeviceIdentity, error) {
	var out []models.DeviceIdentity
	err := s.db.View(func(tx *bolt.Tx) error {
		c := tx.Bucket([]byte(state.BucketDevices)).Cursor()
		for k, v := c.First(); k != nil; k, v = c.Next() {
			var d models.DeviceIdentity
			if err := json.Unmarshal(v, &d); err != nil {
				return fmt.Errorf("directory: decode %q: %w", k, err)
			}
			out = append(out, d)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if out == nil {
		out = []models.DeviceIdentity{}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

// GetDevice implements Store.
func (s *BoltStore) GetDevice(_ context.Context, id string) (models.DeviceIdentity, error) {
	id = strings.TrimSpace(id)
	var d models.DeviceIdentity
	var found bool
	err := s.db.View(func(tx *bolt.Tx) error {
		raw := tx.Bucket([]byte(state.BucketDevices)).Get([]byte(id))
		if raw == nil {
			return nil
		}
		found = true
		return json.Unmarshal(raw, &d)
	})
	if err != nil {
		return models.DeviceIdentity{}, err
	}
	if !found {
		return models.DeviceIdentity{}, fmt.Errorf("directory: get %q: %w", id, ErrNotFound)
	}
	return d, nil
}

// UpsertDevice implements Store.
func (s *BoltStore) UpsertDevice(_ context.Context, d models.DeviceIdentity) (string, error) {
	d.Serial = strings.TrimSpace(d.Serial)
	d.Name = strings.TrimSpace(d.Name)
	var id string
	err := s.db.Update(func(tx *bolt.Tx) error {
		devs := tx.Bucket([]byte(state.BucketDevices))
		bySerial := tx.Bucket([]byte(state.BucketDevicesBySerial))
		byName := tx.Bucket([]byte(state.BucketDevicesByName))
		id = strings.TrimSpace(d.ID)
		if id == "" && d.Serial != "" {
			if existing := bySerial.Get([]byte(d.Serial)); len(existing) > 0 {
				id = string(existing)
			}
		}
		if id == "" {
			id = state.NewUUIDv7()
		}
		d.ID = id
		if d.SiteID == "" {
			d.SiteID = s.db.SiteID()
		}
		if d.TenantID == "" {
			d.TenantID = s.db.TenantID()
		}
		if prevRaw := devs.Get([]byte(id)); prevRaw != nil {
			var prev models.DeviceIdentity
			if json.Unmarshal(prevRaw, &prev) == nil {
				if prev.Serial != "" && prev.Serial != d.Serial {
					_ = bySerial.Delete([]byte(prev.Serial))
				}
				if prev.Name != "" && prev.Name != d.Name {
					_ = byName.Delete([]byte(prev.Name))
				}
			}
		}
		raw, err := json.Marshal(d)
		if err != nil {
			return err
		}
		if err := devs.Put([]byte(id), raw); err != nil {
			return err
		}
		if d.Serial != "" {
			if err := bySerial.Put([]byte(d.Serial), []byte(id)); err != nil {
				return err
			}
		}
		if d.Name != "" {
			if err := byName.Put([]byte(d.Name), []byte(id)); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	return id, nil
}

// SetLifecycle implements Store.
func (s *BoltStore) SetLifecycle(_ context.Context, deviceKey string, st models.LifecycleState) error {
	return s.db.Update(func(tx *bolt.Tx) error {
		id := resolveTx(tx, deviceKey)
		if id == "" {
			return fmt.Errorf("directory: set lifecycle %q: %w", deviceKey, ErrNotFound)
		}
		devs := tx.Bucket([]byte(state.BucketDevices))
		raw := devs.Get([]byte(id))
		if raw == nil {
			return fmt.Errorf("directory: set lifecycle %q: %w", deviceKey, ErrNotFound)
		}
		var d models.DeviceIdentity
		if err := json.Unmarshal(raw, &d); err != nil {
			return err
		}
		d.LifecycleState = st
		next, err := json.Marshal(d)
		if err != nil {
			return err
		}
		return devs.Put([]byte(id), next)
	})
}

// ResolveDeviceID implements Store.
func (s *BoltStore) ResolveDeviceID(_ context.Context, key string) (string, error) {
	var id string
	err := s.db.View(func(tx *bolt.Tx) error {
		id = resolveTx(tx, key)
		return nil
	})
	if err != nil {
		return "", err
	}
	if id == "" {
		return "", fmt.Errorf("directory: resolve %q: %w", key, ErrNotFound)
	}
	return id, nil
}

// DeleteDevice implements Store.
func (s *BoltStore) DeleteDevice(_ context.Context, id string) error {
	id = strings.TrimSpace(id)
	return s.db.Update(func(tx *bolt.Tx) error {
		devs := tx.Bucket([]byte(state.BucketDevices))
		raw := devs.Get([]byte(id))
		if raw == nil {
			return fmt.Errorf("directory: delete %q: %w", id, ErrNotFound)
		}
		var d models.DeviceIdentity
		_ = json.Unmarshal(raw, &d)
		if err := devs.Delete([]byte(id)); err != nil {
			return err
		}
		if d.Serial != "" {
			_ = tx.Bucket([]byte(state.BucketDevicesBySerial)).Delete([]byte(d.Serial))
		}
		if d.Name != "" {
			_ = tx.Bucket([]byte(state.BucketDevicesByName)).Delete([]byte(d.Name))
		}
		return nil
	})
}

func resolveTx(tx *bolt.Tx, key string) string {
	key = strings.TrimSpace(key)
	if key == "" {
		return ""
	}
	if id := tx.Bucket([]byte(state.BucketDevicesBySerial)).Get([]byte(key)); len(id) > 0 {
		return string(id)
	}
	if id := tx.Bucket([]byte(state.BucketDevicesByName)).Get([]byte(key)); len(id) > 0 {
		return string(id)
	}
	if tx.Bucket([]byte(state.BucketDevices)).Get([]byte(key)) != nil {
		return key
	}
	return ""
}

var _ Store = (*BoltStore)(nil)
