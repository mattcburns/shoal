// SPDX-License-Identifier: AGPL-3.0-or-later

package auth_test

import (
	"fmt"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mattcburns/shoal/internal/common/auth"
	"github.com/mattcburns/shoal/internal/common/sqlite"
)

func TestS4APIKeyConcurrentClients(t *testing.T) {
	dir := t.TempDir()
	db, err := sqlite.Open(t.Context(), sqlite.Options{Path: filepath.Join(dir, "shoal.db"), Kind: sqlite.KindShoal})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	st, err := auth.NewSQLiteStore(db)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.PutRole(t.Context(), auth.Role{
		ID:          "custom-s4",
		Permissions: []string{auth.PermDeviceRead, auth.PermDeviceWrite},
	}); err != nil {
		t.Fatal(err)
	}

	const clients = 50
	tokens := make([]string, clients)
	ids := make([]string, clients)
	for i := range clients {
		roles := []string{auth.RoleViewer}
		if i == 1 {
			roles = []string{"custom-s4"}
		}
		created, err := st.CreateKey(t.Context(), auth.CreateKeyInput{
			Name:  fmt.Sprintf("s4-client-%02d", i),
			Roles: roles,
		})
		if err != nil {
			t.Fatal(err)
		}
		tokens[i] = created.Token
		ids[i] = created.Key.KeyID
	}

	for _, tok := range tokens {
		if _, err := st.AuthenticateKey(tok, time.Now().UTC()); err != nil {
			t.Fatal(err)
		}
	}

	var wg sync.WaitGroup
	errCh := make(chan error, clients+2)
	var hits atomic.Int64
	start := time.Now()
	for i := range clients {
		tok := tokens[i]
		allowRevoke := i == 0
		wg.Go(func() {
			for range 20 {
				if _, err := st.AuthenticateKey(tok, time.Now().UTC()); err != nil {
					if allowRevoke {
						return
					}
					errCh <- err
					return
				}
				hits.Add(1)
			}
		})
	}
	wg.Go(func() {
		time.Sleep(1 * time.Millisecond)
		if _, err := st.RevokeKey(t.Context(), ids[0]); err != nil {
			errCh <- err
		}
	})
	wg.Go(func() {
		time.Sleep(1 * time.Millisecond)
		if _, err := st.PutRole(t.Context(), auth.Role{
			ID:          "custom-s4",
			Permissions: []string{auth.PermDeviceRead},
		}); err != nil {
			errCh <- err
		}
	})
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
	if hits.Load() < int64((clients-1)*20) {
		t.Fatalf("auth hits=%d, want >= %d", hits.Load(), (clients-1)*20)
	}
	cachedElapsed := time.Since(start)
	if cachedElapsed > 10*time.Second {
		t.Fatalf("cached API-key auth too slow: %s", cachedElapsed)
	}

	if _, err := st.AuthenticateKey(tokens[0], time.Now().UTC()); err == nil {
		t.Fatal("expected revoked key to fail immediately")
	}
	p, err := st.AuthenticateKey(tokens[1], time.Now().UTC())
	if err != nil {
		t.Fatalf("role-updated key failed: %v", err)
	}
	if p.HasPermission(auth.PermDeviceWrite) {
		t.Fatal("role downgrade did not invalidate cached API-key principal")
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
