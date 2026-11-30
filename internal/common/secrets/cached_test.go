// SPDX-License-Identifier: AGPL-3.0-or-later

package secrets_test

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/mattcburns/shoal/internal/common/secrets"
)

type fakeSecrets struct {
	mu     sync.Mutex
	creds  map[string]secrets.Credential
	gets   map[string]int
	putErr error
	delErr error
	getErr error

	gateRef string
	entered chan struct{}
	release chan struct{}
	gated   bool
}

func newFake() *fakeSecrets {
	return &fakeSecrets{
		creds: make(map[string]secrets.Credential),
		gets:  make(map[string]int),
	}
}

func (f *fakeSecrets) Put(_ context.Context, ref string, cred secrets.Credential) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.putErr != nil {
		return f.putErr
	}
	f.creds[ref] = cred
	return nil
}

func (f *fakeSecrets) Get(_ context.Context, ref string) (secrets.Credential, error) {
	f.mu.Lock()
	f.gets[ref]++
	err := f.getErr
	cred, ok := f.creds[ref]
	gate := f.gated && ref == f.gateRef
	var entered, release chan struct{}
	if gate {
		f.gated = false
		entered = f.entered
		release = f.release
	}
	f.mu.Unlock()

	if gate {
		close(entered)
		<-release
	}
	if err != nil {
		return secrets.Credential{}, err
	}
	if !ok {
		return secrets.Credential{}, secrets.ErrNotFound
	}
	return cred, nil
}

func (f *fakeSecrets) Delete(_ context.Context, ref string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.delErr != nil {
		return f.delErr
	}
	delete(f.creds, ref)
	return nil
}

func (f *fakeSecrets) getN(ref string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.gets[ref]
}

func (f *fakeSecrets) set(ref string, cred secrets.Credential) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.creds[ref] = cred
}

func (f *fakeSecrets) arm(ref string) (entered, release chan struct{}) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.gateRef = ref
	f.entered = make(chan struct{})
	f.release = make(chan struct{})
	f.gated = true
	return f.entered, f.release
}

// manualClock is safe for concurrent Cached reads. Advance is called
// from the test goroutine.
type manualClock struct {
	mu  sync.Mutex
	cur time.Time
}

func newClock(t time.Time) *manualClock {
	return &manualClock{cur: t}
}

func (c *manualClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.cur
}

func (c *manualClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.cur = c.cur.Add(d)
	c.mu.Unlock()
}

