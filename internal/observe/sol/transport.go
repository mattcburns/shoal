// SPDX-License-Identifier: AGPL-3.0-or-later

package sol

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"time"
)

const (
	defaultSOLIdleFlush = 300 * time.Millisecond
	maxSOLLineBytes     = 1 << 20
)

var shoalMarkerPrefix = []byte("SHOAL_")

func isIncompleteShoalMarker(b []byte) bool {
	trimmed := bytes.TrimLeft(b, "\r ")
	if len(trimmed) == 0 {
		return false
	}
	return bytes.HasPrefix(trimmed, shoalMarkerPrefix) || bytes.HasPrefix(shoalMarkerPrefix, trimmed)
}

func sendLine(ctx context.Context, ch chan<- string, line string) bool {
	select {
	case <-ctx.Done():
		return false
	case ch <- line:
		return true
	}
}

func scanLinesWithIdleFlush(ctx context.Context, r io.Reader, ch chan<- string, idleFlush time.Duration) {
	if idleFlush <= 0 {
		idleFlush = defaultSOLIdleFlush
	}
	chunkCh := make(chan []byte, 32)
	go func() {
		defer close(chunkCh)
		buf := make([]byte, 4096)
		for {
			n, err := r.Read(buf)
			if n > 0 {
				cp := make([]byte, n)
				copy(cp, buf[:n])
				select {
				case <-ctx.Done():
					return
				case chunkCh <- cp:
				}
			}
			if err != nil {
				return
			}
		}
	}()

	var pending []byte
	var timer *time.Timer
	var timerCh <-chan time.Time
	resetTimer := func() {
		if len(pending) == 0 || isIncompleteShoalMarker(pending) {
			if timer != nil {
				timer.Stop()
				timerCh = nil
			}
			return
		}
		if timer == nil {
			timer = time.NewTimer(idleFlush)
		} else {
			timer.Reset(idleFlush)
		}
		timerCh = timer.C
	}
	defer func() {
		if timer != nil {
			timer.Stop()
		}
	}()

	for {
		select {
		case <-ctx.Done():
			return
		case chunk, ok := <-chunkCh:
			if !ok {
				if len(pending) > 0 {
					_ = sendLine(ctx, ch, strings.TrimRight(string(pending), "\r"))
				}
				return
			}
			pending = append(pending, chunk...)
			for {
				idx := bytes.IndexByte(pending, '\n')
				if idx < 0 {
					break
				}
				line := strings.TrimRight(string(pending[:idx]), "\r")
				pending = append(pending[:0], pending[idx+1:]...)
				if !sendLine(ctx, ch, line) {
					return
				}
			}
			if len(pending) >= maxSOLLineBytes {
				line := strings.TrimRight(string(pending), "\r")
				pending = pending[:0]
				if !sendLine(ctx, ch, line) {
					return
				}
			}
			resetTimer()
		case <-timerCh:
			timerCh = nil
			if len(pending) > 0 && !isIncompleteShoalMarker(pending) {
				line := strings.TrimRight(string(pending), "\r")
				pending = pending[:0]
				if !sendLine(ctx, ch, line) {
					return
				}
			}
		}
	}
}

type Transport interface {
	Open(ctx context.Context, target string) (<-chan string, error)
	Close() error
}

type WritableTransport interface {
	Transport
	Write(p []byte) (int, error)
}

type RawStreamTransport interface {
	SetRawObserver(fn func([]byte))
	SetByteFilter(fn func([]byte) []byte)
}

type ActivityReporter interface {
	Activity() <-chan struct{}
}

type activityReader struct {
	r           io.Reader
	activity    chan<- struct{}
	tee         io.Writer
	rawObserver func([]byte)
	byteFilter  func([]byte) []byte
}

func (a *activityReader) Read(p []byte) (int, error) {
	n, err := a.r.Read(p)
	if n > 0 {
		data := p[:n]
		if a.byteFilter != nil {
			filtered := a.byteFilter(data)
			if len(filtered) > len(p) {
				filtered = filtered[:len(p)]
			}
			n = copy(p, filtered)
			data = p[:n]
		}
		if n > 0 {
			if a.tee != nil {
				_, _ = a.tee.Write(data)
			}
			if a.rawObserver != nil {
				a.rawObserver(data)
			}
			if a.activity != nil {
				select {
				case a.activity <- struct{}{}:
				default:
				}
			}
		}
	}
	return n, err
}

func solDebugFile(kind, target string) io.WriteCloser {
	dir := strings.TrimSpace(os.Getenv("SHOAL_SOL_DEBUG_DIR"))
	if dir == "" {
		return nil
	}
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return nil
	}
	san := strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '.', r == '-':
			return r
		default:
			return '_'
		}
	}, target)
	if len(san) > 64 {
		san = san[:64]
	}
	name := fmt.Sprintf("sol-%s-%s-%s.raw", kind, san, time.Now().UTC().Format("20060102T150405Z"))
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil
	}
	defer func() { _ = root.Close() }()
	f, err := root.Create(name)
	if err != nil {
		return nil
	}
	return f
}

func closeIfSet(c io.Closer) {
	if c != nil {
		_ = c.Close()
	}
}

type errorTransport struct{ err error }

func (e *errorTransport) Open(context.Context, string) (<-chan string, error) { return nil, e.err }
func (e *errorTransport) Close() error                                        { return nil }

type ReaderTransport struct {
	mu          sync.Mutex
	cancel      context.CancelFunc
	r           io.ReadCloser
	w           io.Writer
	activity    chan struct{}
	rawObserver func([]byte)
	byteFilter  func([]byte) []byte
}

func NewDuplexTransport(r io.ReadCloser, w io.Writer) *ReaderTransport {
	return &ReaderTransport{r: r, w: w}
}

func (t *ReaderTransport) SetRawObserver(fn func([]byte)) {
	t.mu.Lock()
	t.rawObserver = fn
	t.mu.Unlock()
}

func (t *ReaderTransport) SetByteFilter(fn func([]byte) []byte) {
	t.mu.Lock()
	t.byteFilter = fn
	t.mu.Unlock()
}

func (t *ReaderTransport) Write(p []byte) (int, error) {
	t.mu.Lock()
	w := t.w
	t.mu.Unlock()
	if w == nil {
		return 0, fmt.Errorf("sol: reader transport has no writer")
	}
	return w.Write(p)
}

func (t *ReaderTransport) Activity() <-chan struct{} { return t.activity }

func (t *ReaderTransport) Open(ctx context.Context, _ string) (<-chan string, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.r == nil {
		return nil, fmt.Errorf("sol: nil reader")
	}
	ctx, cancel := context.WithCancel(ctx)
	t.cancel = cancel
	r := t.r
	rawObs := t.rawObserver
	filter := t.byteFilter
	t.activity = make(chan struct{}, 8)
	ch := make(chan string, 32)
	go func() {
		defer close(ch)
		scanLinesWithIdleFlush(ctx, &activityReader{r: r, activity: t.activity, rawObserver: rawObs, byteFilter: filter}, ch, defaultSOLIdleFlush)
	}()
	return ch, nil
}

func (t *ReaderTransport) Close() error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.cancel != nil {
		t.cancel()
		t.cancel = nil
	}
	if t.r != nil {
		err := t.r.Close()
		t.r = nil
		return err
	}
	return nil
}
