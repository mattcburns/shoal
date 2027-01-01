// SPDX-License-Identifier: AGPL-3.0-or-later

package directory

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"maps"
	"sync/atomic"
	"time"

	"github.com/mattcburns/shoal/internal/common/models"
)

var ErrNotFound = errors.New("directory: device not found")

type ListPageQuery struct {
	Limit  int
	Cursor string
	Labels map[string]string
}

type DevicePage struct {
	Devices    []models.DeviceIdentity
	NextCursor string
}

type Store interface {
	ListDevices(ctx context.Context) ([]models.DeviceIdentity, error)

	ListDevicesPage(ctx context.Context, q ListPageQuery) (DevicePage, error)

	GetDevice(ctx context.Context, id string) (models.DeviceIdentity, error)

	UpsertDevice(ctx context.Context, d models.DeviceIdentity) (string, error)

	SetLifecycle(ctx context.Context, deviceKey string, state models.LifecycleState) error

	ResolveDeviceID(ctx context.Context, key string) (string, error)

	DeleteDevice(ctx context.Context, id string) error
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
	if len(d.PreviousCredentials) > 0 {
		prev := make([]models.CredentialHistoryEntry, len(d.PreviousCredentials))
		copy(prev, d.PreviousCredentials)
		d.PreviousCredentials = prev
	}
	return d
}
