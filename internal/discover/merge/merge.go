// SPDX-License-Identifier: AGPL-3.0-or-later

package merge

import (
	"strings"

	"github.com/mattcburns/shoal/internal/common/models"
	"github.com/mattcburns/shoal/internal/discover/adapters"
	"github.com/mattcburns/shoal/internal/discover/gate"
)

func Results(partial adapters.Partial) models.NormalizationResult {
	out := models.NormalizationResult{
		Asset:       partial.Asset,
		Confidences: append([]models.FieldConfidence(nil), partial.Confidences...),
	}
	out.NeedsReview = !gate.Accept(partial) || lowRequired(out)
	return out
}

func lowRequired(r models.NormalizationResult) bool {
	for _, field := range []string{"serial", "bmc_ip"} {
		for _, fc := range r.Confidences {
			if strings.EqualFold(fc.Field, field) && fc.Confidence < gate.MinConfidence {
				return true
			}
		}
	}
	return false
}
