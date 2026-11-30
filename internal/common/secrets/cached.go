// SPDX-License-Identifier: AGPL-3.0-or-later

package secrets

import (
	"context"
	"sync"
	"time"
)

// Invalidator drops one cached credential so the next Get reads the
// inner backend. Invalidate does not change the inner backend.
// Backends that do not cache secrets omit this interface.
type Invalidator interface {
	Invalidate(ref string)
}

// Cached wraps a Backend and remembers successful Get results until the
// TTL elapses. Put and Delete drop that ref after the inner call
// succeeds. Errors, including ErrNotFound, are not cached.
type Cached struct {
	inner Backend
	ttl   time.Duration

	mu    sync.Mutex
	now   func() time.Time
	items map[string]cacheEntry
	// gen bumps on every drop. An in-flight Get stores its result only
	// when the generation it observed is still current, so a value
	// invalidated while it was loading is not written back.
	gen map[string]uint64
}

type cacheEntry struct {
	cred    Credential
	expires time.Time
}

// NewCached caches successful Get calls to inner for ttl.
// A non-positive ttl disables caching. inner must be non-nil.
// The clock defaults to time.Now. Tests replace it with SetClock.
func NewCached(inner Backend, ttl time.Duration) *Cached {
	return &Cached{
		inner: inner,
		ttl:   ttl,
		now:   time.Now,
		items: make(map[string]cacheEntry),
		gen:   make(map[string]uint64),
	}
}

// SetClock sets the time source used for TTL expiry.
// A nil clock restores time.Now.
// now must not call methods on this Cached.
func (c *Cached) SetClock(now func() time.Time) {
	if now == nil {
		now = time.Now
	}
	c.mu.Lock()
	c.now = now
	c.mu.Unlock()
}

// Put stores cred on the inner backend and drops ref from the cache.
func (c *Cached) Put(ctx context.Context, ref string, cred Credential) error {
	if err := ValidateRef(ref); err != nil {
		return err
	}
	if err := c.inner.Put(ctx, ref, cred); err != nil {
		return err
	}
	c.drop(ref)
	return nil
}

// Get returns a cached credential when one is still inside the TTL.
// Otherwise it reads the inner backend and caches a successful result.
func (c *Cached) Get(ctx context.Context, ref string) (Credential, error) {
	if err := ValidateRef(ref); err != nil {
		return Credential{}, err
	}
	c.mu.Lock()
	if e, ok := c.items[ref]; ok && c.clockLocked()().Before(e.expires) {
		cred := e.cred
		c.mu.Unlock()
		return cred, nil
	}
	gen := c.gen[ref]
	delete(c.items, ref)
	c.mu.Unlock()

	cred, err := c.inner.Get(ctx, ref)
	if err != nil {
		return Credential{}, err
	}
	if c.ttl <= 0 {
		return cred, nil
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	if c.gen[ref] == gen {
		c.items[ref] = cacheEntry{cred: cred, expires: c.clockLocked()().Add(c.ttl)}
	}
	return cred, nil
}

// Delete removes ref from the inner backend and from the cache.
func (c *Cached) Delete(ctx context.Context, ref string) error {
	if err := ValidateRef(ref); err != nil {
		return err
	}
	if err := c.inner.Delete(ctx, ref); err != nil {
		return err
	}
	c.drop(ref)
	return nil
}

// Invalidate drops ref from the cache.
func (c *Cached) Invalidate(ref string) {
	c.drop(ref)
}

func (c *Cached) drop(ref string) {
	c.mu.Lock()
	c.gen[ref]++
	delete(c.items, ref)
	c.mu.Unlock()
}

// clockLocked returns the time source. c.mu is held by the caller.
func (c *Cached) clockLocked() func() time.Time {
	if c.now == nil {
		return time.Now
	}
	return c.now
}

var (
	_ Backend     = (*Cached)(nil)
	_ Invalidator = (*Cached)(nil)
)
