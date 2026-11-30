// SPDX-License-Identifier: AGPL-3.0-or-later

package secrets_test

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/mattcburns/shoal/internal/common/models"
	"github.com/mattcburns/shoal/internal/common/secrets"
	"github.com/mattcburns/shoal/internal/common/state"
	bolt "go.etcd.io/bbolt"
)

func TestMemoryRoundTrip(t *testing.T) {
	ctx := context.Background()
	b := secrets.NewMemory()
	ref := "lab-node-1"
	pass := "hunter2"
	if err := b.Put(ctx, ref, secrets.Credential{Username: "root", Password: pass}); err != nil {
		t.Fatal(err)
	}
	got, err := b.Get(ctx, ref)
	if err != nil {
		t.Fatal(err)
	}
	if got.Username != "root" || got.Password != pass {
		t.Fatal("credential mismatch")
	}
	if err := b.Delete(ctx, ref); err != nil {
		t.Fatal(err)
	}
	_, err = b.Get(ctx, ref)
	if !errors.Is(err, secrets.ErrNotFound) {
		t.Fatal("want ErrNotFound")
	}
}

func TestNormalizedAssetNeverHoldsPassword(t *testing.T) {
	ctx := context.Background()
	b := secrets.NewMemory()
	ref := "device-serial-1"
	pass := "never-in-asset"
	if err := b.Put(ctx, ref, secrets.Credential{Username: "admin", Password: pass}); err != nil {
		t.Fatal(err)
	}
	asset := models.NormalizedAsset{
		Serial:        "SN1",
		Model:         "X",
		Vendor:        "Y",
		BMCIP:         "10.0.0.1",
		CredentialRef: ref,
	}
	raw, err := json.Marshal(asset)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), pass) {
		t.Fatal("password leaked into NormalizedAsset JSON")
	}
	cred, err := b.Get(ctx, asset.CredentialRef)
	if err != nil {
		t.Fatal(err)
	}
	if cred.Password != pass {
		t.Fatal("resolve failed")
	}
}

func TestRejectTraversalRef(t *testing.T) {
	if err := secrets.ValidateRef("../etc/passwd"); err == nil {
		t.Fatal("expected error")
	}
	if err := secrets.ValidateRef(""); err == nil {
		t.Fatal("expected error")
	}
}

func TestParseKeyDoesNotEchoInput(t *testing.T) {
	bad := "not-a-real-key-zz"
	_, err := secrets.ParseKey(bad)
	if err == nil {
		t.Fatal("expected error")
	}
	if strings.Contains(err.Error(), bad) {
		t.Fatal("key echoed in error")
	}
	raw := bytes.Repeat([]byte{0xab}, 32)
	got, err := secrets.ParseKey(hex.EncodeToString(raw))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, raw) {
		t.Fatal("hex key mismatch")
	}
}

