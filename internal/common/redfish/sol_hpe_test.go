// SPDX-License-Identifier: AGPL-3.0-or-later

package redfish

import "testing"

func TestDetectVendorHPE(t *testing.T) {
	for _, parts := range [][]string{
		{"HPE", "ProLiant DL380 Gen10"},
		{"Hewlett Packard Enterprise", "Synergy 480"},
		{"", "iLO 5"},
	} {
		if got := detectVendor(parts...); got != VendorHPE {
			t.Fatalf("detectVendor(%v) = %q, want %q", parts, got, VendorHPE)
		}
	}
}
