// SPDX-License-Identifier: AGPL-3.0-or-later

package validate

import (
	"fmt"
	"strings"

	"github.com/mattcburns/shoal/internal/common/models"
	"github.com/mattcburns/shoal/internal/common/redact"
)

func NormalizedAsset(a models.NormalizedAsset) error {
	if strings.TrimSpace(a.Serial) == "" {
		return fmt.Errorf("validate: asset serial is required")
	}
	if strings.TrimSpace(a.BMCIP) == "" {
		return fmt.Errorf("validate: asset bmc_ip is required")
	}
	if a.CredentialRef != "" {
		if strings.ContainsAny(a.CredentialRef, "/\\") {
			return fmt.Errorf("validate: invalid credential_ref")
		}
	}
	return nil
}

func FieldConfidence(fc models.FieldConfidence) error {
	if strings.TrimSpace(fc.Field) == "" {
		return fmt.Errorf("validate: confidence field name is required")
	}
	if fc.Confidence < 0 || fc.Confidence > 1 {
		return fmt.Errorf("validate: confidence for %q must be in [0,1]", fc.Field)
	}
	src := strings.ToLower(fc.Source)
	if src != "deterministic" && src != "ai" {
		return fmt.Errorf("validate: confidence source for %q must be deterministic or ai", fc.Field)
	}
	if src == "ai" && strings.TrimSpace(fc.Evidence) == "" {
		return fmt.Errorf("validate: AI confidence for %q requires evidence", fc.Field)
	}
	return nil
}

func NormalizationResult(r models.NormalizationResult) error {
	if err := NormalizedAsset(r.Asset); err != nil {
		return err
	}
	for _, fc := range r.Confidences {
		if err := FieldConfidence(fc); err != nil {
			return err
		}
	}
	return nil
}

func NormalizedEvent(e models.NormalizedEvent) error {
	if strings.TrimSpace(e.DeviceID) == "" {
		return fmt.Errorf("validate: event device_id is required")
	}
	if strings.TrimSpace(e.Message) == "" {
		return fmt.Errorf("validate: event message is required")
	}
	if e.Raw != nil && redact.ContainsSensitiveKey(e.Raw) {
		return fmt.Errorf("validate: event raw still contains sensitive keys")
	}
	return nil
}
