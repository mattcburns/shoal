// SPDX-License-Identifier: AGPL-3.0-or-later

package poll_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mattcburns/shoal/internal/common/redfish"
	"github.com/mattcburns/shoal/internal/common/telemetry"
	"github.com/mattcburns/shoal/internal/observe/poll"
)

type slowBMC struct {
	*redfish.Fake
	delay   time.Duration
	started atomic.Int32
	active  atomic.Int32
	max     atomic.Int32
	openErr error
	selErr  error
	closed  atomic.Int32
}

func (s *slowBMC) Open(ctx context.Context) error {
	if s.openErr != nil {
		return s.openErr
	}
	return s.Fake.Open(ctx)
}

func (s *slowBMC) Close(ctx context.Context) error {
	s.closed.Add(1)
	return s.Fake.Close(ctx)
}

func (s *slowBMC) ListSEL(ctx context.Context, systemID string, opts redfish.SELOptions) ([]redfish.SELEntry, error) {
	s.started.Add(1)
	cur := s.active.Add(1)
	for {
		prev := s.max.Load()
		if cur <= prev || s.max.CompareAndSwap(prev, cur) {
			break
		}
	}
	defer s.active.Add(-1)
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-time.After(s.delay):
	}
	if s.selErr != nil {
		return nil, s.selErr
	}
	return s.Fake.ListSEL(ctx, systemID, opts)
}

