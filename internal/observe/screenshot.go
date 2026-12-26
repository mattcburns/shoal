// SPDX-License-Identifier: AGPL-3.0-or-later

package observe

import (
	"context"
	"encoding/base64"
	"fmt"

	"github.com/mattcburns/shoal/internal/common/redfish"
)

type ScreenshotInput struct {
	DeviceID string
	BMC      redfish.BMC
	SystemID string
	Kind     redfish.ScreenshotKind
	Inline   bool
}

type ScreenshotOutput struct {
	DeviceID    string              `json:"device_id"`
	Source      string              `json:"source"`
	Vendor      string              `json:"vendor,omitempty"`
	Kind        string              `json:"kind,omitempty"`
	MediaType   string              `json:"media_type,omitempty"`
	SizeBytes   int                 `json:"size_bytes"`
	ImageBase64 string              `json:"image_base64,omitempty"`
	Capture     *redfish.Screenshot `json:"capture,omitempty"`
}

func (s *Service) CaptureScreenshot(ctx context.Context, in ScreenshotInput) (ScreenshotOutput, []byte, error) {
	if in.DeviceID == "" {
		return ScreenshotOutput{}, nil, fmt.Errorf("observe: device_id required")
	}
	if in.BMC == nil {
		return ScreenshotOutput{}, nil, fmt.Errorf("observe: bmc required for Redfish capture")
	}
	kind := in.Kind
	if kind == "" {
		kind = redfish.ScreenshotCurrent
	}
	shot, err := in.BMC.CaptureScreenshot(ctx, in.SystemID, kind)
	meta := shot
	meta.Image = nil
	out := ScreenshotOutput{
		DeviceID: in.DeviceID,
		Vendor:   string(shot.Vendor),
		Kind:     string(kind),
		Capture:  &meta,
	}
	if err != nil {
		if s.Log != nil {
			s.Log.Warn("redfish screenshot failed",
				"device_id", in.DeviceID,
				"vendor", string(shot.Vendor),
				"debug_steps", len(shot.Debug),
				"err", err.Error(),
			)
		}
		return out, nil, fmt.Errorf("observe: redfish capture: %w", err)
	}
	source := "redfish_" + string(shot.Vendor)
	if shot.Source != "" {
		source = shot.Source
	}
	out.Source = source
	out.MediaType = shot.MediaType
	out.SizeBytes = len(shot.Image)
	if in.Inline && len(shot.Image) > 0 {
		out.ImageBase64 = base64.StdEncoding.EncodeToString(shot.Image)
	}
	return out, shot.Image, nil
}
