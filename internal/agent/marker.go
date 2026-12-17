// SPDX-License-Identifier: AGPL-3.0-or-later

// Package agent implements the in-guest bare-metal step runner (cmd/shoal-agent)
// that executes built-in disk/image steps and OCI container vendor steps while
// emitting SHOAL|1|... status markers over Serial-over-LAN.
package agent

import (
	"context"
	"fmt"
	"io"
	"strings"
	"sync"
	"time"
)

// Emitter writes structured SHOAL|1|... markers with a strictly increasing sequence number.
type Emitter struct {
	mu  sync.Mutex
	w   io.Writer
	seq int
	now func() time.Time
}

// NewEmitter constructs an Emitter writing to w.
func NewEmitter(w io.Writer) *Emitter {
	return &Emitter{
		w:   w,
		now: func() time.Time { return time.Now().UTC() },
	}
}

// Emit writes a single SHOAL|1|... marker line. Pass percent < 0 for unknown ("-").
func (e *Emitter) Emit(phase string, percent int, state, detail string) error {
	return e.emitInternal(phase, percent, state, sanitizeDetail(detail))
}

// EmitStructured writes a SHOAL|1|... marker preserving '|' delimiters in detail
// (used by DATA and RPC_DONE sub-protocols per docs/sol-protocol.md).
func (e *Emitter) EmitStructured(phase string, percent int, state, rawDetail string) error {
	clean := strings.ReplaceAll(rawDetail, "\r", "")
	clean = strings.ReplaceAll(clean, "\n", "")
	return e.emitInternal(phase, percent, state, strings.TrimSpace(clean))
}

func (e *Emitter) emitInternal(phase string, percent int, state, detail string) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.seq++
	pct := "-"
	if percent >= 0 {
		if percent > 100 {
			percent = 100
		}
		pct = fmt.Sprintf("%d", percent)
	}
	ts := e.now().UTC().Format(time.RFC3339)
	line := fmt.Sprintf("SHOAL|1|%d|%s|%s|%s|%s|%s\n", e.seq, ts, strings.ToUpper(strings.TrimSpace(phase)), pct, strings.ToUpper(strings.TrimSpace(state)), detail)
	_, err := io.WriteString(e.w, line)
	return err
}

// StartHeartbeat emits HEARTBEAT markers on interval until ctx is cancelled.
func (e *Emitter) StartHeartbeat(ctx context.Context, interval time.Duration, phaseFn func() string) func() {
	if interval <= 0 {
		return func() {}
	}
	hbCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		t := time.NewTicker(interval)
		defer t.Stop()
		for {
			select {
			case <-hbCtx.Done():
				return
			case <-t.C:
				phase := "BOOT"
				if phaseFn != nil {
					if p := strings.TrimSpace(phaseFn()); p != "" {
						phase = p
					}
				}
				_ = e.Emit(phase, -1, "HEARTBEAT", "")
			}
		}
	}()
	return func() {
		cancel()
		<-done
	}
}

func sanitizeDetail(s string) string {
	s = strings.ReplaceAll(s, "\r", " ")
	s = strings.ReplaceAll(s, "\n", " ")
	s = strings.ReplaceAll(s, "|", "/")
	s = strings.TrimSpace(s)
	if len(s) > 200 {
		s = s[:200]
	}
	return s
}
