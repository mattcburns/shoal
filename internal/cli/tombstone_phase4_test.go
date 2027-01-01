// SPDX-License-Identifier: AGPL-3.0-or-later

package cli_test

import "testing"

func TestPhase4DeletedCLIAliasesExit2(t *testing.T) {
	cases := [][]string{
		{"sanitize", "run", "-job", "job-1"},
		{"sanitize", "redfish", "-job", "job-1"},
		{"device", "firmware", "-id", "dev-1"},
		{"device", "bios", "-id", "dev-1"},
		{"device", "storage", "-id", "dev-1"},
		{"device", "network", "-id", "dev-1"},
		{"device", "bmc", "-id", "dev-1"},
	}
	for _, args := range cases {
		code, _, errOut := runCLI(t, args...)
		if code != 2 {
			t.Errorf("cli %v: exit %d, want 2; stderr=%s", args, code, errOut)
		}
	}
}
