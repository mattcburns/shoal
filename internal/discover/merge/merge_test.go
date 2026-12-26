// SPDX-License-Identifier: AGPL-3.0-or-later

package merge_test

import (
	"testing"

	"github.com/mattcburns/shoal/internal/common/models"
	"github.com/mattcburns/shoal/internal/discover/adapters"
	"github.com/mattcburns/shoal/internal/discover/merge"
)

func TestResultsAcceptsCompleteDeterministic(t *testing.T) {
	partial := adapters.Partial{
		Asset: models.NormalizedAsset{Serial: "DET", BMCIP: "1.1.1.1", Vendor: "Dell"},
		Confidences: []models.FieldConfidence{
			{Field: "serial", Confidence: 0.95, Source: "deterministic"},
			{Field: "bmc_ip", Confidence: 0.95, Source: "deterministic"},
		},
	}
	got := merge.Results(partial)
	if got.Asset.Serial != "DET" {
		t.Fatalf("serial %q", got.Asset.Serial)
	}
	if got.NeedsReview {
		t.Fatal("expected needs_review=false for complete deterministic asset")
	}
}

func TestResultsFlagsIncompleteOrLowConfidence(t *testing.T) {
	incomplete := adapters.Partial{
		Asset: models.NormalizedAsset{BMCIP: "1.1.1.1"},
	}
	if !merge.Results(incomplete).NeedsReview {
		t.Fatal("expected needs_review=true for missing serial")
	}

	lowConf := adapters.Partial{
		Asset: models.NormalizedAsset{Serial: "S1", BMCIP: "1.1.1.1"},
		Confidences: []models.FieldConfidence{
			{Field: "serial", Confidence: 0.4, Source: "deterministic"},
			{Field: "bmc_ip", Confidence: 0.95, Source: "deterministic"},
		},
	}
	if !merge.Results(lowConf).NeedsReview {
		t.Fatal("expected needs_review=true for low-confidence required field")
	}
}
