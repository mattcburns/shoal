// SPDX-License-Identifier: AGPL-3.0-or-later

package auth_test

import (
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mattcburns/shoal/internal/common/auth"
)

func TestS4APIKeyConcurrentClients(t *testing.T) {
	st, err := auth.NewStore()
	if err != nil {
		t.Fatal(err)
	}
	const clients = 50
	tokens := make([]string, clients)
	ids := make([]string, clients)
	for i := range clients {
		created, err := st.CreateKey(t.Context(), auth.CreateKeyInput{
			Name:  fmt.Sprintf("s4-client-%02d", i),
			Roles: []string{auth.RoleViewer},
		})
		if err != nil {
			t.Fatal(err)
		}
		tokens[i] = created.Token
		ids[i] = created.Key.KeyID
	}

	var wg sync.WaitGroup
	errCh := make(chan error, clients)
	var hits atomic.Int64
	start := time.Now()
	for i := range clients {
		tok := tokens[i]
		wg.Go(func() {
			for range 20 {
				if _, err := st.AuthenticateKey(tok, time.Now().UTC()); err != nil {
					errCh <- err
					return
				}
				hits.Add(1)
			}
		})
	}
	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(30 * time.Second):
		t.Fatal("50 concurrent API-key clients stalled")
	}
	close(errCh)
	for err := range errCh {
		t.Fatal(err)
	}
	if hits.Load() != int64(clients*20) {
		t.Fatalf("auth hits=%d, want %d", hits.Load(), clients*20)
	}
	cachedElapsed := time.Since(start)
	if cachedElapsed > 15*time.Second {
		t.Fatalf("cached API-key auth too slow: %s", cachedElapsed)
	}

	revokeStart := time.Now()
	if _, err := st.RevokeKey(t.Context(), ids[0]); err != nil {
		t.Fatal(err)
	}
	if _, err := st.AuthenticateKey(tokens[0], time.Now().UTC()); err == nil {
		t.Fatal("expected revoked key to fail immediately")
	}
	if time.Since(revokeStart) > 2*time.Second {
		t.Fatalf("revocation latency too high: %s", time.Since(revokeStart))
	}
	if _, err := st.AuthenticateKey(tokens[1], time.Now().UTC()); err != nil {
		t.Fatalf("unrelated key failed after revoke: %v", err)
	}
}

func BenchmarkS4APIKeyAuth(b *testing.B) {
	st, err := auth.NewStore()
	if err != nil {
		b.Fatal(err)
	}
	tokens := make([]string, 50)
	for i := range 50 {
		created, err := st.CreateKey(b.Context(), auth.CreateKeyInput{
			Name:  fmt.Sprintf("s4-bench-%02d", i),
			Roles: []string{auth.RoleViewer},
		})
		if err != nil {
			b.Fatal(err)
		}
		tokens[i] = created.Token
		if _, err := st.AuthenticateKey(created.Token, time.Now().UTC()); err != nil {
			b.Fatal(err)
		}
	}
	b.ResetTimer()
	for i := range b.N {
		if _, err := st.AuthenticateKey(tokens[i%50], time.Now().UTC()); err != nil {
			b.Fatal(err)
		}
	}
}
