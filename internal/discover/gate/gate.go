// SPDX-License-Identifier: AGPL-3.0-or-later

package gate

import (
	"strings"

	"github.com/mattcburns/shoal/internal/common/models"
	"github.com/mattcburns/shoal/internal/discover/adapters"
)

const MinConfidence = 0.6

func Accept(p adapters.Partial) bool {
	if strings.TrimSpace(p.Asset.Serial) == "" || strings.TrimSpace(p.Asset.BMCIP) == "" {
		return false
	}
	need := map[string]bool{"serial": false, "bmc_ip": false}
	for _, fc := range p.Confidences {
		f := strings.ToLower(fc.Field)
		if _, ok := need[f]; !ok {
			continue
		}
		if fc.Confidence >= MinConfidence {
			need[f] = true
		}
	}
	if !need["serial"] {
		if p.Asset.Serial != "" && confidenceFor(p.Confidences, "serial") == 0 {
			need["serial"] = true
		}
	}
	if !need["bmc_ip"] {
		if p.Asset.BMCIP != "" && confidenceFor(p.Confidences, "bmc_ip") == 0 {
			need["bmc_ip"] = true
		}
	}
	for _, ok := range need {
		if !ok {
			return false
		}
	}
	return true
}

func confidenceFor(list []models.FieldConfidence, field string) float64 {
	for _, fc := range list {
		if strings.EqualFold(fc.Field, field) {
			return fc.Confidence
		}
	}
	return 0
}
