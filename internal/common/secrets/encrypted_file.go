// SPDX-License-Identifier: AGPL-3.0-or-later

package secrets

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

const (
	encryptedBlobVersion byte = 1
	encryptedNonceSize        = 12
	masterKeySize             = 32
	masterKeyFilename         = "master.key"
)

type EncryptedFileOptions struct {
	Dir                string
	Key                string
	KeyFile            string
	RequireExternalKey bool
	Logger             *slog.Logger
}

type EncryptedFile struct {
	mu   sync.RWMutex
	dir  string
	aead cipher.AEAD
	key  []byte
}

type sealedCred struct {
	U string `json:"u"`
	P string `json:"p"`
}

func NewEncryptedFile(opts EncryptedFileOptions) (*EncryptedFile, error) {
	dir := strings.TrimSpace(opts.Dir)
	if dir == "" {
		return nil, fmt.Errorf("secrets: empty directory")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("secrets: mkdir: %w", err)
	}
	key, err := resolveMasterKey(dir, opts)
	if err != nil {
		return nil, err
	}
	aead, err := newGCM(key)
	if err != nil {
		return nil, err
	}
	return &EncryptedFile{
		dir:  dir,
		aead: aead,
		key:  key,
	}, nil
}

func newGCM(key []byte) (cipher.AEAD, error) {
	if len(key) != masterKeySize {
		return nil, fmt.Errorf("secrets: encryption key must be %d bytes, got %d", masterKeySize, len(key))
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, fmt.Errorf("secrets: aes cipher: %w", err)
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("secrets: gcm: %w", err)
	}
	return aead, nil
}

func resolveMasterKey(dir string, opts EncryptedFileOptions) ([]byte, error) {
	if raw := strings.TrimSpace(opts.Key); raw != "" {
		return parseEncodedKey(raw)
	}
	if kf := strings.TrimSpace(opts.KeyFile); kf != "" {
		data, err := os.ReadFile(kf)
		if err != nil {
			return nil, fmt.Errorf("secrets: read key file: %w", err)
		}
		return parseKeyBytes(data)
	}
	if opts.RequireExternalKey {
		return nil, fmt.Errorf("secrets: external key required (set SHOAL_SECRETS_KEY or SHOAL_SECRETS_KEY_FILE)")
	}
	return loadOrCreateMasterKey(dir, opts.Logger)
}

func parseKeyBytes(data []byte) ([]byte, error) {
	if len(data) == masterKeySize {
		out := make([]byte, masterKeySize)
		copy(out, data)
		return out, nil
	}
	return parseEncodedKey(strings.TrimSpace(string(data)))
}

func parseEncodedKey(raw string) ([]byte, error) {
	if len(raw) == masterKeySize*2 {
		if b, err := hex.DecodeString(raw); err == nil && len(b) == masterKeySize {
			return b, nil
		}
	}
	if b, err := base64.StdEncoding.DecodeString(raw); err == nil && len(b) == masterKeySize {
		return b, nil
	}
	if b, err := base64.RawStdEncoding.DecodeString(raw); err == nil && len(b) == masterKeySize {
		return b, nil
	}
	return nil, fmt.Errorf("secrets: key must decode to %d bytes (64 hex chars or base64)", masterKeySize)
}

func loadOrCreateMasterKey(dir string, log *slog.Logger) ([]byte, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, fmt.Errorf("secrets: open root: %w", err)
	}
	defer func() { _ = root.Close() }()

	if data, rerr := root.ReadFile(masterKeyFilename); rerr == nil {
		return parseKeyBytes(data)
	} else if !errors.Is(rerr, os.ErrNotExist) {
		return nil, fmt.Errorf("secrets: read master key: %w", rerr)
	}

	key := make([]byte, masterKeySize)
	if _, err := rand.Read(key); err != nil {
		return nil, fmt.Errorf("secrets: generate master key: %w", err)
	}
	encoded := []byte(hex.EncodeToString(key) + "\n")
	tmp := masterKeyFilename + ".tmp"
	if err := writeFileModeRoot(root, tmp, encoded); err != nil {
		return nil, fmt.Errorf("secrets: write master key: %w", err)
	}
	if err := root.Rename(tmp, masterKeyFilename); err != nil {
		_ = root.Remove(tmp)
		return nil, fmt.Errorf("secrets: rename master key: %w", err)
	}
	if log != nil {
		log.Warn("generated local secrets master key; set SHOAL_SECRETS_KEY_FILE, vault, or exec backend for production", "path", filepath.Join(dir, masterKeyFilename))
	}
	return key, nil
}

