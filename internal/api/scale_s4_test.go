// SPDX-License-Identifier: AGPL-3.0-or-later

package api_test

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/mattcburns/shoal/internal/api"
	"github.com/mattcburns/shoal/internal/common/auth"
	"github.com/mattcburns/shoal/internal/common/config"
	"github.com/mattcburns/shoal/internal/common/seediso"
)

func TestS4HTTPConcurrentVirtualISOReaders(t *testing.T) {
	liveDir := t.TempDir()
	payload := make([]byte, 128<<10)
	for i := range payload {
		payload[i] = byte(i*17 + 3)
	}
	for _, name := range []string{"vmlinuz", "initrd.gz", "efiboot.img"} {
		if err := os.WriteFile(filepath.Join(liveDir, name), payload, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	viso, err := seediso.ComposeVirtualISO(seediso.ComposeOptions{
		VolumeID:  "S4_HTTP",
		LiveImage: &seediso.LiveImageConfig{Dir: liveDir},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = viso.Close() }()

	reg := api.NewVirtualISORegistry()
	reg.Register("mounts/s4.iso", viso)
	defer reg.Close()
	ts := httptest.NewServer(http.StripPrefix("/iso/", api.NewISOHandlerWithVirtual("", reg)))
	defer ts.Close()

	full := make([]byte, viso.Size())
	if _, err := viso.ReadAt(full, 0); err != nil {
		t.Fatal(err)
	}
	diskOff := bytes.Index(full, payload[:4096])
	if diskOff < 0 {
		t.Fatal("failed to locate disk-backed payload offset inside VirtualISO")
	}

	const readers = 100
	var wg sync.WaitGroup
	errCh := make(chan error, readers)
	client := ts.Client()
	for i := range readers {
		rel := (i % 16) * 2048
		off := diskOff + rel
		want := payload[rel : rel+4096]
		wg.Go(func() {
			req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, ts.URL+"/iso/mounts/s4.iso", http.NoBody)
			if err != nil {
				errCh <- err
				return
			}
			req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", off, off+4095))
			resp, err := client.Do(req)
			if err != nil {
				errCh <- err
				return
			}
			defer resp.Body.Close()
			if resp.StatusCode != http.StatusPartialContent {
				errCh <- fmt.Errorf("status=%d", resp.StatusCode)
				return
			}
			body, err := io.ReadAll(resp.Body)
			if err != nil {
				errCh <- err
				return
			}
			if !bytes.Equal(body, want) {
				errCh <- fmt.Errorf("body mismatch at off=%d len=%d", off, len(body))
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
	case <-time.After(20 * time.Second):
		t.Fatal("100 concurrent HTTP VirtualISO readers stalled")
	}
	close(errCh)
	for err := range errCh {
		t.Fatal(err)
	}
}

func TestS4HTTPConcurrentAPIKeyClients(t *testing.T) {
	authStore, err := auth.NewStore()
	if err != nil {
		t.Fatal(err)
	}
	authenticator := auth.NewAuthenticator(auth.Config{
		StaticAPIToken: "s4-admin",
		AuthRequired:   true,
		Store:          authStore,
	})
	srv := api.New(config.Config{APIToken: "s4-admin", AuthRequired: true}, nil).
		WithAuth(authStore, authenticator)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	const clients = 50
	tokens := make([]string, clients)
	ids := make([]string, clients)
	for i := range clients {
		created, err := authStore.CreateKey(t.Context(), auth.CreateKeyInput{
			Name:  fmt.Sprintf("s4-http-%02d", i),
			Roles: []string{auth.RoleReadonly},
		})
		if err != nil {
			t.Fatal(err)
		}
		tokens[i] = created.Token
		ids[i] = created.Key.KeyID
	}

	var wg sync.WaitGroup
	errCh := make(chan error, clients)
	client := ts.Client()
	for i := range clients {
		tok := tokens[i]
		wg.Go(func() {
			for range 10 {
				req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, ts.URL+"/v1/auth/whoami", http.NoBody)
				if err != nil {
					errCh <- err
					return
				}
				req.Header.Set("Authorization", "Bearer "+tok)
				resp, err := client.Do(req)
				if err != nil {
					errCh <- err
					return
				}
				_, _ = io.Copy(io.Discard, resp.Body)
				_ = resp.Body.Close()
				if resp.StatusCode != http.StatusOK {
					errCh <- fmt.Errorf("whoami status=%d", resp.StatusCode)
					return
				}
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
		t.Fatal("50 concurrent HTTP API-key clients stalled")
	}
	close(errCh)
	for err := range errCh {
		t.Fatal(err)
	}

	if _, err := authStore.RevokeKey(t.Context(), ids[0]); err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, ts.URL+"/v1/auth/whoami", http.NoBody)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+tokens[0])
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("revoked key status=%d, want 401", resp.StatusCode)
	}
}
