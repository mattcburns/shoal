// SPDX-License-Identifier: AGPL-3.0-or-later

package secrets_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/hex"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/mattcburns/shoal/internal/common/secrets"
)

func repeatByte(b byte, n int) []byte {
	out := make([]byte, n)
	for i := range out {
		out[i] = b
	}
	return out
}

func noticeLogger() (*slog.Logger, *bytes.Buffer) {
	var buf bytes.Buffer
	log := slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelInfo}))
	return log, &buf
}

func TestLoadKeyFromEnvHex(t *testing.T) {
	want := repeatByte(0x11, 32)
	encoded := strings.ToUpper(hex.EncodeToString(want))
	dir := t.TempDir()
	other := filepath.Join(dir, "other.key")
	if err := os.WriteFile(other, []byte(hex.EncodeToString(repeatByte(0x22, 32))+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	log, buf := noticeLogger()

	got, err := secrets.LoadKey(secrets.KeyConfig{
		Key:     "  " + encoded + "\n",
		KeyFile: other,
		Dir:     dir,
		Log:     log,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("env hex key mismatch")
	}
	if buf.Len() != 0 {
		t.Fatalf("notice logged for env key: %s", buf.String())
	}
	if _, err := os.Stat(filepath.Join(dir, "master.key")); !os.IsNotExist(err) {
		t.Fatalf("master.key created despite env key: %v", err)
	}
}

func TestLoadKeyFromEnvBase64(t *testing.T) {
	want := repeatByte(0xab, 32)
	std := base64.StdEncoding.EncodeToString(want)
	raw := base64.RawStdEncoding.EncodeToString(want)
	if len(std) == 64 || len(raw) == 64 {
		t.Fatalf("fixture unexpectedly looks like 64 hex chars")
	}

	got, err := secrets.LoadKey(secrets.KeyConfig{Key: std})
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Fatal("std base64 mismatch")
	}
	got, err = secrets.LoadKey(secrets.KeyConfig{Key: raw})
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Fatal("raw base64 mismatch")
	}
}

func TestLoadKeyFromFile(t *testing.T) {
	dir := t.TempDir()
	want := repeatByte(0x3c, 32)

	hexPath := filepath.Join(dir, "hex.key")
	if err := os.WriteFile(hexPath, []byte(hex.EncodeToString(want)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := secrets.LoadKey(secrets.KeyConfig{KeyFile: hexPath, Dir: dir})
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Fatal("hex file mismatch")
	}

	b64Path := filepath.Join(dir, "b64.key")
	if err := os.WriteFile(b64Path, []byte(base64.StdEncoding.EncodeToString(want)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err = secrets.LoadKey(secrets.KeyConfig{KeyFile: b64Path})
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Fatal("base64 file mismatch")
	}

	// Raw 32 bytes outside the hex/base64 alphabet, plus a copy with a trailing newline.
	raw := make([]byte, 32)
	for i := range raw {
		raw[i] = byte(0x80 + i)
	}
	rawPath := filepath.Join(dir, "raw.key")
	if err := os.WriteFile(rawPath, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	got, err = secrets.LoadKey(secrets.KeyConfig{KeyFile: rawPath})
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, raw) {
		t.Fatal("raw file mismatch")
	}

	nl := append(append([]byte{}, raw...), '\n')
	nlPath := filepath.Join(dir, "raw-nl.key")
	if err := os.WriteFile(nlPath, nl, 0o600); err != nil {
		t.Fatal(err)
	}
	got, err = secrets.LoadKey(secrets.KeyConfig{KeyFile: nlPath})
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, raw) {
		t.Fatal("raw file with newline mismatch")
	}

	if _, err := os.Stat(filepath.Join(dir, "master.key")); !os.IsNotExist(err) {
		t.Fatalf("master.key created despite key file: %v", err)
	}
}

func TestLoadKeyWhitespaceKeyFallsThroughToFile(t *testing.T) {
	dir := t.TempDir()
	want := repeatByte(0x44, 32)
	path := filepath.Join(dir, "fallthrough.key")
	if err := os.WriteFile(path, []byte(hex.EncodeToString(want)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := secrets.LoadKey(secrets.KeyConfig{Key: " \n\t ", KeyFile: path})
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Fatal("whitespace Key did not fall through to the file")
	}
}

func TestLoadKeyAutoGenerate(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "secrets")
	log, buf := noticeLogger()
	key, err := secrets.LoadKey(secrets.KeyConfig{Dir: dir, Log: log})
	if err != nil {
		t.Fatal(err)
	}
	if len(key) != 32 {
		t.Fatalf("len %d", len(key))
	}
	path := filepath.Join(dir, "master.key")
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" {
		if perm := info.Mode().Perm(); perm != 0o600 {
			t.Fatalf("file mode %o want 0600", perm)
		}
	}
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(body, []byte(".tmp")) {
		t.Fatal("tmp marker left in key file")
	}
	decoded, err := hex.DecodeString(strings.TrimSpace(string(body)))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(decoded, key) {
		t.Fatal("master.key does not match returned key")
	}
	notice := buf.String()
	if !strings.Contains(notice, "generated local master.key") || !strings.Contains(notice, "SHOAL_SECRETS_KEY_FILE") {
		t.Fatalf("notice %q", notice)
	}
	if strings.Contains(notice, hex.EncodeToString(key)) || strings.Contains(notice, "not-in-the-notice") {
		t.Fatal("notice contains key material")
	}
	if _, err := os.Stat(path + ".tmp"); !os.IsNotExist(err) {
		t.Fatalf("leftover tmp: %v", err)
	}

	log2, buf2 := noticeLogger()
	again, err := secrets.LoadKey(secrets.KeyConfig{Dir: dir, Log: log2})
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(again, key) {
		t.Fatal("second load changed the key")
	}
	if buf2.Len() != 0 {
		t.Fatalf("notice repeated: %s", buf2.String())
	}

	ctx := context.Background()
	store, err := secrets.NewEncryptedFile(dir, key)
	if err != nil {
		t.Fatal(err)
	}
	cred := secrets.Credential{Username: "root", Password: "not-in-the-notice"}
	if err := store.Put(ctx, "bmc-1", cred); err != nil {
		t.Fatal(err)
	}
	got, err := store.Get(ctx, "bmc-1")
	if err != nil {
		t.Fatal(err)
	}
	if got != cred {
		t.Fatalf("round trip %+v", got)
	}
}

func TestLoadKeyReusesExistingMasterKey(t *testing.T) {
	dir := t.TempDir()
	want := repeatByte(0x55, 32)
	body := []byte(hex.EncodeToString(want) + "\n")
	path := filepath.Join(dir, "master.key")
	if err := os.WriteFile(path, body, 0o600); err != nil {
		t.Fatal(err)
	}
	log, buf := noticeLogger()
	got, err := secrets.LoadKey(secrets.KeyConfig{Dir: dir, Log: log})
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Fatal("existing master.key was not reused")
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(after, body) {
		t.Fatal("existing master.key was rewritten")
	}
	if buf.Len() != 0 {
		t.Fatalf("notice on existing key: %s", buf.String())
	}
}

func TestLoadKeyRequireExternal(t *testing.T) {
	parent := t.TempDir()
	dir := filepath.Join(parent, "secrets")
	log, buf := noticeLogger()
	_, err := secrets.LoadKey(secrets.KeyConfig{Dir: dir, RequireExternal: true, Log: log})
	if err == nil {
		t.Fatal("expected error")
	}
	if !strings.Contains(err.Error(), "SHOAL_SECRETS_KEY") {
		t.Fatalf("err %v", err)
	}
	if _, statErr := os.Stat(dir); !os.IsNotExist(statErr) {
		t.Fatalf("directory created: %v", statErr)
	}
	if buf.Len() != 0 {
		t.Fatalf("notice on refusal: %s", buf.String())
	}

	want := repeatByte(0x66, 32)
	got, err := secrets.LoadKey(secrets.KeyConfig{
		Key:             hex.EncodeToString(want),
		RequireExternal: true,
		Dir:             dir,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Fatal("require-external rejected an explicit key")
	}

	path := filepath.Join(parent, "external.key")
	if err := os.WriteFile(path, []byte(hex.EncodeToString(want)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err = secrets.LoadKey(secrets.KeyConfig{
		KeyFile:         path,
		RequireExternal: true,
		Dir:             dir,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Fatal("require-external rejected a key file")
	}
	if _, statErr := os.Stat(filepath.Join(dir, "master.key")); !os.IsNotExist(statErr) {
		t.Fatalf("master.key created: %v", statErr)
	}
}

func TestLoadKeyBadLength(t *testing.T) {
	shortHex := hex.EncodeToString(repeatByte(0x71, 16))
	longB64 := base64.StdEncoding.EncodeToString(repeatByte(0x72, 48))
	shortB64 := base64.StdEncoding.EncodeToString(repeatByte(0x73, 16))
	dir := t.TempDir()
	good := filepath.Join(dir, "good.key")
	if err := os.WriteFile(good, []byte(hex.EncodeToString(repeatByte(0x10, 32))+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	cases := []string{shortHex, longB64, shortB64}
	for _, c := range cases {
		_, err := secrets.LoadKey(secrets.KeyConfig{Key: c, KeyFile: good})
		if err == nil {
			t.Fatalf("accepted %q", c)
		}
		if !strings.Contains(err.Error(), "32 bytes") {
			t.Fatalf("err %v", err)
		}
		if strings.Contains(err.Error(), c) {
			t.Fatalf("error contains key material: %v", err)
		}
	}

	rawShort := filepath.Join(dir, "short.key")
	if err := os.WriteFile(rawShort, repeatByte(0x01, 16), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := secrets.LoadKey(secrets.KeyConfig{KeyFile: rawShort})
	if err == nil || !strings.Contains(err.Error(), "32 bytes") {
		t.Fatalf("raw short: %v", err)
	}

	// 32 hex chars is a 16-byte key, not a raw 32-byte key.
	textShort := filepath.Join(dir, "text-short.key")
	if err := os.WriteFile(textShort, []byte(shortHex+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err = secrets.LoadKey(secrets.KeyConfig{KeyFile: textShort})
	if err == nil || !strings.Contains(err.Error(), "32 bytes") {
		t.Fatalf("text short: %v", err)
	}
}

func TestLoadKeyMalformed(t *testing.T) {
	dir := t.TempDir()
	good := filepath.Join(dir, "good.key")
	if err := os.WriteFile(good, []byte(hex.EncodeToString(repeatByte(0x10, 32))+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cases := []string{
		"abc",
		"a===",
		"not-a-key-SENTINEL",
		strings.Repeat("ab", 31) + "a!",
	}
	for _, c := range cases {
		_, err := secrets.LoadKey(secrets.KeyConfig{Key: c, KeyFile: good, Dir: dir})
		if err == nil {
			t.Fatalf("accepted %q", c)
		}
		if !strings.Contains(err.Error(), "malformed") {
			t.Fatalf("%q: %v", c, err)
		}
		if strings.Contains(err.Error(), "SENTINEL") || strings.Contains(err.Error(), c) {
			t.Fatalf("error contains key material: %v", err)
		}
	}

	badPath := filepath.Join(dir, "bad.key")
	if err := os.WriteFile(badPath, []byte("a===\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := secrets.LoadKey(secrets.KeyConfig{KeyFile: badPath, Dir: dir})
	if err == nil || !strings.Contains(err.Error(), "malformed") {
		t.Fatalf("file: %v", err)
	}
	if _, statErr := os.Stat(filepath.Join(dir, "master.key")); !os.IsNotExist(statErr) {
		t.Fatalf("fell through to master.key: %v", statErr)
	}
}

func TestLoadKeyMissingFile(t *testing.T) {
	dir := t.TempDir()
	missing := filepath.Join(dir, "missing.key")
	_, err := secrets.LoadKey(secrets.KeyConfig{KeyFile: missing, Dir: dir})
	if err == nil {
		t.Fatal("expected error")
	}
	if !strings.Contains(err.Error(), "read key file") {
		t.Fatalf("err %v", err)
	}
	if _, statErr := os.Stat(filepath.Join(dir, "master.key")); !os.IsNotExist(statErr) {
		t.Fatalf("fell through to master.key: %v", statErr)
	}
}

func TestLoadKeyDoesNotReplaceCorruptMasterKey(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "master.key")
	body := []byte("abcd\n")
	if err := os.WriteFile(path, body, 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := secrets.LoadKey(secrets.KeyConfig{Dir: dir})
	if err == nil || !strings.Contains(err.Error(), "32 bytes") {
		t.Fatalf("err %v", err)
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(after, body) {
		t.Fatal("corrupt master.key was replaced")
	}
}

func TestLoadKeyEmptyDir(t *testing.T) {
	_, err := secrets.LoadKey(secrets.KeyConfig{})
	if err == nil || !strings.Contains(err.Error(), "empty directory") {
		t.Fatalf("err %v", err)
	}
}