func encryptedFilename(ref string) (string, error) {
	if err := ValidateRef(ref); err != nil {
		return "", err
	}
	return ref + ".enc", nil
}

func (f *EncryptedFile) Put(_ context.Context, ref string, cred Credential) error {
	name, err := encryptedFilename(ref)
	if err != nil {
		return err
	}
	plaintext, err := json.Marshal(sealedCred{U: cred.Username, P: cred.Password})
	if err != nil {
		return fmt.Errorf("secrets: marshal: %w", err)
	}
	f.mu.RLock()
	aead := f.aead
	f.mu.RUnlock()

	nonce := make([]byte, encryptedNonceSize)
	if _, err := rand.Read(nonce); err != nil {
		return fmt.Errorf("secrets: nonce: %w", err)
	}
	sealed := aead.Seal(nil, nonce, plaintext, []byte(ref))
	blob := make([]byte, 0, 1+encryptedNonceSize+len(sealed))
	blob = append(blob, encryptedBlobVersion)
	blob = append(blob, nonce...)
	blob = append(blob, sealed...)

	root, err := os.OpenRoot(f.dir)
	if err != nil {
		return fmt.Errorf("secrets: open root: %w", err)
	}
	defer func() { _ = root.Close() }()

	tmp := name + ".tmp"
	if err := writeFileModeRoot(root, tmp, blob); err != nil {
		return fmt.Errorf("secrets: write: %w", err)
	}
	if err := root.Rename(tmp, name); err != nil {
		_ = root.Remove(tmp)
		return fmt.Errorf("secrets: rename: %w", err)
	}
	return nil
}

func writeFileModeRoot(root *os.Root, name string, data []byte) error {
	const mode os.FileMode = 0o600
	wf, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, mode)
	if err != nil {
		return err
	}
	if _, err := wf.Write(data); err != nil {
		_ = wf.Close()
		_ = root.Remove(name)
		return err
	}
	if err := wf.Chmod(mode); err != nil {
		_ = wf.Close()
		_ = root.Remove(name)
		return err
	}
	return wf.Close()
}

func (f *EncryptedFile) Get(_ context.Context, ref string) (Credential, error) {
	name, err := encryptedFilename(ref)
	if err != nil {
		return Credential{}, err
	}
	root, err := os.OpenRoot(f.dir)
	if err != nil {
		return Credential{}, fmt.Errorf("secrets: open root: %w", err)
	}
	defer func() { _ = root.Close() }()

	data, err := root.ReadFile(name)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return Credential{}, ErrNotFound
		}
		return Credential{}, fmt.Errorf("secrets: read: %w", err)
	}
	f.mu.RLock()
	key := append([]byte(nil), f.key...)
	f.mu.RUnlock()
	return DecodeEncryptedBlob(key, ref, data)
}

