// SPDX-License-Identifier: AGPL-3.0-or-later

package poll_test

import (
	"context"
	"errors"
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
}

func (s *slowBMC) Open(ctx context.Context) error {
	if s.openErr != nil {
		return s.openErr
	}
	return s.Fake.Open(ctx)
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
	return s.Fake.ListSEL(ctx, systemID, opts)
}

func TestPollerFansOutConcurrentTargets(t *testing.T) {
	store := telemetry.NewMemory()
	slow := &slowBMC{Fake: redfish.NewFake(), delay: 80 * time.Millisecond}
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

	ctx, cancel := context.WithTimeout(context.Background(), 400*time.Millisecond)
	defer cancel()
	done := make(chan struct{})
	go func() {
		p.Run(ctx)
		close(done)
	}()

	deadline := time.Now().Add(250 * time.Millisecond)
	for time.Now().Before(deadline) {
		if slow.started.Load() >= 2 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if slow.started.Load() < 2 {
		t.Fatalf("expected concurrent polls to start, started=%d", slow.started.Load())
	}
	cancel()
	<-done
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
