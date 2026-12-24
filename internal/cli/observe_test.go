// SPDX-License-Identifier: AGPL-3.0-or-later

package cli

import "testing"

func TestCmdObservePowerRejectsInvalidResetType(t *testing.T) {
	rc := cmdObservePower([]string{
		"-device-id", "dev1",
		"-bmc-url", "http://127.0.0.1:1",
		"-reset-type", "NotARealResetType",
	})
	if rc != 2 {
		t.Fatalf("cmdObservePower rc = %d, want 2 (validation rejection)", rc)
	}
}
