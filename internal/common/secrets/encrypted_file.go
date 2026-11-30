// SPDX-License-Identifier: AGPL-3.0-or-later

package secrets

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
)

// EncryptedFile is a directory-backed Backend. Each credential is one
// AES-256-GCM file at <dir>/<ref>.enc, mode 0600. On disk the file is a
// fresh 12-byte nonce followed by the ciphertext and GCM tag. The
// credential ref is the AAD, so a file copied onto another ref does not
// decrypt.
type EncryptedFile struct {
	mu   sync.Mutex
	dir  string
	aead cipher.AEAD
}

// NewEncryptedFile creates an encrypted-file backend under dir (created
// with 0700 if missing). key must be 32 bytes.
func NewEncryptedFile(dir string, key []byte) (*EncryptedFile, error) {
	if dir == "" {
		return nil, fmt.Errorf("secrets: empty directory")
	}
	if len(key) != 32 {
		return nil, fmt.Errorf("secrets: encryption key must be 32 bytes")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("secrets: mkdir: %w", err)
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, fmt.Errorf("secrets: aes: %w", err)
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("secrets: gcm: %w", err)
	}
	if aead.NonceSize() != 12 {
		return nil, fmt.Errorf("secrets: unexpected gcm nonce size %d", aead.NonceSize())
	}
	return &EncryptedFile{dir: dir, aead: aead}, nil
}

var _ Backend = (*EncryptedFile)(nil)

// credentialWire is the JSON credential shape: {"username","password"}.
// EncryptedFile seals it. Exec sends and reads the same object.
// Vault stores it under the KV v2 "data" field.
type credentialWire struct {
	Username string `json:"username"`
	Password string `json:"password"`
}

func (e *EncryptedFile) path(ref string) (string, error) {
	if err := ValidateRef(ref); err != nil {
		return "", err
	}
	return filepath.Join(e.dir, ref+".enc"), nil
}

// Put encrypts cred and writes it atomically (temp file, fsync, rename).
func (e *EncryptedFile) Put(_ context.Context, ref string, cred Credential) error {
	p, err := e.path(ref)
	if err != nil {
		return err
	}
	blob, err := e.seal(ref, cred)
	if err != nil {
		return err
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	return atomicWriteEncrypted(p, blob)
}

// Get decrypts the credential file for ref.
func (e *EncryptedFile) Get(_ context.Context, ref string) (Credential, error) {
	p, err := e.path(ref)
	if err != nil {
		return Credential{}, err
	}
	blob, err := os.ReadFile(p)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return Credential{}, ErrNotFound
		}
		return Credential{}, fmt.Errorf("secrets: read: %w", err)
	}
	return e.open(ref, blob)
}

// Delete removes the credential file. A missing file is not an error.
func (e *EncryptedFile) Delete(_ context.Context, ref string) error {
	p, err := e.path(ref)
	if err != nil {
		return err
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("secrets: delete: %w", err)
	}
	return nil
}

func (e *EncryptedFile) seal(ref string, cred Credential) ([]byte, error) {
	plain, err := json.Marshal(credentialWire{Username: cred.Username, Password: cred.Password})
	if err != nil {
		return nil, fmt.Errorf("secrets: marshal: %w", err)
	}
	defer wipe(plain)

	nonce := make([]byte, e.aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, fmt.Errorf("secrets: nonce: %w", err)
	}
	sealed := e.aead.Seal(nil, nonce, plain, []byte(ref))
	blob := make([]byte, 0, len(nonce)+len(sealed))
	blob = append(blob, nonce...)
	blob = append(blob, sealed...)
	return blob, nil
}

func (e *EncryptedFile) open(ref string, blob []byte) (Credential, error) {
	ns := e.aead.NonceSize()
	if len(blob) < ns+e.aead.Overhead() {
		return Credential{}, fmt.Errorf("secrets: decrypt: short ciphertext")
	}
	plain, err := e.aead.Open(nil, blob[:ns], blob[ns:], []byte(ref))
	if err != nil {
		return Credential{}, fmt.Errorf("secrets: decrypt: %w", err)
	}
	defer wipe(plain)

	var wire credentialWire
	if err := json.Unmarshal(plain, &wire); err != nil {
		return Credential{}, fmt.Errorf("secrets: unmarshal: %w", err)
	}
	return Credential{Username: wire.Username, Password: wire.Password}, nil
}

// atomicWriteEncrypted writes data to path via path.tmp, fsync, then rename.
// The committed file is mode 0600.
func atomicWriteEncrypted(path string, data []byte) error {
	tmp := path + ".tmp"
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return fmt.Errorf("secrets: write: %w", err)
	}
	committed := false
	defer func() {
		if !committed {
			_ = os.Remove(tmp)
		}
	}()
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return fmt.Errorf("secrets: write: %w", err)
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return fmt.Errorf("secrets: fsync: %w", err)
	}
	if err := f.Chmod(0o600); err != nil {
		_ = f.Close()
		return fmt.Errorf("secrets: chmod: %w", err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("secrets: write: %w", err)
	}
	if err := os.Rename(tmp, path); err != nil {
		return fmt.Errorf("secrets: rename: %w", err)
	}
	committed = true
	return nil
}

func wipe(b []byte) {
	for i := range b {
		b[i] = 0
	}
}
