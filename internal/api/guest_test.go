// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mattcburns/shoal/internal/agent"
	"github.com/mattcburns/shoal/internal/common/blobstore"
	"github.com/mattcburns/shoal/internal/common/config"
	"github.com/mattcburns/shoal/internal/common/eventlog"
	"github.com/mattcburns/shoal/internal/common/redfish"
	"github.com/mattcburns/shoal/internal/primitives"
)

func newGuestTestEnv(t *testing.T) (*primitives.Kernel, *httptest.Server, *blobstore.Store) {
	t.Helper()
	isoDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(isoDir, "local-os.img"), []byte("0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZ"), 0o644); err != nil {
		t.Fatalf("write local iso: %v", err)
	}
	bs, err := blobstore.New(blobstore.Options{
		Dir:    t.TempDir(),
		ISODir: isoDir,
	})
	if err != nil {
		t.Fatalf("blobstore.New: %v", err)
	}
	fakeBMC := &redfish.Fake{
		Systems: []redfish.SystemInfo{{ID: "1", PowerState: "On"}},
		Boot:    map[string]redfish.BootInfo{"1": {OverrideEnabled: "Disabled", OverrideTarget: "None"}},
		Media:   map[string]redfish.VirtualMedia{"/redfish/v1/Managers/1/VirtualMedia/CD": {URI: "/redfish/v1/Managers/1/VirtualMedia/CD", Inserted: false}},
	}
	k, err := primitives.NewKernel(primitives.KernelOptions{
		JobsDir: t.TempDir(),
		Events:  eventlog.NewMemoryStore(256),
		Blobs:   bs,
		NewBMC: func(redfish.Config) (redfish.BMC, error) {
			return fakeBMC, nil
		},
	})
	if err != nil {
		t.Fatalf("NewKernel: %v", err)
	}
	srv := New(config.Config{APIToken: "op-secret-token"}, slog.Default()).WithPrimitives(k)
	ts := httptest.NewServer(srv.Handler())
	return k, ts, bs
}

