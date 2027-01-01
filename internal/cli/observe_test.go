// SPDX-License-Identifier: AGPL-3.0-or-later

package cli

import "testing"

func TestCmdObserveRemovedDirectBMCVerbs(t *testing.T) {
	if rc := cmdObserve([]string{"ocr", "-device-id", "dev1"}); rc != 2 {
		t.Fatalf("expected exit 2 for removed observe ocr, got %d", rc)
	}
	if rc := cmdObserve([]string{"screenshot"}); rc != 2 {
		t.Fatalf("expected exit 2 for removed observe screenshot, got %d", rc)
	}
	if rc := cmdObserve([]string{"power"}); rc != 2 {
		t.Fatalf("expected exit 2 for removed observe power, got %d", rc)
	}
	if rc := cmdObserve([]string{"status"}); rc != 2 {
		t.Fatalf("expected exit 2 for missing status flags, got %d", rc)
	}
}
