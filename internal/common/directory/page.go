// SPDX-License-Identifier: AGPL-3.0-or-later

package directory

import (
	"fmt"
	"strings"

	"github.com/mattcburns/shoal/internal/common/models"
	"github.com/mattcburns/shoal/internal/common/sqlite"
)

func pageDevices(all []models.DeviceIdentity, q ListPageQuery) (DevicePage, error) {
	limit := sqlite.ClampPageLimit(q.Limit, sqlite.DefaultPageLimit)
	after := ""
	if strings.TrimSpace(q.Cursor) != "" {
		cur, err := sqlite.DecodeCursor(q.Cursor)
		if err != nil {
			return DevicePage{}, fmt.Errorf("directory: invalid cursor: %w", err)
		}
		if len(cur.Keys) != 1 {
			return DevicePage{}, fmt.Errorf("directory: %w", sqlite.ErrInvalidCursor)
		}
		after = cur.Keys[0]
	}
	filtered := make([]models.DeviceIdentity, 0, len(all))
	for _, d := range all {
		if after != "" && d.ID <= after {
			continue
		}
		if !matchesLabels(d.Labels, q.Labels) {
			continue
		}
		filtered = append(filtered, d)
	}
	page := DevicePage{Devices: filtered}
	if len(filtered) > limit {
		page.Devices = filtered[:limit]
		next, err := sqlite.NextCursor(true, page.Devices[len(page.Devices)-1].ID)
		if err != nil {
			return DevicePage{}, err
		}
		page.NextCursor = next
	}
	if page.Devices == nil {
		page.Devices = []models.DeviceIdentity{}
	}
	return page, nil
}

func matchesLabels(devLabels, filter map[string]string) bool {
	for k, want := range filter {
		if devLabels[k] != want {
			return false
		}
	}
	return true
}
