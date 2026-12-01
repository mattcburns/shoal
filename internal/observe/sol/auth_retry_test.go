// SPDX-License-Identifier: AGPL-3.0-or-later

package sol_test

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mattcburns/shoal/internal/common/redfish"
	"github.com/mattcburns/shoal/internal/common/secrets"
	"github.com/mattcburns/shoal/internal/observe/sol"
)

const (
	solOldPass = "pw-old-401-sentinel"
	solNewPass = "pw-new-401-sentinel"
)

type solMutable struct {
	mu   sync.Mutex
	cred secrets.Credential
}

func (m *solMutable) Get(context.Context, string) (secrets.Credential, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.cred, nil
}

func (m *solMutable) Put(_ context.Context, _ string, cred secrets.Credential) error {
	m.mu.Lock()
	m.cred = cred
	m.mu.Unlock()
	return nil
}

func (m *solMutable) Delete(context.Context, string) error { return nil }

func (m *solMutable) set(cred secrets.Credential) {
	m.mu.Lock()
	m.cred = cred
	m.mu.Unlock()
}

type solScript struct {
	mu     sync.Mutex
	mode   string
	want   string
	passes []string
}

func (s *solScript) factory(cfg redfish.Config) (redfish.BMC, error) {
	s.mu.Lock()
	s.passes = append(s.passes, cfg.Password)
	mode, want := s.mode, s.want
	s.mu.Unlock()
	f := redfish.NewFake()
	f.SOLStream = redfish.NewFakeSOLLines(redfish.SOLConnectSSH, "sol-line")
	switch mode {
	case "open-always":
		f.OpenErr = redfish.UnauthorizedError()
	case "open-once":
		if cfg.Password != want {
			f.OpenErr = redfish.UnauthorizedError()
		}
	case "sol":
		f.SOLErr = redfish.UnauthorizedError()
	}
	return f, nil
}

func (s *solScript) n() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.passes)
}

func (s *solScript) pass(i int) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if i < 0 || i >= len(s.passes) {
		return ""
	}
	return s.passes[i]
}

func primeSOL(t *testing.T) (*solMutable, *secrets.Cached) {
	t.Helper()
	inner := &solMutable{cred: secrets.Credential{Username: "root", Password: solOldPass}}
	cached := secrets.NewCached(inner, time.Hour)
	if _, err := cached.Get(context.Background(), "bmc-sol"); err != nil {
		t.Fatal(err)
	}
	inner.set(secrets.Credential{Username: "root", Password: solNewPass})
	return inner, cached
}

func TestRedfishTransportRetriesUnauthorizedOpenOnce(t *testing.T) {
	script := &solScript{mode: "open-once", want: solNewPass}
	_, cached := primeSOL(t)
	tr := &sol.RedfishTransport{
		NewBMC:        script.factory,
		Secrets:       cached,
		CredentialRef: "bmc-sol",
		SystemID:      "1",
	}
	lines, err := tr.Open(context.Background(), "http://bmc")
	if err != nil {
		t.Fatal(err)
	}
	select {
	case line := <-lines:
		if line != "sol-line" {
			t.Fatalf("line %q", line)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out")
	}
	if err := tr.Close(); err != nil {
		t.Fatal(err)
	}
	if script.n() != 2 || script.pass(0) != solOldPass || script.pass(1) != solNewPass {
		t.Fatal("retry did not use the new credential")
	}
}

func TestRedfishTransportDoesNotRetrySecondUnauthorizedOpen(t *testing.T) {
	script := &solScript{mode: "open-always", want: solNewPass}
	_, cached := primeSOL(t)
	tr := &sol.RedfishTransport{
		NewBMC:        script.factory,
		Secrets:       cached,
		CredentialRef: "bmc-sol",
	}
	_, err := tr.Open(context.Background(), "http://bmc")
	if err == nil || !redfish.IsUnauthorized(err) {
		t.Fatalf("err %v", err)
	}
	if script.n() != 2 {
		t.Fatalf("dials %d", script.n())
	}
	if strings.Contains(err.Error(), solOldPass) || strings.Contains(err.Error(), solNewPass) {
		t.Fatal("password leaked")
	}
}

func TestRedfishTransportDoesNotRetryOpenSOL(t *testing.T) {
	script := &solScript{mode: "sol", want: solNewPass}
	_, cached := primeSOL(t)
	tr := &sol.RedfishTransport{
		NewBMC:        script.factory,
		Secrets:       cached,
		CredentialRef: "bmc-sol",
		SystemID:      "1",
	}
	_, err := tr.Open(context.Background(), "http://bmc")
	if err == nil || !redfish.IsUnauthorized(err) {
		t.Fatalf("err %v", err)
	}
	if script.n() != 1 {
		t.Fatalf("dials %d", script.n())
	}
	if strings.Contains(err.Error(), solOldPass) || strings.Contains(err.Error(), solNewPass) {
		t.Fatal("password leaked")
	}
}

func TestRedfishTransportUsesDefaultCredsWhenRefEmpty(t *testing.T) {
	script := &solScript{}
	tr := &sol.RedfishTransport{
		NewBMC:          script.factory,
		DefaultUsername: "root",
		DefaultPassword: solNewPass,
		SystemID:        "1",
	}
	lines, err := tr.Open(context.Background(), "http://bmc")
	if err != nil {
		t.Fatal(err)
	}
	<-lines
	if err := tr.Close(); err != nil {
		t.Fatal(err)
	}
	if script.n() != 1 || script.pass(0) != solNewPass {
		t.Fatalf("default password was not passed to NewBMC (dials=%d pass=%q)", script.n(), script.pass(0))
	}
}
