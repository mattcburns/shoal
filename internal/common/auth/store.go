// SPDX-License-Identifier: AGPL-3.0-or-later

package auth

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/argon2"
)

const (
	keysFileName         = "keys.json"
	rolesFileName        = "roles.json"
	oidcMappingsFileName = "oidc_mappings.json"
	apiKeyPrefix         = "shoal_ak_"
	verifiedCacheTTL     = 60 * time.Second
	verifiedCacheCap     = 256
)

type verifiedCacheEntry struct {
	keyID     string
	principal Principal
	expires   time.Time
	prev      *verifiedCacheEntry
	next      *verifiedCacheEntry
}

type verifiedCache struct {
	items  map[string]*verifiedCacheEntry
	head   *verifiedCacheEntry
	tail   *verifiedCacheEntry
	macKey []byte
}

func newVerifiedCache() (*verifiedCache, error) {
	macKey := make([]byte, 32)
	if _, err := rand.Read(macKey); err != nil {
		return nil, fmt.Errorf("auth store: verified cache key: %w", err)
	}
	return &verifiedCache{items: make(map[string]*verifiedCacheEntry), macKey: macKey}, nil
}

func (c *verifiedCache) cacheKey(keyID, secret string) string {
	mac := hmac.New(sha256.New, c.macKey)
	_, _ = mac.Write([]byte(secret))
	return keyID + ":" + hex.EncodeToString(mac.Sum(nil))
}

func clonePrincipal(p Principal) Principal {
	p.Roles = slices.Clone(p.Roles)
	p.Scopes = cloneScopes(p.Scopes)
	p.Permissions = slices.Clone(p.Permissions)
	p.Capabilities = slices.Clone(p.Capabilities)
	return p
}

func (c *verifiedCache) get(key string, now time.Time) (Principal, bool) {
	if c == nil {
		return Principal{}, false
	}
	ent, ok := c.items[key]
	if !ok {
		return Principal{}, false
	}
	if !now.Before(ent.expires) {
		c.remove(ent)
		return Principal{}, false
	}
	c.moveFront(ent)
	return clonePrincipal(ent.principal), true
}

func (c *verifiedCache) put(key, keyID string, p Principal, now time.Time) {
	if c == nil {
		return
	}
	if ent, ok := c.items[key]; ok {
		ent.principal = clonePrincipal(p)
		ent.expires = now.Add(verifiedCacheTTL)
		ent.keyID = keyID
		c.moveFront(ent)
		return
	}
	ent := &verifiedCacheEntry{
		keyID:     keyID,
		principal: clonePrincipal(p),
		expires:   now.Add(verifiedCacheTTL),
	}
	c.items[key] = ent
	c.pushFront(ent)
	for len(c.items) > verifiedCacheCap && c.tail != nil {
		c.remove(c.tail)
	}
}

func (c *verifiedCache) invalidateKey(keyID string) {
	if c == nil || keyID == "" {
		return
	}
	for key, ent := range c.items {
		if ent.keyID == keyID {
			c.remove(ent)
			delete(c.items, key)
		}
	}
}

func (c *verifiedCache) pushFront(ent *verifiedCacheEntry) {
	ent.prev = nil
	ent.next = c.head
	if c.head != nil {
		c.head.prev = ent
	}
	c.head = ent
	if c.tail == nil {
		c.tail = ent
	}
}

func (c *verifiedCache) moveFront(ent *verifiedCacheEntry) {
	if c.head == ent {
		return
	}
	c.unlink(ent)
	c.pushFront(ent)
}

func (c *verifiedCache) unlink(ent *verifiedCacheEntry) {
	if ent.prev != nil {
		ent.prev.next = ent.next
	} else if c.head == ent {
		c.head = ent.next
	}
	if ent.next != nil {
		ent.next.prev = ent.prev
	} else if c.tail == ent {
		c.tail = ent.prev
	}
	ent.prev = nil
	ent.next = nil
}

func (c *verifiedCache) remove(ent *verifiedCacheEntry) {
	c.unlink(ent)
	for key, cur := range c.items {
		if cur == ent {
			delete(c.items, key)
			break
		}
	}
}

type Store struct {
	dir string

	mu           sync.RWMutex
	builtins     map[string]Role
	keys         map[string]APIKeyRecord
	roles        map[string]Role
	oidcMappings map[string]OIDCMapping
	verified     *verifiedCache
}

