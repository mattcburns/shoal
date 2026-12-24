// SPDX-License-Identifier: AGPL-3.0-or-later

package discover

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/mattcburns/shoal/internal/common/models"
	"github.com/mattcburns/shoal/internal/common/redact"
	"github.com/mattcburns/shoal/internal/common/validate"
	"github.com/mattcburns/shoal/internal/core/fewshot"
)

type ConfirmRequest struct {
	Kind     string                     `json:"kind"`
	Input    map[string]any             `json:"input"`
	Partial  *models.NormalizedAsset    `json:"partial,omitempty"`
	Result   models.NormalizationResult `json:"result"`
	DeviceID string                     `json:"device_id,omitempty"`
}

type ConfirmResult struct {
	Learned bool   `json:"learned"`
	ID      string `json:"id,omitempty"`
	Prompt  string `json:"prompt"`
}

func (s *Service) Confirm(ctx context.Context, req ConfirmRequest) (ConfirmResult, error) {
	if s.FewShot == nil {
		return ConfirmResult{}, fmt.Errorf("discover: few-shot store not configured (set SHOAL_FEWSHOT_DIR)")
	}
	kind := strings.ToLower(strings.TrimSpace(req.Kind))
	switch kind {
	case "redfish_json", "csv", "photo":
	default:
		return ConfirmResult{}, fmt.Errorf("discover: confirm kind must be redfish_json, csv, or photo")
	}
	if req.Input == nil {
		return ConfirmResult{}, fmt.Errorf("discover: confirm input is required")
	}
	if hasSensitiveKeys(req.Input) {
		return ConfirmResult{}, fmt.Errorf("discover: confirm input must not include secret-shaped keys (strip password/token fields entirely)")
	}
	clean := redact.Map(req.Input)
	if err := validate.NormalizationResult(req.Result); err != nil {
		return ConfirmResult{}, fmt.Errorf("discover: confirm result: %w", err)
	}
	out := req.Result
	out.NeedsReview = false

	ex := fewshot.Example{
		CreatedAt: time.Now().UTC(),
		Prompt:    fewshot.PromptReconcileAsset,
		Kind:      kind,
		Input:     clean,
		Partial:   req.Partial,
		Output:    out,
		Source:    "operator_confirm",
		DeviceID:  req.DeviceID,
	}
	stored, err := s.FewShot.Append(ctx, ex)
	if err != nil {
		return ConfirmResult{}, fmt.Errorf("discover: learn: %w", err)
	}
	if s.Log != nil {
		s.Log.Info("discover confirmed few-shot",
			"kind", kind,
			"serial", out.Asset.Serial,
			"device_id", req.DeviceID,
			"id", stored.ID,
		)
	}
	return ConfirmResult{
		Learned: true,
		ID:      stored.ID,
		Prompt:  fewshot.PromptReconcileAsset,
	}, nil
}

func hasSensitiveKeys(m map[string]any) bool {
	if m == nil {
		return false
	}
	for k, v := range m {
		if redact.IsSensitiveKey(k) {
			return true
		}
		switch t := v.(type) {
		case map[string]any:
			if hasSensitiveKeys(t) {
				return true
			}
		case []any:
			for _, el := range t {
				if nested, ok := el.(map[string]any); ok && hasSensitiveKeys(nested) {
					return true
				}
			}
		}
	}
	return false
}
