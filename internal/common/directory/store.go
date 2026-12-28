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

type Store interface {
	ListDevices(ctx context.Context) ([]models.DeviceIdentity, error)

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
	return d
}
