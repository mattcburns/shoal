// SPDX-License-Identifier: AGPL-3.0-or-later

package sol

import (
	"bufio"
	"context"
	"fmt"
	"net"
	"strings"
	"sync"
	"time"

	"github.com/mattcburns/shoal/internal/common/netvrf"
)

type TCPTransport struct {
	DialTimeout time.Duration
	VRF         string

	mu       sync.Mutex
	cancel   context.CancelFunc
	conn     net.Conn
	activity chan struct{}
}

func (t *TCPTransport) Activity() <-chan struct{} { return t.activity }

func (t *TCPTransport) Open(ctx context.Context, target string) (<-chan string, error) {
	t.mu.Lock()
	defer t.mu.Unlock()

	addr := strings.TrimSpace(target)
	if addr == "" {
		return nil, fmt.Errorf("sol: tcp_sol requires host:port serial target")
	}
	timeout := t.DialTimeout
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	dialer, err := netvrf.Dialer(t.VRF, timeout)
	if err != nil {
		return nil, fmt.Errorf("sol: tcp dialer: %w", err)
	}
	conn, err := dialer.DialContext(ctx, "tcp", addr)
	if err != nil {
		return nil, fmt.Errorf("sol: tcp dial %s: %w", addr, err)
	}

	t.conn = conn
	runCtx, cancel := context.WithCancel(ctx)
	t.cancel = cancel
	t.activity = make(chan struct{}, 8)
	dbg := solDebugFile("tcp", addr)
	ch := make(chan string, 32)

	go func() {
		defer close(ch)
		defer closeIfSet(dbg)
		defer func() { _ = conn.Close() }()
		sc := bufio.NewScanner(&activityReader{r: conn, activity: t.activity, tee: dbg})
		sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
		for sc.Scan() {
			select {
			case <-runCtx.Done():
				return
			case ch <- sc.Text():
			}
		}
	}()
	return ch, nil
}

func (t *TCPTransport) Close() error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.cancel != nil {
		t.cancel()
		t.cancel = nil
	}
	if t.conn != nil {
		err := t.conn.Close()
		t.conn = nil
		return err
	}
	return nil
}

func (t *TCPTransport) Write(p []byte) (int, error) {
	t.mu.Lock()
	conn := t.conn
	t.mu.Unlock()
	if conn == nil {
		return 0, fmt.Errorf("sol: tcp transport not connected")
	}
	_ = conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
	defer func() { _ = conn.SetWriteDeadline(time.Time{}) }()
	return conn.Write(p)
}

var _ WritableTransport = (*TCPTransport)(nil)