func (f *EncryptedFile) Rekey(newKeyRaw string, updateMasterKey bool) (int, error) {
	newKey, err := parseEncodedKey(strings.TrimSpace(newKeyRaw))
	if err != nil {
		return 0, err
	}
	newAEAD, err := newGCM(newKey)
	if err != nil {
		return 0, err
	}

	f.mu.Lock()
	defer f.mu.Unlock()

	root, err := os.OpenRoot(f.dir)
	if err != nil {
		return 0, fmt.Errorf("secrets: open root: %w", err)
	}
	defer func() { _ = root.Close() }()

	entries, err := fs.ReadDir(root.FS(), ".")
	if err != nil {
		return 0, fmt.Errorf("secrets: readdir: %w", err)
	}

	count := 0
	for _, ent := range entries {
		if ent.IsDir() || !strings.HasSuffix(ent.Name(), ".enc") {
			continue
		}
		ref := strings.TrimSuffix(ent.Name(), ".enc")
		if err := ValidateRef(ref); err != nil {
			return count, err
		}
		raw, err := root.ReadFile(ent.Name())
		if err != nil {
			return count, fmt.Errorf("secrets: read %s: %w", ent.Name(), err)
		}
		cred, err := DecodeEncryptedBlob(f.key, ref, raw)
		if err != nil {
			return count, fmt.Errorf("secrets: decrypt %s: %w", ref, err)
		}
		plaintext, err := json.Marshal(sealedCred{U: cred.Username, P: cred.Password})
		if err != nil {
			return count, fmt.Errorf("secrets: marshal %s: %w", ref, err)
		}
		nonce := make([]byte, encryptedNonceSize)
		if _, err := rand.Read(nonce); err != nil {
			return count, fmt.Errorf("secrets: nonce: %w", err)
		}
		sealed := newAEAD.Seal(nil, nonce, plaintext, []byte(ref))
		blob := make([]byte, 0, 1+encryptedNonceSize+len(sealed))
		blob = append(blob, encryptedBlobVersion)
		blob = append(blob, nonce...)
		blob = append(blob, sealed...)
		tmp := ent.Name() + ".tmp"
		if err := writeFileModeRoot(root, tmp, blob); err != nil {
			return count, fmt.Errorf("secrets: write %s: %w", tmp, err)
		}
		if err := root.Rename(tmp, ent.Name()); err != nil {
			_ = root.Remove(tmp)
			return count, fmt.Errorf("secrets: rename %s: %w", ent.Name(), err)
		}
		count++
	}

	if updateMasterKey {
		encoded := []byte(hex.EncodeToString(newKey) + "\n")
		tmp := masterKeyFilename + ".tmp"
		if err := writeFileModeRoot(root, tmp, encoded); err != nil {
			return count, fmt.Errorf("secrets: write master key: %w", err)
		}
		if err := root.Rename(tmp, masterKeyFilename); err != nil {
			_ = root.Remove(tmp)
			return count, fmt.Errorf("secrets: rename master key: %w", err)
		}
	}

	f.key = newKey
	f.aead = newAEAD
	return count, nil
}

func (f *EncryptedFile) Delete(_ context.Context, ref string) error {
	name, err := encryptedFilename(ref)
	if err != nil {
		return err
	}
	root, err := os.OpenRoot(f.dir)
	if err != nil {
		return fmt.Errorf("secrets: open root: %w", err)
	}
	defer func() { _ = root.Close() }()

	if err := root.Remove(name); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("secrets: delete: %w", err)
	}
	return nil
}

func DecodeEncryptedBlob(key []byte, ref string, blob []byte) (Credential, error) {
	aead, err := newGCM(key)
	if err != nil {
		return Credential{}, err
	}
	minLen := 1 + encryptedNonceSize + aead.Overhead()
	if len(blob) < minLen {
		return Credential{}, fmt.Errorf("secrets: ciphertext truncated")
	}
	if blob[0] != encryptedBlobVersion {
		return Credential{}, fmt.Errorf("secrets: unsupported ciphertext version %d", blob[0])
	}
	nonce := blob[1 : 1+encryptedNonceSize]
	ciphertext := blob[1+encryptedNonceSize:]
	plaintext, err := aead.Open(nil, nonce, ciphertext, []byte(ref))
	if err != nil {
		return Credential{}, fmt.Errorf("secrets: decrypt: %w", err)
	}
	var sc sealedCred
	if err := json.Unmarshal(plaintext, &sc); err != nil {
		return Credential{}, fmt.Errorf("secrets: unmarshal: %w", err)
	}
	return Credential{Username: sc.U, Password: sc.P}, nil
}