func TestLocalEncryptsAndReopens(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	path := filepath.Join(dir, "state.db")
	key := bytes.Repeat([]byte{0x42}, 32)
	pass := "local-secret-value"
	db, err := state.Open(path, state.Options{})
	if err != nil {
		t.Fatal(err)
	}
	local, err := secrets.NewLocal(db, key)
	if err != nil {
		t.Fatal(err)
	}
	if err := local.Put(ctx, "bmc-1", secrets.Credential{Username: "root", Password: pass}); err != nil {
		t.Fatal(err)
	}
	if err := local.Put(ctx, "bmc-2", secrets.Credential{Username: "other", Password: "second-secret-value"}); err != nil {
		t.Fatal(err)
	}
	var stored []byte
	if err := db.View(func(tx *bolt.Tx) error {
		stored = append([]byte(nil), tx.Bucket([]byte(state.BucketSecrets)).Get([]byte("bmc-1"))...)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(stored, []byte(pass)) || bytes.Contains(stored, []byte("root")) {
		t.Fatal("plaintext stored in secrets_local")
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	db2, err := state.Open(path, state.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db2.Close() })
	again, err := secrets.NewLocal(db2, key)
	if err != nil {
		t.Fatal(err)
	}
	got, err := again.Get(ctx, "bmc-1")
	if err != nil {
		t.Fatal(err)
	}
	if got.Username != "root" || got.Password != pass {
		t.Fatal("credential mismatch")
	}

	wrong, err := secrets.NewLocal(db2, bytes.Repeat([]byte{0x7}, 32))
	if err != nil {
		t.Fatal(err)
	}
	_, err = wrong.Get(ctx, "bmc-1")
	if err == nil || strings.Contains(err.Error(), pass) {
		t.Fatal("wrong key should fail without echoing the password")
	}

	if err := db2.Update(func(tx *bolt.Tx) error {
		b := tx.Bucket([]byte(state.BucketSecrets))
		a := append([]byte(nil), b.Get([]byte("bmc-1"))...)
		c := append([]byte(nil), b.Get([]byte("bmc-2"))...)
		if err := b.Put([]byte("bmc-1"), c); err != nil {
			return err
		}
		return b.Put([]byte("bmc-2"), a)
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := again.Get(ctx, "bmc-1"); err == nil || strings.Contains(err.Error(), pass) {
		t.Fatal("swapped ciphertext should fail authentication")
	}
}

func TestLocalRefusesStartWithoutKey(t *testing.T) {
	db := openTestDB(t)
	if _, err := secrets.Open(secrets.Options{Backend: "local", DB: db}); err == nil {
		t.Fatal("expected missing key error")
	}
	bad := "echo-me-not-zz"
	_, err := secrets.Open(secrets.Options{Backend: "local", DB: db, Key: bad})
	if err == nil || strings.Contains(err.Error(), bad) {
		t.Fatal("invalid key should fail without echoing the key")
	}
	b, err := secrets.Open(secrets.Options{Backend: "local", DB: db, AllowDevKey: true})
	if err != nil {
		t.Fatal(err)
	}
	pass := "dev-key-secret"
	if err := b.Put(context.Background(), "bmc-dev", secrets.Credential{Username: "u", Password: pass}); err != nil {
		t.Fatal(err)
	}
	got, err := b.Get(context.Background(), "bmc-dev")
	if err != nil || got.Password != pass {
		t.Fatal("dev key round trip failed")
	}
}

func TestLocalKeyFile(t *testing.T) {
	db := openTestDB(t)
	keyPath := filepath.Join(t.TempDir(), "key")
	key := bytes.Repeat([]byte{0x11}, 32)
	if err := os.WriteFile(keyPath, []byte(hex.EncodeToString(key)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	b, err := secrets.Open(secrets.Options{Backend: "local", DB: db, KeyFile: keyPath})
	if err != nil {
		t.Fatal(err)
	}
	pass := "from-file"
	if err := b.Put(context.Background(), "bmc-file", secrets.Credential{Username: "u", Password: pass}); err != nil {
		t.Fatal(err)
	}
	got, err := b.Get(context.Background(), "bmc-file")
	if err != nil || got.Password != pass {
		t.Fatal("key file round trip failed")
	}
}

func TestVaultKV2CacheAndAppRole(t *testing.T) {
	ctx := context.Background()
	var mu sync.Mutex
	store := map[string]secrets.Credential{}
	var gets int
	tokenOK := "app-token"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/auth/approle/login" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"auth":{"client_token":"` + tokenOK + `"}}`))
			return
		}
		if r.Header.Get("X-Vault-Token") != tokenOK {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		ref := strings.TrimPrefix(r.URL.Path, "/v1/secret/data/")
		meta := strings.TrimPrefix(r.URL.Path, "/v1/secret/metadata/")
		switch {
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/secret/data/"):
			mu.Lock()
			gets++
			cred, ok := store[ref]
			mu.Unlock()
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			raw, _ := json.Marshal(map[string]any{"data": map[string]any{"data": cred}})
			_, _ = w.Write(raw)
		case r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/v1/secret/data/"):
			var body struct {
				Data secrets.Credential `json:"data"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			mu.Lock()
			store[ref] = body.Data
			mu.Unlock()
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/v1/secret/metadata/"):
			mu.Lock()
			delete(store, meta)
			mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)

	pass := "vault-secret-value"
	b, err := secrets.Open(secrets.Options{
		Backend:     "vault",
		VaultAddr:   srv.URL,
		VaultRoleID: "role",
		VaultSecret: "secret-id",
		VaultMount:  "secret",
		VaultKV:     2,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := b.Put(ctx, "bmc-v", secrets.Credential{Username: "root", Password: pass}); err != nil {
		t.Fatal(err)
	}
	got, err := b.Get(ctx, "bmc-v")
	if err != nil || got.Username != "root" || got.Password != pass {
		t.Fatal("vault get failed")
	}
	mu.Lock()
	afterFirst := gets
	mu.Unlock()
	if _, err := b.Get(ctx, "bmc-v"); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	if gets != afterFirst {
		mu.Unlock()
		t.Fatal("cache should serve the second get")
	}
	mu.Unlock()
	if err := b.Delete(ctx, "bmc-v"); err != nil {
		t.Fatal(err)
	}
	_, err = b.Get(ctx, "bmc-v")
	if !errors.Is(err, secrets.ErrNotFound) {
		t.Fatal("want ErrNotFound")
	}
}

func TestVaultUnauthorizedDropsCache(t *testing.T) {
	ctx := context.Background()
	var hits int
	ok := true
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		if !ok {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		raw, _ := json.Marshal(map[string]any{"data": map[string]any{"data": secrets.Credential{Username: "u", Password: "p"}}})
		_, _ = w.Write(raw)
	}))
	t.Cleanup(srv.Close)
	b, err := secrets.Open(secrets.Options{
		Backend:    "vault",
		VaultAddr:  srv.URL,
		VaultToken: "tok",
		VaultKV:    2,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.Get(ctx, "bmc-a"); err != nil {
		t.Fatal(err)
	}
	ok = false
	// Put drops the cache, so the next Get must hit Vault and see 401.
	if err := b.Put(ctx, "bmc-a", secrets.Credential{Username: "u", Password: "p"}); !errors.Is(err, secrets.ErrUnauthorized) {
		t.Fatal("want unauthorized")
	}
	if _, err := b.Get(ctx, "bmc-a"); !errors.Is(err, secrets.ErrUnauthorized) {
		t.Fatal("want unauthorized on get")
	}
	ok = true
	if _, err := b.Get(ctx, "bmc-a"); err != nil {
		t.Fatal(err)
	}
	if hits < 3 {
		t.Fatalf("hits=%d", hits)
	}
}

func TestExecRoundTripAndReadOnly(t *testing.T) {
	ctx := context.Background()
	bin := buildHelper(t)
	dir := t.TempDir()
	t.Setenv("SHOAL_SECRETS_HELPER_DIR", dir)
	b, err := secrets.Open(secrets.Options{Backend: "exec", Cmd: bin})
	if err != nil {
		t.Fatal(err)
	}
	pass := "exec-secret-value"
	if err := b.Put(ctx, "bmc-e", secrets.Credential{Username: "root", Password: pass}); err != nil {
		t.Fatal(err)
	}
	got, err := b.Get(ctx, "bmc-e")
	if err != nil || got.Username != "root" || got.Password != pass {
		t.Fatal("exec get failed")
	}
	gets := countHits(dir, "get ")
	if _, err := b.Get(ctx, "bmc-e"); err != nil {
		t.Fatal(err)
	}
	if countHits(dir, "get ") != gets {
		t.Fatal("cache should serve the second get")
	}
	if err := b.Delete(ctx, "bmc-e"); err != nil {
		t.Fatal(err)
	}
	_, err = b.Get(ctx, "bmc-e")
	if !errors.Is(err, secrets.ErrNotFound) {
		t.Fatal("want ErrNotFound")
	}
	err = b.Put(ctx, "readonly", secrets.Credential{Username: "u", Password: pass})
	if !errors.Is(err, secrets.ErrNotImplemented) || strings.Contains(err.Error(), pass) {
		t.Fatal("read-only put should be ErrNotImplemented without the password")
	}
}

func buildHelper(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module helper\n\ngo 1.24\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte(helperSrc), 0o600); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(dir, "helper.exe")
	cmd := exec.Command("go", "build", "-o", bin, ".")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("build helper: %v\n%s", err, out)
	}
	return bin
}

func countHits(dir, prefix string) int {
	b, err := os.ReadFile(filepath.Join(dir, "hits"))
	if err != nil {
		return 0
	}
	n := 0
	for _, line := range strings.Split(string(b), "\n") {
		if strings.HasPrefix(line, prefix) {
			n++
		}
	}
	return n
}

const helperSrc = `package main

import (
	"io"
	"os"
	"path/filepath"
)

func main() {
	if len(os.Args) != 3 {
		os.Exit(1)
	}
	op, ref := os.Args[1], os.Args[2]
	dir := os.Getenv("SHOAL_SECRETS_HELPER_DIR")
	if dir == "" {
		os.Exit(1)
	}
	if f, err := os.OpenFile(filepath.Join(dir, "hits"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600); err == nil {
		_, _ = f.WriteString(op + " " + ref + "\n")
		_ = f.Close()
	}
	path := filepath.Join(dir, ref+".json")
	switch op {
	case "get":
		b, err := os.ReadFile(path)
		if err != nil {
			os.Exit(2)
		}
		_, _ = os.Stdout.Write(b)
	case "put":
		if ref == "readonly" {
			os.Exit(78)
		}
		body, _ := io.ReadAll(os.Stdin)
		if err := os.WriteFile(path, body, 0o600); err != nil {
			os.Exit(1)
		}
	case "delete":
		if ref == "readonly" {
			os.Exit(78)
		}
		_ = os.Remove(path)
	default:
		os.Exit(1)
	}
}
`

func openTestDB(t *testing.T) *state.DB {
	t.Helper()
	dir := t.TempDir()
	db, err := state.Open(filepath.Join(dir, "state.db"), state.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}