func doGuestReq(t *testing.T, method, url, token string, body []byte, extraHeaders map[string]string) *http.Response {
	t.Helper()
	var rdr io.Reader
	if body != nil {
		rdr = bytes.NewReader(body)
	}
	req, err := http.NewRequest(method, url, rdr)
	if err != nil {
		t.Fatalf("NewRequest %s %s: %v", method, url, err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range extraHeaders {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("Do %s %s: %v", method, url, err)
	}
	return resp
}

func TestGuestEndpointsReadyPollResultAndRevocation(t *testing.T) {
	ctx := context.Background()
	k, ts, _ := newGuestTestEnv(t)
	defer ts.Close()

	started, err := k.StartJob(ctx, primitives.StartJobInput{
		DeviceID:        "dev-guest-api",
		BMCEndpoint:     "https://192.0.2.10",
		BMCUsername:     "admin",
		BMCPassword:     "pass",
		Intent:          "inspect",
		AllowDisruptive: true,
	})
	if err != nil {
		t.Fatalf("StartJob: %v", err)
	}
	jobID := started.Job.ID
	defer k.GuestBroker().RevokeJob(jobID)

	gtok, err := k.GuestBroker().MintBootstrap(jobID, "dev-guest-api", 5*time.Minute)
	if err != nil {
		t.Fatalf("MintBootstrap: %v", err)
	}

	// 1. Oversized /v1/guest/ready body -> 413
	bigBody := append([]byte(`{"hostname":"`), bytes.Repeat([]byte("a"), maxGuestReadyBodyBytes+10)...)
	bigBody = append(bigBody, []byte(`"}`)...)
	resp := doGuestReq(t, http.MethodPost, ts.URL+"/v1/guest/ready", gtok, bigBody, nil)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized ready: want 413, got %d", resp.StatusCode)
	}

	// 2. Valid /v1/guest/ready -> 200 + gsess_ token
	helloBytes, _ := json.Marshal(agent.GuestHello{
		OS:           "linux",
		Arch:         "amd64",
		Hostname:     "shoal-live-test",
		HardwareTags: []string{"pci:15b3:1017"},
	})
	resp = doGuestReq(t, http.MethodPost, ts.URL+"/v1/guest/ready", gtok, helloBytes, nil)
	var readyOut struct {
		SessionToken string `json:"session_token"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&readyOut); err != nil {
		_ = resp.Body.Close()
		t.Fatalf("decode ready response: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.HasPrefix(readyOut.SessionToken, "gsess_") {
		t.Fatalf("ready failed: status=%d token=%q", resp.StatusCode, readyOut.SessionToken)
	}
	sessTok := readyOut.SessionToken

	// 3. Replaying single-use gtok_ -> 401
	resp = doGuestReq(t, http.MethodPost, ts.URL+"/v1/guest/ready", gtok, helloBytes, nil)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("replayed gtok_: want 401, got %d", resp.StatusCode)
	}

	// 4. Invalid wait query param on /v1/guest/poll -> 400
	resp = doGuestReq(t, http.MethodGet, ts.URL+"/v1/guest/poll?wait=notaduration", sessTok, nil, nil)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("bad wait param: want 400, got %d", resp.StatusCode)
	}

	// 5. Idle /v1/guest/poll?wait=1s -> 204 No Content
	resp = doGuestReq(t, http.MethodGet, ts.URL+"/v1/guest/poll?wait=1s", sessTok, nil, nil)
	bodyBytes, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent || len(bodyBytes) != 0 {
		t.Fatalf("idle poll: want 204 empty, got %d body=%q", resp.StatusCode, string(bodyBytes))
	}

	// 6. Full RPC round-trip: CallRPC enqueues -> guest polls 200 -> guest posts mismatched ID (400) ->
	//    guest posts unknown ID (404) -> guest posts matching ID (200) -> CallRPC returns result.
	rpcDone := make(chan struct {
		resp agent.GuestRPCResponse
		err  error
	}, 1)
	go func() {
		r, rerr := k.GuestBroker().CallRPC(ctx, jobID, agent.GuestRPCRequest{
			Method:  "exec",
			Command: "uname",
			Args:    []string{"-r"},
		})
		rpcDone <- struct {
			resp agent.GuestRPCResponse
			err  error
		}{resp: r, err: rerr}
	}()

	resp = doGuestReq(t, http.MethodGet, ts.URL+"/v1/guest/poll?wait=5s", sessTok, nil, nil)
	var polledReq agent.GuestRPCRequest
	if err := json.NewDecoder(resp.Body).Decode(&polledReq); err != nil {
		_ = resp.Body.Close()
		t.Fatalf("decode polled req: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || polledReq.Method != "exec" || polledReq.ID == "" {
		t.Fatalf("unexpected polled req: status=%d req=%+v", resp.StatusCode, polledReq)
	}

	// Mismatched response ID vs path ID -> 400
	badIDBytes, _ := json.Marshal(agent.GuestRPCResponse{ID: "wrong-id", OK: true})
	resp = doGuestReq(t, http.MethodPost, ts.URL+"/v1/guest/rpc/"+polledReq.ID+"/result", sessTok, badIDBytes, nil)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("mismatched rpc id: want 400, got %d", resp.StatusCode)
	}

	// Unknown RPC ID -> 404
	unknownBytes, _ := json.Marshal(agent.GuestRPCResponse{ID: "rpc_unknown", OK: true})
	resp = doGuestReq(t, http.MethodPost, ts.URL+"/v1/guest/rpc/rpc_unknown/result", sessTok, unknownBytes, nil)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("unknown rpc id: want 404, got %d", resp.StatusCode)
	}

	// Matching RPC result -> 200
	okBytes, _ := json.Marshal(agent.GuestRPCResponse{
		ID:       polledReq.ID,
		OK:       true,
		ExitCode: 0,
		Stdout:   "6.8.0-shoal\n",
	})
	resp = doGuestReq(t, http.MethodPost, ts.URL+"/v1/guest/rpc/"+polledReq.ID+"/result", sessTok, okBytes, nil)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("submit result: want 200, got %d", resp.StatusCode)
	}

	select {
	case out := <-rpcDone:
		if out.err != nil || !out.resp.OK || out.resp.Stdout != "6.8.0-shoal\n" {
			t.Fatalf("CallRPC outcome mismatch: resp=%+v err=%v", out.resp, out.err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for CallRPC completion")
	}

	// 7. Complete job -> session token immediately revoked -> poll/result/blobs return 401.
	if _, err := k.VerifyBMCHygiene(ctx, jobID); err != nil {
		t.Fatalf("VerifyBMCHygiene: %v", err)
	}
	if _, err := k.CompleteJob(ctx, jobID, "done", false); err != nil {
		t.Fatalf("CompleteJob: %v", err)
	}
	resp = doGuestReq(t, http.MethodGet, ts.URL+"/v1/guest/poll?wait=1s", sessTok, nil, nil)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("poll after CompleteJob: want 401, got %d", resp.StatusCode)
	}
	resp = doGuestReq(t, http.MethodPost, ts.URL+"/v1/guest/rpc/"+polledReq.ID+"/result", sessTok, okBytes, nil)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("result after CompleteJob: want 401, got %d", resp.StatusCode)
	}
}

func TestGuestBlobIsolationAndRangeReads(t *testing.T) {
	ctx := context.Background()
	k, ts, bs := newGuestTestEnv(t)
	defer ts.Close()

	jobA, err := k.StartJob(ctx, primitives.StartJobInput{
		DeviceID:    "dev-blob-a",
		BMCEndpoint: "https://192.0.2.11",
		BMCUsername: "admin",
		BMCPassword: "pass",
		Intent:      "deploy",
	})
	if err != nil {
		t.Fatalf("StartJob A: %v", err)
	}
	jobB, err := k.StartJob(ctx, primitives.StartJobInput{
		DeviceID:    "dev-blob-b",
		BMCEndpoint: "https://192.0.2.12",
		BMCUsername: "admin",
		BMCPassword: "pass",
		Intent:      "deploy",
	})
	if err != nil {
		t.Fatalf("StartJob B: %v", err)
	}
	defer k.GuestBroker().RevokeJob(jobA.Job.ID)
	defer k.GuestBroker().RevokeJob(jobB.Job.ID)

	// Mint & exchange sessions for Job A and Job B.
	mintSession := func(jobID, devID string) string {
		gtok, err := k.GuestBroker().MintBootstrap(jobID, devID, 5*time.Minute)
		if err != nil {
			t.Fatalf("MintBootstrap %s: %v", jobID, err)
		}
		_, _, sessTok, err := k.GuestBroker().ExchangeReady(ctx, gtok, agent.GuestHello{Hostname: devID})
		if err != nil {
			t.Fatalf("ExchangeReady %s: %v", jobID, err)
		}
		return sessTok
	}
	sessA := mintSession(jobA.Job.ID, "dev-blob-a")
	sessB := mintSession(jobB.Job.ID, "dev-blob-b")

	// Blobs pinned to Job A: CAS disk blob, RAM secret blob, local ISO blob.
	casPayload := []byte("ABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789")
	casA, err := k.BlobPut(ctx, jobA.Job.ID, "disk.img", casPayload, false)
	if err != nil {
		t.Fatalf("BlobPut CAS A: %v", err)
	}
	ramPayload := []byte("top-secret-for-job-a-only")
	ramA, err := k.BlobPut(ctx, jobA.Job.ID, "seed.cfg", ramPayload, true)
	if err != nil {
		t.Fatalf("BlobPut RAM A: %v", err)
	}
	localA, err := k.BlobFetch(ctx, jobA.Job.ID, "local-os.img", "", "")
	if err != nil {
		t.Fatalf("BlobFetch local A: %v", err)
	}
	// Unpinned global blob (no jobID).
	unpinned, err := bs.Put(ctx, blobstore.PutRequest{Filename: "unpinned.bin", Data: []byte("unpinned")})
	if err != nil {
		t.Fatalf("bs.Put unpinned: %v", err)
	}

	// 1. Job A fetches full CAS blob -> 200 with exact bytes & Content-Length.
	resp := doGuestReq(t, http.MethodGet, ts.URL+"/v1/guest/blobs/"+casA.ID, sessA, nil, nil)
	got, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !bytes.Equal(got, casPayload) {
		t.Fatalf("Job A full CAS read: status=%d got=%q", resp.StatusCode, string(got))
	}

	// 2. Job A Range read on CAS disk blob -> 206 Partial Content.
	resp = doGuestReq(t, http.MethodGet, ts.URL+"/v1/guest/blobs/"+casA.ID, sessA, nil, map[string]string{
		"Range": "bytes=5-14",
	})
	got, _ = io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusPartialContent || string(got) != "FGHIJKLMNO" {
		t.Fatalf("Job A CAS Range read: status=%d got=%q", resp.StatusCode, string(got))
	}

	// 3. Job A Range read on local ISO blob -> 206 Partial Content.
	resp = doGuestReq(t, http.MethodGet, ts.URL+"/v1/guest/blobs/"+localA.ID, sessA, nil, map[string]string{
		"Range": "bytes=0-9",
	})
	got, _ = io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusPartialContent || string(got) != "0123456789" {
		t.Fatalf("Job A local Range read: status=%d got=%q", resp.StatusCode, string(got))
	}

	// 4. Job A reads its own RAM blob -> 200.
	resp = doGuestReq(t, http.MethodGet, ts.URL+"/v1/guest/blobs/"+ramA.ID, sessA, nil, nil)
	got, _ = io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !bytes.Equal(got, ramPayload) {
		t.Fatalf("Job A own RAM read: status=%d got=%q", resp.StatusCode, string(got))
	}

	// 5. Cross-job isolation: Job B must NOT read Job A's CAS, RAM secret, local, or unpinned blobs -> 403.
	for _, id := range []string{casA.ID, ramA.ID, localA.ID, unpinned.ID, "sha256:nonexistent"} {
		resp = doGuestReq(t, http.MethodGet, ts.URL+"/v1/guest/blobs/"+id, sessB, nil, nil)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusForbidden {
			t.Fatalf("Job B accessing %q: want 403, got %d", id, resp.StatusCode)
		}
	}

	// 6. Job A also cannot read unpinned global blob -> 403.
	resp = doGuestReq(t, http.MethodGet, ts.URL+"/v1/guest/blobs/"+unpinned.ID, sessA, nil, nil)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("Job A accessing unpinned blob: want 403, got %d", resp.StatusCode)
	}

	// 7. Defense-in-depth: even if Job A's RAM secret blob were somehow pinned to Job B,
	//    Job B must still be rejected because Meta.JobID != jobB.
	bs.Pin(jobB.Job.ID, ramA.ID)
	resp = doGuestReq(t, http.MethodGet, ts.URL+"/v1/guest/blobs/"+ramA.ID, sessB, nil, nil)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("Job B accessing Job A RAM secret even if pinned: want 403, got %d", resp.StatusCode)
	}
}
