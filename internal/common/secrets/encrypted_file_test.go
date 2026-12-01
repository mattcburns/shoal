// SPDX-License-Identifier: AGPL-3.0-or-later

package secrets_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/mattcburns/shoal/internal/common/secrets"
)

func testKey(t *testing.T) []byte {
	t.Helper()
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		t.Fatal(err)
	}
	return key
}

func newEncrypted(t *testing.T, dir string, key []byte) *secrets.EncryptedFile {
	t.Helper()
	b, err := secrets.NewEncryptedFile(dir, key)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func assertNoPlaintext(t *testing.T, file []byte, parts ...string) {
	t.Helper()
	for _, p := range parts {
		if p == "" {
			continue
		}
		if bytes.Contains(file, []byte(p)) {
			t.Fatalf("plaintext %q appears in ciphertext file", p)
		}
	}
}

func TestEncryptedFileRoundTrip(t *testing.T) {
	ctx := context.Background()
	dir := filepath.Join(t.TempDir(), "secrets")
	key := testKey(t)
	b := newEncrypted(t, dir, key)

	ref := "bmc-1.pending"
	cred := secrets.Credential{Username: "root-sentinel-user", Password: "hunter2-sentinel-password"}
	if err := b.Put(ctx, ref, cred); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, ref+".enc")
	first, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if perm := info.Mode().Perm(); perm != 0o600 {
			t.Fatalf("file mode %o want 0600", perm)
		}
	}

	got, err := b.Get(ctx, ref)
	if err != nil {
		t.Fatal(err)
	}
	if got != cred {
		t.Fatalf("got %+v", got)
	}

	// A new backend with the same key reads the file from disk.
	reopened := newEncrypted(t, dir, key)
	got, err = reopened.Get(ctx, ref)
	if err != nil {
		t.Fatal(err)
	}
	if got != cred {
		t.Fatalf("reopen got %+v", got)
	}

	// A second write of the same credential uses a fresh nonce.
	if err := b.Put(ctx, ref, cred); err != nil {
		t.Fatal(err)
	}
	second, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(first, second) {
		t.Fatal("second write reused nonce bytes")
	}
	if _, err := os.Stat(path + ".tmp"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("temp file left behind: %v", err)
	}

	cred2 := secrets.Credential{Username: "other-sentinel-user", Password: "other-sentinel-password"}
	if err := b.Put(ctx, ref, cred2); err != nil {
		t.Fatal(err)
	}
	got, err = b.Get(ctx, ref)
	if err != nil {
		t.Fatal(err)
	}
	if got != cred2 {
		t.Fatalf("overwrite got %+v", got)
	}

	if err := b.Delete(ctx, ref); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Get(ctx, ref); !errors.Is(err, secrets.ErrNotFound) {
		t.Fatalf("after delete: %v", err)
	}
	if err := b.Delete(ctx, ref); err != nil {
		t.Fatalf("second delete: %v", err)
	}
}

func TestEncryptedFileWrongKey(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	key := testKey(t)
	b := newEncrypted(t, dir, key)
	ref := "node-a"
	if err := b.Put(ctx, ref, secrets.Credential{Username: "u", Password: "p-sentinel"}); err != nil {
		t.Fatal(err)
	}

	other := append([]byte(nil), key...)
	other[0] ^= 0xff
	wrong := newEncrypted(t, dir, other)
	_, err := wrong.Get(ctx, ref)
	if err == nil {
		t.Fatal("wrong key decrypted")
	}
	if errors.Is(err, secrets.ErrNotFound) {
		t.Fatalf("wrong key returned ErrNotFound: %v", err)
	}

	// The original key still opens the file.
	got, err := b.Get(ctx, ref)
	if err != nil {
		t.Fatal(err)
	}
	if got.Password != "p-sentinel" {
		t.Fatalf("got %+v", got)
	}
}

