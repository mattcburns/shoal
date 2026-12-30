// SPDX-License-Identifier: AGPL-3.0-or-later

package auth

import (
	"context"
	"errors"
	"time"
)

var (
	ErrNotFound        = errors.New("auth: not found")
	ErrValidation      = errors.New("auth: validation error")
	ErrBuiltinReadOnly = errors.New("auth: built-in role is read-only")
	ErrUnauthorized    = errors.New("auth: unauthorized")
	ErrForbidden       = errors.New("auth: forbidden")
)

const (
	PermDeviceRead           = "device:read"
	PermDeviceWrite          = "device:write"
	PermDeviceDelete         = "device:delete"
	PermDevicePower          = "device:power"
	PermDeviceAuthRead       = "device:credentials:read"
	PermDeviceAuthWrite      = "device:credentials:write"
	PermJobRead              = "job:read"
	PermJobStart             = "job:start"
	PermJobManage            = "job:manage"
	PermEventRead            = "event:read"
	PermDiscoverWrite        = "discover:write"
	PermObserveRead          = "observe:read"
	PermObservePoll          = "observe:poll"
	PermScriptRead           = "script:read"
	PermScriptWrite          = "script:write"
	PermScriptRun            = "script:run"
	PermGuidanceRead         = "guidance:read"
	PermGuidanceWrite        = "guidance:write"
	PermGuidanceFeedback     = "guidance:feedback"
	PermVendorRead           = "vendor:read"
	PermVendorWrite          = "vendor:write"
	PermBundleRead           = "bundle:read"
	PermBundleWrite          = "bundle:write"
	PermAuditRead            = "audit:read"
	PermAuthRead             = "auth:read"
	PermAuthManage           = "auth:manage"
	PermAdminDrain           = "admin:drain"
	PermMetricsRead          = "metrics:read"
	PermDebugRead            = "debug:read"
	PermSecuritySanitize     = "security:sanitize"
	PermSecuritySanitizeRead = "security:sanitize:read"
	PermSecurityAttest       = "security:attest"
	PermSecurityAttestRead   = "security:attest:read"
	PermSecurityTrustWrite   = "security:trust:write"
)

const (
	CapDisruptive      = "allow_disruptive"
	CapDestructive     = "allow_destructive"
	CapBMCAuthMutation = "allow_credential_mutation"
	CapSanitize        = "allow_sanitize"
	CapTrustWrite      = "allow_trust_write"
)

const (
	RoleViewer          = "viewer"
	RoleOperator        = "operator"
	RoleProvisioner     = "provisioner"
	RoleSecurityOfficer = "security-officer"
	RoleAuditor         = "auditor"
	RoleAdmin           = "admin"
)

func AllPermissions() []string {
	return []string{
		PermDeviceRead,
		PermDeviceWrite,
		PermDeviceDelete,
		PermDevicePower,
		PermDeviceAuthRead,
		PermDeviceAuthWrite,
		PermJobRead,
		PermJobStart,
		PermJobManage,
		PermEventRead,
		PermDiscoverWrite,
		PermObserveRead,
		PermObservePoll,
		PermScriptRead,
		PermScriptWrite,
		PermScriptRun,
		PermGuidanceRead,
		PermGuidanceWrite,
		PermGuidanceFeedback,
		PermVendorRead,
		PermVendorWrite,
		PermBundleRead,
		PermBundleWrite,
		PermAuditRead,
		PermAuthRead,
		PermAuthManage,
		PermAdminDrain,
		PermMetricsRead,
		PermDebugRead,
		PermSecuritySanitize,
		PermSecuritySanitizeRead,
		PermSecurityAttest,
		PermSecurityAttestRead,
		PermSecurityTrustWrite,
	}
}

func AllCapabilities() []string {
	return []string{
		CapDisruptive,
		CapDestructive,
		CapBMCAuthMutation,
		CapSanitize,
		CapTrustWrite,
	}
}

type Scope struct {
	DeviceSelector  map[string]string `json:"device_selector"`
	MaxCapabilities []string          `json:"max_capabilities,omitempty"`
}

type Role struct {
	ID              string   `json:"id"`
	Description     string   `json:"description,omitempty"`
	Builtin         bool     `json:"builtin,omitempty"`
	Permissions     []string `json:"permissions"`
	MaxCapabilities []string `json:"max_capabilities,omitempty"`
	Uncapped        bool     `json:"uncapped,omitempty"`
}

type APIKeyRecord struct {
	KeyID         string     `json:"key_id"`
	Name          string     `json:"name"`
	SaltHex       string     `json:"salt_hex"`
	SecretHashHex string     `json:"secret_hash_hex"`
	Roles         []string   `json:"roles"`
	Scopes        []Scope    `json:"scopes"`
	ExpiresAt     *time.Time `json:"expires_at,omitempty"`
	Disabled      bool       `json:"disabled,omitempty"`
	CreatedAt     time.Time  `json:"created_at"`
	CreatedBy     string     `json:"created_by,omitempty"`
	LastUsedAt    *time.Time `json:"last_used_at,omitempty"`
}

type APIKeyView struct {
	KeyID      string     `json:"key_id"`
	Name       string     `json:"name"`
	Roles      []string   `json:"roles"`
	Scopes     []Scope    `json:"scopes"`
	ExpiresAt  *time.Time `json:"expires_at,omitempty"`
	Disabled   bool       `json:"disabled,omitempty"`
	CreatedAt  time.Time  `json:"created_at"`
	CreatedBy  string     `json:"created_by,omitempty"`
	LastUsedAt *time.Time `json:"last_used_at,omitempty"`
}

type CreateKeyInput struct {
	Name      string     `json:"name"`
	Roles     []string   `json:"roles"`
	Scopes    []Scope    `json:"scopes"`
	ExpiresAt *time.Time `json:"expires_at,omitempty"`
	CreatedBy string     `json:"created_by,omitempty"`
}

type CreateKeyResult struct {
	Key   APIKeyView `json:"key"`
	Token string     `json:"token"`
}

type UpdateKeyInput struct {
	Name        *string    `json:"name,omitempty"`
	Roles       []string   `json:"roles,omitempty"`
	Scopes      []Scope    `json:"scopes,omitempty"`
	ExpiresAt   *time.Time `json:"expires_at,omitempty"`
	ClearExpiry bool       `json:"clear_expiry,omitempty"`
	Disabled    *bool      `json:"disabled,omitempty"`
}

type OIDCMapping struct {
	ID          string   `json:"id"`
	Description string   `json:"description,omitempty"`
	Claim       string   `json:"claim"`
	MatchValue  string   `json:"match_value"`
	Roles       []string `json:"roles"`
	Scopes      []Scope  `json:"scopes"`
}

type Principal struct {
	ID           string   `json:"principal_id"`
	Type         string   `json:"principal_type"`
	Name         string   `json:"name,omitempty"`
	Roles        []string `json:"roles"`
	Scopes       []Scope  `json:"scopes"`
	Permissions  []string `json:"permissions"`
	Capabilities []string `json:"capabilities,omitempty"`
	Uncapped     bool     `json:"uncapped,omitempty"`
	AuthMode     string   `json:"auth_mode,omitempty"`
}

type principalCtxKey struct{}

func WithPrincipal(ctx context.Context, p Principal) context.Context {
	return context.WithValue(ctx, principalCtxKey{}, p)
}

func PrincipalFromContext(ctx context.Context) (p Principal, ok bool) {
	if ctx == nil {
		return Principal{}, false
	}
	v, ok := ctx.Value(principalCtxKey{}).(Principal)
	return v, ok
}
