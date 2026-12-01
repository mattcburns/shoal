// SPDX-License-Identifier: AGPL-3.0-or-later

package primitives

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mattcburns/shoal/internal/common/eventlog"
	"github.com/mattcburns/shoal/internal/common/redfish"
	"github.com/mattcburns/shoal/internal/common/secrets"
)

const (
	authOldPass = "pw-old-401-sentinel"
	authNewPass = "pw-new-401-sentinel"
)

type mutableSecret struct {
	mu   sync.Mutex
	cred secrets.Credential
}

func (m *mutableSecret) Get(context.Context, string) (secrets.Credential, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.cred, nil
}

func (m *mutableSecret) Put(_ context.Context, _ string, cred secrets.Credential) error {
	m.mu.Lock()
	m.cred = cred
	m.mu.Unlock()
	return nil
}

func (m *mutableSecret) Delete(context.Context, string) error { return nil }

func (m *mutableSecret) set(cred secrets.Credential) {
	m.mu.Lock()
	m.cred = cred
	m.mu.Unlock()
}

type authScript struct {
	mu          sync.Mutex
	mode        string
	want        string
	opens       int
	gets        int
	raws        int
	finds       int
	sets        int
	openPass    []string
	getPass     []string
	rawPass     []string
	findPass    []string
	setPassSeen []string
}

func (s *authScript) factory(cfg redfish.Config) (redfish.BMC, error) {
	return &authBMC{Fake: redfish.NewFake(), pass: cfg.Password, s: s}, nil
}

type authBMC struct {
	*redfish.Fake
	pass string
	s    *authScript
}

func (b *authBMC) Open(context.Context) error {
	b.s.mu.Lock()
	b.s.opens++
	b.s.openPass = append(b.s.openPass, b.pass)
	mode, want := b.s.mode, b.s.want
	b.s.mu.Unlock()
	switch mode {
	case "open-always":
		return redfish.UnauthorizedError()
	case "open-other":
		return errors.New("boom")
	case "open-once":
		if b.pass != want {
			return redfish.UnauthorizedError()
		}
	}
	return nil
}

func (b *authBMC) GetSystem(ctx context.Context, id string) (redfish.SystemInfo, error) {
	b.s.mu.Lock()
	b.s.gets++
	b.s.getPass = append(b.s.getPass, b.pass)
	mode, want := b.s.mode, b.s.want
	b.s.mu.Unlock()
	if mode == "get-always" || (mode == "get-once" && b.pass != want) {
		return redfish.SystemInfo{}, redfish.UnauthorizedError()
	}
	return b.Fake.GetSystem(ctx, id)
}

func (b *authBMC) RawRequest(ctx context.Context, req redfish.RawHTTPRequest) (redfish.RawHTTPResponse, error) {
	b.s.mu.Lock()
	b.s.raws++
	b.s.rawPass = append(b.s.rawPass, b.pass)
	mode, want := b.s.mode, b.s.want
	b.s.mu.Unlock()
	if mode == "raw-always" || (mode == "raw-once" && b.pass != want) {
		return redfish.RawHTTPResponse{StatusCode: http.StatusUnauthorized}, nil
	}
	return b.Fake.RawRequest(ctx, req)
}

func (b *authBMC) FindAccount(_ context.Context, username string) (redfish.Account, error) {
	b.s.mu.Lock()
	b.s.finds++
	b.s.findPass = append(b.s.findPass, b.pass)
	mode, want := b.s.mode, b.s.want
	b.s.mu.Unlock()
	if mode == "find-always" || (mode == "find-once" && b.pass != want) {
		return redfish.Account{}, redfish.UnauthorizedError()
	}
	return redfish.Account{URI: "/redfish/v1/AccountService/Accounts/1", ID: "1", ETag: `"e1"`, Username: username}, nil
}

func (b *authBMC) SetAccountPassword(_ context.Context, _, _, _ string) error {
	b.s.mu.Lock()
	b.s.sets++
	b.s.setPassSeen = append(b.s.setPassSeen, b.pass)
	mode := b.s.mode
	b.s.mu.Unlock()
	if mode == "set-unauth" {
		return redfish.UnauthorizedError()
	}
	return nil
}

func (s *authScript) counts() (opens, gets, raws int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.opens, s.gets, s.raws
}

