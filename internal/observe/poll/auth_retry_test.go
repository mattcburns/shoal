// SPDX-License-Identifier: AGPL-3.0-or-later

package poll_test

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mattcburns/shoal/internal/common/redfish"
	"github.com/mattcburns/shoal/internal/common/secrets"
	"github.com/mattcburns/shoal/internal/common/telemetry"
	"github.com/mattcburns/shoal/internal/observe/poll"
)

const (
	pollOldPass = "pw-old-401-sentinel"
	pollNewPass = "pw-new-401-sentinel"
)

type pollMutable struct {
	mu   sync.Mutex
	cred secrets.Credential
}

func (m *pollMutable) Get(context.Context, string) (secrets.Credential, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.cred, nil
}

func (m *pollMutable) Put(_ context.Context, _ string, cred secrets.Credential) error {
	m.mu.Lock()
	m.cred = cred
	m.mu.Unlock()
	return nil
}

func (m *pollMutable) Delete(context.Context, string) error { return nil }

func (m *pollMutable) set(cred secrets.Credential) {
	m.mu.Lock()
	m.cred = cred
	m.mu.Unlock()
}

type pollScript struct {
	mu     sync.Mutex
	mode   string
	want   string
	passes []string
	hits   map[string]int
}

func (s *pollScript) factory(cfg redfish.Config) (redfish.BMC, error) {
	s.mu.Lock()
	s.passes = append(s.passes, cfg.Password)
	s.mu.Unlock()
	f := redfish.NewFake()
	f.SEL = []redfish.SELEntry{{ID: "1", Message: "ok", Severity: "OK", ODataID: "/e/1", Created: time.Now().UTC()}}
	return &pollBMC{Fake: f, pass: cfg.Password, s: s}, nil
}

func (s *pollScript) deny(kind, pass string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.hits == nil {
		s.hits = map[string]int{}
	}
	s.hits[kind]++
	if s.mode == kind+"-always" {
		return true
	}
	return s.mode == kind+"-once" && pass != s.want
}

func (s *pollScript) hit(kind string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.hits[kind]
}

func (s *pollScript) dials() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.passes)
}

func (s *pollScript) pass(i int) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if i < 0 || i >= len(s.passes) {
		return ""
	}
	return s.passes[i]
}

type pollBMC struct {
	*redfish.Fake
	pass string
	s    *pollScript
}

func (b *pollBMC) Open(context.Context) error {
	if b.s.deny("open", b.pass) {
		return redfish.UnauthorizedError()
	}
	if b.s.mode == "open-other" {
		b.s.mu.Lock()
		b.s.hits["open-other"]++
		b.s.mu.Unlock()
		return errors.New("boom")
	}
	return nil
}

func (b *pollBMC) ListSEL(ctx context.Context, systemID string, opts redfish.SELOptions) ([]redfish.SELEntry, error) {
	if b.s.deny("sel", b.pass) {
		return nil, redfish.UnauthorizedError()
	}
	return b.Fake.ListSEL(ctx, systemID, opts)
}

func (b *pollBMC) ListSensors(ctx context.Context, systemID string) ([]redfish.SensorSample, error) {
	if b.s.deny("sensors", b.pass) {
		return nil, redfish.UnauthorizedError()
	}
	return b.Fake.ListSensors(ctx, systemID)
}

func (b *pollBMC) ListFirmware(ctx context.Context) ([]redfish.FirmwareComponent, error) {
	if b.s.deny("firmware", b.pass) {
		return nil, redfish.UnauthorizedError()
	}
	return b.Fake.ListFirmware(ctx)
}

func (b *pollBMC) GetSystem(ctx context.Context, systemID string) (redfish.SystemInfo, error) {
	if b.s.deny("system", b.pass) {
		return redfish.SystemInfo{}, redfish.UnauthorizedError()
	}
	return b.Fake.GetSystem(ctx, systemID)
}

func primePoll(t *testing.T) *secrets.Cached {
	t.Helper()
	inner := &pollMutable{cred: secrets.Credential{Username: "root", Password: pollOldPass}}
	cached := secrets.NewCached(inner, time.Hour)
	if _, err := cached.Get(context.Background(), "bmc-poll"); err != nil {
		t.Fatal(err)
	}
	inner.set(secrets.Credential{Username: "root", Password: pollNewPass})
	return cached
}

