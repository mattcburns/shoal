// SPDX-License-Identifier: AGPL-3.0-or-later

package relay

import (
	"os/exec"
	"strings"
	"testing"
)

func TestPackageDoesNotImportState(t *testing.T) {
	out, err := exec.Command("go", "list", "-deps", "-f", "{{.ImportPath}}", ".").CombinedOutput()
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	for _, line := range strings.Split(string(out), "\n") {
		if strings.Contains(line, "internal/common/state") {
			t.Fatalf("relay depends on state: %s", line)
		}
	}
}