func (s *authScript) passAt(kind string, i int) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var seq []string
	switch kind {
	case "open":
		seq = s.openPass
	case "get":
		seq = s.getPass
	case "raw":
		seq = s.rawPass
	case "find":
		seq = s.findPass
	}
	if i < 0 || i >= len(seq) {
		return ""
	}
	return seq[i]
}

type logSniff struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *logSniff) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

func (l *logSniff) contains(sub string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return strings.Contains(l.buf.String(), sub)
}

func cachedSwap(t *testing.T, ref string) (*mutableSecret, *secrets.Cached) {
	t.Helper()
	inner := &mutableSecret{cred: secrets.Credential{Username: "root", Password: authOldPass}}
	cached := secrets.NewCached(inner, time.Hour)
	if _, err := cached.Get(context.Background(), ref); err != nil {
		t.Fatal(err)
	}
	inner.set(secrets.Credential{Username: "root", Password: authNewPass})
	return inner, cached
}

func newAuthKernel(t *testing.T, sec secrets.Backend, script *authScript, user, pass string) (*Kernel, *logSniff) {
	t.Helper()
	logs := &logSniff{}
	k, err := NewKernel(KernelOptions{
		Log:                slog.New(slog.NewTextHandler(logs, nil)),
		Secrets:            sec,
		NewBMC:             script.factory,
		DefaultBMCUsername: user,
		DefaultBMCPassword: pass,
	})
	if err != nil {
		t.Fatal(err)
	}
	return k, logs
}

func assertNoAuthSecret(t *testing.T, logs *logSniff, extra string) {
	t.Helper()
	if logs.contains(authOldPass) || logs.contains(authNewPass) {
		t.Fatal("log contains a password")
	}
	if extra != "" && (strings.Contains(extra, authOldPass) || strings.Contains(extra, authNewPass)) {
		t.Fatal("error contains a password")
	}
}

func TestOpenRetriesUnauthorizedOnce(t *testing.T) {
	script := &authScript{mode: "open-once", want: authNewPass}
	_, cached := cachedSwap(t, "bmc-auth")
	k, logs := newAuthKernel(t, cached, script, "", "")
	bmc, err := k.openBMCWith(context.Background(), "http://bmc", "bmc-auth")
	if err != nil {
		t.Fatal(err)
	}
	_ = bmc.Close(context.Background())
	opens, _, _ := script.counts()
	if opens != 2 {
		t.Fatalf("opens %d", opens)
	}
	if script.passAt("open", 0) != authOldPass || script.passAt("open", 1) != authNewPass {
		t.Fatal("retry did not use the new credential")
	}
	assertNoAuthSecret(t, logs, "")
}

func TestOpenDoesNotRetrySecondUnauthorized(t *testing.T) {
	script := &authScript{mode: "open-always", want: authNewPass}
	_, cached := cachedSwap(t, "bmc-auth")
	k, logs := newAuthKernel(t, cached, script, "", "")
	_, err := k.openBMCWith(context.Background(), "http://bmc", "bmc-auth")
	if !redfish.IsUnauthorized(err) {
		t.Fatalf("err %v", err)
	}
	opens, _, _ := script.counts()
	if opens != 2 {
		t.Fatalf("opens %d", opens)
	}
	assertNoAuthSecret(t, logs, err.Error())
}

func TestOpenDoesNotRetryOtherErrors(t *testing.T) {
	script := &authScript{mode: "open-other"}
	k, _ := newAuthKernel(t, secrets.NewMemory(), script, "root", authOldPass)
	_, err := k.openBMCWith(context.Background(), "http://bmc", "")
	if err == nil || redfish.IsUnauthorized(err) || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("err %v", err)
	}
	opens, _, _ := script.counts()
	if opens != 1 {
		t.Fatalf("opens %d", opens)
	}
}

func TestGetSystemRetriesUnauthorizedOnce(t *testing.T) {
	script := &authScript{mode: "get-once", want: authNewPass}
	_, cached := cachedSwap(t, "bmc-auth")
	k, logs := newAuthKernel(t, cached, script, "", "")
	bmc, err := k.openBMCWith(context.Background(), "http://bmc", "bmc-auth")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = bmc.Close(context.Background()) }()
	sys, err := bmc.GetSystem(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	if sys.ID != "1" {
		t.Fatalf("system %q", sys.ID)
	}
	_, gets, _ := script.counts()
	if gets != 2 {
		t.Fatalf("gets %d", gets)
	}
	if script.passAt("get", 0) != authOldPass || script.passAt("get", 1) != authNewPass {
		t.Fatal("retry did not use the new credential")
	}
	assertNoAuthSecret(t, logs, "")
}

