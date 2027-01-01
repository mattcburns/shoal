// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build linux

package tpm

import "testing"

func TestEventLogCandidatesPreferStash(t *testing.T) {
	got := eventLogCandidates()
	if len(got) == 0 || got[0] != eventLogStash {
		t.Fatalf("expected stash path first, got %v", got)
	}
}
