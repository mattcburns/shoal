// SPDX-License-Identifier: AGPL-3.0-or-later

package sanitize

import (
	"strings"
	"testing"
	"time"

	"github.com/mattcburns/shoal/internal/common/security"
)

func TestStoreSaveListMarkdown(t *testing.T) {
	st, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	saved, err := st.Save(Certificate{
		JobID: "agjob_1",
		Device: DeviceMetadata{
			DeviceID: "node-1",
			Vendor:   "Dell",
			Model:    "PowerEdge",
			Serial:   "SN123",
		},
		Level:       "clear",
		Plane:       "inband",
		StartedAt:   time.Now().UTC().Add(-10 * time.Second),
		CompletedAt: time.Now().UTC(),
		Media: []MediaRecord{
			{Path: "/dev/sda", SizeBytes: 1024, Method: "zero-overwrite", SamplesChecked: 8, NonZeroSamples: 0, Passed: true},
		},
		Platform:  PlatformRecord{Requested: true, TPMCleared: true, TPMDetail: "ok"},
		Passed:    true,
		Principal: "sec-officer",
		Warnings:  []string{security.ReceiptSigningDisabledWarning},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(st.List("node-1", "")) != 1 {
		t.Fatal("expected 1 cert")
	}
	got, err := st.Get(saved.CertID)
	if err != nil {
		t.Fatal(err)
	}
	md := RenderMarkdown(got)
	if !strings.Contains(md, "Certificate of Sanitization") || !strings.Contains(md, "receipt_signing_disabled") || !strings.Contains(md, "/dev/sda") {
		t.Fatalf("unexpected markdown:\n%s", md)
	}
}