func TestGetSystemDoesNotRetrySecondUnauthorized(t *testing.T) {
	script := &authScript{mode: "get-always", want: authNewPass}
	_, cached := cachedSwap(t, "bmc-auth")
	k, logs := newAuthKernel(t, cached, script, "", "")
	bmc, err := k.openBMCWith(context.Background(), "http://bmc", "bmc-auth")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = bmc.Close(context.Background()) }()
	_, err = bmc.GetSystem(context.Background(), "")
	if !redfish.IsUnauthorized(err) {
		t.Fatalf("err %v", err)
	}
	_, gets, _ := script.counts()
	if gets != 2 {
		t.Fatalf("gets %d", gets)
	}
	assertNoAuthSecret(t, logs, err.Error())
}

func TestRawRequestRetriesUnauthorizedOnce(t *testing.T) {
	script := &authScript{mode: "raw-once", want: authNewPass}
	inner := &mutableSecret{cred: secrets.Credential{Username: "root", Password: authOldPass}}
	cached := secrets.NewCached(inner, time.Hour)
	k, logs := newAuthKernel(t, cached, script, "", "")
	ctx := context.Background()
	res, err := k.StartJob(ctx, StartJobInput{
		DeviceID:    "node-auth",
		BMCEndpoint: "http://bmc",
		Intent:      "read power",
		BMCUsername: "root",
		BMCPassword: authOldPass,
	})
	if err != nil {
		t.Fatal(err)
	}
	inner.set(secrets.Credential{Username: "root", Password: authNewPass})
	resp, _, err := k.RedfishRequest(ctx, res.Job.ID, redfish.RawHTTPRequest{
		Method: http.MethodGet,
		Path:   "/redfish/v1/Systems/1",
	})
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status %d", resp.StatusCode)
	}
	_, _, raws := script.counts()
	if raws != 2 {
		t.Fatalf("raws %d", raws)
	}
	if script.passAt("raw", 0) != authOldPass || script.passAt("raw", 1) != authNewPass {
		t.Fatal("retry did not use the new credential")
	}
	assertNoAuthSecret(t, logs, "")
	assertEventsOmitPasswords(t, k)
}

func TestRawRequestDoesNotRetrySecondUnauthorized(t *testing.T) {
	script := &authScript{mode: "raw-always", want: authNewPass}
	inner := &mutableSecret{cred: secrets.Credential{Username: "root", Password: authOldPass}}
	cached := secrets.NewCached(inner, time.Hour)
	k, logs := newAuthKernel(t, cached, script, "", "")
	ctx := context.Background()
	res, err := k.StartJob(ctx, StartJobInput{
		DeviceID:    "node-auth",
		BMCEndpoint: "http://bmc",
		Intent:      "read power",
		BMCUsername: "root",
		BMCPassword: authOldPass,
	})
	if err != nil {
		t.Fatal(err)
	}
	inner.set(secrets.Credential{Username: "root", Password: authNewPass})
	resp, _, err := k.RedfishRequest(ctx, res.Job.ID, redfish.RawHTTPRequest{
		Method: http.MethodGet,
		Path:   "/redfish/v1/Systems/1",
	})
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("status %d", resp.StatusCode)
	}
	_, _, raws := script.counts()
	if raws != 2 {
		t.Fatalf("raws %d", raws)
	}
	assertNoAuthSecret(t, logs, "")
}

