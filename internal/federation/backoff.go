// SPDX-License-Identifier: AGPL-3.0-or-later

package federation

import (
	"crypto/rand"
	"time"
)

// Backoff is the reconnect delay for attempt (0-based).
// The base doubles from 1s and caps at 30s. unit in [0,1] applies ±20% jitter.
// unit 0.5 is the midpoint, so attempt 0 is exactly 1s.
func Backoff(attempt int, unit float64) time.Duration {
	if attempt < 0 {
		attempt = 0
	}
	if unit < 0 {
		unit = 0
	}
	if unit > 1 {
		unit = 1
	}
	shift := attempt
	if shift > 5 {
		shift = 5
	}
	base := time.Second << shift
	if shift >= 5 || base > 30*time.Second {
		base = 30 * time.Second
	}
	delta := time.Duration(float64(base) * 0.2 * ((unit * 2) - 1))
	d := base + delta
	if d > 30*time.Second {
		d = 30 * time.Second
	}
	if d < time.Millisecond {
		d = time.Millisecond
	}
	return d
}

// Jitter returns a value in [0,1] for Backoff.
func Jitter() float64 {
	var b [1]byte
	if _, err := rand.Read(b[:]); err != nil {
		return 0.5
	}
	return float64(b[0]) / 255
}
