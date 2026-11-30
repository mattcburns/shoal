// SPDX-License-Identifier: AGPL-3.0-or-later

package secrets

import (
	"context"
	"errors"
	"sync"
	"time"
)

const defaultCacheTTL = 60 * time.Second

type cacheItem struct {
	cred Credential
	exp  time.Time
}

// cacheBackend keeps successful Gets in RAM. Put and Delete drop the ref.
// A 401 (ErrUnauthorized) also drops it.
type cacheBackend struct {
	next Backend
	ttl  time.Duration
	now  func() time.Time
	mu   sync.Mutex
	item map[string]cacheItem
}

func newCache(next Backend, ttl time.Duration) Backend {
	if ttl <= 0 {
		ttl = defaultCacheTTL
	}
	return &cacheBackend{
		next: next,
		ttl:  ttl,
		now:  time.Now,
		item: map[string]cacheItem{},
	}
}

func (c *cacheBackend) drop(ref string) {
	c.mu.Lock()
	delete(c.item, ref)
	c.mu.Unlock()
}

func (c *cacheBackend) Get(ctx context.Context, ref string) (Credential, error) {
	if err := ValidateRef(ref); err != nil {
		return Credential{}, err
	}
	now := c.now()
	c.mu.Lock()
	if it, ok := c.item[ref]; ok && now.Before(it.exp) {
		cred := it.cred
		c.mu.Unlock()
		return cred, nil
	}
	c.mu.Unlock()
	cred, err := c.next.Get(ctx, ref)
	if err != nil {
		if errors.Is(err, ErrUnauthorized) {
			c.drop(ref)
		}
		return Credential{}, err
	}
	c.mu.Lock()
	c.item[ref] = cacheItem{cred: cred, exp: c.now().Add(c.ttl)}
	c.mu.Unlock()
	return cred, nil
}

func (c *cacheBackend) Put(ctx context.Context, ref string, cred Credential) error {
	c.drop(ref)
	err := c.next.Put(ctx, ref, cred)
	if errors.Is(err, ErrUnauthorized) {
		c.drop(ref)
	}
	return err
}

func (c *cacheBackend) Delete(ctx context.Context, ref string) error {
	c.drop(ref)
	err := c.next.Delete(ctx, ref)
	if errors.Is(err, ErrUnauthorized) {
		c.drop(ref)
	}
	return err
}
