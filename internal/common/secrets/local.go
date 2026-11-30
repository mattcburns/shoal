// SPDX-License-Identifier: AGPL-3.0-or-later

package secrets

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"

	"github.com/mattcburns/shoal/internal/common/state"
	bolt "go.etcd.io/bbolt"
)

// Local stores AES-256-GCM ciphertext in the secrets_local bucket.
// The key is not written to the database. ref is the GCM additional data.
type Local struct {
	db  *state.DB
	key []byte
}

// NewLocal returns a local backend. key must be 32 bytes. db stays open.
func NewLocal(db *state.DB, key []byte) (*Local, error) {
	if db == nil {
		return nil, fmt.Errorf("secrets: local backend requires the state database")
	}
	if len(key) != 32 {
		return nil, fmt.Errorf("secrets: local key must be 32 bytes")
	}
	k := make([]byte, 32)
	copy(k, key)
	return &Local{db: db, key: k}, nil
}

func (l *Local) aead() (cipher.AEAD, error) {
	block, err := aes.NewCipher(l.key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

// Put encrypts cred and stores nonce||ciphertext under ref.
func (l *Local) Put(_ context.Context, ref string, cred Credential) error {
	if err := ValidateRef(ref); err != nil {
		return err
	}
	plain, err := json.Marshal(cred)
	if err != nil {
		return fmt.Errorf("secrets: marshal: %w", err)
	}
	aead, err := l.aead()
	if err != nil {
		return fmt.Errorf("secrets: cipher: %w", err)
	}
	nonce := make([]byte, aead.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return fmt.Errorf("secrets: nonce: %w", err)
	}
	ct := aead.Seal(nil, nonce, plain, []byte(ref))
	val := append(nonce, ct...)
	return l.db.Update(func(tx *bolt.Tx) error {
		return tx.Bucket([]byte(state.BucketSecrets)).Put([]byte(ref), val)
	})
}

// Get decrypts the record for ref.
func (l *Local) Get(_ context.Context, ref string) (Credential, error) {
	if err := ValidateRef(ref); err != nil {
		return Credential{}, err
	}
	var raw []byte
	err := l.db.View(func(tx *bolt.Tx) error {
		v := tx.Bucket([]byte(state.BucketSecrets)).Get([]byte(ref))
		if v == nil {
			return ErrNotFound
		}
		raw = append([]byte(nil), v...)
		return nil
	})
	if err != nil {
		return Credential{}, err
	}
	aead, err := l.aead()
	if err != nil {
		return Credential{}, fmt.Errorf("secrets: cipher: %w", err)
	}
	ns := aead.NonceSize()
	if len(raw) < ns+aead.Overhead() {
		return Credential{}, fmt.Errorf("secrets: corrupt record %s", ref)
	}
	plain, err := aead.Open(nil, raw[:ns], raw[ns:], []byte(ref))
	if err != nil {
		return Credential{}, fmt.Errorf("secrets: decrypt %s failed", ref)
	}
	var cred Credential
	if err := json.Unmarshal(plain, &cred); err != nil {
		return Credential{}, fmt.Errorf("secrets: decrypt %s failed", ref)
	}
	return cred, nil
}

// Delete removes ref. A missing ref is success.
func (l *Local) Delete(_ context.Context, ref string) error {
	if err := ValidateRef(ref); err != nil {
		return err
	}
	return l.db.Update(func(tx *bolt.Tx) error {
		return tx.Bucket([]byte(state.BucketSecrets)).Delete([]byte(ref))
	})
}
