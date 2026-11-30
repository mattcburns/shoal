// SPDX-License-Identifier: AGPL-3.0-or-later

// Package secrets stores BMC (and similar) credentials behind opaque refs.
// Passwords never appear on NormalizedAsset or in logs.
package secrets

import (
	"context"
	"errors"
	"fmt"
)

// ErrNotFound is returned when a credential_ref cannot be resolved.
var ErrNotFound = errors.New("secrets: credential not found")

// ErrNotImplemented is returned when a backend refuses a write (exec exit 78).
// HTTP handlers map it to 501.
var ErrNotImplemented = errors.New("secrets: backend does not support this operation")

// ErrUnauthorized is returned when Vault answers 401.
// The RAM cache drops the ref when Get, Put, or Delete returns this error.
var ErrUnauthorized = errors.New("secrets: unauthorized")

// Credential is a username/password pair held only in the secret backend.
type Credential struct {
	Username string `json:"username"`
	Password string `json:"password"`
}

// Backend stores and resolves credentials by opaque reference.
type Backend interface {
	Put(ctx context.Context, ref string, cred Credential) error
	Get(ctx context.Context, ref string) (Credential, error)
	Delete(ctx context.Context, ref string) error
}

// ValidateRef rejects empty or path-traversal-like refs.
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
