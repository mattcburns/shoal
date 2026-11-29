// SPDX-License-Identifier: AGPL-3.0-or-later

package cli

import "testing"

func TestParseInbandCheckFlagWindowsPaths(t *testing.T) {
	sp, err := parseInbandCheckFlag(`json_valid:C:\Users\runner\meta_data.json`)
	if err != nil {
		t.Fatalf("json_valid windows path: %v", err)
	}
	if sp.Kind != "json_valid" || sp.Path != `C:\Users\runner\meta_data.json` || sp.Expect != "" {
		t.Fatalf("unexpected json_valid spec: %+v", sp)
	}

	sp2, err := parseInbandCheckFlag(`file_contains:C:\Users\runner\meta_data.json:cli-exp-01`)
	if err != nil {
		t.Fatalf("file_contains windows path: %v", err)
	}
	if sp2.Kind != "file_contains" || sp2.Path != `C:\Users\runner\meta_data.json` || sp2.Expect != "cli-exp-01" {
		t.Fatalf("unexpected file_contains spec: %+v", sp2)
	}
}
