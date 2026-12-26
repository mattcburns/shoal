// SPDX-License-Identifier: AGPL-3.0-or-later

package observe_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"testing"

	"github.com/mattcburns/shoal/internal/common/redfish"
	"github.com/mattcburns/shoal/internal/observe"
)

func TestCaptureScreenshot(t *testing.T) {
	pngBytes := []byte{0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a}
	fakeBMC := redfish.NewFake()
	fakeBMC.Screenshot = &redfish.Screenshot{
		Image:     pngBytes,
		MediaType: "image/png",
		Vendor:    redfish.VendorDell,
		Kind:      redfish.ScreenshotCurrent,
		Source:    "dell_export_server_screenshot",
	}

	svc := observe.New(nil, nil, nil, nil)

	out, raw, err := svc.CaptureScreenshot(context.Background(), observe.ScreenshotInput{
		DeviceID: "dev-shot-1",
		BMC:      fakeBMC,
		Inline:   false,
	})
	if err != nil {
		t.Fatalf("CaptureScreenshot: %v", err)
	}
	if !bytes.Equal(raw, pngBytes) {
		t.Fatalf("raw bytes mismatch")
	}
	if out.ImageBase64 != "" {
		t.Fatalf("expected empty ImageBase64 when Inline=false")
	}
	if out.SizeBytes != len(pngBytes) || out.MediaType != "image/png" || out.Vendor != "dell" {
		t.Fatalf("unexpected output: %+v", out)
	}

	outInline, _, err := svc.CaptureScreenshot(context.Background(), observe.ScreenshotInput{
		DeviceID: "dev-shot-1",
		BMC:      fakeBMC,
		Inline:   true,
	})
	if err != nil {
		t.Fatalf("CaptureScreenshot inline: %v", err)
	}
	if outInline.ImageBase64 != base64.StdEncoding.EncodeToString(pngBytes) {
		t.Fatalf("unexpected base64: %q", outInline.ImageBase64)
	}
}

func TestCaptureScreenshotValidation(t *testing.T) {
	svc := observe.New(nil, nil, nil, nil)
	if _, _, err := svc.CaptureScreenshot(context.Background(), observe.ScreenshotInput{}); err == nil {
		t.Fatal("expected error for missing device_id")
	}
	if _, _, err := svc.CaptureScreenshot(context.Background(), observe.ScreenshotInput{DeviceID: "d1"}); err == nil {
		t.Fatal("expected error for missing bmc")
	}
}
