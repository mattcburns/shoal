// SPDX-License-Identifier: AGPL-3.0-or-later

package cli_test

import (
	"strings"
	"testing"
)

func TestPhase4CanonicalInventoryAndSanitizeCLI(t *testing.T) {
	code, out, errOut := runCLI(t, "help")
	if code != 0 {
		t.Fatalf("help exit %d stderr=%s", code, errOut)
	}
	for _, want := range []string{"inventory", "guest", "sanitize"} {
		if !strings.Contains(out, want) {
			t.Errorf("usage missing %q", want)
		}
	}
	for _, banned := range []string{"firmware | bios | storage | network | bmc", "sanitize   NIST SP 800-88 sanitization: run | redfish"} {
		if strings.Contains(out, banned) {
			t.Errorf("usage still lists dropped alias %q", banned)
		}
	}

	code, _, errOut = runCLI(t, "device", "inventory")
	if code != 2 {
		t.Fatalf("device inventory without -id: exit %d, want 2; stderr=%s", code, errOut)
	}
	code, _, errOut = runCLI(t, "guest", "sanitize")
	if code != 2 {
		t.Fatalf("guest sanitize without -job: exit %d, want 2; stderr=%s", code, errOut)
	}
	code, _, errOut = runCLI(t, "redfish", "sanitize")
	if code != 2 {
		t.Fatalf("redfish sanitize without -job: exit %d, want 2; stderr=%s", code, errOut)
	}

	code, out, errOut = runCLI(t, "primitives", "list", "-group", "media")
	if code != 0 || !strings.Contains(out, "media.compose-iso") {
		t.Fatalf("primitives list from OpenAPI catalog code=%d out=%s err=%s", code, out, errOut)
	}
}
