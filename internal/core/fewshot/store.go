// SPDX-License-Identifier: AGPL-3.0-or-later

package fewshot

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/mattcburns/shoal/internal/common/models"
	"github.com/mattcburns/shoal/internal/common/redact"
)

const PromptReconcileAsset = "reconcile_asset.v1"

const DefaultLoadLimit = 12

type Example struct {
	ID        string                     `json:"id"`
	CreatedAt time.Time                  `json:"created_at"`
	Prompt    string                     `json:"prompt"`
	Kind      string                     `json:"kind"`
	Input     map[string]any             `json:"input"`
	Partial   *models.NormalizedAsset    `json:"partial,omitempty"`
	Output    models.NormalizationResult `json:"output"`
	Source    string                     `json:"source"`
	DeviceID  string                     `json:"device_id,omitempty"`
}

type Store interface {
	Append(ctx context.Context, ex Example) (Example, error)
	Load(ctx context.Context, prompt string, limit int) ([]Example, error)
}

func ValidateExample(ex Example) error {
	if ex.Prompt == "" {
		return fmt.Errorf("fewshot: prompt name required")
	}
	if ex.Kind == "" {
		return fmt.Errorf("fewshot: kind required")
	}
	if ex.Input == nil {
		return fmt.Errorf("fewshot: input required")
	}
	if redact.ContainsSensitiveKey(ex.Input) {
		return fmt.Errorf("fewshot: input still contains sensitive keys")
	}
	if ex.Source == "" {
		return fmt.Errorf("fewshot: source required")
	}
	if ex.Output.Asset.Serial == "" || ex.Output.Asset.BMCIP == "" {
		return fmt.Errorf("fewshot: output asset requires serial and bmc_ip")
	}
	return nil
}

func FormatForPrompt(examples []Example) string {
	if len(examples) == 0 {
		return ""
	}
	var buf []byte
	for _, ex := range examples {
		type pair struct {
			Input  map[string]any             `json:"input"`
			Output models.NormalizationResult `json:"output"`
		}
		line, err := json.Marshal(pair{Input: ex.Input, Output: ex.Output})
		if err != nil {
			continue
		}
		buf = append(buf, line...)
		buf = append(buf, '\n')
	}
	return string(buf)
}
