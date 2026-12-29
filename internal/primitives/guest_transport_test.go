// SPDX-License-Identifier: AGPL-3.0-or-later

package primitives

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mattcburns/shoal/internal/agent"
	"github.com/mattcburns/shoal/internal/common/blobstore"
	"github.com/mattcburns/shoal/internal/common/eventlog"
	"github.com/mattcburns/shoal/internal/common/models"
	"github.com/mattcburns/shoal/internal/common/redfish"
	"github.com/mattcburns/shoal/internal/observe/sol"
)

type fakeDualSOL struct {
	mu      sync.Mutex
	lines   chan string
	onWrite func(string)
	closed  bool
}

func newFakeDualSOL(onWrite func(string, chan string)) *fakeDualSOL {
	f := &fakeDualSOL{lines: make(chan string, 64)}
	f.onWrite = func(s string) {
		if onWrite != nil {
			onWrite(s, f.lines)
		}
	}
	return f
}

func (f *fakeDualSOL) Open(_ context.Context, _ string) (<-chan string, error) {
	return f.lines, nil
}

func (f *fakeDualSOL) Write(p []byte) (int, error) {
	if f.onWrite != nil {
		f.onWrite(string(p))
	}
	return len(p), nil
}

func (f *fakeDualSOL) Close() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.closed {
		f.closed = true
		close(f.lines)
	}
	return nil
}

func encodeSOLUplinkLines(t *testing.T, resp agent.GuestRPCResponse) []string {
	t.Helper()
	raw, err := json.Marshal(resp)
	if err != nil {
		t.Fatal(err)
	}
	var gzBuf bytes.Buffer
	gw := gzip.NewWriter(&gzBuf)
	_, _ = gw.Write(raw)
	_ = gw.Close()
	gzBytes := gzBuf.Bytes()
	sum := sha256.Sum256(gzBytes)
	b64 := base64.StdEncoding.EncodeToString(gzBytes)

	var chunks []string
	for len(b64) > agent.MaxGuestChunkBase64Len {
		chunks = append(chunks, b64[:agent.MaxGuestChunkBase64Len])
		b64 = b64[agent.MaxGuestChunkBase64Len:]
	}
	chunks = append(chunks, b64)

	var out []string
	total := len(chunks)
	for i, ch := range chunks {
		crc := crc32.ChecksumIEEE([]byte(ch))
		out = append(out, fmt.Sprintf("SHOAL|1|%d|2026-12-26T00:00:00Z|DATA|-|OK|%s|%d/%d|%08x|%s", i+1, resp.ID, i, total, crc, ch))
	}
	out = append(out, fmt.Sprintf("SHOAL|1|%d|2026-12-26T00:00:00Z|RPC_DONE|100|OK|%s|%d|%s", total+1, resp.ID, total, hex.EncodeToString(sum[:])))
	return out
}