func NewStore(dir string) (*Store, error) {
	dir = strings.TrimSpace(dir)
	if dir != "" {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return nil, fmt.Errorf("auth store: mkdir %s: %w", dir, err)
		}
	}
	verified, err := newVerifiedCache()
	if err != nil {
		return nil, err
	}
	s := &Store{
		dir:          dir,
		builtins:     builtinRoles(),
		keys:         make(map[string]APIKeyRecord),
		roles:        make(map[string]Role),
		oidcMappings: make(map[string]OIDCMapping),
		verified:     verified,
	}
	if dir != "" {
		if err := s.loadAll(); err != nil {
			return nil, err
		}
	}
	return s, nil
}

func (s *Store) loadAll() error {
	root, err := os.OpenRoot(s.dir)
	if err != nil {
		return fmt.Errorf("auth store: open root: %w", err)
	}
	defer func() { _ = root.Close() }()

	if err := readJSONFile(root, keysFileName, &s.keys); err != nil {
		return err
	}
	if s.keys == nil {
		s.keys = make(map[string]APIKeyRecord)
	}
	if err := readJSONFile(root, rolesFileName, &s.roles); err != nil {
		return err
	}
	if s.roles == nil {
		s.roles = make(map[string]Role)
	}
	if err := readJSONFile(root, oidcMappingsFileName, &s.oidcMappings); err != nil {
		return err
	}
	if s.oidcMappings == nil {
		s.oidcMappings = make(map[string]OIDCMapping)
	}
	return nil
}

func readJSONFile(root *os.Root, name string, dst any) error {
	raw, err := root.ReadFile(name)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("auth store: read %s: %w", name, err)
	}
	if len(raw) == 0 {
		return nil
	}
	if err := json.Unmarshal(raw, dst); err != nil {
		return fmt.Errorf("auth store: decode %s: %w", name, err)
	}
	return nil
}

func (s *Store) persistFileLocked(name string, data any) error {
	if s.dir == "" {
		return nil
	}
	raw, err := json.MarshalIndent(data, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	root, err := os.OpenRoot(s.dir)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	tmp := ".tmp-" + name
	_ = root.Remove(tmp)
	f, err := root.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(raw); err != nil {
		_ = f.Close()
		_ = root.Remove(tmp)
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		_ = root.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		_ = root.Remove(tmp)
		return err
	}
	if err := root.Rename(tmp, name); err != nil {
		_ = root.Remove(tmp)
		return err
	}
	return nil
}

func (s *Store) HasKeys() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, k := range s.keys {
		if !k.Disabled {
			return true
		}
	}
	return false
}

func (s *Store) ListKeys() []APIKeyView {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]APIKeyView, 0, len(s.keys))
	for _, rec := range s.keys {
		out = append(out, toKeyView(rec))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].KeyID < out[j].KeyID })
	return out
}

func (s *Store) GetKey(id string) (APIKeyView, error) {
	id = strings.TrimSpace(id)
	s.mu.RLock()
	defer s.mu.RUnlock()
	rec, ok := s.keys[id]
	if !ok {
		return APIKeyView{}, fmt.Errorf("%w: api key %q", ErrNotFound, id)
	}
	return toKeyView(rec), nil
}

func (s *Store) CreateKey(in CreateKeyInput) (CreateKeyResult, error) {
	name := strings.TrimSpace(in.Name)
	if name == "" {
		return CreateKeyResult{}, fmt.Errorf("%w: api key name is required", ErrValidation)
	}
	if len(in.Roles) == 0 {
		return CreateKeyResult{}, fmt.Errorf("%w: at least one role is required", ErrValidation)
	}
	if err := validateScopes(in.Scopes); err != nil {
		return CreateKeyResult{}, err
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	for _, r := range in.Roles {
		if !s.roleExistsLocked(r) {
			return CreateKeyResult{}, fmt.Errorf("%w: unknown role %q", ErrValidation, r)
		}
	}

	keyID, err := randomKeyID()
	if err != nil {
		return CreateKeyResult{}, err
	}
	secretBytes := make([]byte, 32)
	if _, err := rand.Read(secretBytes); err != nil {
		return CreateKeyResult{}, err
	}
	secretStr := base64.RawURLEncoding.EncodeToString(secretBytes)
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return CreateKeyResult{}, err
	}
	digest := hashKeySecret(salt, secretStr)
	rec := APIKeyRecord{
		KeyID:         keyID,
		Name:          name,
		SaltHex:       hex.EncodeToString(salt),
		SecretHashHex: hex.EncodeToString(digest),
		Roles:         slices.Clone(in.Roles),
		Scopes:        cloneScopes(in.Scopes),
		ExpiresAt:     in.ExpiresAt,
		CreatedAt:     time.Now().UTC(),
		CreatedBy:     strings.TrimSpace(in.CreatedBy),
	}
	s.keys[keyID] = rec
	if err := s.persistFileLocked(keysFileName, s.keys); err != nil {
		delete(s.keys, keyID)
		return CreateKeyResult{}, err
	}
	return CreateKeyResult{
		Key:   toKeyView(rec),
		Token: apiKeyPrefix + keyID + "_" + secretStr,
	}, nil
}

