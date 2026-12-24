// SPDX-License-Identifier: AGPL-3.0-or-later

package adapters

import (
	"fmt"
	"strings"

	"github.com/mattcburns/shoal/internal/common/models"
)

type Partial struct {
	Asset       models.NormalizedAsset
	Confidences []models.FieldConfidence
}

type Adapter interface {
	Kind() string
	Parse(in models.RawAssetInput) (Partial, error)
}

func conf(field string, c float64, evidence string) models.FieldConfidence {
	return models.FieldConfidence{
		Field:      field,
		Confidence: c,
		Source:     "deterministic",
		Evidence:   evidence,
	}
}

func firstString(m map[string]any, keys ...string) (val, key string) {
	for _, k := range keys {
		if v, ok := m[k]; ok {
			switch t := v.(type) {
			case string:
				if s := strings.TrimSpace(t); s != "" {
					return s, k
				}
			case fmt.Stringer:
				if s := strings.TrimSpace(t.String()); s != "" {
					return s, k
				}
			}
		}
		for mk, mv := range m {
			if strings.EqualFold(mk, k) {
				if s, ok := mv.(string); ok {
					if s = strings.TrimSpace(s); s != "" {
						return s, mk
					}
				}
			}
		}
	}
	return "", ""
}
