// SPDX-License-Identifier: AGPL-3.0-or-later

package cli_test

import (
	"strings"
	"testing"
)

func TestPhase3DeletedCLICommandsExit2(t *testing.T) {
	cases := [][]string{
		{"trust-bundle"},
		{"trust-bundle", "list"},
		{"trust-bundle", "put", "-id", "tb", "-file", "x.json"},
		{"attest", "policy"},
		{"attest", "policy", "list"},
		{"attest", "policy", "put", "-id", "p1", "-file", "p.json"},
		{"attest", "policy", "delete", "-id", "p1"},
		{"auth", "role", "put", "-file", "role.json"},
		{"auth", "role", "delete", "-id", "custom"},
		{"auth", "oidc-mapping", "put", "-file", "map.json"},
		{"auth", "oidc-mapping", "delete", "-id", "map-1"},
	}
	for _, args := range cases {
		code, _, errOut := runCLI(t, args...)
		if code != 2 {
			t.Errorf("cli %v: exit %d, want 2; stderr=%s", args, code, errOut)
		}
	}

	code, out, errOut := runCLI(t, "help")
	if code != 0 {
		t.Fatalf("help exit %d stderr=%s", code, errOut)
	}
	for _, banned := range []string{"trust-bundle", "attest     TPM 2.0 attestation: tpm | policy | receipt"} {
		if strings.Contains(out, banned) {
			t.Errorf("usage still mentions deleted surface %q", banned)
		}
	}
}