func (s *Store) UpdateKey(id string, in UpdateKeyInput) (APIKeyView, error) {
	id = strings.TrimSpace(id)
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, ok := s.keys[id]
	if !ok {
		return APIKeyView{}, fmt.Errorf("%w: api key %q", ErrNotFound, id)
	}
	prev := rec
	if in.Name != nil {
		n := strings.TrimSpace(*in.Name)
		if n == "" {
			return APIKeyView{}, fmt.Errorf("%w: api key name cannot be empty", ErrValidation)
		}
		rec.Name = n
	}
	if in.Roles != nil {
		if len(in.Roles) == 0 {
			return APIKeyView{}, fmt.Errorf("%w: at least one role is required", ErrValidation)
		}
		for _, r := range in.Roles {
			if !s.roleExistsLocked(r) {
				return APIKeyView{}, fmt.Errorf("%w: unknown role %q", ErrValidation, r)
			}
		}
		rec.Roles = slices.Clone(in.Roles)
	}
	if in.Scopes != nil {
		if err := validateScopes(in.Scopes); err != nil {
			return APIKeyView{}, err
		}
		rec.Scopes = cloneScopes(in.Scopes)
	}
	if in.ClearExpiry {
		rec.ExpiresAt = nil
	} else if in.ExpiresAt != nil {
		t := in.ExpiresAt.UTC()
		rec.ExpiresAt = &t
	}
	if in.Disabled != nil {
		rec.Disabled = *in.Disabled
	}
	s.keys[id] = rec
	if err := s.persistFileLocked(keysFileName, s.keys); err != nil {
		s.keys[id] = prev
		return APIKeyView{}, err
	}
	s.verified.invalidateKey(id)
	return toKeyView(rec), nil
}

func (s *Store) RevokeKey(id string) (APIKeyView, error) {
	disabled := true
	return s.UpdateKey(id, UpdateKeyInput{Disabled: &disabled})
}

func (s *Store) DeleteKey(id string) error {
	id = strings.TrimSpace(id)
	s.mu.Lock()
	defer s.mu.Unlock()
	prev, ok := s.keys[id]
	if !ok {
		return fmt.Errorf("%w: api key %q", ErrNotFound, id)
	}
	delete(s.keys, id)
	if err := s.persistFileLocked(keysFileName, s.keys); err != nil {
		s.keys[id] = prev
		return err
	}
	s.verified.invalidateKey(id)
	return nil
}

