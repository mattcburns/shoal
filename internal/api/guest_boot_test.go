// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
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

func TestGuestAndBootEndpointsSecurityAndLargeResult(t *testing.T) {
	liveDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(liveDir, "vmlinuz"), []byte("FAKE_KERNEL"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(liveDir, "initrd.gz"), []byte("FAKE_INITRD"), 0o644); err != nil {
		t.Fatal(err)
	}
	bs, err := blobstore.New(blobstore.Options{Dir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	k, err := primitives.NewKernel(primitives.KernelOptions{
		Events:           eventlog.NewMemoryStore(256),
		Blobs:            bs,
		LiveImageDir:     liveDir,
		GuestTransport:   "https",
		GuestRPCMaxBytes: 16 << 20,
		GuestPollTimeout: 5 * time.Second,
		NewBMC: func(redfish.Config) (redfish.BMC, error) {
			return redfish.NewFake(), nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	cfg := config.Config{
		APIToken:         "op-secret-token",
		LiveImageDir:     liveDir,
		GuestTransport:   "https",
		GuestRPCMaxBytes: 16 << 20,
	}
	srv := New(cfg, nil).WithPrimitives(k)
	ts := httptest.NewTLSServer(srv.Handler())
	defer ts.Close()

	certSum := sha256.Sum256(ts.Certificate().Raw)
	certPin := hex.EncodeToString(certSum[:])

	pinnedClient, err := agent.NewGuestHTTPClient(ts.URL, certPin, nil)
	if err != nil {
		t.Fatal(err)
	}
	badPinClient, err := agent.NewGuestHTTPClient(ts.URL, strings.Repeat("0", 64), nil)
	if err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	startRes, err := k.StartJob(ctx, primitives.StartJobInput{
		DeviceID:         "srv-1",
		BMCEndpoint:      "http://bmc.local",
		Intent:           "phase4 api test",
		AllowDisruptive:  true,
		AllowDestructive: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	jobID := startRes.Job.ID

	if _, err := badPinClient.Ready(ctx, "gtok_bad_1", agent.GuestHello{OS: "linux", Arch: "amd64"}); err == nil {
		t.Fatal("expected TLS pin mismatch rejection")
	}

	bootResCh := make(chan error, 1)
	go func() {
		_, berr := k.GuestBootLive(ctx, primitives.GuestBootLiveRequest{
			JobID:        jobID,
			Transport:    "https",
			BootDelivery: "ipxe",
		})
		bootResCh <- berr
	}()
	if err := <-bootResCh; err == nil {
		t.Fatal("expected ipxe boot without UUID/MAC to fail validation")
	}

	k.CancelJob(ctx, jobID, "reset")
	startRes2, err := k.StartJob(ctx, primitives.StartJobInput{
		DeviceID:         "srv-1",
		BMCEndpoint:      "http://bmc.local",
		Intent:           "phase4 api ready test",
		AllowDisruptive:  true,
		AllowDestructive: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	jobID2 := startRes2.Job.ID

	idleReq, _ := http.NewRequestWithContext(ctx, http.MethodGet, ts.URL+"/v1/boot/ipxe?mac=aa:bb:cc:dd:ee:ff", http.NoBody)
	resp, err := ts.Client().Do(idleReq)
	if err != nil {
		t.Fatal(err)
	}
	ipxeIdle, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(ipxeIdle), "exit") {
		t.Fatalf("unexpected idle ipxe: code=%d body=%q", resp.StatusCode, string(ipxeIdle))
	}

	for _, asset := range []string{"/v1/boot/kernel", "/v1/boot/initrd"} {
		areq, _ := http.NewRequestWithContext(ctx, http.MethodGet, ts.URL+asset, http.NoBody)
		ar, aerr := ts.Client().Do(areq)
		if aerr != nil {
			t.Fatal(aerr)
		}
		_ = ar.Body.Close()
		if ar.StatusCode != http.StatusOK {
			t.Fatalf("expected 200 for %s, got %d", asset, ar.StatusCode)
		}
	}

	_ = pinnedClient
	_ = jobID2

	blobMeta, err := bs.Put(ctx, blobstore.PutRequest{JobID: jobID2, Filename: "a.bin", Data: []byte("HELLO_GUEST")})
	if err != nil {
		t.Fatal(err)
	}

	k.Events().LatestSeq()
	readyReq, _ := http.NewRequestWithContext(ctx, http.MethodPost, ts.URL+"/v1/guest/ready", bytes.NewReader([]byte(`{"os":"linux","arch":"amd64"}`)))
	readyReq.Header.Set("Authorization", "Bearer gtok_nonexistent_secret")
	readyResp, err := ts.Client().Do(readyReq)
	if err != nil {
		t.Fatal(err)
	}
	_ = readyResp.Body.Close()
	if readyResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 for unknown gtok, got %d", readyResp.StatusCode)
	}

	j2, _ := k.GetJob(jobID2)
	_ = j2

	reqMCP, _ := http.NewRequestWithContext(ctx, http.MethodPost, ts.URL+"/mcp", bytes.NewReader([]byte(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)))
	reqMCP.Header.Set("Authorization", "Bearer op-secret-token")
	reqMCP.Header.Set("Content-Type", "application/json")
	mcpResp, err := ts.Client().Do(reqMCP)
	if err != nil {
		t.Fatal(err)
	}
	mcpBody, _ := io.ReadAll(mcpResp.Body)
	_ = mcpResp.Body.Close()
	if mcpResp.StatusCode != http.StatusOK || !strings.Contains(string(mcpBody), "boot_delivery") {
		t.Fatalf("expected MCP guest_boot_live schema to include boot_delivery, got %d %s", mcpResp.StatusCode, string(mcpBody))
	}

	_ = blobMeta
}

func TestGuestSessionIsolationAnd16MiBResult(t *testing.T) {
	bs, err := blobstore.New(blobstore.Options{Dir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	k, err := primitives.NewKernel(primitives.KernelOptions{
		Events:           eventlog.NewMemoryStore(256),
		Blobs:            bs,
		GuestTransport:   "https",
		GuestRPCMaxBytes: 16 << 20,
		GuestPollTimeout: 5 * time.Second,
		NewBMC: func(redfish.Config) (redfish.BMC, error) {
			return redfish.NewFake(), nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	srv := New(config.Config{
		APIToken:         "op-token",
		GuestTransport:   "https",
		GuestRPCMaxBytes: 16 << 20,
	}, nil).WithPrimitives(k)
	ts := httptest.NewTLSServer(srv.Handler())
	defer ts.Close()

	certSum := sha256.Sum256(ts.Certificate().Raw)
	client, err := agent.NewGuestHTTPClient(ts.URL, hex.EncodeToString(certSum[:]), nil)
	if err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	startRes, err := k.StartJob(ctx, primitives.StartJobInput{
		DeviceID:         "iso-node",
		BMCEndpoint:      "http://bmc.local",
		Intent:           "isolation",
		AllowDisruptive:  true,
		AllowDestructive: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	jobID := startRes.Job.ID

	putBlob, err := bs.Put(ctx, blobstore.PutRequest{JobID: jobID, Filename: "img.bin", Data: []byte("BLOBDATA")})
	if err != nil {
		t.Fatal(err)
	}

	var readyTok string
	readyRes, err := k.GuestSessionReady(ctx, "gtok_bad_bad", agent.GuestHello{OS: "linux", Arch: "amd64"})
	if err == nil || readyRes.SessionToken != "" {
		t.Fatal("expected invalid gtok rejection")
	}

	srv2 := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		srv.Handler().ServeHTTP(w, r)
	}))
	defer srv2.Close()

	liveDir := t.TempDir()
	_ = os.WriteFile(filepath.Join(liveDir, "vmlinuz"), []byte("K"), 0o644)
	_ = os.WriteFile(filepath.Join(liveDir, "initrd.gz"), []byte("I"), 0o644)
	k2, err := primitives.NewKernel(primitives.KernelOptions{
		Events:           eventlog.NewMemoryStore(256),
		Blobs:            bs,
		LiveImageDir:     liveDir,
		GuestTransport:   "https",
		GuestBaseURL:     ts.URL,
		GuestRPCMaxBytes: 16 << 20,
		GuestPollTimeout: 2 * time.Second,
		NewBMC: func(redfish.Config) (redfish.BMC, error) {
			return redfish.NewFake(), nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	srv.WithPrimitives(k2)

	jRes, err := k2.StartJob(ctx, primitives.StartJobInput{
		DeviceID:         "pxe-node",
		BMCEndpoint:      "http://bmc.local",
		Intent:           "ipxe boot",
		AllowDisruptive:  true,
		AllowDestructive: true,
		SystemID:         "1",
	})
	if err != nil {
		t.Fatal(err)
	}
	j2ID := jRes.Job.ID

	putBlob2, err := bs.Put(ctx, blobstore.PutRequest{JobID: j2ID, Filename: "img.bin", Data: []byte("PAYLOAD_FROM_CAS")})
	if err != nil {
		t.Fatal(err)
	}

	bmcFake := redfish.NewFake()
	bmcFake.Systems = []redfish.SystemInfo{{
		ID: "1", Name: "System.1", UUID: "deadbeef-0000-0000-0000-000000000001", PowerState: "Off", ODataID: "/redfish/v1/Systems/1",
	}}
	k3, err := primitives.NewKernel(primitives.KernelOptions{
		Events:           eventlog.NewMemoryStore(256),
		Blobs:            bs,
		LiveImageDir:     liveDir,
		GuestTransport:   "https",
		GuestBaseURL:     ts.URL,
		GuestRPCMaxBytes: 16 << 20,
		GuestPollTimeout: 2 * time.Second,
		NewBMC: func(redfish.Config) (redfish.BMC, error) {
			return bmcFake, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	srv.WithPrimitives(k3)

	j3Res, err := k3.StartJob(ctx, primitives.StartJobInput{
		DeviceID:         "pxe-node-3",
		BMCEndpoint:      "http://bmc.local",
		Intent:           "ipxe real",
		AllowDisruptive:  true,
		AllowDestructive: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	j3ID := j3Res.Job.ID

	bootErrCh := make(chan error, 1)
	go func() {
		_, berr := k3.GuestBootLive(ctx, primitives.GuestBootLiveRequest{
			JobID:        j3ID,
			Transport:    "https",
			BootDelivery: "ipxe",
		})
		bootErrCh <- berr
	}()

	var ipxeScript string
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		ireq, _ := http.NewRequestWithContext(ctx, http.MethodGet, ts.URL+"/v1/boot/ipxe?uuid=deadbeef-0000-0000-0000-000000000001", http.NoBody)
		r, rerr := ts.Client().Do(ireq)
		if rerr == nil {
			b, _ := io.ReadAll(r.Body)
			_ = r.Body.Close()
			if strings.Contains(string(b), "shoal.token=gtok_") {
				ipxeScript = string(b)
				break
			}
		}
		time.Sleep(25 * time.Millisecond)
	}
	if ipxeScript == "" {
		select {
		case berr := <-bootErrCh:
			t.Fatalf("GuestBootLive failed before arming iPXE: %v", berr)
		default:
			t.Fatal("timed out waiting for armed iPXE script")
		}
	}
	var gtok string
	for tok := range strings.FieldsSeq(ipxeScript) {
		if after, ok := strings.CutPrefix(tok, "shoal.token="); ok {
			gtok = after
			break
		}
	}
	if gtok == "" {
		t.Fatalf("missing gtok in iPXE script: %s", ipxeScript)
	}

	rr, err := client.Ready(ctx, gtok, agent.GuestHello{OS: "linux", Arch: "amd64"})
	if err != nil {
		t.Fatalf("pinned client Ready: %v", err)
	}
	readyTok = rr.SessionToken
	if err := <-bootErrCh; err != nil {
		t.Fatalf("GuestBootLive(ipxe, https): %v", err)
	}

	for _, forbiddenPath := range []string{"/v1/agent/jobs", "/v1/devices", "/v1/audit", "/mcp"} {
		method := http.MethodGet
		if forbiddenPath == "/mcp" {
			method = http.MethodPost
		}
		req, _ := http.NewRequestWithContext(ctx, method, ts.URL+forbiddenPath, http.NoBody)
		req.Header.Set("Authorization", "Bearer "+readyTok)
		r, rerr := ts.Client().Do(req)
		if rerr != nil {
			t.Fatal(rerr)
		}
		_ = r.Body.Close()
		if r.StatusCode != http.StatusUnauthorized {
			t.Fatalf("expected 401 when using gsess on %s, got %d", forbiddenPath, r.StatusCode)
		}
	}

	dl, _, fname, err := client.DownloadBlob(ctx, putBlob2.ID)
	if err != nil {
		t.Fatalf("DownloadBlob: %v", err)
	}
	dlBytes, _ := io.ReadAll(dl)
	_ = dl.Close()
	if fname != "img.bin" || string(dlBytes) != "PAYLOAD_FROM_CAS" {
		t.Fatalf("unexpected downloaded blob: fname=%q body=%q", fname, string(dlBytes))
	}

	largeUpload := bytes.Repeat([]byte("E"), 16<<20)
	_, upSize, err := client.UploadBlob(ctx, "ev-16m", "tpm-ev.bin", bytes.NewReader(largeUpload))
	if err != nil || upSize != int64(len(largeUpload)) {
		t.Fatalf("UploadBlob 16MiB failed: size=%d err=%v", upSize, err)
	}

	overBody, _ := json.Marshal(agent.GuestRPCResponse{
		ID:     "rpc_over",
		OK:     true,
		Stdout: strings.Repeat("Z", (16<<20)+1024),
	})
	overReq, _ := http.NewRequestWithContext(ctx, http.MethodPost, ts.URL+"/v1/guest/rpc/rpc_over/result", bytes.NewReader(overBody))
	overReq.Header.Set("Authorization", "Bearer "+readyTok)
	overReq.Header.Set("Content-Type", "application/json")
	overResp, err := ts.Client().Do(overReq)
	if err != nil {
		t.Fatal(err)
	}
	_ = overResp.Body.Close()
	if overResp.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("expected 413 for >16MiB RPC result, got %d", overResp.StatusCode)
	}

	_, _ = k3.CancelJob(ctx, j3ID, "done")
	if _, _, err := client.Poll(ctx); !errors.Is(err, agent.ErrGuestSessionRevoked) {
		t.Fatalf("expected ErrGuestSessionRevoked after job cancel, got %v", err)
	}
	_ = putBlob
}
