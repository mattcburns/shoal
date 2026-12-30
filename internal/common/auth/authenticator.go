// SPDX-License-Identifier: AGPL-3.0-or-later

package auth

import (
	"context"
	"crypto/subtle"
	"strings"
	"time"
)

type Config struct {
	StaticAPIToken string
	AuthRequired   bool
	Store          *Store
	OIDC           *OIDCVerifier
}

type Authenticator struct {
	staticToken string
	required    bool
	store       *Store
	oidc        *OIDCVerifier
	nowFunc     func() time.Time
}

func NewAuthenticator(cfg Config) *Authenticator {
	return &Authenticator{
		staticToken: strings.TrimSpace(cfg.StaticAPIToken),
		required:    cfg.AuthRequired,
		store:       cfg.Store,
		oidc:        cfg.OIDC,
		nowFunc:     time.Now,
	}
}

func (a *Authenticator) AuthActive() bool {
	if a == nil {
		return false
	}
	if a.required || a.staticToken != "" || a.oidc != nil {
		return true
	}
	return a.store != nil && a.store.HasKeys()
}

func (a *Authenticator) Authenticate(ctx context.Context, bearer string) (Principal, error) {
	bearer = strings.TrimSpace(bearer)
	if bearer == "" {
		if !a.AuthActive() {
			return a.anonymousAdmin(), nil
		}
		return Principal{}, ErrUnauthorized
	}
	if a.staticToken != "" && subtle.ConstantTimeCompare([]byte(bearer), []byte(a.staticToken)) == 1 {
		return a.staticAdmin(), nil
	}
	if strings.HasPrefix(bearer, apiKeyPrefix) && a.store != nil {
		return a.store.authenticateKey(ctx, bearer, a.nowFunc())
	}
	if a.oidc != nil && strings.Count(bearer, ".") == 2 {
		claims, err := a.oidc.VerifyToken(ctx, bearer, a.nowFunc())
		if err != nil {
			return Principal{}, err
		}
		return a.oidc.MapClaimsToPrincipal(claims, a.store)
	}
	return Principal{}, ErrUnauthorized
}

func (a *Authenticator) anonymousAdmin() Principal {
	builtins := builtinRoles()
	return buildPrincipal("anonymous:local", "anonymous", "local-dev", "anonymous", []Role{builtins[RoleAdmin]}, []Scope{WildcardScope()})
}

func (a *Authenticator) staticAdmin() Principal {
	builtins := builtinRoles()
	return buildPrincipal("static:api-token", "static_token", "bootstrap-admin", "static_token", []Role{builtins[RoleAdmin]}, []Scope{WildcardScope()})
}
