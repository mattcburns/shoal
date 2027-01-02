// SPDX-License-Identifier: AGPL-3.0-or-later

package sol

import (
	"bytes"
	"fmt"
	"sync"
)

const minScrubSecretLen = 4

var scrubReplacement = []byte("[REDACTED]")

type Scrubber struct {
	mu      sync.Mutex
	secrets [][]byte
	pending []byte
}

func NewScrubber() *Scrubber {
	return &Scrubber{}
}

func (s *Scrubber) Register(secret []byte) error {
	if len(secret) < minScrubSecretLen {
		return fmt.Errorf("sol: secret must be at least %d bytes for echo scrubbing", minScrubSecretLen)
	}
	cp := make([]byte, len(secret))
	copy(cp, secret)
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, existing := range s.secrets {
		if bytes.Equal(existing, cp) {
			zeroBytes(cp)
			return nil
		}
	}
	s.secrets = append(s.secrets, cp)
	return nil
}

func (s *Scrubber) Scrub(p []byte) []byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.secrets) == 0 || len(p) == 0 {
		return p
	}
	buf := make([]byte, 0, len(s.pending)+len(p))
	buf = append(buf, s.pending...)
	buf = append(buf, p...)
	zeroBytes(s.pending)
	s.pending = s.pending[:0]

	var out []byte
	i := 0
	for i < len(buf) {
		matchedLen := s.matchAtLocked(buf[i:])
		if matchedLen > 0 {
			out = append(out, scrubReplacement...)
			i += matchedLen
			continue
		}
		if s.isPrefixLocked(buf[i:]) {
			s.pending = append(s.pending, buf[i:]...)
			break
		}
		out = append(out, buf[i])
		i++
	}
	zeroBytes(buf)
	return out
}

func (s *Scrubber) Flush() []byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.pending) == 0 {
		return nil
	}
	out := make([]byte, len(s.pending))
	copy(out, s.pending)
	zeroBytes(s.pending)
	s.pending = s.pending[:0]
	return out
}

func (s *Scrubber) Close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, sec := range s.secrets {
		zeroBytes(sec)
	}
	s.secrets = nil
	zeroBytes(s.pending)
	s.pending = nil
}

func (s *Scrubber) matchAtLocked(b []byte) int {
	best := 0
	for _, sec := range s.secrets {
		if len(sec) > best && bytes.HasPrefix(b, sec) {
			best = len(sec)
		}
	}
	return best
}

func (s *Scrubber) isPrefixLocked(b []byte) bool {
	if len(b) == 0 {
		return false
	}
	for _, sec := range s.secrets {
		if len(b) < len(sec) && bytes.HasPrefix(sec, b) {
			return true
		}
	}
	return false
}

func zeroBytes(b []byte) {
	for i := range b {
		b[i] = 0
	}
}