func TestEncryptedFileTamperedCiphertext(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	b := newEncrypted(t, dir, testKey(t))
	ref := "node-b"
	if err := b.Put(ctx, ref, secrets.Credential{Username: "u", Password: "p-sentinel"}); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, ref+".enc")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(data) < 13 {
		t.Fatalf("ciphertext too short: %d", len(data))
	}
	// Flip a ciphertext byte past the 12-byte nonce.
	data[12] ^= 0xff
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	_, err = b.Get(ctx, ref)
	if err == nil {
		t.Fatal("tampered ciphertext decrypted")
	}
	if errors.Is(err, secrets.ErrNotFound) {
		t.Fatalf("tamper returned ErrNotFound: %v", err)
	}
}

func TestEncryptedFileCopiedToOtherRef(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	b := newEncrypted(t, dir, testKey(t))
	src := "ref-src"
	dst := "ref-dst"
	cred := secrets.Credential{Username: "admin-sentinel", Password: "swap-sentinel-password"}
	if err := b.Put(ctx, src, cred); err != nil {
		t.Fatal(err)
	}
	blob, err := os.ReadFile(filepath.Join(dir, src+".enc"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, dst+".enc"), blob, 0o600); err != nil {
		t.Fatal(err)
	}
	_, err = b.Get(ctx, dst)
	if err == nil {
		t.Fatal("ciphertext copied to another ref decrypted")
	}
	if errors.Is(err, secrets.ErrNotFound) {
		t.Fatalf("swap returned ErrNotFound: %v", err)
	}
	got, err := b.Get(ctx, src)
	if err != nil {
		t.Fatal(err)
	}
	if got != cred {
		t.Fatalf("source ref damaged: %+v", got)
	}
}

func TestEncryptedFileErrNotFound(t *testing.T) {
	ctx := context.Background()
	b := newEncrypted(t, t.TempDir(), testKey(t))
	_, err := b.Get(ctx, "missing-ref")
	if !errors.Is(err, secrets.ErrNotFound) {
		t.Fatalf("want ErrNotFound, got %v", err)
	}
}

func TestEncryptedFileRejectsBadRef(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	b := newEncrypted(t, dir, testKey(t))
	cred := secrets.Credential{Username: "u", Password: "p"}
	bad := []string{"", ".", "..", "a/b", `a\b`, "x\x00y", "../etc/passwd"}
	for _, ref := range bad {
		if err := b.Put(ctx, ref, cred); err == nil {
			t.Fatalf("Put %q: want error", ref)
		}
		if _, err := b.Get(ctx, ref); err == nil {
			t.Fatalf("Get %q: want error", ref)
		}
		if err := b.Delete(ctx, ref); err == nil {
			t.Fatalf("Delete %q: want error", ref)
		}
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("bad refs created files: %d", len(entries))
	}
}

func TestEncryptedFileNoPlaintext(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	b := newEncrypted(t, dir, testKey(t))
	ref := "node-c"
	user := "plaintext-username-sentinel"
	pass := "plaintext-password-sentinel"
	if err := b.Put(ctx, ref, secrets.Credential{Username: user, Password: pass}); err != nil {
		t.Fatal(err)
	}
	file, err := os.ReadFile(filepath.Join(dir, ref+".enc"))
	if err != nil {
		t.Fatal(err)
	}
	assertNoPlaintext(t, file, user, pass, "username", "password")
	got, err := b.Get(ctx, ref)
	if err != nil {
		t.Fatal(err)
	}
	if got.Username != user || got.Password != pass {
		t.Fatalf("round trip lost the credential")
	}
}

func TestEncryptedFileRejectsBadConfig(t *testing.T) {
	key := testKey(t)
	if _, err := secrets.NewEncryptedFile("", key); err == nil {
		t.Fatal("empty dir: want error")
	}
	dir := t.TempDir()
	for _, n := range []int{0, 16, 31, 33} {
		k := make([]byte, n)
		if _, err := secrets.NewEncryptedFile(dir, k); err == nil {
			t.Fatalf("key length %d: want error", n)
		}
	}
	if _, err := secrets.NewEncryptedFile(dir, key); err != nil {
		t.Fatal(err)
	}
}