func TestGuestTokenSingleUseRevocationAndDualFallback(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	bmc := redfish.NewFake()
	ev := eventlog.NewMemoryStore(256)
	bs, err := blobstore.New(blobstore.Options{Dir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}

	var seenIDs sync.Map
	fakeSOL := newFakeDualSOL(func(written string, out chan string) {
		if idx := strings.Index(written, "SHOAL_RPC_PART|"); idx >= 0 {
			parts := strings.Split(strings.TrimSpace(written[idx:]), "|")
			if len(parts) >= 3 {
				reqID := parts[2]
				if _, loaded := seenIDs.LoadOrStore(reqID, true); loaded {
					return
				}
				resp := agent.GuestRPCResponse{ID: reqID, OK: true, ExitCode: 0, Stdout: "sol-fallback-ok"}
				lines := encodeSOLUplinkLines(t, resp)
				go func() {
					time.Sleep(10 * time.Millisecond)
					for _, ln := range lines {
						out <- ln
					}
				}()
			}
		}
	})

	k, err := NewKernel(KernelOptions{
		Events:           ev,
		Blobs:            bs,
		GuestTransport:   "dual",
		GuestPollTimeout: 5 * time.Second,
		DualHTTPSGrace:   200 * time.Millisecond,
		NewBMC: func(redfish.Config) (redfish.BMC, error) {
			return bmc, nil
		},
		NewSOLTransport: func(models.WatchSession) sol.Transport {
			return fakeSOL
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	startRes, err := k.StartJob(ctx, StartJobInput{
		DeviceID:         "node-dual",
		BMCEndpoint:      "http://bmc.local",
		Intent:           "test dual transport",
		AllowDisruptive:  true,
		AllowDestructive: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	jobID := startRes.Job.ID

	k.mu.Lock()
	gtok := k.mintGuestBootstrapTokenLocked(jobID, "node-dual", "dual", false)
	if j := k.jobs[jobID]; j != nil {
		j.GuestTransport = "dual"
	}
	k.mu.Unlock()

	ready, err := k.GuestSessionReady(ctx, gtok, agent.GuestHello{OS: "linux", Arch: "amd64"})
	if err != nil {
		t.Fatalf("GuestSessionReady: %v", err)
	}
	if !strings.HasPrefix(ready.SessionToken, "gsess_") {
		t.Fatalf("expected gsess_ token, got %q", ready.SessionToken)
	}
	if _, err := k.GuestSessionReady(ctx, gtok, agent.GuestHello{OS: "linux", Arch: "amd64"}); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("expected burned gtok to fail with ErrUnauthorized, got %v", err)
	}

	k.mu.Lock()
	k.httpSessions[jobID].close()
	k.mu.Unlock()

	rpcResp, _, err := k.CallGuestRPC(ctx, jobID, agent.GuestRPCRequest{
		Method:  "exec",
		Command: "uname",
		Args:    []string{"-a"},
	}, false, "")
	if err != nil {
		t.Fatalf("expected SOL fallback RPC to succeed: %v", err)
	}
	if !rpcResp.OK || rpcResp.Stdout != "sol-fallback-ok" {
		t.Fatalf("unexpected fallback response: %+v", rpcResp)
	}

	since, err := ev.Since(ctx, eventlog.SinceFilter{JobID: jobID, Types: []string{"guest.transport_fallback"}})
	if err != nil || len(since.Events) == 0 {
		t.Fatalf("expected guest.transport_fallback event, got %+v err=%v", since.Events, err)
	}

	if _, err := k.CancelJob(ctx, jobID, "done"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := k.PollGuestRPC(ctx, ready.SessionToken, 100*time.Millisecond); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("expected revoked gsess after cancel, got %v", err)
	}
}

func TestIPXEBindingLookupAndCrossJobBlobIsolation(t *testing.T) {
	ctx := context.Background()
	bs, err := blobstore.New(blobstore.Options{Dir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	k, err := NewKernel(KernelOptions{
		Blobs:      bs,
		ISOBaseURL: "https://10.0.10.5:8088/iso",
		NewBMC: func(redfish.Config) (redfish.BMC, error) {
			return redfish.NewFake(), nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	j1, err := k.StartJob(ctx, StartJobInput{DeviceID: "n1", BMCEndpoint: "http://bmc1", Intent: "j1", AllowDisruptive: true})
	if err != nil {
		t.Fatal(err)
	}
	j2, err := k.StartJob(ctx, StartJobInput{DeviceID: "n2", BMCEndpoint: "http://bmc2", Intent: "j2", AllowDisruptive: true})
	if err != nil {
		t.Fatal(err)
	}

	secBlob, err := k.BlobPut(ctx, j1.Job.ID, "secret.txt", []byte("topsecret"), true)
	if err != nil {
		t.Fatal(err)
	}

	k.mu.Lock()
	gtok2 := k.mintGuestBootstrapTokenLocked(j2.Job.ID, "n2", "https", false)
	k.ipxeBindings[j2.Job.ID] = &ipxeBootBinding{
		jobID:          j2.Job.ID,
		deviceID:       "n2",
		uuid:           "11111111-2222-3333-4444-555555555555",
		macs:           []string{"aa:bb:cc:dd:ee:01"},
		bootstrapToken: gtok2,
		transport:      "https",
		expiresAt:      time.Now().UTC().Add(time.Minute),
	}
	k.mu.Unlock()

	if cfg, ok := k.LookupIPXEBoot("AA-BB-CC-DD-EE-01", ""); !ok || cfg.JobID != j2.Job.ID || cfg.GuestBaseURL != "https://10.0.10.5:8088" {
		t.Fatalf("expected iPXE match by MAC, got ok=%v cfg=%+v", ok, cfg)
	}
	if cfg, ok := k.LookupIPXEBoot("", "11111111-2222-3333-4444-555555555555"); !ok || cfg.JobID != j2.Job.ID {
		t.Fatalf("expected iPXE match by UUID, got ok=%v cfg=%+v", ok, cfg)
	}
	if _, ok := k.LookupIPXEBoot("00:11:22:33:44:55", ""); ok {
		t.Fatal("expected unmatched MAC to return false")
	}

	ready2, err := k.GuestSessionReady(ctx, gtok2, agent.GuestHello{OS: "linux", Arch: "amd64"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := k.ResolveGuestBlob(ready2.SessionToken, secBlob.ID); !errors.Is(err, ErrPolicyBlocked) {
		t.Fatalf("expected cross-job secret RAM blob to be blocked, got %v", err)
	}
	if _, err := k.UploadGuestBlob(ctx, ready2.SessionToken, "../evil", "a.bin", io.NopCloser(strings.NewReader("x")), 100); !errors.Is(err, ErrValidation) {
		t.Fatalf("expected invalid upload_id rejection, got %v", err)
	}
}

func TestVerifyInbandRoutesOverHTTPS(t *testing.T) {
	ctx := t.Context()
	ev := eventlog.NewMemoryStore(64)
	bs, err := blobstore.New(blobstore.Options{Dir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	k, err := NewKernel(KernelOptions{
		Events: ev,
		Blobs:  bs,
		NewBMC: func(redfish.Config) (redfish.BMC, error) {
			return redfish.NewFake(), nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	started, err := k.StartJob(ctx, StartJobInput{
		DeviceID:        "n-https",
		BMCEndpoint:     "http://bmc",
		Intent:          "verify inband over https",
		AllowDisruptive: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	jobID := started.Job.ID
	k.mu.Lock()
	gtok := k.mintGuestBootstrapTokenLocked(jobID, "n-https", string(agent.TransportHTTPS), false)
	k.jobs[jobID].GuestTransport = string(agent.TransportHTTPS)
	k.mu.Unlock()

	ready, err := k.GuestSessionReady(ctx, gtok, agent.GuestHello{OS: "linux", Arch: "amd64"})
	if err != nil {
		t.Fatal(err)
	}

	done := make(chan error, 1)
	go func() {
		req, ok, perr := k.PollGuestRPC(ctx, ready.SessionToken, 2*time.Second)
		if perr != nil {
			done <- perr
			return
		}
		if !ok || req.Method != "inband_check" {
			done <- errors.New("expected inband_check RPC over HTTPS")
			return
		}
		done <- k.SubmitGuestRPCResult(ctx, ready.SessionToken, req.ID, agent.GuestRPCResponse{
			ID:       req.ID,
			OK:       true,
			ExitCode: 0,
			CheckResults: []agent.InbandCheckResult{
				{Kind: "file_exists", Target: "/mnt/cidata/user-data", Passed: true, Detail: "ok"},
			},
		})
	}()

	assertion, err := k.VerifyInband(ctx, jobID, []agent.InbandCheckSpec{
		{Kind: "file_exists", Path: "/mnt/cidata/user-data"},
	}, "")
	if err != nil {
		t.Fatalf("VerifyInband over HTTPS failed: %v", err)
	}
	if !assertion.Passed {
		t.Fatalf("expected passed assertion, got %+v", assertion)
	}
	if err := <-done; err != nil {
		t.Fatalf("HTTPS guest worker error: %v", err)
	}
	since, err := ev.Since(ctx, eventlog.SinceFilter{JobID: jobID, Types: []string{"guest.rpc_completed"}})
	if err != nil || len(since.Events) != 1 || since.Events[0].Data["transport"] != "https" {
		t.Fatalf("expected 1 HTTPS guest.rpc_completed event, got %+v err=%v", since.Events, err)
	}
}
