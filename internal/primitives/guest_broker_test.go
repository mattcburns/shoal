// SPDX-License-Identifier: AGPL-3.0-or-later

package primitives

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mattcburns/shoal/internal/agent"
	"github.com/mattcburns/shoal/internal/common/eventlog"
	"github.com/mattcburns/shoal/internal/common/redfish"
)

func TestGuestBrokerBootstrapTTLAndSingleUse(t *testing.T) {
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	var clockMu sync.Mutex
	b := NewGuestBroker(nil)
	b.SetClock(func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return now
	})

	tok, err := b.MintBootstrap("job-1", "dev-1", 5*time.Minute)
	if err != nil {
		t.Fatalf("MintBootstrap: %v", err)
	}
	if !strings.HasPrefix(tok, "gtok_") {
		t.Fatalf("unexpected token prefix: %q", tok)
	}

	// Wrong prefix or unknown token fails with ErrUnauthorized.
	if _, _, _, err := b.ExchangeReady(context.Background(), "not-a-gtok", agent.GuestHello{}); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("expected ErrUnauthorized for bad prefix, got %v", err)
	}
	if _, _, _, err := b.ExchangeReady(context.Background(), "gtok_deadbeef", agent.GuestHello{}); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("expected ErrUnauthorized for unknown token, got %v", err)
	}

	// Advance past TTL: ExchangeReady must fail with ErrUnauthorized.
	clockMu.Lock()
	now = now.Add(6 * time.Minute)
	clockMu.Unlock()
	if _, _, _, err := b.ExchangeReady(context.Background(), tok, agent.GuestHello{}); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("expected ErrUnauthorized for expired token, got %v", err)
	}

	// Mint fresh token, exchange once -> succeeds; replay must fail with ErrUnauthorized.
	tok2, err := b.MintBootstrap("job-1", "dev-1", 5*time.Minute)
	if err != nil {
		t.Fatalf("MintBootstrap 2: %v", err)
	}
	jobID, devID, sessTok, err := b.ExchangeReady(context.Background(), tok2, agent.GuestHello{OS: "linux", Arch: "amd64"})
	if err != nil {
		t.Fatalf("ExchangeReady: %v", err)
	}
	if jobID != "job-1" || devID != "dev-1" || !strings.HasPrefix(sessTok, "gsess_") {
		t.Fatalf("unexpected exchange result: job=%q dev=%q sess=%q", jobID, devID, sessTok)
	}
	if _, _, _, err := b.ExchangeReady(context.Background(), tok2, agent.GuestHello{}); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("expected ErrUnauthorized on bootstrap replay, got %v", err)
	}
	if jid, did, ok := b.ValidateSession(sessTok); !ok || jid != "job-1" || did != "dev-1" {
		t.Fatalf("ValidateSession failed: ok=%v jid=%q did=%q", ok, jid, did)
	}
	// Bootstrap token must never pass ValidateSession.
	if _, _, ok := b.ValidateSession(tok2); ok {
		t.Fatal("bootstrap token must not validate as session token")
	}
}

