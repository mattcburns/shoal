// SPDX-License-Identifier: AGPL-3.0-or-later

package secrets

import (
	"context"
	"errors"
	"fmt"
)

var (
	ErrNotFound = errors.New("secrets: credential not found")
	ErrReadOnly = errors.New("secrets: backend is read-only")
)

type Credential struct {
	Username string
	Password string
}

type Backend interface {
	Put(ctx context.Context, ref string, cred Credential) error
	Get(ctx context.Context, ref string) (Credential, error)
	Delete(ctx context.Context, ref string) error
}

type Invalidator interface {
	Invalidate(ref string)
}

func ValidateRef(ref string) error {
	if ref == "" {
		return fmt.Errorf("secrets: empty credential_ref")
	}
	for _, c := range ref {
		if c == '/' || c == '\\' || c == 0 {
			return fmt.Errorf("secrets: invalid credential_ref")
		}
	}
	if ref == "." || ref == ".." {
		return fmt.Errorf("secrets: invalid credential_ref")
	}
	return nil
}