func (s *Store) AuthenticateKey(token string, now time.Time) (Principal, error) {
	keyID, secret, ok := parseAPIKey(token)
	if !ok {
		return Principal{}, ErrUnauthorized
	}
	cacheKey := s.verified.cacheKey(keyID, secret)

	s.mu.Lock()
	if p, hit := s.verified.get(cacheKey, now); hit {
		rec, exists := s.keys[keyID]
		if !exists || rec.Disabled || (rec.ExpiresAt != nil && now.After(*rec.ExpiresAt)) {
			s.verified.invalidateKey(keyID)
			s.mu.Unlock()
			return Principal{}, ErrUnauthorized
		}
		t := now.UTC()
		rec.LastUsedAt = &t
		s.keys[keyID] = rec
		s.mu.Unlock()
		return p, nil
	}
	rec, exists := s.keys[keyID]
	if !exists || rec.Disabled || (rec.ExpiresAt != nil && now.After(*rec.ExpiresAt)) {
		s.mu.Unlock()
		return Principal{}, ErrUnauthorized
	}
	salt, err := hex.DecodeString(rec.SaltHex)
	if err != nil {
		s.mu.Unlock()
		return Principal{}, ErrUnauthorized
	}
	wantHash, err := hex.DecodeString(rec.SecretHashHex)
	if err != nil {
		s.mu.Unlock()
		return Principal{}, ErrUnauthorized
	}
	s.mu.Unlock()

	gotHash := hashKeySecret(salt, secret)
	if subtle.ConstantTimeCompare(gotHash, wantHash) != 1 {
		return Principal{}, ErrUnauthorized
	}

	s.mu.Lock()
	rec, exists = s.keys[keyID]
	if !exists || rec.Disabled || (rec.ExpiresAt != nil && now.After(*rec.ExpiresAt)) {
		s.mu.Unlock()
		return Principal{}, ErrUnauthorized
	}
	t := now.UTC()
	rec.LastUsedAt = &t
	s.keys[keyID] = rec
	roles := s.resolveRolesLocked(rec.Roles)
	p := buildPrincipal("key:"+rec.KeyID, "api_key", rec.Name, "api_key", roles, rec.Scopes)
	s.verified.put(cacheKey, keyID, p, now)
	s.mu.Unlock()
	return p, nil
}