func TestPollerFansOutConcurrentTargets(t *testing.T) {
	store := telemetry.NewMemory()
	slow := &slowBMC{Fake: redfish.NewFake(), delay: 120 * time.Millisecond}
	p := poll.New(nil, store, func(redfish.Config) (redfish.BMC, error) { return slow, nil })
	p.SetMaxConcurrent(2)
	p.IdleInterval = 20 * time.Millisecond
	p.WatchInterval = 20 * time.Millisecond
	if err := p.SetTarget(context.Background(), poll.Target{DeviceID: "a", BMC: redfish.Config{BaseURL: "http://a"}}); err != nil {
		t.Fatal(err)
	}
	if err := p.SetTarget(context.Background(), poll.Target{DeviceID: "b", BMC: redfish.Config{BaseURL: "http://b"}}); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	done := make(chan struct{})
	go func() {
		p.Run(ctx)
		close(done)
	}()

	deadline := time.Now().Add(350 * time.Millisecond)
	for time.Now().Before(deadline) {
		if slow.max.Load() >= 2 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if slow.max.Load() < 2 {
		t.Fatalf("expected truly concurrent polls, max=%d started=%d", slow.max.Load(), slow.started.Load())
	}
	cancel()
	<-done
}

func TestPollerSlowTargetDoesNotBlockFastTicks(t *testing.T) {
	store := telemetry.NewMemory()
	slow := &slowBMC{Fake: redfish.NewFake(), delay: 300 * time.Millisecond}
	fast := &slowBMC{Fake: redfish.NewFake(), delay: 5 * time.Millisecond}
	p := poll.New(nil, store, func(cfg redfish.Config) (redfish.BMC, error) {
		if cfg.BaseURL == "http://slow" {
			return slow, nil
		}
		return fast, nil
	})
	p.SetMaxConcurrent(2)
	p.IdleInterval = 25 * time.Millisecond
	p.WatchInterval = 25 * time.Millisecond
	_ = p.SetTarget(context.Background(), poll.Target{DeviceID: "slow", BMC: redfish.Config{BaseURL: "http://slow"}})
	_ = p.SetTarget(context.Background(), poll.Target{DeviceID: "fast", BMC: redfish.Config{BaseURL: "http://fast"}})

	ctx, cancel := context.WithTimeout(context.Background(), 220*time.Millisecond)
	defer cancel()
	p.Run(ctx)
	if fast.started.Load() < 3 {
		t.Fatalf("expected fast target to tick while slow target runs, fast started=%d", fast.started.Load())
	}
}

func TestPollerShortLivedContextDoesNotPoisonCachedClient(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/redfish/v1/":
			_, _ = w.Write([]byte(`{"Systems":{"@odata.id":"/redfish/v1/Systems"},"Managers":{"@odata.id":"/redfish/v1/Managers"},"Chassis":{"@odata.id":"/redfish/v1/Chassis"}}`))
		case "/redfish/v1/Systems":
			_, _ = w.Write([]byte(`{"Members":[{"@odata.id":"/redfish/v1/Systems/1"}]}`))
		case "/redfish/v1/Systems/1":
			_, _ = w.Write([]byte(`{"Id":"1","Name":"node1","PowerState":"On"}`))
		case "/redfish/v1/Managers", "/redfish/v1/Chassis":
			_, _ = w.Write([]byte(`{"Members":[]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer ts.Close()

	store := telemetry.NewMemory()
	p := poll.New(nil, store, redfish.NewBMC)
	defer p.Close(context.Background())

	tgt := poll.Target{DeviceID: "ctx-test", SystemID: "1", BMC: redfish.Config{BaseURL: ts.URL, AuthMode: "basic"}}
	reqCtx, cancelReq := context.WithCancel(context.Background())
	if _, err := p.PollOnce(reqCtx, tgt); err != nil {
		cancelReq()
		t.Fatalf("first poll failed: %v", err)
	}
	cancelReq()

	res, err := p.PollOnce(context.Background(), tgt)
	if err != nil {
		t.Fatalf("second poll poisoned by canceled first ctx: %v", err)
	}
	if res.PowerState != "On" {
		t.Fatalf("power state = %q, want On", res.PowerState)
	}
}

func TestPollerEvictsCachedClientOnError(t *testing.T) {
	store := telemetry.NewMemory()
	var opens atomic.Int32
	first := &slowBMC{Fake: redfish.NewFake(), selErr: errors.New("session expired")}
	second := &slowBMC{Fake: redfish.NewFake()}
	p := poll.New(nil, store, func(redfish.Config) (redfish.BMC, error) {
		if opens.Add(1) == 1 {
			return first, nil
		}
		return second, nil
	})
	defer p.Close(context.Background())
	tgt := poll.Target{DeviceID: "sess", BMC: redfish.Config{BaseURL: "http://sess"}}
	if _, err := p.PollOnce(context.Background(), tgt); err == nil {
		t.Fatal("expected first poll to fail")
	}
	if _, err := p.PollOnce(context.Background(), tgt); err != nil {
		t.Fatalf("expected second poll to reopen cleanly: %v", err)
	}
	if opens.Load() != 2 {
		t.Fatalf("opens=%d, want 2", opens.Load())
	}
	if first.closed.Load() < 1 {
		t.Fatalf("expected evicted client to be closed")
	}
}

func TestPollerBackoffAndRemoveTargetClearsSEL(t *testing.T) {
	store := telemetry.NewMemory()
	failing := &slowBMC{Fake: redfish.NewFake(), openErr: errors.New("bmc down")}
	p := poll.New(nil, store, func(redfish.Config) (redfish.BMC, error) { return failing, nil })
	p.WatchInterval = 15 * time.Millisecond
	p.IdleInterval = 15 * time.Millisecond
	p.BackoffCap = 60 * time.Millisecond
	if err := p.SetTarget(context.Background(), poll.Target{DeviceID: "dead", BMC: redfish.Config{BaseURL: "http://dead"}}); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Millisecond)
	defer cancel()
	p.Run(ctx)
	if p.FailStreak("dead") < 1 {
		t.Fatalf("expected backoff streak after failed polls, got %d", p.FailStreak("dead"))
	}

	ok := redfish.NewFake()
	ok.SEL = []redfish.SELEntry{{ID: "1", Message: "ok", Created: time.Now().UTC(), ODataID: "/e/1"}}
	p2 := poll.New(nil, store, func(redfish.Config) (redfish.BMC, error) { return ok, nil })
	p2.SELSeenCap = 2
	tgt := poll.Target{DeviceID: "live", BMC: redfish.Config{BaseURL: "http://live"}}
	if err := p2.SetTarget(context.Background(), tgt); err != nil {
		t.Fatal(err)
	}
	if _, err := p2.PollOnce(context.Background(), tgt); err != nil {
		t.Fatal(err)
	}
	ok.SEL = []redfish.SELEntry{
		{ID: "1", Message: "ok", Created: time.Now().UTC(), ODataID: "/e/1"},
		{ID: "2", Message: "two", Created: time.Now().UTC(), ODataID: "/e/2"},
		{ID: "3", Message: "three", Created: time.Now().UTC(), ODataID: "/e/3"},
	}
	if _, err := p2.PollOnce(context.Background(), tgt); err != nil {
		t.Fatal(err)
	}
	if p2.SeenSELCount("live") != 2 {
		t.Fatalf("seenSEL cap = %d, want 2", p2.SeenSELCount("live"))
	}
	p2.RemoveTarget(context.Background(), "live")
	if p2.SeenSELCount("live") != 0 {
		t.Fatalf("RemoveTarget left seenSEL=%d", p2.SeenSELCount("live"))
	}
}

func TestPollerConcurrentSetMaxConcurrentAndRemove(_ *testing.T) {
	store := telemetry.NewMemory()
	p := poll.New(nil, store, func(redfish.Config) (redfish.BMC, error) {
		return &slowBMC{Fake: redfish.NewFake(), delay: 5 * time.Millisecond}, nil
	})
	defer p.Close(context.Background())

	var wg sync.WaitGroup
	for i := range 8 {
		id := "dev-" + string(rune('a'+i))
		wg.Go(func() {
			for range 5 {
				tgt := poll.Target{DeviceID: id, BMC: redfish.Config{BaseURL: "http://" + id}}
				_ = p.SetTarget(context.Background(), tgt)
				p.SetMaxConcurrent(2 + (i % 3))
				_, _ = p.PollOnce(context.Background(), tgt)
				p.RemoveTarget(context.Background(), id)
			}
		})
	}
	wg.Wait()
}

func TestPollOnceDoesNotDoublePollInFlight(t *testing.T) {
	store := telemetry.NewMemory()
	slow := &slowBMC{Fake: redfish.NewFake(), delay: 60 * time.Millisecond}
	p := poll.New(nil, store, func(redfish.Config) (redfish.BMC, error) { return slow, nil })
	tgt := poll.Target{DeviceID: "one", BMC: redfish.Config{BaseURL: "http://one"}}
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		_, _ = p.PollOnce(context.Background(), tgt)
	}()
	time.Sleep(10 * time.Millisecond)
	go func() {
		defer wg.Done()
		_, _ = p.PollOnce(context.Background(), tgt)
	}()
	wg.Wait()
	if slow.started.Load() != 2 {
		t.Fatalf("serialized overlapping polls started=%d want 2 sequential", slow.started.Load())
	}
	if slow.max.Load() != 1 {
		t.Fatalf("inFlight allowed overlapping polls, max=%d", slow.max.Load())
	}
}
