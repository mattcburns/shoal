// SPDX-License-Identifier: AGPL-3.0-or-later

package secrets_test

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mattcburns/shoal/internal/common/models"
	"github.com/mattcburns/shoal/internal/common/secrets"
)

func TestMemoryRoundTrip(t *testing.T) {
	ctx := context.Background()
	b := secrets.NewMemory()
	ref := "lab-node-1"
	if err := b.Put(ctx, ref, secrets.Credential{Username: "root", Password: "hunter2"}); err != nil {
		t.Fatal(err)
	}
	got, err := b.Get(ctx, ref)
	if err != nil {
		t.Fatal(err)
	}
	if got.Username != "root" || got.Password != "hunter2" {
		t.Fatalf("got %+v", got)
	}
	if err := b.Delete(ctx, ref); err != nil {
		t.Fatal(err)
	}
	_, err = b.Get(ctx, ref)
	if !errors.Is(err, secrets.ErrNotFound) {
		t.Fatalf("want ErrNotFound, got %v", err)
	}
}

func TestEncryptedFileRoundTripAndAAD(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	b, err := secrets.NewEncryptedFile(secrets.EncryptedFileOptions{Dir: dir})
	if err != nil {
		t.Fatal(err)
	}
	ref := "cred-abc"
	if err := b.Put(ctx, ref, secrets.Credential{Username: "bmc-admin", Password: "super-secret-password"}); err != nil {
		t.Fatal(err)
	}
	got, err := b.Get(ctx, ref)
	if err != nil {
		t.Fatal(err)
	}
	if got.Username != "bmc-admin" || got.Password != "super-secret-password" {
		t.Fatalf("got %+v", got)
	}
	encPath := filepath.Join(dir, ref+".enc")
	raw, err := os.ReadFile(encPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "bmc-admin") || strings.Contains(string(raw), "super-secret-password") {
		t.Fatalf("plaintext leaked into encrypted secret file")
	}
	if runtime.GOOS != "windows" {
		info, err := os.Stat(encPath)
		if err != nil {
			t.Fatal(err)
		}
		if perm := info.Mode().Perm(); perm != 0o600 {
			t.Fatalf("enc file mode %o want 0600", perm)
		}
		keyInfo, err := os.Stat(filepath.Join(dir, "master.key"))
		if err != nil {
			t.Fatal(err)
		}
		if perm := keyInfo.Mode().Perm(); perm != 0o600 {
			t.Fatalf("master.key mode %o want 0600", perm)
		}
	}

	swappedPath := filepath.Join(dir, "cred-other.enc")
	if err := os.WriteFile(swappedPath, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Get(ctx, "cred-other"); err == nil {
		t.Fatal("expected AAD failure when ciphertext is swapped to another ref")
	}

	if err := b.Delete(ctx, ref); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Get(ctx, ref); !errors.Is(err, secrets.ErrNotFound) {
		t.Fatalf("want ErrNotFound after delete, got %v", err)
	}
}

func TestEncryptedFileKeySources(t *testing.T) {
	ctx := context.Background()
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		t.Fatal(err)
	}

	dir1 := t.TempDir()
	bHex, err := secrets.NewEncryptedFile(secrets.EncryptedFileOptions{
		Dir: dir1,
		Key: hex.EncodeToString(key),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := bHex.Put(ctx, "r1", secrets.Credential{Username: "u", Password: "p"}); err != nil {
		t.Fatal(err)
	}

	keyFile := filepath.Join(t.TempDir(), "secrets.key")
	if err := os.WriteFile(keyFile, []byte(base64.StdEncoding.EncodeToString(key)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	bFile, err := secrets.NewEncryptedFile(secrets.EncryptedFileOptions{
		Dir:     dir1,
		KeyFile: keyFile,
	})
	if err != nil {
		t.Fatal(err)
	}
	got, err := bFile.Get(ctx, "r1")
	if err != nil || got.Password != "p" {
		t.Fatalf("cross-encoding key decrypt failed: got=%+v err=%v", got, err)
	}

	dir2 := t.TempDir()
	if _, err := secrets.NewEncryptedFile(secrets.EncryptedFileOptions{
		Dir:                dir2,
		RequireExternalKey: true,
	}); err == nil {
		t.Fatal("expected error when RequireExternalKey is true and no key supplied")
	}
}

func TestEncryptedFileRekey(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	oldKey := make([]byte, 32)
	newKey := make([]byte, 32)
	if _, err := rand.Read(oldKey); err != nil {
		t.Fatal(err)
	}
	if _, err := rand.Read(newKey); err != nil {
		t.Fatal(err)
	}
	ef, err := secrets.NewEncryptedFile(secrets.EncryptedFileOptions{
		Dir: dir,
		Key: hex.EncodeToString(oldKey),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := ef.Put(ctx, "node-a", secrets.Credential{Username: "root", Password: "pw-a"}); err != nil {
		t.Fatal(err)
	}
	if err := ef.Put(ctx, "node-b", secrets.Credential{Username: "admin", Password: "pw-b"}); err != nil {
		t.Fatal(err)
	}
	n, err := ef.Rekey(hex.EncodeToString(newKey), true)
	if err != nil {
		t.Fatal(err)
	}
	if n != 2 {
		t.Fatalf("expected 2 rekeyed entries, got %d", n)
	}

	oldReader, err := secrets.NewEncryptedFile(secrets.EncryptedFileOptions{
		Dir: dir,
		Key: hex.EncodeToString(oldKey),
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := oldReader.Get(ctx, "node-a"); err == nil {
		t.Fatal("expected old key to fail after rekey")
	}

	newReader, err := secrets.NewEncryptedFile(secrets.EncryptedFileOptions{
		Dir:                dir,
		RequireExternalKey: false,
	})
	if err != nil {
		t.Fatal(err)
	}
	gotA, err := newReader.Get(ctx, "node-a")
	if err != nil || gotA.Password != "pw-a" {
		t.Fatalf("node-a got=%+v err=%v", gotA, err)
	}
	gotB, err := newReader.Get(ctx, "node-b")
	if err != nil || gotB.Password != "pw-b" {
		t.Fatalf("node-b got=%+v err=%v", gotB, err)
	}
}

func TestVaultStaticTokenAndTokenFile(t *testing.T) {
	ctx := context.Background()
	var mu sync.Mutex
	store := map[string]map[string]any{}
	var lastToken, lastNS string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		lastToken = r.Header.Get("X-Vault-Token")
		lastNS = r.Header.Get("X-Vault-Namespace")
		switch {
		case r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/v1/kv/data/bmc/"):
			var body struct {
				Data map[string]any `json:"data"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			ref := strings.TrimPrefix(r.URL.Path, "/v1/kv/data/bmc/")
			store[ref] = body.Data
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"data":{"version":1}}`))
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/kv/data/bmc/"):
			ref := strings.TrimPrefix(r.URL.Path, "/v1/kv/data/bmc/")
			d, ok := store[ref]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"data": d}})
		case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/v1/kv/metadata/bmc/"):
			ref := strings.TrimPrefix(r.URL.Path, "/v1/kv/metadata/bmc/")
			delete(store, ref)
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer ts.Close()

	tokFile := filepath.Join(t.TempDir(), "vault-token")
	if err := os.WriteFile(tokFile, []byte("tok-v1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	v, err := secrets.NewVault(secrets.VaultOptions{
		Addr:      ts.URL,
		TokenFile: tokFile,
		Mount:     "kv",
		Prefix:    "bmc",
		Namespace: "infra",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := v.Put(ctx, "node-1", secrets.Credential{Username: "root", Password: "pw1"}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(tokFile, []byte("tok-v2\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := v.Get(ctx, "node-1")
	if err != nil || got.Username != "root" || got.Password != "pw1" {
		t.Fatalf("got=%+v err=%v", got, err)
	}
	mu.Lock()
	if lastToken != "tok-v2" || lastNS != "infra" {
		t.Fatalf("token=%q ns=%q", lastToken, lastNS)
	}
	mu.Unlock()
	if err := v.Delete(ctx, "node-1"); err != nil {
		t.Fatal(err)
	}
	if _, err := v.Get(ctx, "node-1"); !errors.Is(err, secrets.ErrNotFound) {
		t.Fatalf("want ErrNotFound, got %v", err)
	}
}

func TestVaultAppRole(t *testing.T) {
	ctx := context.Background()
	var logins int
	var mu sync.Mutex
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if r.Method == http.MethodPost && r.URL.Path == "/v1/auth/approle/login" {
			logins++
			_ = json.NewEncoder(w).Encode(map[string]any{
				"auth": map[string]any{
					"client_token":   "approle-tok",
					"lease_duration": 3600,
				},
			})
			return
		}
		if r.Header.Get("X-Vault-Token") != "approle-tok" {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"data": map[string]any{
				"data": map[string]any{"username": "admin", "password": "secret"},
			},
		})
	}))
	defer ts.Close()

	v, err := secrets.NewVault(secrets.VaultOptions{
		Addr:     ts.URL,
		RoleID:   "role-1",
		SecretID: "secret-1",
	})
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		got, err := v.Get(ctx, "node-2")
		if err != nil || got.Password != "secret" {
			t.Fatalf("got=%+v err=%v", got, err)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if logins != 1 {
		t.Fatalf("expected 1 approle login with token reuse, got %d", logins)
	}
}

func TestExecHelperProcess(_ *testing.T) {
	if os.Getenv("GO_WANT_SECRETS_HELPER") != "1" {
		return
	}
	args := os.Args
	sep := -1
	for i, a := range args {
		if a == "--" {
			sep = i
			break
		}
	}
	if sep == -1 || len(args) < sep+3 {
		os.Exit(2)
	}
	op, ref := args[sep+1], args[sep+2]
	switch op {
	case "get":
		switch ref {
		case "node-ok":
			_, _ = os.Stdout.WriteString(`{"username":"exec-u","password":"exec-p"}`)
			os.Exit(0)
		case "node-miss":
			os.Exit(44)
		default:
			_, _ = os.Stderr.WriteString("not found")
			os.Exit(2)
		}
	case "put":
		if ref == "readonly" {
			os.Exit(78)
		}
		var cred struct {
			Username string `json:"username"`
			Password string `json:"password"`
		}
		if err := json.NewDecoder(os.Stdin).Decode(&cred); err != nil {
			os.Exit(1)
		}
		if cred.Username != "u2" || cred.Password != "p2" {
			os.Exit(3)
		}
		os.Exit(0)
	case "delete":
		if ref == "readonly" {
			os.Exit(78)
		}
		os.Exit(0)
	default:
		os.Exit(2)
	}
}

func TestExecBackend(t *testing.T) {
	t.Setenv("GO_WANT_SECRETS_HELPER", "1")
	e, err := secrets.NewExec(secrets.ExecOptions{
		Command: os.Args[0],
		Args:    []string{"-test.run=^TestExecHelperProcess$", "--"},
		Timeout: 5 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	got, err := e.Get(ctx, "node-ok")
	if err != nil || got.Username != "exec-u" || got.Password != "exec-p" {
		t.Fatalf("get got=%+v err=%v", got, err)
	}
	if _, err := e.Get(ctx, "node-miss"); !errors.Is(err, secrets.ErrNotFound) {
		t.Fatalf("want ErrNotFound for exit 44, got %v", err)
	}
	if _, err := e.Get(ctx, "node-other"); !errors.Is(err, secrets.ErrNotFound) {
		t.Fatalf("want ErrNotFound for exit 2 not found, got %v", err)
	}
	if err := e.Put(ctx, "node-ok", secrets.Credential{Username: "u2", Password: "p2"}); err != nil {
		t.Fatalf("put err=%v", err)
	}
	if err := e.Put(ctx, "readonly", secrets.Credential{Username: "u2", Password: "p2"}); !errors.Is(err, secrets.ErrReadOnly) {
		t.Fatalf("want ErrReadOnly, got %v", err)
	}
	if err := e.Delete(ctx, "readonly"); !errors.Is(err, secrets.ErrReadOnly) {
		t.Fatalf("want ErrReadOnly on delete, got %v", err)
	}
}

func TestParseExecCommand(t *testing.T) {
	cmd, args, err := secrets.ParseExecCommand(`"/usr/local/bin/my helper" --profile prod`)
	if err != nil {
		t.Fatal(err)
	}
	if cmd != "/usr/local/bin/my helper" || len(args) != 2 || args[0] != "--profile" || args[1] != "prod" {
		t.Fatalf("cmd=%q args=%v", cmd, args)
	}
	tmp := filepath.Join(t.TempDir(), "my helper.bin")
	if err := os.WriteFile(tmp, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd, args, err = secrets.ParseExecCommand(tmp)
	if err != nil || cmd != tmp || len(args) != 0 {
		t.Fatalf("existing path with spaces failed: cmd=%q args=%v err=%v", cmd, args, err)
	}
	cmd, args, err = secrets.ParseExecCommand(`"C:\Program Files\Shoal\verify.exe" --flag "value with spaces" --msg "say \"hi\""`)
	if err != nil {
		t.Fatal(err)
	}
	if cmd != `C:\Program Files\Shoal\verify.exe` || len(args) != 4 || args[0] != "--flag" || args[1] != "value with spaces" || args[2] != "--msg" || args[3] != `say "hi"` {
		t.Fatalf("windows quoted path failed: cmd=%q args=%q", cmd, args)
	}
	cmd, args, err = secrets.ParseExecCommand(`"\\server\share\verify.exe" --ok`)
	if err != nil {
		t.Fatal(err)
	}
	if cmd != `\\server\share\verify.exe` || len(args) != 1 || args[0] != "--ok" {
		t.Fatalf("windows UNC quoted path failed: cmd=%q args=%q", cmd, args)
	}
}

type countingBackend struct {
	inner secrets.Backend
	mu    sync.Mutex
	gets  int
}

func (c *countingBackend) Get(ctx context.Context, ref string) (secrets.Credential, error) {
	c.mu.Lock()
	c.gets++
	c.mu.Unlock()
	return c.inner.Get(ctx, ref)
}

func (c *countingBackend) Put(ctx context.Context, ref string, cred secrets.Credential) error {
	return c.inner.Put(ctx, ref, cred)
}

func (c *countingBackend) Delete(ctx context.Context, ref string) error {
	return c.inner.Delete(ctx, ref)
}

func TestCachedBackend(t *testing.T) {
	ctx := context.Background()
	mem := secrets.NewMemory()
	_ = mem.Put(ctx, "r1", secrets.Credential{Username: "u", Password: "p1"})
	cb := &countingBackend{inner: mem}
	cached := secrets.NewCached(cb, 200*time.Millisecond)

	if _, err := cached.Get(ctx, "r1"); err != nil {
		t.Fatal(err)
	}
	if _, err := cached.Get(ctx, "r1"); err != nil {
		t.Fatal(err)
	}
	if cb.gets != 1 {
		t.Fatalf("expected 1 inner get, got %d", cb.gets)
	}
	if err := cached.Put(ctx, "r1", secrets.Credential{Username: "u", Password: "p2"}); err != nil {
		t.Fatal(err)
	}
	got, err := cached.Get(ctx, "r1")
	if err != nil || got.Password != "p2" {
		t.Fatalf("expected refreshed password p2, got=%+v err=%v", got, err)
	}
	if cb.gets != 2 {
		t.Fatalf("expected 2 inner gets after Put invalidation, got %d", cb.gets)
	}
	cached.Invalidate("r1")
	if _, err := cached.Get(ctx, "r1"); err != nil {
		t.Fatal(err)
	}
	if cb.gets != 3 {
		t.Fatalf("expected 3 inner gets after Invalidate, got %d", cb.gets)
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
		t.Fatalf("password leaked into NormalizedAsset JSON: %s", raw)
	}
	cred, err := b.Get(ctx, asset.CredentialRef)
	if err != nil {
		t.Fatal(err)
	}
	if cred.Password != pass {
		t.Fatalf("resolve failed: %+v", cred)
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