func (s *Store) ListRoles() []Role {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var out []Role
	for _, r := range s.builtins {
		out = append(out, cloneRole(r))
	}
	for _, r := range s.roles {
		out = append(out, cloneRole(r))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

func (s *Store) GetRole(id string) (Role, error) {
	id = strings.TrimSpace(id)
	s.mu.RLock()
	defer s.mu.RUnlock()
	if r, ok := s.builtins[id]; ok {
		return cloneRole(r), nil
	}
	if r, ok := s.roles[id]; ok {
		return cloneRole(r), nil
	}
	return Role{}, fmt.Errorf("%w: role %q", ErrNotFound, id)
}

func (s *Store) PutRole(r Role) (Role, error) {
	r.ID = strings.ToLower(strings.TrimSpace(r.ID))
	r.Builtin = false
	if err := validateRole(r); err != nil {
		return Role{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, isBuiltin := s.builtins[r.ID]; isBuiltin {
		return Role{}, fmt.Errorf("%w: %q", ErrBuiltinReadOnly, r.ID)
	}
	prev, existed := s.roles[r.ID]
	s.roles[r.ID] = cloneRole(r)
	if err := s.persistFileLocked(rolesFileName, s.roles); err != nil {
		if existed {
			s.roles[r.ID] = prev
		} else {
			delete(s.roles, r.ID)
		}
		return Role{}, err
	}
	return cloneRole(r), nil
}

func (s *Store) DeleteRole(id string) error {
	id = strings.ToLower(strings.TrimSpace(id))
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, isBuiltin := s.builtins[id]; isBuiltin {
		return fmt.Errorf("%w: %q", ErrBuiltinReadOnly, id)
	}
	prev, ok := s.roles[id]
	if !ok {
		return fmt.Errorf("%w: role %q", ErrNotFound, id)
	}
	delete(s.roles, id)
	if err := s.persistFileLocked(rolesFileName, s.roles); err != nil {
		s.roles[id] = prev
		return err
	}
	return nil
}

func (s *Store) ListOIDCMappings() []OIDCMapping {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]OIDCMapping, 0, len(s.oidcMappings))
	for _, m := range s.oidcMappings {
		out = append(out, cloneOIDCMapping(m))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

func (s *Store) GetOIDCMapping(id string) (OIDCMapping, error) {
	id = strings.TrimSpace(id)
	s.mu.RLock()
	defer s.mu.RUnlock()
	m, ok := s.oidcMappings[id]
	if !ok {
		return OIDCMapping{}, fmt.Errorf("%w: oidc mapping %q", ErrNotFound, id)
	}
	return cloneOIDCMapping(m), nil
}

func (s *Store) PutOIDCMapping(m OIDCMapping) (OIDCMapping, error) {
	m.ID = strings.ToLower(strings.TrimSpace(m.ID))
	m.Claim = strings.TrimSpace(m.Claim)
	m.MatchValue = strings.TrimSpace(m.MatchValue)
	if !slugRe.MatchString(m.ID) {
		return OIDCMapping{}, fmt.Errorf("%w: oidc mapping id %q must match %s", ErrValidation, m.ID, slugRe.String())
	}
	if m.Claim == "" || m.MatchValue == "" {
		return OIDCMapping{}, fmt.Errorf("%w: claim and match_value are required", ErrValidation)
	}
	if len(m.Roles) == 0 {
		return OIDCMapping{}, fmt.Errorf("%w: at least one role is required", ErrValidation)
	}
	if err := validateScopes(m.Scopes); err != nil {
		return OIDCMapping{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, r := range m.Roles {
		if !s.roleExistsLocked(r) {
			return OIDCMapping{}, fmt.Errorf("%w: unknown role %q", ErrValidation, r)
		}
	}
	prev, existed := s.oidcMappings[m.ID]
	s.oidcMappings[m.ID] = cloneOIDCMapping(m)
	if err := s.persistFileLocked(oidcMappingsFileName, s.oidcMappings); err != nil {
		if existed {
			s.oidcMappings[m.ID] = prev
		} else {
			delete(s.oidcMappings, m.ID)
		}
		return OIDCMapping{}, err
	}
	return cloneOIDCMapping(m), nil
}

func (s *Store) DeleteOIDCMapping(id string) error {
	id = strings.ToLower(strings.TrimSpace(id))
	s.mu.Lock()
	defer s.mu.Unlock()
	prev, ok := s.oidcMappings[id]
	if !ok {
		return fmt.Errorf("%w: oidc mapping %q", ErrNotFound, id)
	}
	delete(s.oidcMappings, id)
	if err := s.persistFileLocked(oidcMappingsFileName, s.oidcMappings); err != nil {
		s.oidcMappings[id] = prev
		return err
	}
	return nil
}

func (s *Store) ResolvePrincipal(id, typ, name, mode string, roleNames []string, scopes []Scope) Principal {
	s.mu.RLock()
	roles := s.resolveRolesLocked(roleNames)
	s.mu.RUnlock()
	return buildPrincipal(id, typ, name, mode, roles, scopes)
}

func (s *Store) roleExistsLocked(name string) bool {
	if _, ok := s.builtins[name]; ok {
		return true
	}
	_, ok := s.roles[name]
	return ok
}

func (s *Store) resolveRolesLocked(names []string) []Role {
	seen := make(map[string]bool)
	var out []Role
	for _, name := range names {
		if seen[name] {
			continue
		}
		if r, ok := s.builtins[name]; ok {
			seen[name] = true
			out = append(out, r)
		} else if r, ok := s.roles[name]; ok {
			seen[name] = true
			out = append(out, r)
		}
	}
	return out
}

func toKeyView(rec APIKeyRecord) APIKeyView {
	return APIKeyView{
		KeyID:      rec.KeyID,
		Name:       rec.Name,
		Roles:      slices.Clone(rec.Roles),
		Scopes:     cloneScopes(rec.Scopes),
		ExpiresAt:  rec.ExpiresAt,
		Disabled:   rec.Disabled,
		CreatedAt:  rec.CreatedAt,
		CreatedBy:  rec.CreatedBy,
		LastUsedAt: rec.LastUsedAt,
	}
}

func cloneOIDCMapping(m OIDCMapping) OIDCMapping {
	m.Roles = slices.Clone(m.Roles)
	m.Scopes = cloneScopes(m.Scopes)
	return m
}

func randomKeyID() (string, error) {
	b := make([]byte, 4)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return "ak_" + hex.EncodeToString(b), nil
}

func parseAPIKey(token string) (keyID, secret string, ok bool) {
	if !strings.HasPrefix(token, apiKeyPrefix) {
		return "", "", false
	}
	rest := strings.TrimPrefix(token, apiKeyPrefix)
	if !strings.HasPrefix(rest, "ak_") {
		return "", "", false
	}
	sep := strings.IndexByte(rest[3:], '_')
	if sep <= 0 {
		return "", "", false
	}
	keyID = rest[:3+sep]
	secret = rest[3+sep+1:]
	if secret == "" {
		return "", "", false
	}
	return keyID, secret, true
}

func hashKeySecret(salt []byte, secret string) []byte {
	return argon2.IDKey([]byte(secret), salt, 1, 19*1024, 1, 32)
}
