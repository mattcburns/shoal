// SPDX-License-Identifier: AGPL-3.0-or-later

package cli_test

import (
	"strings"
	"testing"
)

func TestPhase2DeletedCLICommandsExit2(t *testing.T) {
	cases := [][]string{
		{"script"},
		{"script", "list"},
		{"script", "run", "-id", "inspect-hardware"},
		{"bundle"},
		{"bundle", "list"},
		{"guidance"},
		{"guidance", "list"},
		{"plan"},
		{"plan", "set"},
		{"rotate"},
		{"rotate", "list"},
		{"blob", "pull-oci", "-image", "example.invalid/tool:1"},
		{"power"},
		{"observe", "power", "-device-id", "dev1", "-bmc-url", "http://127.0.0.1:1", "-reset-type", "On"},
		{"observe", "screenshot", "-device-id", "dev1", "-bmc-url", "http://127.0.0.1:1"},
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
	for _, banned := range []string{"  script ", "  bundle ", "  guidance ", "  plan ", "  rotate ", "pull-oci", "observe    Monitoring: status | poll | screenshot | power"} {
		if strings.Contains(out, banned) {
			t.Errorf("usage still mentions deleted surface %q", banned)
		}
	}
	if !strings.Contains(out, "discover") {
		t.Fatal("usage must keep discover")
	}
}

func TestPhase2DiscoverProbeLabeledOffline(t *testing.T) {
	code, out, errOut := runCLI(t, "help")
	if code != 0 {
		t.Fatalf("help exit %d stderr=%s", code, errOut)
	}
	combined := out + errOut
	if !strings.Contains(strings.ToLower(combined), "offline") {
		t.Fatalf("help must label discover probe as offline; usage=%s", out)
	}
}
