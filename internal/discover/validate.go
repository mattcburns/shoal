// SPDX-License-Identifier: AGPL-3.0-or-later

package discover

import (
	"fmt"
	"strings"

	"github.com/mattcburns/shoal/internal/common/models"
)

// RawAssetInput checks kind and payload presence.
func RawAssetInput(in models.RawAssetInput) error {
	switch strings.ToLower(in.Kind) {
	case "redfish_json":
		if len(in.RedfishJSON) == 0 {
			return fmt.Errorf("validate: redfish_json payload is required")
		}
	case "csv":
		if len(in.CSVRow) == 0 {
			return fmt.Errorf("validate: csv_row payload is required")
		}
	default:
		return fmt.Errorf("validate: unknown raw asset kind %q", in.Kind)
	}
	return nil
}
