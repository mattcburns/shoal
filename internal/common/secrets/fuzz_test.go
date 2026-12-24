// SPDX-License-Identifier: AGPL-3.0-or-later

package secrets_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"

	"github.com/mattcburns/shoal/internal/common/secrets"
)

func FuzzDecodeEncryptedBlob(f *testing.F) {
	sum := sha256.Sum256([]byte("fuzz-secrets-key"))
	key := sum[:]
	dir := f.TempDir()
	ef, err := secrets.NewEncryptedFile(secrets.EncryptedFileOptions{
		Dir: dir,
		Key: hex.EncodeToString(key),
	})
	if err != nil {
		f.Fatal(err)
	}
	if err := ef.Put(context.Background(), "node-1", secrets.Credential{Username: "root", Password: "pw"}); err != nil {
		f.Fatal(err)
	}
	validBlob, err := os.ReadFile(filepath.Join(dir, "node-1.enc"))
	if err != nil {
		f.Fatal(err)
	}

	f.Add("node-1", validBlob)
	f.Add("node-2", validBlob)
	f.Add("node-1", []byte{})
	f.Add("node-1", []byte{0x02, 0x00, 0x00})
	f.Add("", []byte{0x01})

	f.Fuzz(func(_ *testing.T, ref string, blob []byte) {
		_, _ = secrets.DecodeEncryptedBlob(key, ref, blob)
	})
}