func TestGuestBrokerWaitReadyAndMultiBootRemint(t *testing.T) {
	b := NewGuestBroker(nil)
	tok1, err := b.MintBootstrap("job-multi", "dev-1", time.Minute)
	if err != nil {
		t.Fatal(err)
	}

	// Start a WaitReady goroutine on boot #1, then replace it via a second MintBootstrap.
	waitErrCh := make(chan error, 1)
	go func() {
		_, werr := b.WaitReady(context.Background(), "job-multi")
		waitErrCh <- werr
	}()
	time.Sleep(20 * time.Millisecond)

	tok2, err := b.MintBootstrap("job-multi", "dev-1", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	select {
	case werr := <-waitErrCh:
		if !errors.Is(werr, ErrPolicyBlocked) {
			t.Fatalf("expected replaced WaitReady to get ErrPolicyBlocked, got %v", werr)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for replaced WaitReady to unblock")
	}

	// Old bootstrap token is now invalid.
	if _, _, _, err := b.ExchangeReady(context.Background(), tok1, agent.GuestHello{}); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("expected old bootstrap token rejected, got %v", err)
	}

	// New WaitReady unblocks when tok2 exchanges.
	helloCh := make(chan agent.GuestHello, 1)
	go func() {
		h, werr := b.WaitReady(context.Background(), "job-multi")
		if werr != nil {
			t.Errorf("WaitReady 2: %v", werr)
			return
		}
		helloCh <- h
	}()
	time.Sleep(20 * time.Millisecond)
	wantHello := agent.GuestHello{Hostname: "node-1", OS: "linux", Arch: "amd64", HardwareTags: []string{"nic-mlx5"}}
	if _, _, _, err := b.ExchangeReady(context.Background(), tok2, wantHello); err != nil {
		t.Fatalf("ExchangeReady 2: %v", err)
	}
	select {
	case got := <-helloCh:
		if got.Hostname != "node-1" || len(got.HardwareTags) != 1 || got.HardwareTags[0] != "nic-mlx5" {
			t.Fatalf("unexpected hello: %+v", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for WaitReady 2")
	}

	// Calling WaitReady after already ready returns immediately.
	got2, err := b.WaitReady(context.Background(), "job-multi")
	if err != nil || got2.Hostname != "node-1" {
		t.Fatalf("immediate WaitReady got=%+v err=%v", got2, err)
	}
}

func TestGuestBrokerConcurrentRPCPollAndSubmit(t *testing.T) {
	b := NewGuestBroker(nil)
	tok, err := b.MintBootstrap("job-rpc", "dev-1", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	_, _, sessTok, err := b.ExchangeReady(context.Background(), tok, agent.GuestHello{OS: "linux", Arch: "amd64"})
	if err != nil {
		t.Fatal(err)
	}

	// Idle poll returns (nil, false, nil).
	req, ok, err := b.Poll(context.Background(), sessTok, 30*time.Millisecond)
	if err != nil || ok || req != nil {
		t.Fatalf("expected idle poll (nil, false, nil), got req=%v ok=%v err=%v", req, ok, err)
	}

	// Simulated guest worker polling and answering 4 concurrent CallRPC requests sequentially.
	guestCtx, cancelGuest := context.WithCancel(context.Background())
	defer cancelGuest()
	go func() {
		for {
			r, hasWork, perr := b.Poll(guestCtx, sessTok, 200*time.Millisecond)
			if perr != nil {
				return
			}
			if !hasWork {
				continue
			}
			_ = b.SubmitResult(sessTok, agent.GuestRPCResponse{
				ID:       r.ID,
				OK:       true,
				ExitCode: 0,
				Stdout:   "echo:" + r.Command,
			})
		}
	}()

	const n = 4
	var wg sync.WaitGroup
	errs := make(chan error, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		cmd := "cmd-" + string(rune('a'+i))
		go func(c string) {
			defer wg.Done()
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			resp, cerr := b.CallRPC(ctx, "job-rpc", agent.GuestRPCRequest{Method: "exec", Command: c})
			if cerr != nil {
				errs <- cerr
				return
			}
			if !resp.OK || resp.Stdout != "echo:"+c {
				errs <- errors.New("unexpected stdout: " + resp.Stdout)
			}
		}(cmd)
	}
	wg.Wait()
	close(errs)
	for e := range errs {
		t.Fatal(e)
	}

	// Submitting an unknown or duplicate RPC ID returns ErrNotFound.
	if err := b.SubmitResult(sessTok, agent.GuestRPCResponse{ID: "rpc_unknown", OK: true}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound for unknown rpc id, got %v", err)
	}
	if err := b.SubmitResult(sessTok, agent.GuestRPCResponse{}); !errors.Is(err, ErrValidation) {
		t.Fatalf("expected ErrValidation for empty rpc id, got %v", err)
	}
}

func TestGuestBrokerRevokeUnblocksWaiters(t *testing.T) {
	b := NewGuestBroker(nil)
	tok, err := b.MintBootstrap("job-rev", "dev-1", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	_, _, sessTok, err := b.ExchangeReady(context.Background(), tok, agent.GuestHello{OS: "linux", Arch: "amd64"})
	if err != nil {
		t.Fatal(err)
	}

	// 1. Start CallRPC and have the guest pick it up via Poll (leaving CallRPC waiting for SubmitResult).
	rpcErrCh := make(chan error, 1)
	go func() {
		_, rerr := b.CallRPC(context.Background(), "job-rev", agent.GuestRPCRequest{Method: "exec", Command: "sleep"})
		rpcErrCh <- rerr
	}()
	req, ok, err := b.Poll(context.Background(), sessTok, 2*time.Second)
	if err != nil || !ok || req == nil {
		t.Fatalf("initial Poll expected queued RPC, got req=%v ok=%v err=%v", req, ok, err)
	}

	// 2. Start a second Poll with no pending work so both CallRPC and Poll are blocked.
	pollErrCh := make(chan error, 1)
	go func() {
		_, _, perr := b.Poll(context.Background(), sessTok, 5*time.Second)
		pollErrCh <- perr
	}()
	time.Sleep(30 * time.Millisecond)

	b.RevokeJob("job-rev")

	select {
	case perr := <-pollErrCh:
		if !errors.Is(perr, ErrUnauthorized) {
			t.Fatalf("expected Poll ErrUnauthorized on revoke, got %v", perr)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Poll did not unblock on RevokeJob")
	}
	select {
	case rerr := <-rpcErrCh:
		if !errors.Is(rerr, ErrPolicyBlocked) {
			t.Fatalf("expected CallRPC ErrPolicyBlocked on revoke, got %v", rerr)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("CallRPC did not unblock on RevokeJob")
	}
	if _, _, ok := b.ValidateSession(sessTok); ok {
		t.Fatal("revoked session token must fail ValidateSession")
	}
}

func TestKernelHTTPGuestTransportRPCVerifyAndTeardownNoTokenLeak(t *testing.T) {
	jobsDir := t.TempDir()
	evStore := eventlog.NewMemoryStore(256)
	fakeBMC := redfish.NewFake()
	k, err := NewKernel(KernelOptions{
		JobsDir: jobsDir,
		Events:  evStore,
		NewBMC: func(_ redfish.Config) (redfish.BMC, error) {
			return fakeBMC, nil
		},
		// Deliberately leave NewSOLTransport nil so any accidental SOL call fails.
	})
	if err != nil {
		t.Fatalf("NewKernel: %v", err)
	}

	ctx := context.Background()
	startRes, err := k.StartJob(ctx, StartJobInput{
		DeviceID:        "dev-http-1",
		BMCEndpoint:     "http://fake-bmc",
		Intent:          "inspect-http",
		AllowDisruptive: true,
	})
	if err != nil {
		t.Fatalf("StartJob: %v", err)
	}
	jobID := startRes.Job.ID

	// Mark job as using HTTP guest transport and mint a bootstrap token.
	k.mu.Lock()
	k.jobs[jobID].GuestTransport = GuestTransportHTTP
	_ = k.persistJobLocked(k.jobs[jobID])
	k.mu.Unlock()

	gtok, err := k.GuestBroker().MintBootstrap(jobID, "dev-http-1", time.Minute)
	if err != nil {
		t.Fatalf("MintBootstrap: %v", err)
	}
	_, _, gsess, err := k.GuestBroker().ExchangeReady(ctx, gtok, agent.GuestHello{
		Hostname:     "live-http-1",
		OS:           "linux",
		Arch:         "amd64",
		HardwareTags: []string{"gpu-nvidia", "nvme-samsung"},
	})
	if err != nil {
		t.Fatalf("ExchangeReady: %v", err)
	}

	// Verify hardware_tags were merged onto the live job by the ready callback.
	jobSnap, err := k.GetJob(jobID)
	if err != nil {
		t.Fatalf("GetJob: %v", err)
	}
	joinedTags := strings.Join(jobSnap.FingerprintTags, ",")
	if !strings.Contains(joinedTags, "gpu-nvidia") || !strings.Contains(joinedTags, "nvme-samsung") {
		t.Fatalf("expected merged hardware tags, got %v", jobSnap.FingerprintTags)
	}

	// Run simulated guest responder for CallGuestRPC + VerifyInband.
	guestCtx, stopGuest := context.WithCancel(ctx)
	defer stopGuest()
	go func() {
		for {
			req, ok, perr := k.GuestBroker().Poll(guestCtx, gsess, 100*time.Millisecond)
			if perr != nil {
				return
			}
			if !ok {
				continue
			}
			switch req.Method {
			case "exec":
				_ = k.GuestBroker().SubmitResult(gsess, agent.GuestRPCResponse{
					ID:     req.ID,
					OK:     true,
					Stdout: "hello-over-http",
				})
			case "inband_check":
				_ = k.GuestBroker().SubmitResult(gsess, agent.GuestRPCResponse{
					ID: req.ID,
					OK: true,
					CheckResults: []agent.InbandCheckResult{
						{Kind: "file_exists", Target: "/etc/hostname", Passed: true, Detail: "exists"},
					},
				})
			}
		}
	}()

	// 1. CallGuestRPC dispatches over httpGuestTransport (no SOL needed).
	execResp, _, err := k.CallGuestRPC(ctx, jobID, agent.GuestRPCRequest{
		Method:  "exec",
		Command: "echo",
		Args:    []string{"hi"},
	}, false, "")
	if err != nil {
		t.Fatalf("CallGuestRPC over HTTP: %v", err)
	}
	if !execResp.OK || execResp.Stdout != "hello-over-http" {
		t.Fatalf("unexpected CallGuestRPC resp: %+v", execResp)
	}

	// 2. VerifyInband also dispatches over httpGuestTransport!
	assertion, err := k.VerifyInband(ctx, jobID, []agent.InbandCheckSpec{
		{Kind: "file_exists", Path: "/etc/hostname"},
	}, "")
	if err != nil {
		t.Fatalf("VerifyInband over HTTP: %v", err)
	}
	if !assertion.Passed || assertion.Scheme != SchemeOOBInbandGuest {
		t.Fatalf("unexpected VerifyInband assertion: %+v", assertion)
	}

	// 3. VerifyBMCHygiene + CompleteJob revokes the guest session token.
	if _, err := k.VerifyBMCHygiene(ctx, jobID); err != nil {
		t.Fatalf("VerifyBMCHygiene: %v", err)
	}
	if _, err := k.CompleteJob(ctx, jobID, "done", false); err != nil {
		t.Fatalf("CompleteJob: %v", err)
	}
	if _, _, ok := k.GuestBroker().ValidateSession(gsess); ok {
		t.Fatal("expected CompleteJob teardown to revoke guest session token")
	}

	// 4. Assert zero leakage of gtok_ or gsess_ in eventlog or persisted job JSON.
	evs, _ := evStore.Since(ctx, eventlog.SinceFilter{AfterSeq: 0, JobID: jobID, Limit: 500})
	evRaw, _ := json.Marshal(evs.Events)
	if strings.Contains(string(evRaw), gtok) || strings.Contains(string(evRaw), gsess) {
		t.Fatal("guest token leaked into eventlog")
	}
	if !strings.Contains(string(evRaw), `"guest.ready"`) {
		t.Fatalf("expected guest.ready event in eventlog: %s", evRaw)
	}
	jobDisk, err := os.ReadFile(filepath.Join(jobsDir, jobID+".json"))
	if err != nil {
		t.Fatalf("read persisted job: %v", err)
	}
	if strings.Contains(string(jobDisk), gtok) || strings.Contains(string(jobDisk), gsess) {
		t.Fatal("guest token leaked into persisted job JSON")
	}
}
