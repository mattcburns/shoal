// SPDX-License-Identifier: AGPL-3.0-or-later

package secrets

import (
	"context"
	"sync"
	"time"
)

type cacheEntry struct {
	cred    Credential
	expires time.Time
}

type Cached struct {
	inner   Backend
	ttl     time.Duration
	mu      sync.Mutex
	entries map[string]cacheEntry
	now     func() time.Time
}

func NewCached(inner Backend, ttl time.Duration) *Cached {
	return &Cached{
		inner:   inner,
		ttl:     ttl,
		entries: make(map[string]cacheEntry),
		now:     time.Now,
	}
}

func (c *Cached) Get(ctx context.Context, ref string) (Credential, error) {
	if c.ttl <= 0 {
		return c.inner.Get(ctx, ref)
	}
	c.mu.Lock()
	if ent, ok := c.entries[ref]; ok && c.now().Before(ent.expires) {
		c.mu.Unlock()
		return ent.cred, nil
	}
	c.mu.Unlock()

	cred, err := c.inner.Get(ctx, ref)
	if err != nil {
		c.Invalidate(ref)
		return Credential{}, err
	}
	c.mu.Lock()
	c.entries[ref] = cacheEntry{
		cred:    cred,
		expires: c.now().Add(c.ttl),
	}
	c.mu.Unlock()
	return cred, nil
}

func (c *Cached) Put(ctx context.Context, ref string, cred Credential) error {
	c.Invalidate(ref)
	return c.inner.Put(ctx, ref, cred)
}

func (c *Cached) Delete(ctx context.Context, ref string) error {
	c.Invalidate(ref)
	return c.inner.Delete(ctx, ref)
}

func (c *Cached) Invalidate(ref string) {
	c.mu.Lock()
	delete(c.entries, ref)
	c.mu.Unlock()
}

func (c *Cached) InvalidateAll() {
	c.mu.Lock()
	clear(c.entries)
	c.mu.Unlock()
}
