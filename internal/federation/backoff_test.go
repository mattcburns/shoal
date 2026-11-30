// SPDX-License-Identifier: AGPL-3.0-or-later

package federation

import (
	"testing"
	"time"
)

func TestBackoff(t *testing.T) {
	if d := Backoff(0, 0.5); d != time.Second {
		t.Fatalf("attempt 0 midpoint = %s", d)
	}
	if d := Backoff(0, 0); d < 700*time.Millisecond || d > time.Second {
		t.Fatalf("attempt 0 low jitter = %s", d)
	}
	if d := Backoff(100, 1); d != 30*time.Second {
		t.Fatalf("capped backoff = %s", d)
	}
	if d := Backoff(100, 0); d > 30*time.Second || d < 20*time.Second {
		t.Fatalf("capped low jitter = %s", d)
	}
}

func TestShouldRenew(t *testing.T) {
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	end := start.Add(24 * time.Hour)
	if ShouldRenew(start, start, end) {
		t.Fatal("fresh certificate must not renew")
	}
	if ShouldRenew(start.Add(16*time.Hour), start, end) {
		t.Fatal("exactly one third remaining must not renew")
	}
	if !ShouldRenew(start.Add(16*time.Hour+time.Second), start, end) {
		t.Fatal("under one third remaining must renew")
	}
	if !ShouldRenew(end.Add(time.Second), start, end) {
		t.Fatal("expired certificate must renew")
	}
	if !ShouldRenew(start, start, start) {
		t.Fatal("zero lifetime must renew")
	}
}
