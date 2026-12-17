// SPDX-License-Identifier: AGPL-3.0-or-later

package agent_test

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mattcburns/shoal/internal/agent"
	"github.com/mattcburns/shoal/internal/observe/sol"
)

func TestGuestDaemonRoundTripExecStreamPutGetAndNackRetransmit(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// Full-duplex pipe pair: hostW -> guestIn, guestOut -> hostR
	guestInR, hostW := io.Pipe()
	hostR, guestOutW := io.Pipe()

	dir := t.TempDir()
	gd := &agent.GuestDaemon{
		In:                guestInR,
		Emitter:           agent.NewEmitter(guestOutW),
		WorkDir:           filepath.Join(dir, "work"),
		CDROMDir:          dir,
		LinePace:          0,
		HeartbeatInterval: time.Hour,
	}
	go func() {
		_ = gd.Serve(ctx)
		_ = guestOutW.Close()
	}()

	sc := bufio.NewScanner(hostR)
	// 1. Expect GUEST_READY marker on startup.
	if !sc.Scan() {
		t.Fatalf("expected GUEST_READY line")
	}
	m, ok := sol.ParseLine(sc.Text())
	if !ok || m.Phase != "GUEST_READY" {
		t.Fatalf("unexpected startup marker: %q", sc.Text())
	}

	callRPC := func(req agent.GuestRPCRequest, dropChunkZeroOnce bool) agent.GuestRPCResponse {
		t.Helper()
		lines, err := agent.EncodeDownlinkRPC(req)
		if err != nil {
			t.Fatalf("EncodeDownlinkRPC: %v", err)
		}
		for _, ln := range lines {
			if len(ln) >= 80 {
				t.Fatalf("downlink line exceeded 80 columns (%d): %s", len(ln), ln)
			}
			_, _ = io.WriteString(hostW, ln+"\n")
		}

		chunks := map[int]string{}
		dropped := false
		for sc.Scan() {
			raw := sc.Text()
			mk, ok := sol.ParseLine(raw)
			if !ok {
				continue
			}
			if (mk.Phase == "DATA" || mk.Phase == "RPC_DONE") && len(raw) > 120 {
				t.Fatalf("uplink %s line unexpectedly long (%d): %s", mk.Phase, len(raw), raw)
			}
			if mk.Phase == "DATA" {
				rID, idx, _, ch, ok := agent.ParseUplinkDataDetail(mk.Detail)
				if ok && rID == req.ID {
					if dropChunkZeroOnce && !dropped && idx == 0 {
						dropped = true
						continue // simulate corrupted/dropped UART line!
					}
					chunks[idx] = ch
				}
			} else if mk.Phase == "RPC_DONE" {
				rID, total, shaHex, ok := agent.ParseUplinkRPCDoneDetail(mk.Detail)
				if !ok || rID != req.ID {
					continue
				}
				if len(chunks) < total {
					// Request selective retransmit of missing chunk 0 via SHOAL_NACK!
					_, _ = io.WriteString(hostW, "SHOAL_NACK|"+req.ID+"|0\n")
					continue
				}
				ordered := make([]string, total)
				for i := 0; i < total; i++ {
					ordered[i] = chunks[i]
				}
				resp, err := agent.DecodeUplinkChunks(ordered, shaHex)
				if err != nil {
					t.Fatalf("DecodeUplinkChunks: %v", err)
				}
				return resp
			}
		}
		t.Fatalf("EOF waiting for RPC %s", req.ID)
		return agent.GuestRPCResponse{}
	}

	// 2. put_file + get_file (exercising SHOAL_NACK selective retransmit on get_file!).
	cfgPath := filepath.Join(dir, "etc", "netplan.yaml")
	wantContent := "network:\n  version: 2\n  ethernets:\n    eth0:\n      dhcp4: false\n"
	putResp := callRPC(agent.GuestRPCRequest{
		ID:            "r1",
		Method:        "put_file",
		Path:          cfgPath,
		ContentBase64: base64.StdEncoding.EncodeToString([]byte(wantContent)),
	}, false)
	if !putResp.OK || putResp.BytesWritten != int64(len(wantContent)) {
		t.Fatalf("put_file failed: %+v", putResp)
	}

	getResp := callRPC(agent.GuestRPCRequest{
		ID:     "r2",
		Method: "get_file",
		Path:   cfgPath,
	}, true /* drop chunk 0 and recover via SHOAL_NACK */)
	if !getResp.OK {
		t.Fatalf("get_file failed: %+v", getResp)
	}
	gotBytes, _ := base64.StdEncoding.DecodeString(getResp.ContentBase64)
	if string(gotBytes) != wantContent {
		t.Fatalf("get_file content = %q, want %q", string(gotBytes), wantContent)
	}

	// 3. exec command.
	execResp := callRPC(agent.GuestRPCRequest{
		ID:      "r3",
		Method:  "exec",
		Command: "sh",
		Args:    []string{"-c", "echo hello-from-guestd"},
	}, false)
	if !execResp.OK || strings.TrimSpace(execResp.Stdout) != "hello-from-guestd" {
		t.Fatalf("exec failed: %+v", execResp)
	}

	// 4. stream_image (.gz -> raw file).
	var gzBuf bytes.Buffer
	gw := gzip.NewWriter(&gzBuf)
	_, _ = gw.Write([]byte("RAW_DISK_IMAGE_BYTES_12345"))
	_ = gw.Close()
	srcGz := filepath.Join(dir, "os.raw.gz")
	dstRaw := filepath.Join(dir, "target.disk")
	_ = os.WriteFile(srcGz, gzBuf.Bytes(), 0o644)

	streamResp := callRPC(agent.GuestRPCRequest{
		ID:     "r4",
		Method: "stream_image",
		Source: srcGz,
		Target: dstRaw,
	}, false)
	if !streamResp.OK || streamResp.BytesWritten != 26 {
		t.Fatalf("stream_image failed: %+v", streamResp)
	}
	written, _ := os.ReadFile(dstRaw)
	if string(written) != "RAW_DISK_IMAGE_BYTES_12345" {
		t.Fatalf("target disk = %q", string(written))
	}

	_ = hostW.Close()
}