func TestCachedHitAndTTLExpiry(t *testing.T) {
	ctx := context.Background()
	const ref = "bmc-1.pending"
	inner := newFake()
	v1 := secrets.Credential{Username: "root", Password: "pw-v1"}
	v2 := secrets.Credential{Username: "root", Password: "pw-v2"}
	inner.set(ref, v1)

	clk := newClock(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	ttl := time.Minute
	c := secrets.NewCached(inner, ttl)
	c.SetClock(clk.Now)

	got, err := c.Get(ctx, ref)
	if err != nil {
		t.Fatal(err)
	}
	if got != v1 {
		t.Fatalf("got %+v", got)
	}
	if _, err := c.Get(ctx, ref); err != nil {
		t.Fatal(err)
	}
	if n := inner.getN(ref); n != 1 {
		t.Fatalf("inner gets %d, want 1", n)
	}

	// Inner changed, but the cached value is still inside the TTL.
	inner.set(ref, v2)
	clk.Advance(ttl - time.Nanosecond)
	got, err = c.Get(ctx, ref)
	if err != nil {
		t.Fatal(err)
	}
	if got != v1 {
		t.Fatalf("before expiry got %+v", got)
	}
	if n := inner.getN(ref); n != 1 {
		t.Fatalf("inner gets %d before expiry, want 1", n)
	}

	clk.Advance(time.Nanosecond)
	got, err = c.Get(ctx, ref)
	if err != nil {
		t.Fatal(err)
	}
	if got != v2 {
		t.Fatalf("after expiry got %+v", got)
	}
	if n := inner.getN(ref); n != 2 {
		t.Fatalf("inner gets %d after expiry, want 2", n)
	}
	if _, err := c.Get(ctx, ref); err != nil {
		t.Fatal(err)
	}
	if n := inner.getN(ref); n != 2 {
		t.Fatalf("re-cached gets %d, want 2", n)
	}
}

func TestCachedInvalidatesOnPutAndDelete(t *testing.T) {
	ctx := context.Background()
	const ref = "bmc-1"
	const other = "bmc-2"
	inner := newFake()
	c := secrets.NewCached(inner, time.Hour)

	v1 := secrets.Credential{Username: "root", Password: "pw-v1"}
	v2 := secrets.Credential{Username: "root", Password: "pw-v2"}
	otherCred := secrets.Credential{Username: "root", Password: "pw-other"}
	if err := c.Put(ctx, ref, v1); err != nil {
		t.Fatal(err)
	}
	if err := c.Put(ctx, other, otherCred); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Get(ctx, ref); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Get(ctx, other); err != nil {
		t.Fatal(err)
	}
	if n := inner.getN(ref); n != 1 {
		t.Fatalf("gets %d, want 1", n)
	}

	if err := c.Put(ctx, ref, v2); err != nil {
		t.Fatal(err)
	}
	got, err := c.Get(ctx, ref)
	if err != nil {
		t.Fatal(err)
	}
	if got != v2 {
		t.Fatalf("after put got %+v", got)
	}
	if n := inner.getN(ref); n != 2 {
		t.Fatalf("gets %d after put, want 2", n)
	}
	if n := inner.getN(other); n != 1 {
		t.Fatalf("other gets %d, want 1", n)
	}

	if err := c.Delete(ctx, ref); err != nil {
		t.Fatal(err)
	}
	_, err = c.Get(ctx, ref)
	if !errors.Is(err, secrets.ErrNotFound) {
		t.Fatalf("after delete got %v", err)
	}
	if n := inner.getN(ref); n != 3 {
		t.Fatalf("gets %d after delete, want 3", n)
	}
	got, err = c.Get(ctx, other)
	if err != nil {
		t.Fatal(err)
	}
	if got != otherCred {
		t.Fatalf("other cred %+v", got)
	}
	if n := inner.getN(other); n != 1 {
		t.Fatalf("other gets %d after unrelated delete, want 1", n)
	}
}

func TestCachedExplicitInvalidate(t *testing.T) {
	ctx := context.Background()
	const ref = "bmc-1"
	const other = "bmc-2"
	inner := newFake()
	c := secrets.NewCached(inner, time.Hour)
	var asBackend secrets.Backend = c
	inv, ok := asBackend.(secrets.Invalidator)
	if !ok {
		t.Fatal("Cached does not implement Invalidator")
	}

	v1 := secrets.Credential{Username: "root", Password: "pw-v1"}
	v2 := secrets.Credential{Username: "root", Password: "pw-v2"}
	otherCred := secrets.Credential{Username: "root", Password: "pw-other"}
	inner.set(ref, v1)
	inner.set(other, otherCred)
	if _, err := c.Get(ctx, ref); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Get(ctx, other); err != nil {
		t.Fatal(err)
	}

	inner.set(ref, v2)
	inv.Invalidate(ref)
	// Missing refs are a no-op.
	inv.Invalidate("absent")

	direct, err := inner.Get(ctx, ref)
	if err != nil {
		t.Fatal(err)
	}
	if direct != v2 {
		t.Fatalf("invalidate changed inner: %+v", direct)
	}

	got, err := c.Get(ctx, ref)
	if err != nil {
		t.Fatal(err)
	}
	if got != v2 {
		t.Fatalf("after invalidate got %+v", got)
	}
	if n := inner.getN(ref); n != 3 {
		// one warm Get, one direct inner.Get above, one post-invalidate Get
		t.Fatalf("gets %d, want 3", n)
	}
	if _, err := c.Get(ctx, other); err != nil {
		t.Fatal(err)
	}
	if n := inner.getN(other); n != 1 {
		t.Fatalf("other gets %d, want 1", n)
	}
}

func TestCachedDoesNotStoreErrors(t *testing.T) {
	ctx := context.Background()
	const ref = "bmc-1"
	inner := newFake()
	c := secrets.NewCached(inner, time.Hour)

	_, err := c.Get(ctx, ref)
	if !errors.Is(err, secrets.ErrNotFound) {
		t.Fatalf("got %v", err)
	}
	_, err = c.Get(ctx, ref)
	if !errors.Is(err, secrets.ErrNotFound) {
		t.Fatalf("got %v", err)
	}
	if n := inner.getN(ref); n != 2 {
		t.Fatalf("not-found gets %d, want 2", n)
	}

	inner.getErr = errors.New("secrets: backend unavailable")
	_, err = c.Get(ctx, ref)
	if err == nil || errors.Is(err, secrets.ErrNotFound) {
		t.Fatalf("got %v", err)
	}
	_, err = c.Get(ctx, ref)
	if err == nil {
		t.Fatal("cached an error")
	}
	if n := inner.getN(ref); n != 4 {
		t.Fatalf("error gets %d, want 4", n)
	}
}

func TestCachedWriteErrorKeepsEntry(t *testing.T) {
	ctx := context.Background()
	const ref = "bmc-1"
	inner := newFake()
	c := secrets.NewCached(inner, time.Hour)
	v1 := secrets.Credential{Username: "root", Password: "pw-v1"}
	if err := c.Put(ctx, ref, v1); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Get(ctx, ref); err != nil {
		t.Fatal(err)
	}

	inner.putErr = errors.New("secrets: put failed")
	err := c.Put(ctx, ref, secrets.Credential{Username: "root", Password: "pw-v2"})
	if err == nil {
		t.Fatal("expected put error")
	}
	got, err := c.Get(ctx, ref)
	if err != nil {
		t.Fatal(err)
	}
	if got != v1 {
		t.Fatalf("failed put dropped cache: %+v", got)
	}
	if n := inner.getN(ref); n != 1 {
		t.Fatalf("gets %d, want 1", n)
	}

	inner.delErr = errors.New("secrets: delete failed")
	if err := c.Delete(ctx, ref); err == nil {
		t.Fatal("expected delete error")
	}
	got, err = c.Get(ctx, ref)
	if err != nil {
		t.Fatal(err)
	}
	if got != v1 {
		t.Fatalf("failed delete dropped cache: %+v", got)
	}
	if n := inner.getN(ref); n != 1 {
		t.Fatalf("gets %d after failed delete, want 1", n)
	}
}

func TestCachedInFlightGetDoesNotRepopulate(t *testing.T) {
	ctx := context.Background()
	const ref = "bmc-1"
	inner := newFake()
	v1 := secrets.Credential{Username: "root", Password: "pw-v1"}
	v2 := secrets.Credential{Username: "root", Password: "pw-v2"}
	inner.set(ref, v1)
	entered, release := inner.arm(ref)

	c := secrets.NewCached(inner, time.Hour)
	type result struct {
		cred secrets.Credential
		err  error
	}
	done := make(chan result, 1)
	go func() {
		cred, err := c.Get(ctx, ref)
		done <- result{cred, err}
	}()
	<-entered

	inner.set(ref, v2)
	c.Invalidate(ref)
	close(release)

	first := <-done
	if first.err != nil {
		t.Fatal(first.err)
	}
	if first.cred != v1 {
		t.Fatalf("in-flight get got %+v", first.cred)
	}

	got, err := c.Get(ctx, ref)
	if err != nil {
		t.Fatal(err)
	}
	if got != v2 {
		t.Fatalf("cached stale in-flight value: %+v", got)
	}
	if n := inner.getN(ref); n != 2 {
		t.Fatalf("gets %d, want 2", n)
	}
}

func TestCachedZeroTTL(t *testing.T) {
	ctx := context.Background()
	const ref = "bmc-1"
	cred := secrets.Credential{Username: "root", Password: "pw-v1"}
	for _, ttl := range []time.Duration{0, -time.Second} {
		inner := newFake()
		inner.set(ref, cred)
		c := secrets.NewCached(inner, ttl)
		for i := 0; i < 2; i++ {
			got, err := c.Get(ctx, ref)
			if err != nil {
				t.Fatal(err)
			}
			if got != cred {
				t.Fatalf("ttl %s got %+v", ttl, got)
			}
		}
		if n := inner.getN(ref); n != 2 {
			t.Fatalf("ttl %s gets %d, want 2", ttl, n)
		}
	}
}

func TestCachedRejectsBadRef(t *testing.T) {
	ctx := context.Background()
	inner := newFake()
	c := secrets.NewCached(inner, time.Hour)
	cred := secrets.Credential{Username: "root", Password: "pw-v1"}
	bad := []string{"", "a/b", `a\b`, ".", "..", "has\x00nul"}
	for _, ref := range bad {
		if err := c.Put(ctx, ref, cred); err == nil {
			t.Fatalf("put %q succeeded", ref)
		}
		if _, err := c.Get(ctx, ref); err == nil {
			t.Fatalf("get %q succeeded", ref)
		}
		if err := c.Delete(ctx, ref); err == nil {
			t.Fatalf("delete %q succeeded", ref)
		}
	}
	if n := inner.getN("a/b"); n != 0 {
		t.Fatalf("inner was called %d times", n)
	}
	inner.mu.Lock()
	defer inner.mu.Unlock()
	if len(inner.creds) != 0 {
		t.Fatalf("inner has %d creds", len(inner.creds))
	}
}

func TestCachedConcurrent(t *testing.T) {
	ctx := context.Background()
	inner := newFake()
	c := secrets.NewCached(inner, time.Minute)
	const refs = 4
	for i := 0; i < refs; i++ {
		ref := fmt.Sprintf("ref-%d", i)
		if err := c.Put(ctx, ref, secrets.Credential{Username: "root", Password: "pw-0"}); err != nil {
			t.Fatal(err)
		}
	}

	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			for n := 0; n < 100; n++ {
				ref := fmt.Sprintf("ref-%d", (g+n)%refs)
				cred := secrets.Credential{Username: "root", Password: fmt.Sprintf("pw-%d-%d", g, n)}
				switch n % 5 {
				case 0:
					if err := c.Put(ctx, ref, cred); err != nil {
						t.Errorf("put: %v", err)
					}
				case 1:
					if err := c.Delete(ctx, ref); err != nil {
						t.Errorf("delete: %v", err)
					}
				case 2:
					c.Invalidate(ref)
				default:
					_, _ = c.Get(ctx, ref)
				}
			}
		}(g)
	}
	wg.Wait()

	for i := 0; i < refs; i++ {
		ref := fmt.Sprintf("ref-%d", i)
		got, err := c.Get(ctx, ref)
		want, wantErr := inner.Get(ctx, ref)
		if wantErr != nil {
			if !errors.Is(err, secrets.ErrNotFound) {
				t.Fatalf("%s: got %v, want ErrNotFound", ref, err)
			}
			continue
		}
		if err != nil {
			t.Fatalf("%s: %v", ref, err)
		}
		if got != want {
			t.Fatalf("%s: cache %+v inner %+v", ref, got, want)
		}
	}
}
