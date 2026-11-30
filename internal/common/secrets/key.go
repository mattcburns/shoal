// SPDX-License-Identifier: AGPL-3.0-or-later

package secrets

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"strings"
)

// devKeyMaterial is the lab-only key used when SHOAL_SECRETS_ALLOW_DEV_KEY=true
// and no real key is configured. It is not a secret.
const devKeyMaterial = "shoal-dev-key-not-for-production"

func devKey() []byte {
	sum := sha256.Sum256([]byte(devKeyMaterial))
	out := make([]byte, len(sum))
	copy(out, sum[:])
	return out
}

// ParseKey decodes a 32-byte AES key from hex or standard base64.
// The error text does not echo the input.
func ParseKey(s string) ([]byte, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil, fmt.Errorf("secrets: empty key")
	}
	if b, err := hex.DecodeString(s); err == nil && len(b) == 32 {
		return b, nil
	}
	if b, err := base64.StdEncoding.DecodeString(s); err == nil && len(b) == 32 {
		return b, nil
	}
	if b, err := base64.RawStdEncoding.DecodeString(s); err == nil && len(b) == 32 {
		return b, nil
	}
	return nil, fmt.Errorf("secrets: key must be 32 bytes encoded as hex or base64")
}
