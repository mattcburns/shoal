// SPDX-License-Identifier: AGPL-3.0-or-later

package secrets

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

const masterKeyFile = "master.key"

var (
	errMalformedKey        = errors.New("secrets: malformed encryption key")
	errKeyLength           = errors.New("secrets: encryption key must be 32 bytes")
	errExternalKeyRequired = errors.New("secrets: SHOAL_SECRETS_KEY or SHOAL_SECRETS_KEY_FILE is required")
)

// KeyConfig selects the 32-byte AES key returned by LoadKey.
// LoadKey does not read the process environment. Callers pass the
// SHOAL_SECRETS_KEY value, the SHOAL_SECRETS_KEY_FILE path, and the
// secrets directory.
type KeyConfig struct {
	// Key is the SHOAL_SECRETS_KEY value: 64 hex characters, or
	// standard base64 of 32 bytes. Empty skips this source.
	Key string
	// KeyFile is the SHOAL_SECRETS_KEY_FILE path. The file holds the
	// same text as Key, or exactly 32 raw bytes. Empty skips this source.
	KeyFile string
	// Dir is the secrets directory. Auto-generation writes <Dir>/master.key.
	Dir string
	// RequireExternal is SHOAL_SECRETS_REQUIRE_EXTERNAL_KEY.
	// When true, LoadKey does not create master.key.
	RequireExternal bool
	// Log receives the one-time notice when master.key is created.
	// A nil logger uses slog.Default().
	Log *slog.Logger
}

// LoadKey returns a 32-byte key for NewEncryptedFile.
//
// Priority:
//  1. cfg.Key (SHOAL_SECRETS_KEY)
//  2. cfg.KeyFile (SHOAL_SECRETS_KEY_FILE)
//  3. <Dir>/master.key, created mode 0600 when missing
//
// Step 3 is skipped when RequireExternal is set. A source that is
// present but invalid is an error and does not fall through.
func LoadKey(cfg KeyConfig) ([]byte, error) {
	if strings.TrimSpace(cfg.Key) != "" {
		return parseKeyText(cfg.Key)
	}
	if strings.TrimSpace(cfg.KeyFile) != "" {
		return loadKeyFile(cfg.KeyFile)
	}
	if cfg.RequireExternal {
		return nil, errExternalKeyRequired
	}
	return loadOrCreateMasterKey(cfg)
}

func (cfg KeyConfig) logger() *slog.Logger {
	if cfg.Log != nil {
		return cfg.Log
	}
	return slog.Default()
}

func loadKeyFile(path string) ([]byte, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("secrets: read key file: %w", err)
	}
	defer wipe(data)
	key, err := decodeKeyBytes(data)
	if err != nil {
		return nil, err
	}
	return key, nil
}

var masterKeyMu sync.Mutex

func loadOrCreateMasterKey(cfg KeyConfig) ([]byte, error) {
	if cfg.Dir == "" {
		return nil, fmt.Errorf("secrets: empty directory")
	}
	if err := os.MkdirAll(cfg.Dir, 0o700); err != nil {
		return nil, fmt.Errorf("secrets: mkdir: %w", err)
	}
	path := filepath.Join(cfg.Dir, masterKeyFile)

	masterKeyMu.Lock()
	defer masterKeyMu.Unlock()

	if _, err := os.Stat(path); err == nil {
		return loadKeyFile(path)
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("secrets: read key file: %w", err)
	}

	key, err := createMasterKey(path)
	if errors.Is(err, os.ErrExist) {
		return loadKeyFile(path)
	}
	if err != nil {
		return nil, err
	}
	cfg.logger().Warn("secrets: generated local master.key; set SHOAL_SECRETS_KEY_FILE or use vault or exec for production", "path", path)
	return key, nil
}

// createMasterKey writes a new key with O_EXCL so an existing file is
// never replaced. The on-disk form is 64 hex chars plus a newline.
func createMasterKey(path string) ([]byte, error) {
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		return nil, fmt.Errorf("secrets: key: %w", err)
	}
	encoded := make([]byte, hex.EncodedLen(len(key))+1)
	hex.Encode(encoded[:len(encoded)-1], key)
	encoded[len(encoded)-1] = '\n'
	defer wipe(encoded)

	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		wipe(key)
		return nil, err
	}
	committed := false
	defer func() {
		if !committed {
			_ = f.Close()
			_ = os.Remove(path)
			wipe(key)
		}
	}()
	if _, err := f.Write(encoded); err != nil {
		return nil, fmt.Errorf("secrets: write: %w", err)
	}
	if err := f.Sync(); err != nil {
		return nil, fmt.Errorf("secrets: fsync: %w", err)
	}
	if err := f.Chmod(0o600); err != nil {
		return nil, fmt.Errorf("secrets: chmod: %w", err)
	}
	if err := f.Close(); err != nil {
		return nil, fmt.Errorf("secrets: write: %w", err)
	}
	committed = true
	return key, nil
}

// decodeKeyBytes accepts 64 hex chars, base64 of 32 bytes, or exactly
// 32 raw bytes. Text of the wrong length is not treated as a raw key.
func decodeKeyBytes(data []byte) ([]byte, error) {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 {
		return nil, errKeyLength
	}
	if isTextKey(trimmed) {
		return parseKeyText(string(trimmed))
	}
	if len(data) == 32 {
		return append([]byte(nil), data...), nil
	}
	if len(trimmed) == 32 {
		return append([]byte(nil), trimmed...), nil
	}
	// Not hex or base64, and not a 32-byte raw key.
	return nil, errKeyLength
}

func parseKeyText(s string) ([]byte, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil, errKeyLength
	}
	if isHexString(s) {
		if len(s)%2 != 0 {
			return nil, errMalformedKey
		}
		raw, err := hex.DecodeString(s)
		if err != nil {
			return nil, errMalformedKey
		}
		if len(raw) != 32 {
			wipe(raw)
			return nil, errKeyLength
		}
		return raw, nil
	}
	raw, err := decodeBase64Key(s)
	if err != nil {
		return nil, errMalformedKey
	}
	if len(raw) != 32 {
		wipe(raw)
		return nil, errKeyLength
	}
	return raw, nil
}

func decodeBase64Key(s string) ([]byte, error) {
	if raw, err := base64.StdEncoding.DecodeString(s); err == nil {
		return raw, nil
	}
	return base64.RawStdEncoding.DecodeString(s)
}

func isHexString(s string) bool {
	if s == "" {
		return false
	}
	for _, c := range s {
		switch {
		case c >= '0' && c <= '9':
		case c >= 'a' && c <= 'f':
		case c >= 'A' && c <= 'F':
		default:
			return false
		}
	}
	return true
}

func isTextKey(b []byte) bool {
	if len(b) == 0 {
		return false
	}
	for _, c := range b {
		switch {
		case c >= '0' && c <= '9':
		case c >= 'a' && c <= 'z':
		case c >= 'A' && c <= 'Z':
		case c == '+' || c == '/' || c == '=':
		default:
			return false
		}
	}
	return true
}