func TestPollTaskOnceRetriesRawUnauthorizedOnce(t *testing.T) {
	for _, mode := range []string{"raw-once", "raw-always"} {
		t.Run(mode, func(t *testing.T) {
			script := &authScript{mode: mode, want: authNewPass}
			_, cached := cachedSwap(t, "bmc-auth")
			k, logs := newAuthKernel(t, cached, script, "", "")
			resp, err := k.pollTaskOnce(context.Background(), AgentJob{
				BMCEndpoint:   "http://bmc",
				CredentialRef: "bmc-auth",
			}, "/redfish/v1/TaskService/Tasks/1")
			if err != nil {
				t.Fatal(err)
			}
			_, _, raws := script.counts()
			if raws != 2 {
				t.Fatalf("raws %d", raws)
			}
			if mode == "raw-once" {
				if resp.StatusCode != http.StatusOK {
					t.Fatalf("status %d", resp.StatusCode)
				}
				if script.passAt("raw", 0) != authOldPass || script.passAt("raw", 1) != authNewPass {
					t.Fatal("retry did not use the new credential")
				}
			} else if resp.StatusCode != http.StatusUnauthorized {
				t.Fatalf("status %d", resp.StatusCode)
			}
			assertNoAuthSecret(t, logs, "")
		})
	}
}

func TestBlobPutDoesNotInvalidateCachedSecret(t *testing.T) {
	inner, cached := cachedSwap(t, "bmc-auth")
	_ = inner
	k, logs := newAuthKernel(t, cached, &authScript{}, "", "")
	k.blobs = mustBlobStore(t)
	_, err := k.BlobPut(context.Background(), "", "note.txt", []byte("token {{secret:bmc-auth}}"), false)
	if err != nil {
		t.Fatal(err)
	}
	cred, err := cached.Get(context.Background(), "bmc-auth")
	if err != nil {
		t.Fatal(err)
	}
	if cred.Password != authOldPass {
		t.Fatal("BlobPut invalidated the cached credential")
	}
	assertNoAuthSecret(t, logs, "")
}

func TestOpenRetriesWithoutInvalidator(t *testing.T) {
	script := &authScript{mode: "open-always"}
	k, logs := newAuthKernel(t, secrets.NewMemory(), script, "root", authOldPass)
	_, err := k.openBMCWith(context.Background(), "http://bmc", "")
	if !redfish.IsUnauthorized(err) {
		t.Fatalf("err %v", err)
	}
	opens, _, _ := script.counts()
	if opens != 2 {
		t.Fatalf("opens %d", opens)
	}
	if script.passAt("open", 0) != authOldPass || script.passAt("open", 1) != authOldPass {
		t.Fatal("empty ref did not keep the default credential")
	}
	assertNoAuthSecret(t, logs, err.Error())
}

func TestAccountClientForwardedOnAuthRetryBMC(t *testing.T) {
	script := &authScript{mode: "find-once", want: authNewPass}
	_, cached := cachedSwap(t, "bmc-auth")
	k, logs := newAuthKernel(t, cached, script, "", "")
	bmc, err := k.openBMCWith(context.Background(), "http://bmc", "bmc-auth")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = bmc.Close(context.Background()) }()

	ac, ok := bmc.(redfish.AccountClient)
	if !ok {
		t.Fatal("authRetryBMC does not implement AccountClient")
	}
	acct, err := ac.FindAccount(context.Background(), "root")
	if err != nil {
		t.Fatal(err)
	}
	if acct.URI != "/redfish/v1/AccountService/Accounts/1" {
		t.Fatalf("acct %+v", acct)
	}
	if script.finds != 2 || script.passAt("find", 0) != authOldPass || script.passAt("find", 1) != authNewPass {
		t.Fatal("FindAccount did not retry with new credential")
	}

	// SetAccountPassword must not auto-retry so RotatePassword keeps its exact attempt budget.
	script.mu.Lock()
	script.mode = "set-unauth"
	script.mu.Unlock()
	err = ac.SetAccountPassword(context.Background(), acct.URI, acct.ETag, authNewPass)
	if !redfish.IsUnauthorized(err) {
		t.Fatalf("want unauthorized, got %v", err)
	}
	if script.sets != 1 {
		t.Fatalf("sets = %d, want 1 (no auto-retry)", script.sets)
	}
	assertNoAuthSecret(t, logs, err.Error())
}

func assertEventsOmitPasswords(t *testing.T, k *Kernel) {
	t.Helper()
	res, err := k.events.Since(context.Background(), eventlog.SinceFilter{Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	for _, ev := range res.Events {
		blob := ev.Summary + ev.Type
		for key, val := range ev.Data {
			blob += key
			if s, ok := val.(string); ok {
				blob += s
			}
		}
		if strings.Contains(blob, authOldPass) || strings.Contains(blob, authNewPass) {
			t.Fatal("event contains a password")
		}
	}
}