func TestPollOnceRetriesUnauthorizedCycleOnce(t *testing.T) {
	kinds := []string{"open", "sel", "sensors", "firmware", "system"}
	for _, kind := range kinds {
		t.Run(kind, func(t *testing.T) {
			script := &pollScript{mode: kind + "-once", want: pollNewPass}
			cached := primePoll(t)
			p := poll.New(nil, telemetry.NewMemory(), script.factory)
			target := poll.Target{
				DeviceID:      "dev-auth",
				CredentialRef: "bmc-poll",
				Secrets:       cached,
				BMC:           redfish.Config{BaseURL: "http://bmc", Username: "stale", Password: "pw-stale-field-sentinel"},
			}
			if _, err := p.PollOnce(context.Background(), target); err != nil {
				t.Fatal(err)
			}
			if script.dials() != 2 || script.hit(kind) != 2 {
				t.Fatalf("dials %d hits %d", script.dials(), script.hit(kind))
			}
			if script.pass(0) != pollOldPass || script.pass(1) != pollNewPass {
				t.Fatal("retry did not use the new credential")
			}
			if target.BMC.Password != "pw-stale-field-sentinel" {
				t.Fatal("PollOnce wrote a credential back onto the caller target")
			}
		})
	}
}

func TestPollOnceDoesNotRetrySecondUnauthorized(t *testing.T) {
	kinds := []string{"open", "sel", "sensors", "firmware", "system"}
	for _, kind := range kinds {
		t.Run(kind, func(t *testing.T) {
			script := &pollScript{mode: kind + "-always", want: pollNewPass}
			cached := primePoll(t)
			p := poll.New(nil, telemetry.NewMemory(), script.factory)
			_, err := p.PollOnce(context.Background(), poll.Target{
				DeviceID:      "dev-auth",
				CredentialRef: "bmc-poll",
				Secrets:       cached,
				BMC:           redfish.Config{BaseURL: "http://bmc"},
			})
			if err == nil || !redfish.IsUnauthorized(err) {
				t.Fatalf("err %v", err)
			}
			if script.dials() != 2 || script.hit(kind) != 2 {
				t.Fatalf("dials %d hits %d", script.dials(), script.hit(kind))
			}
			if strings.Contains(err.Error(), pollOldPass) || strings.Contains(err.Error(), pollNewPass) {
				t.Fatal("error contains a password")
			}
		})
	}
}

func TestPollOnceDoesNotRetryOtherOpenErrors(t *testing.T) {
	script := &pollScript{mode: "open-other"}
	p := poll.New(nil, telemetry.NewMemory(), script.factory)
	_, err := p.PollOnce(context.Background(), poll.Target{
		DeviceID: "dev-auth",
		BMC:      redfish.Config{BaseURL: "http://bmc"},
	})
	if err == nil || redfish.IsUnauthorized(err) || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("err %v", err)
	}
	if script.dials() != 1 {
		t.Fatalf("dials %d", script.dials())
	}
}

func TestSetTargetDropsPassword(t *testing.T) {
	p := poll.New(nil, telemetry.NewMemory(), nil)
	err := p.SetTarget(poll.Target{
		DeviceID: "dev-auth",
		BMC:      redfish.Config{BaseURL: "http://bmc", Username: "root", Password: pollOldPass},
	})
	if err != nil {
		t.Fatal(err)
	}
	got := p.Targets()
	if len(got) != 1 || got[0].BMC.Password != "" || got[0].BMC.Username != "" {
		t.Fatal("stored poll target contains a credential")
	}
}

func TestPollOnceEmptyRefUsesDefaultCreds(t *testing.T) {
	script := &pollScript{}
	p := poll.New(nil, telemetry.NewMemory(), script.factory)
	p.SetDefaultCreds("root", pollOldPass)
	target := poll.Target{DeviceID: "dev-auth", BMC: redfish.Config{BaseURL: "http://bmc"}}
	if _, err := p.PollOnce(context.Background(), target); err != nil {
		t.Fatal(err)
	}
	if script.pass(0) != pollOldPass {
		t.Fatal("empty credential ref did not use the configured default")
	}
	if target.BMC.Password != "" {
		t.Fatal("poll target contains a password")
	}
}
