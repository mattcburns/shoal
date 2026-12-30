// SPDX-License-Identifier: AGPL-3.0-or-later

package agent

import (
	"bufio"
	"bytes"
	"compress/bzip2"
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
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/mattcburns/shoal/internal/agent/cc"
	"github.com/mattcburns/shoal/internal/agent/tpm"
)

const MaxGuestChunkBase64Len = 36

const maxExecCaptureBytes = 128 << 10

const defaultMaxHTTPCaptureBytes = 8 << 20

type GuestHello struct {
	Hostname      string   `json:"hostname,omitempty"`
	OS            string   `json:"os"`
	Arch          string   `json:"arch"`
	CDROMMount    string   `json:"cdrom_mount,omitempty"`
	CDROMFiles    []string `json:"cdrom_files,omitempty"`
	ReadOnlyDisks bool     `json:"read_only_disks"`
	HardwareTags  []string `json:"hardware_tags,omitempty"`
}

type InbandCheckSpec struct {
	Kind    string   `json:"kind"`
	Path    string   `json:"path,omitempty"`
	Expect  string   `json:"expect,omitempty"`
	Command string   `json:"command,omitempty"`
	Args    []string `json:"args,omitempty"`
}

type InbandCheckResult struct {
	Kind   string `json:"kind"`
	Target string `json:"target"`
	Passed bool   `json:"passed"`
	Detail string `json:"detail"`
}

type GuestRPCRequest struct {
	ID            string            `json:"id"`
	Method        string            `json:"method"`
	Command       string            `json:"command,omitempty"`
	Args          []string          `json:"args,omitempty"`
	Env           map[string]string `json:"env,omitempty"`
	ContainerTar  string            `json:"container_tar,omitempty"`
	Source        string            `json:"source,omitempty"`
	Target        string            `json:"target,omitempty"`
	Path          string            `json:"path,omitempty"`
	ContentBase64 string            `json:"content_base64,omitempty"`
	Mode          uint32            `json:"mode,omitempty"`
	MaxBytes      int64             `json:"max_bytes,omitempty"`
	Checks        []InbandCheckSpec `json:"checks,omitempty"`
	Payload       json.RawMessage   `json:"payload,omitempty"`
	Timeout       string            `json:"timeout,omitempty"`
}

type GuestRPCResponse struct {
	ID            string              `json:"id"`
	OK            bool                `json:"ok"`
	ExitCode      int                 `json:"exit_code"`
	Stdout        string              `json:"stdout,omitempty"`
	Stderr        string              `json:"stderr,omitempty"`
	Truncated     bool                `json:"truncated,omitempty"`
	BytesWritten  int64               `json:"bytes_written,omitempty"`
	SHA256        string              `json:"sha256,omitempty"`
	ContentBase64 string              `json:"content_base64,omitempty"`
	DurationMS    int64               `json:"duration_ms"`
	Hello         *GuestHello         `json:"hello,omitempty"`
	CheckResults  []InbandCheckResult `json:"check_results,omitempty"`
	Data          json.RawMessage     `json:"data,omitempty"`
	Error         string              `json:"error,omitempty"`
}

func EncodeDownlinkRPC(req GuestRPCRequest) ([]string, error) {
	if strings.TrimSpace(req.ID) == "" {
		return nil, fmt.Errorf("guestd: request id required")
	}
	rawJSON, err := json.Marshal(req)
	if err != nil {
		return nil, err
	}
	gz, err := gzipBytes(rawJSON)
	if err != nil {
		return nil, err
	}
	b64 := base64.StdEncoding.EncodeToString(gz)
	chunks := splitFixed(b64, MaxGuestChunkBase64Len)
	total := len(chunks)
	lines := make([]string, 0, total)
	for i, ch := range chunks {
		crc := crc32.ChecksumIEEE([]byte(ch))
		lines = append(lines, fmt.Sprintf("SHOAL_RPC_PART|1|%s|%d/%d|%08x|%s", req.ID, i, total, crc, ch))
	}
	return lines, nil
}

func ParseUplinkDataDetail(detail string) (reqID string, idx, total int, chunk string, ok bool) {
	parts := strings.SplitN(strings.TrimSpace(detail), "|", 4)
	if len(parts) != 4 {
		return "", 0, 0, "", false
	}
	reqID = parts[0]
	idxStr, totStr, hasSlash := strings.Cut(parts[1], "/")
	if !hasSlash {
		return "", 0, 0, "", false
	}
	var err1, err2 error
	idx, err1 = strconv.Atoi(idxStr)
	total, err2 = strconv.Atoi(totStr)
	if err1 != nil || err2 != nil || idx < 0 || total <= 0 || idx >= total {
		return "", 0, 0, "", false
	}
	wantCRC, err := strconv.ParseUint(parts[2], 16, 32)
	if err != nil {
		return "", 0, 0, "", false
	}
	chunk = parts[3]
	if uint64(crc32.ChecksumIEEE([]byte(chunk))) != wantCRC {
		return "", 0, 0, "", false
	}
	return reqID, idx, total, chunk, true
}

func ParseUplinkRPCDoneDetail(detail string) (reqID string, total int, shaHex string, ok bool) {
	parts := strings.SplitN(strings.TrimSpace(detail), "|", 3)
	if len(parts) != 3 {
		return "", 0, "", false
	}
	tot, err := strconv.Atoi(parts[1])
	if err != nil || tot <= 0 {
		return "", 0, "", false
	}
	return parts[0], tot, strings.ToLower(parts[2]), true
}

func DecodeUplinkChunks(chunks []string, wantSHA256 string) (GuestRPCResponse, error) {
	joined := strings.Join(chunks, "")
	gz, err := base64.StdEncoding.DecodeString(joined)
	if err != nil {
		return GuestRPCResponse{}, fmt.Errorf("guestd: base64 decode: %w", err)
	}
	sum := sha256.Sum256(gz)
	gotSHA := hex.EncodeToString(sum[:])
	if wantSHA256 != "" && !strings.EqualFold(gotSHA, wantSHA256) {
		return GuestRPCResponse{}, fmt.Errorf("guestd: sha256 mismatch (got %s, want %s)", gotSHA, wantSHA256)
	}
	rawJSON, err := gunzipBytes(gz)
	if err != nil {
		return GuestRPCResponse{}, fmt.Errorf("guestd: gunzip: %w", err)
	}
	var resp GuestRPCResponse
	if err := json.Unmarshal(rawJSON, &resp); err != nil {
		return GuestRPCResponse{}, fmt.Errorf("guestd: json decode: %w", err)
	}
	return resp, nil
}

type cachedReply struct {
	reqID  string
	chunks []string
	shaHex string
}

type inboundRPCBuffer struct {
	total  int
	chunks map[int]string
}

type GuestDaemon struct {
	In                  io.Reader
	Emitter             *Emitter
	Runner              ContainerRunner
	WorkDir             string
	CDROMDir            string
	ReadOnlyDisks       bool
	LinePace            time.Duration
	HeartbeatInterval   time.Duration
	TransportMode       TransportMode
	APIURL              string
	BootstrapToken      string
	CASHA256            string
	HTTPClient          *http.Client
	MaxHTTPCaptureBytes int

	mu         sync.Mutex
	history    []cachedReply
	httpClient *GuestHTTPClient
}

func (d *GuestDaemon) httpCaptureLimit() int {
	if d.MaxHTTPCaptureBytes > 0 {
		return d.MaxHTTPCaptureBytes
	}
	return defaultMaxHTTPCaptureBytes
}

func (d *GuestDaemon) activeHTTPClient() *GuestHTTPClient {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.httpClient
}

func (d *GuestDaemon) setActiveHTTPClient(hc *GuestHTTPClient) {
	d.mu.Lock()
	d.httpClient = hc
	d.mu.Unlock()
}

func (d *GuestDaemon) Serve(ctx context.Context) error {
	mode, err := ParseTransportMode(string(d.TransportMode))
	if err != nil {
		return err
	}
	if d.WorkDir != "" {
		_ = os.MkdirAll(d.WorkDir, 0o750)
	}
	if d.ReadOnlyDisks {
		applyLinuxReadOnlyBlockGuard(ctx)
	}

	hello := d.collectHello()
	switch mode {
	case TransportSOL:
		return d.runTransport(ctx, &SOLTransport{daemon: d}, hello)
	case TransportHTTPS:
		hc, err := NewGuestHTTPClient(d.APIURL, d.CASHA256, d.HTTPClient)
		if err != nil {
			return err
		}
		d.setActiveHTTPClient(hc)
		defer d.setActiveHTTPClient(nil)
		return d.runTransport(ctx, &HTTPSTransport{Client: hc, BootstrapToken: d.BootstrapToken}, hello)
	case TransportDual:
		if d.In == nil || d.Emitter == nil {
			return fmt.Errorf("guestd: dual mode requires SOL reader and emitter")
		}
		hc, err := NewGuestHTTPClient(d.APIURL, d.CASHA256, d.HTTPClient)
		if err != nil {
			return err
		}
		d.setActiveHTTPClient(hc)
		defer d.setActiveHTTPClient(nil)
		dualCtx, cancelDual := context.WithCancel(ctx)
		defer cancelDual()
		htDone := make(chan struct{})
		ht := &HTTPSTransport{Client: hc, BootstrapToken: d.BootstrapToken}
		go func() {
			defer close(htDone)
			if herr := d.runTransport(dualCtx, ht, hello); herr != nil && dualCtx.Err() == nil {
				fmt.Fprintf(os.Stderr, "shoal-agent: %s side-channel stopped: %v\n", ht.Name(), herr)
			}
		}()
		solErr := d.runTransport(dualCtx, &SOLTransport{daemon: d}, hello)
		cancelDual()
		<-htDone
		return solErr
	default:
		return fmt.Errorf("guestd: unsupported transport mode %q", mode)
	}
}

func (d *GuestDaemon) runTransport(ctx context.Context, tr GuestTransport, hello GuestHello) error {
	overHTTPS := tr.Name() == string(TransportHTTPS)
	return tr.Start(ctx, hello, func(rctx context.Context, req GuestRPCRequest) GuestRPCResponse {
		return d.dispatchForTransport(rctx, req, overHTTPS)
	})
}

func (d *GuestDaemon) serveSOL(ctx context.Context, hello GuestHello, handler func(context.Context, GuestRPCRequest) GuestRPCResponse) error {
	if d.In == nil || d.Emitter == nil {
		return fmt.Errorf("guestd: reader and emitter are required")
	}

	helloJSON, _ := json.Marshal(hello)
	_ = d.Emitter.EmitStructured("GUEST_READY", 100, "OK", base64.StdEncoding.EncodeToString(helloJSON))

	hb := d.HeartbeatInterval
	if hb == 0 {
		hb = 15 * time.Second
	}
	var activePhase sync.Map
	activePhase.Store("p", "GUEST_IDLE")
	stopHB := d.Emitter.StartHeartbeat(ctx, hb, func() string {
		v, _ := activePhase.Load("p")
		s, _ := v.(string)
		return s
	})
	defer stopHB()

	lineCh := make(chan string, 64)
	errCh := make(chan error, 1)
	go func() {
		sc := bufio.NewScanner(d.In)
		sc.Buffer(make([]byte, 0, 64*1024), 512*1024)
		for sc.Scan() {
			select {
			case <-ctx.Done():
				return
			case lineCh <- sc.Text():
			}
		}
		errCh <- sc.Err()
		close(lineCh)
	}()

	pending := map[string]*inboundRPCBuffer{}
	for {
		select {
		case <-ctx.Done():
			return nil
		case err := <-errCh:
			return err
		case rawLine, ok := <-lineCh:
			if !ok {
				return nil
			}
			line := strings.TrimSpace(rawLine)
			if idx := strings.Index(line, "SHOAL_RPC_PART|"); idx >= 0 {
				d.handlePartLine(ctx, line[idx:], pending, &activePhase, handler)
			} else if idx := strings.Index(line, "SHOAL_NACK|"); idx >= 0 {
				d.handleNackLine(line[idx:])
			}
		}
	}
}

func (d *GuestDaemon) handlePartLine(ctx context.Context, line string, pending map[string]*inboundRPCBuffer, activePhase *sync.Map, handler func(context.Context, GuestRPCRequest) GuestRPCResponse) {
	parts := strings.SplitN(line, "|", 6)
	if len(parts) != 6 || parts[1] != "1" {
		return
	}
	reqID := parts[2]
	idxStr, totStr, ok := strings.Cut(parts[3], "/")
	if !ok {
		return
	}
	idx, err1 := strconv.Atoi(idxStr)
	tot, err2 := strconv.Atoi(totStr)
	if err1 != nil || err2 != nil || idx < 0 || tot <= 0 || idx >= tot {
		return
	}
	wantCRC, err := strconv.ParseUint(parts[4], 16, 32)
	if err != nil {
		return
	}
	chunk := parts[5]
	if uint64(crc32.ChecksumIEEE([]byte(chunk))) != wantCRC {
		_ = d.Emitter.EmitStructured("RPC_RX_ERR", -1, "WARN", fmt.Sprintf("%s|bad_crc|%d", reqID, idx))
		return
	}

	buf, exists := pending[reqID]
	if !exists || buf.total != tot {
		buf = &inboundRPCBuffer{total: tot, chunks: make(map[int]string, tot)}
		pending[reqID] = buf
	}
	buf.chunks[idx] = chunk
	if len(buf.chunks) < tot {
		return
	}
	delete(pending, reqID)

	ordered := make([]string, tot)
	for i := range tot {
		ordered[i] = buf.chunks[i]
	}
	gz, err := base64.StdEncoding.DecodeString(strings.Join(ordered, ""))
	if err != nil {
		d.sendResponse(GuestRPCResponse{ID: reqID, OK: false, ExitCode: 2, Error: "base64 decode: " + err.Error()})
		return
	}
	rawJSON, err := gunzipBytes(gz)
	if err != nil {
		d.sendResponse(GuestRPCResponse{ID: reqID, OK: false, ExitCode: 2, Error: "gunzip: " + err.Error()})
		return
	}
	var req GuestRPCRequest
	if err := json.Unmarshal(rawJSON, &req); err != nil {
		d.sendResponse(GuestRPCResponse{ID: reqID, OK: false, ExitCode: 2, Error: "json: " + err.Error()})
		return
	}
	req.ID = reqID

	activePhase.Store("p", "GUEST_EXEC")
	resp := handler(ctx, req)
	activePhase.Store("p", "GUEST_IDLE")
	d.sendResponse(resp)
}

func (d *GuestDaemon) handleNackLine(line string) {
	parts := strings.SplitN(line, "|", 3)
	if len(parts) != 3 {
		return
	}
	reqID := parts[1]
	d.mu.Lock()
	var hit *cachedReply
	for i := range d.history {
		if d.history[i].reqID == reqID {
			cp := d.history[i]
			hit = &cp
			break
		}
	}
	d.mu.Unlock()
	if hit == nil {
		return
	}
	total := len(hit.chunks)
	for s := range strings.SplitSeq(parts[2], ",") {
		idx, err := strconv.Atoi(strings.TrimSpace(s))
		if err != nil || idx < 0 || idx >= total {
			continue
		}
		ch := hit.chunks[idx]
		crc := crc32.ChecksumIEEE([]byte(ch))
		_ = d.Emitter.EmitStructured("DATA", -1, "OK", fmt.Sprintf("%s|%d/%d|%08x|%s", reqID, idx, total, crc, ch))
		if d.LinePace > 0 {
			time.Sleep(d.LinePace)
		}
	}
	_ = d.Emitter.EmitStructured("RPC_DONE", 100, "OK", fmt.Sprintf("%s|%d|%s", reqID, total, hit.shaHex))
}

func (d *GuestDaemon) sendResponse(resp GuestRPCResponse) {
	rawJSON, err := json.Marshal(resp)
	if err != nil {
		return
	}
	gz, err := gzipBytes(rawJSON)
	if err != nil {
		return
	}
	sum := sha256.Sum256(gz)
	shaHex := hex.EncodeToString(sum[:])
	b64 := base64.StdEncoding.EncodeToString(gz)
	chunks := splitFixed(b64, MaxGuestChunkBase64Len)
	total := len(chunks)

	d.mu.Lock()
	if len(d.history) >= 4 {
		d.history = d.history[1:]
	}
	d.history = append(d.history, cachedReply{reqID: resp.ID, chunks: chunks, shaHex: shaHex})
	d.mu.Unlock()

	for i, ch := range chunks {
		crc := crc32.ChecksumIEEE([]byte(ch))
		_ = d.Emitter.EmitStructured("DATA", -1, "OK", fmt.Sprintf("%s|%d/%d|%08x|%s", resp.ID, i, total, crc, ch))
		if d.LinePace > 0 {
			time.Sleep(d.LinePace)
		}
	}
	_ = d.Emitter.EmitStructured("RPC_DONE", 100, "OK", fmt.Sprintf("%s|%d|%s", resp.ID, total, shaHex))
}

func (d *GuestDaemon) dispatchForTransport(ctx context.Context, req GuestRPCRequest, overHTTPS bool) GuestRPCResponse {
	start := time.Now()
	timeout := 15 * time.Minute
	if strings.TrimSpace(req.Timeout) != "" {
		if dur, err := time.ParseDuration(strings.TrimSpace(req.Timeout)); err == nil && dur > 0 {
			timeout = dur
		}
	}
	rctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	captureMax := maxExecCaptureBytes
	if overHTTPS {
		captureMax = d.httpCaptureLimit()
	}

	var resp GuestRPCResponse
	switch strings.ToLower(strings.TrimSpace(req.Method)) {
	case "ping":
		h := d.collectHello()
		resp = GuestRPCResponse{ID: req.ID, OK: true, ExitCode: 0, Hello: &h}
	case "exec":
		resp = d.execCmd(rctx, req, captureMax)
	case "stream_image":
		resp = d.streamImage(rctx, req)
	case "put_file":
		resp = d.putFile(req)
	case "get_file":
		resp = d.getFile(rctx, req, int64(captureMax))
	case "inband_check":
		resp = d.runInbandChecks(rctx, req.Checks)
	case "tpm_attest":
		resp = d.runTPMAttest(req.Payload)
	case "tpm_clear":
		resp = d.runTPMClear()
	case "sanitize":
		resp = d.runSanitizeRPC(rctx, req.Payload)
	case "cc_probe":
		rep := cc.Probe(rctx)
		raw, _ := json.Marshal(rep)
		resp = GuestRPCResponse{ID: req.ID, OK: true, ExitCode: 0, Data: raw}
	case "cc_attest":
		var attReq cc.AttestRequest
		if len(req.Payload) > 0 {
			if err := json.Unmarshal(req.Payload, &attReq); err != nil {
				resp = GuestRPCResponse{ID: req.ID, OK: false, ExitCode: 2, Error: "invalid cc_attest payload: " + err.Error()}
				break
			}
		}
		if strings.TrimSpace(attReq.ContainerTar) != "" {
			cResp := d.execCmd(rctx, GuestRPCRequest{
				ID:           req.ID,
				ContainerTar: attReq.ContainerTar,
				Env:          map[string]string{"SHOAL_CC_NONCE": attReq.NonceHex},
			}, captureMax)
			if !cResp.OK {
				resp = GuestRPCResponse{ID: req.ID, OK: false, ExitCode: cResp.ExitCode, Stderr: cResp.Stderr, Error: "cc_attest container failed: " + cResp.Error}
				break
			}
			var ev cc.AttestEvidence
			if err := json.Unmarshal([]byte(strings.TrimSpace(cResp.Stdout)), &ev); err != nil || !ev.HasAny() {
				resp = GuestRPCResponse{ID: req.ID, OK: false, ExitCode: 1, Stdout: cResp.Stdout, Error: "cc_attest container did not emit valid evidence JSON"}
				break
			}
			raw, _ := json.Marshal(ev)
			resp = GuestRPCResponse{ID: req.ID, OK: true, ExitCode: 0, Data: raw}
			break
		}
		ev, err := cc.CollectEvidence(rctx, attReq)
		if err != nil {
			resp = GuestRPCResponse{ID: req.ID, OK: false, ExitCode: 1, Error: err.Error()}
			break
		}
		raw, _ := json.Marshal(ev)
		resp = GuestRPCResponse{ID: req.ID, OK: true, ExitCode: 0, Data: raw}
	default:
		resp = GuestRPCResponse{ID: req.ID, OK: false, ExitCode: 2, Error: "unknown method " + req.Method}
	}
	resp.ID = req.ID
	resp.DurationMS = time.Since(start).Milliseconds()
	return resp
}

func (d *GuestDaemon) execCmd(ctx context.Context, req GuestRPCRequest, captureMax int) GuestRPCResponse {
	var outBuf, errBuf cappedBuffer
	outBuf.max = captureMax
	errBuf.max = captureMax

	containerTar := strings.TrimSpace(req.ContainerTar)
	if containerTar != "" {
		if blobID, isBlob := strings.CutPrefix(containerTar, "blob:"); isBlob {
			hc := d.activeHTTPClient()
			if hc == nil {
				return GuestRPCResponse{OK: false, ExitCode: 2, Error: "blob container_tar requires active HTTPS transport"}
			}
			rc, _, _, err := hc.DownloadBlob(ctx, blobID)
			if err != nil {
				return GuestRPCResponse{OK: false, ExitCode: 1, Error: "download container blob: " + err.Error()}
			}
			tmpDir := d.WorkDir
			if tmpDir == "" {
				tmpDir = os.TempDir()
			}
			_ = os.MkdirAll(tmpDir, 0o750)
			tf, terr := os.CreateTemp(tmpDir, "shoal-oci-*.tar")
			if terr != nil {
				_ = rc.Close()
				return GuestRPCResponse{OK: false, ExitCode: 1, Error: terr.Error()}
			}
			tmpPath := tf.Name()
			defer func() { _ = os.Remove(tmpPath) }()
			_, cerr := io.Copy(tf, rc)
			_ = rc.Close()
			if closeErr := tf.Close(); cerr == nil {
				cerr = closeErr
			}
			if cerr != nil {
				return GuestRPCResponse{OK: false, ExitCode: 1, Error: "save container blob: " + cerr.Error()}
			}
			containerTar = tmpPath
		}
		spec := ContainerSpec{
			Name:  req.ID,
			Image: containerTar,
			Args:  append([]string{req.Command}, req.Args...),
			Env:   req.Env,
		}
		vars := loadVars(d.WorkDir)
		var err error
		if d.Runner != nil && func() bool { _, isPodman := d.Runner.(*PodmanRunner); return !isPodman }() {
			err = d.Runner.Run(ctx, spec, d.WorkDir, vars)
		} else {
			runner := &PodmanRunner{Stdout: &outBuf, Stderr: &errBuf}
			if pr, ok := d.Runner.(*PodmanRunner); ok && pr != nil && pr.Binary != "" {
				runner.Binary = pr.Binary
			}
			err = runner.Run(ctx, spec, d.WorkDir, vars)
		}
		code := exitCodeFromErr(err)
		return GuestRPCResponse{
			OK:        err == nil,
			ExitCode:  code,
			Stdout:    outBuf.String(),
			Stderr:    errBuf.String(),
			Truncated: outBuf.truncated || errBuf.truncated,
			Error:     errStr(err),
		}
	}

	if strings.TrimSpace(req.Command) == "" {
		return GuestRPCResponse{OK: false, ExitCode: 2, Error: "command is required"}
	}
	cmd := exec.CommandContext(ctx, req.Command, req.Args...)
	if len(req.Env) > 0 {
		env := os.Environ()
		for k, v := range req.Env {
			env = append(env, k+"="+v)
		}
		cmd.Env = env
	}
	cmd.Stdout = &outBuf
	cmd.Stderr = &errBuf
	err := cmd.Run()
	code := exitCodeFromErr(err)
	return GuestRPCResponse{
		OK:        err == nil,
		ExitCode:  code,
		Stdout:    outBuf.String(),
		Stderr:    errBuf.String(),
		Truncated: outBuf.truncated || errBuf.truncated,
		Error:     errStr(err),
	}
}

var qemuImgConvert = func(ctx context.Context, src, dst string) error {
	cmd := exec.CommandContext(ctx, "qemu-img", "convert", "-O", "raw", src, dst)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("qemu-img convert: %w: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

func detectVirtualDiskFormat(magic []byte, lowerName string) string {
	switch {
	case len(magic) >= 4 && magic[0] == 'Q' && magic[1] == 'F' && magic[2] == 'I' && magic[3] == 0xfb:
		return "qcow2"
	case len(magic) >= 8 && string(magic[:8]) == "vhdxfile":
		return "vhdx"
	case len(magic) >= 8 && string(magic[:8]) == "conectix":
		return "vhd"
	case len(magic) >= 4 && string(magic[:4]) == "KDMV":
		return "vmdk"
	}
	trimmed := lowerName
	for _, comp := range []string{".gz", ".bz2", ".zst", ".zstd", ".xz"} {
		trimmed = strings.TrimSuffix(trimmed, comp)
	}
	switch {
	case strings.HasSuffix(trimmed, ".qcow2") || strings.HasSuffix(trimmed, ".qcow"):
		return "qcow2"
	case strings.HasSuffix(trimmed, ".vhdx"):
		return "vhdx"
	case strings.HasSuffix(trimmed, ".vhd"):
		return "vhd"
	case strings.HasSuffix(trimmed, ".vmdk"):
		return "vmdk"
	default:
		return ""
	}
}

func (d *GuestDaemon) streamImage(ctx context.Context, req GuestRPCRequest) GuestRPCResponse {
	if d.ReadOnlyDisks {
		return GuestRPCResponse{OK: false, ExitCode: 3, Error: "blocked: job lease lacks allow_destructive (read-only disk guard active)"}
	}
	src := strings.TrimSpace(req.Source)
	dst := strings.TrimSpace(req.Target)
	if src == "" || dst == "" {
		return GuestRPCResponse{OK: false, ExitCode: 2, Error: "source and target are required"}
	}

	var (
		rawCloser io.ReadCloser
		totalRaw  int64
		srcLabel  = filepath.Base(src)
		isRemote  bool
	)
	if blobID, isBlob := strings.CutPrefix(src, "blob:"); isBlob {
		hc := d.activeHTTPClient()
		if hc == nil {
			return GuestRPCResponse{OK: false, ExitCode: 2, Error: "blob source requires active HTTPS transport"}
		}
		rc, sz, fname, err := hc.DownloadBlob(ctx, blobID)
		if err != nil {
			return GuestRPCResponse{OK: false, ExitCode: 1, Error: err.Error()}
		}
		rawCloser = rc
		totalRaw = sz
		if fname != "" {
			srcLabel = fname
		} else {
			srcLabel = blobID
		}
		isRemote = true
	} else {
		inFile, err := os.Open(src)
		if err != nil {
			return GuestRPCResponse{OK: false, ExitCode: 1, Error: err.Error()}
		}
		st, err := inFile.Stat()
		if err != nil {
			_ = inFile.Close()
			return GuestRPCResponse{OK: false, ExitCode: 1, Error: err.Error()}
		}
		rawCloser = inFile
		totalRaw = st.Size()
	}
	defer func() { _ = rawCloser.Close() }()

	br := bufio.NewReaderSize(rawCloser, 64<<10)
	var reader io.Reader = br
	var compCmd *exec.Cmd
	compressed := false
	magic, _ := br.Peek(8)
	lower := strings.ToLower(srcLabel)
	switch {
	case (len(magic) >= 2 && magic[0] == 0x1f && magic[1] == 0x8b) || strings.HasSuffix(lower, ".gz"):
		gz, gerr := gzip.NewReader(br)
		if gerr != nil {
			return GuestRPCResponse{OK: false, ExitCode: 1, Error: gerr.Error()}
		}
		defer func() { _ = gz.Close() }()
		reader = gz
		totalRaw = 0
		compressed = true
	case (len(magic) >= 3 && magic[0] == 0x42 && magic[1] == 0x5a && magic[2] == 0x68) || strings.HasSuffix(lower, ".bz2"):
		reader = bzip2.NewReader(br)
		totalRaw = 0
		compressed = true
	case (len(magic) >= 4 && magic[0] == 0x28 && magic[1] == 0xb5 && magic[2] == 0x2f && magic[3] == 0xfd) || strings.HasSuffix(lower, ".zst") || strings.HasSuffix(lower, ".zstd"):
		if isRemote {
			compCmd = exec.CommandContext(ctx, "zstdcat")
			compCmd.Stdin = br
		} else {
			compCmd = exec.CommandContext(ctx, "zstdcat", src)
		}
		pipe, perr := compCmd.StdoutPipe()
		if perr != nil {
			return GuestRPCResponse{OK: false, ExitCode: 1, Error: perr.Error()}
		}
		if serr := compCmd.Start(); serr != nil {
			return GuestRPCResponse{OK: false, ExitCode: 1, Error: "zstdcat: " + serr.Error()}
		}
		reader = pipe
		totalRaw = 0
		compressed = true
	case (len(magic) >= 6 && magic[0] == 0xfd && magic[1] == 0x37 && magic[2] == 0x7a && magic[3] == 0x58 && magic[4] == 0x5a && magic[5] == 0x00) || strings.HasSuffix(lower, ".xz"):
		if isRemote {
			compCmd = exec.CommandContext(ctx, "xzcat")
			compCmd.Stdin = br
		} else {
			compCmd = exec.CommandContext(ctx, "xzcat", src)
		}
		pipe, perr := compCmd.StdoutPipe()
		if perr != nil {
			return GuestRPCResponse{OK: false, ExitCode: 1, Error: perr.Error()}
		}
		if serr := compCmd.Start(); serr != nil {
			return GuestRPCResponse{OK: false, ExitCode: 1, Error: "xzcat: " + serr.Error()}
		}
		reader = pipe
		totalRaw = 0
		compressed = true
	}

	var innerMagic []byte
	if compressed {
		innerBR := bufio.NewReaderSize(reader, 64<<10)
		innerMagic, _ = innerBR.Peek(8)
		reader = innerBR
	} else {
		innerMagic = magic
	}

	if vdiskFmt := detectVirtualDiskFormat(innerMagic, lower); vdiskFmt != "" {
		convertSrc := src
		if isRemote || compressed {
			tmpDir := "/shoal/work"
			if st, serr := os.Stat(tmpDir); serr != nil || !st.IsDir() {
				tmpDir = os.TempDir()
			}
			tmpFile, terr := os.CreateTemp(tmpDir, "shoal-vdisk-*."+vdiskFmt)
			if terr != nil {
				return GuestRPCResponse{OK: false, ExitCode: 1, Error: terr.Error()}
			}
			tmpPath := tmpFile.Name()
			defer func() { _ = os.Remove(tmpPath) }()
			buf := make([]byte, 1<<20)
			for {
				if err := ctx.Err(); err != nil {
					_ = tmpFile.Close()
					return GuestRPCResponse{OK: false, ExitCode: 5, Error: err.Error()}
				}
				n, rerr := reader.Read(buf)
				if n > 0 {
					if _, werr := tmpFile.Write(buf[:n]); werr != nil {
						_ = tmpFile.Close()
						return GuestRPCResponse{OK: false, ExitCode: 1, Error: werr.Error()}
					}
				}
				if rerr == io.EOF {
					break
				}
				if rerr != nil {
					_ = tmpFile.Close()
					return GuestRPCResponse{OK: false, ExitCode: 1, Error: rerr.Error()}
				}
			}
			if cerr := tmpFile.Close(); cerr != nil {
				return GuestRPCResponse{OK: false, ExitCode: 1, Error: cerr.Error()}
			}
			if compCmd != nil {
				if werr := compCmd.Wait(); werr != nil {
					return GuestRPCResponse{OK: false, ExitCode: 1, Error: werr.Error()}
				}
			}
			convertSrc = tmpPath
		}
		_ = d.Emitter.Emit("IMAGE_WRITE", 0, "OK", fmt.Sprintf("converting %s (%s) -> %s", srcLabel, vdiskFmt, filepath.Base(dst)))
		if err := qemuImgConvert(ctx, convertSrc, dst); err != nil {
			return GuestRPCResponse{OK: false, ExitCode: 1, Error: err.Error()}
		}
		if _, err := exec.LookPath("partprobe"); err == nil {
			_ = exec.CommandContext(ctx, "partprobe", dst).Run()
		}
		defaultUdevSettle(ctx)
		var written int64
		if st, serr := os.Stat(dst); serr == nil {
			written = st.Size()
		}
		_ = d.Emitter.Emit("IMAGE_WRITE", 100, "OK", fmt.Sprintf("converted %s image to %s", vdiskFmt, filepath.Base(dst)))
		return GuestRPCResponse{
			OK:           true,
			ExitCode:     0,
			BytesWritten: written,
		}
	}

	outFile, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return GuestRPCResponse{OK: false, ExitCode: 1, Error: err.Error()}
	}
	defer func() { _ = outFile.Close() }()

	_ = d.Emitter.Emit("IMAGE_WRITE", 0, "OK", fmt.Sprintf("streaming %s -> %s", srcLabel, filepath.Base(dst)))
	buf := make([]byte, 1<<20)
	h := sha256.New()
	var written int64
	lastPct := -1
	for {
		if err := ctx.Err(); err != nil {
			return GuestRPCResponse{OK: false, ExitCode: 5, Error: err.Error()}
		}
		n, rerr := reader.Read(buf)
		if n > 0 {
			if _, werr := outFile.Write(buf[:n]); werr != nil {
				return GuestRPCResponse{OK: false, ExitCode: 1, Error: werr.Error()}
			}
			_, _ = h.Write(buf[:n])
			written += int64(n)
			if totalRaw > 0 {
				pct := int((written * 100) / totalRaw)
				if pct >= lastPct+20 && pct < 100 {
					lastPct = pct
					_ = d.Emitter.Emit("IMAGE_WRITE", pct, "OK", fmt.Sprintf("wrote %d bytes", written))
				}
			}
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			return GuestRPCResponse{OK: false, ExitCode: 1, Error: rerr.Error()}
		}
	}
	if compCmd != nil {
		if werr := compCmd.Wait(); werr != nil {
			return GuestRPCResponse{OK: false, ExitCode: 1, Error: werr.Error()}
		}
	}
	if err := outFile.Sync(); err != nil {
		return GuestRPCResponse{OK: false, ExitCode: 1, Error: err.Error()}
	}
	if _, err := exec.LookPath("partprobe"); err == nil {
		_ = exec.CommandContext(ctx, "partprobe", dst).Run()
	}
	defaultUdevSettle(ctx)
	_ = d.Emitter.Emit("IMAGE_WRITE", 100, "OK", fmt.Sprintf("streamed %d bytes to %s", written, filepath.Base(dst)))

	return GuestRPCResponse{
		OK:           true,
		ExitCode:     0,
		BytesWritten: written,
		SHA256:       hex.EncodeToString(h.Sum(nil)),
	}
}

func (d *GuestDaemon) putFile(req GuestRPCRequest) GuestRPCResponse {
	dst := strings.TrimSpace(req.Path)
	if dst == "" {
		return GuestRPCResponse{OK: false, ExitCode: 2, Error: "path is required"}
	}
	data, err := base64.StdEncoding.DecodeString(req.ContentBase64)
	if err != nil {
		return GuestRPCResponse{OK: false, ExitCode: 2, Error: "content_base64: " + err.Error()}
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o750); err != nil {
		return GuestRPCResponse{OK: false, ExitCode: 1, Error: err.Error()}
	}
	mode := os.FileMode(req.Mode)
	if mode == 0 {
		mode = 0o644
	}
	if err := os.WriteFile(dst, data, mode); err != nil {
		return GuestRPCResponse{OK: false, ExitCode: 1, Error: err.Error()}
	}
	sum := sha256.Sum256(data)
	return GuestRPCResponse{
		OK:           true,
		ExitCode:     0,
		BytesWritten: int64(len(data)),
		SHA256:       hex.EncodeToString(sum[:]),
	}
}

func (d *GuestDaemon) getFile(ctx context.Context, req GuestRPCRequest, defaultMax int64) GuestRPCResponse {
	src := strings.TrimSpace(req.Path)
	if src == "" {
		return GuestRPCResponse{OK: false, ExitCode: 2, Error: "path is required"}
	}
	if uploadID, isBlob := strings.CutPrefix(strings.TrimSpace(req.Target), "blob:"); isBlob {
		hc := d.activeHTTPClient()
		if hc == nil {
			return GuestRPCResponse{OK: false, ExitCode: 2, Error: "blob upload target requires active HTTPS transport"}
		}
		f, err := os.Open(src)
		if err != nil {
			return GuestRPCResponse{OK: false, ExitCode: 1, Error: err.Error()}
		}
		defer func() { _ = f.Close() }()
		shaHex, size, err := hc.UploadBlob(ctx, uploadID, filepath.Base(src), f)
		if err != nil {
			return GuestRPCResponse{OK: false, ExitCode: 1, Error: err.Error()}
		}
		return GuestRPCResponse{
			OK:           true,
			ExitCode:     0,
			BytesWritten: size,
			SHA256:       shaHex,
		}
	}
	maxB := req.MaxBytes
	if maxB <= 0 {
		maxB = defaultMax
	}
	if maxB <= 0 {
		maxB = maxExecCaptureBytes
	}
	f, err := os.Open(src)
	if err != nil {
		return GuestRPCResponse{OK: false, ExitCode: 1, Error: err.Error()}
	}
	defer func() { _ = f.Close() }()
	data, err := io.ReadAll(io.LimitReader(f, maxB+1))
	if err != nil {
		return GuestRPCResponse{OK: false, ExitCode: 1, Error: err.Error()}
	}
	trunc := false
	if int64(len(data)) > maxB {
		data = data[:maxB]
		trunc = true
	}
	sum := sha256.Sum256(data)
	return GuestRPCResponse{
		OK:            true,
		ExitCode:      0,
		ContentBase64: base64.StdEncoding.EncodeToString(data),
		SHA256:        hex.EncodeToString(sum[:]),
		Truncated:     trunc,
	}
}

func (d *GuestDaemon) runInbandChecks(ctx context.Context, checks []InbandCheckSpec) GuestRPCResponse {
	if len(checks) == 0 {
		return GuestRPCResponse{OK: false, ExitCode: 2, Error: "at least one check is required"}
	}
	allOK := true
	results := make([]InbandCheckResult, 0, len(checks))
	for _, c := range checks {
		res := evalSingleInbandCheck(ctx, c)
		if !res.Passed {
			allOK = false
		}
		results = append(results, res)
	}
	code := 0
	if !allOK {
		code = 1
	}
	return GuestRPCResponse{
		OK:           allOK,
		ExitCode:     code,
		CheckResults: results,
	}
}

func evalSingleInbandCheck(ctx context.Context, c InbandCheckSpec) InbandCheckResult {
	kind := strings.ToLower(strings.TrimSpace(c.Kind))
	switch kind {
	case "file_exists":
		st, err := os.Stat(c.Path)
		if err != nil {
			return InbandCheckResult{Kind: kind, Target: c.Path, Passed: false, Detail: err.Error()}
		}
		if st.Size() == 0 {
			return InbandCheckResult{Kind: kind, Target: c.Path, Passed: false, Detail: "file is empty (0 bytes)"}
		}
		return InbandCheckResult{Kind: kind, Target: c.Path, Passed: true, Detail: fmt.Sprintf("exists (%d bytes)", st.Size())}

	case "file_sha256":
		f, err := os.Open(c.Path)
		if err != nil {
			return InbandCheckResult{Kind: kind, Target: c.Path, Passed: false, Detail: err.Error()}
		}
		h := sha256.New()
		_, cerr := io.Copy(h, f)
		_ = f.Close()
		if cerr != nil {
			return InbandCheckResult{Kind: kind, Target: c.Path, Passed: false, Detail: cerr.Error()}
		}
		got := hex.EncodeToString(h.Sum(nil))
		want := strings.ToLower(strings.TrimSpace(c.Expect))
		if got != want {
			return InbandCheckResult{Kind: kind, Target: c.Path, Passed: false, Detail: fmt.Sprintf("sha256=%s, want %s", got, want)}
		}
		return InbandCheckResult{Kind: kind, Target: c.Path, Passed: true, Detail: "sha256=" + got}

	case "file_contains":
		b, err := os.ReadFile(c.Path)
		if err != nil {
			return InbandCheckResult{Kind: kind, Target: c.Path, Passed: false, Detail: err.Error()}
		}
		re, err := regexp.Compile(c.Expect)
		if err != nil {
			return InbandCheckResult{Kind: kind, Target: c.Path, Passed: false, Detail: "bad regex: " + err.Error()}
		}
		if !re.Match(b) {
			return InbandCheckResult{Kind: kind, Target: c.Path, Passed: false, Detail: fmt.Sprintf("pattern %q not found", c.Expect)}
		}
		return InbandCheckResult{Kind: kind, Target: c.Path, Passed: true, Detail: fmt.Sprintf("matched %q", c.Expect)}

	case "json_valid":
		b, err := os.ReadFile(c.Path)
		if err != nil {
			return InbandCheckResult{Kind: kind, Target: c.Path, Passed: false, Detail: err.Error()}
		}
		var v any
		if err := json.Unmarshal(b, &v); err != nil {
			return InbandCheckResult{Kind: kind, Target: c.Path, Passed: false, Detail: "invalid JSON: " + err.Error()}
		}
		return InbandCheckResult{Kind: kind, Target: c.Path, Passed: true, Detail: "valid JSON"}

	case "gpt_or_mbr":
		f, err := os.Open(c.Path)
		if err != nil {
			return InbandCheckResult{Kind: kind, Target: c.Path, Passed: false, Detail: err.Error()}
		}
		defer func() { _ = f.Close() }()
		hdr := make([]byte, 1024)
		n, _ := io.ReadFull(f, hdr)
		if n < 512 {
			return InbandCheckResult{Kind: kind, Target: c.Path, Passed: false, Detail: fmt.Sprintf("read %d bytes (<512)", n)}
		}
		hasGPT := n >= 520 && string(hdr[512:520]) == "EFI PART"
		hasMBR := hdr[510] == 0x55 && hdr[511] == 0xAA
		if !hasGPT && !hasMBR {
			return InbandCheckResult{Kind: kind, Target: c.Path, Passed: false, Detail: "missing GPT ('EFI PART') and MBR (0x55AA) signatures"}
		}
		sig := "MBR"
		if hasGPT {
			sig = "GPT"
		}
		return InbandCheckResult{Kind: kind, Target: c.Path, Passed: true, Detail: sig + " partition table signature present"}

	case "partlabel_exists":
		label := strings.TrimSpace(c.Expect)
		if label == "" {
			label = strings.TrimSpace(c.Path)
		}
		byPart := "/dev/disk/by-partlabel/" + label
		if _, err := os.Stat(byPart); err == nil {
			return InbandCheckResult{Kind: kind, Target: label, Passed: true, Detail: byPart + " present"}
		}
		matches, _ := filepath.Glob("/sys/class/block/*/uevent")
		for _, uev := range matches {
			if b, err := os.ReadFile(uev); err == nil {
				for ln := range strings.SplitSeq(string(b), "\n") {
					if strings.TrimSpace(ln) == "PARTNAME="+label {
						return InbandCheckResult{Kind: kind, Target: label, Passed: true, Detail: filepath.Dir(uev) + " has PARTNAME=" + label}
					}
				}
			}
		}
		return InbandCheckResult{Kind: kind, Target: label, Passed: false, Detail: "partition label not found"}

	case "secure_boot_state":
		efiDir := strings.TrimSpace(c.Path)
		if efiDir == "" {
			efiDir = "/sys/firmware/efi/efivars"
		}
		sbPath := filepath.Join(efiDir, "SecureBoot-8be4df61-93ca-11d2-aa0d-00e098032b8c")
		smPath := filepath.Join(efiDir, "SetupMode-8be4df61-93ca-11d2-aa0d-00e098032b8c")
		sbRaw, sbErr := os.ReadFile(sbPath)
		verityNote := ""
		for _, vPath := range []string{"/etc/shoal-verity.status", "/run/shoal-verity.status"} {
			if vb, vErr := os.ReadFile(vPath); vErr == nil {
				verityNote = " " + strings.ReplaceAll(strings.TrimSpace(string(vb)), "\n", " ")
				break
			}
		}
		if sbErr != nil || len(sbRaw) < 5 {
			want := strings.ToLower(strings.TrimSpace(c.Expect))
			if want == "any" {
				return InbandCheckResult{Kind: kind, Target: efiDir, Passed: true, Detail: "efivars unavailable (non-UEFI or missing var)" + verityNote}
			}
			return InbandCheckResult{Kind: kind, Target: efiDir, Passed: false, Detail: "SecureBoot efivar unavailable" + verityNote}
		}
		sbEnabled := sbRaw[4] == 1
		setupMode := false
		if smRaw, smErr := os.ReadFile(smPath); smErr == nil && len(smRaw) >= 5 {
			setupMode = smRaw[4] == 1
		}
		state := "disabled"
		if setupMode {
			state = "setup_mode"
		} else if sbEnabled {
			state = "enabled"
		}
		want := strings.ToLower(strings.TrimSpace(c.Expect))
		if want == "" {
			want = "enabled"
		}
		passed := want == "any" || state == want
		return InbandCheckResult{Kind: kind, Target: efiDir, Passed: passed, Detail: fmt.Sprintf("secure_boot=%s setup_mode=%v%s", state, setupMode, verityNote)}

	case "cmd_zero":
		if strings.TrimSpace(c.Command) == "" {
			return InbandCheckResult{Kind: kind, Target: "", Passed: false, Detail: "command required"}
		}
		cmd := exec.CommandContext(ctx, c.Command, c.Args...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			return InbandCheckResult{Kind: kind, Target: c.Command, Passed: false, Detail: fmt.Sprintf("%v: %s", err, strings.TrimSpace(string(out)))}
		}
		return InbandCheckResult{Kind: kind, Target: c.Command, Passed: true, Detail: "exit 0"}

	default:
		return InbandCheckResult{Kind: kind, Target: c.Path, Passed: false, Detail: "unknown check kind " + kind}
	}
}

func (d *GuestDaemon) runTPMAttest(payload json.RawMessage) GuestRPCResponse {
	var req tpm.AttestRequest
	if len(bytes.TrimSpace(payload)) > 0 {
		if err := json.Unmarshal(payload, &req); err != nil {
			return GuestRPCResponse{OK: false, ExitCode: 2, Error: "invalid tpm_attest payload: " + err.Error()}
		}
	}
	client, err := tpm.OpenDefault()
	if err != nil {
		return GuestRPCResponse{OK: false, ExitCode: 6, Error: err.Error()}
	}
	defer func() { _ = client.Close() }()
	ev, err := client.CollectEvidence(req)
	if err != nil {
		return GuestRPCResponse{OK: false, ExitCode: 6, Error: err.Error()}
	}
	raw, err := json.Marshal(ev)
	if err != nil {
		return GuestRPCResponse{OK: false, ExitCode: 1, Error: err.Error()}
	}
	return GuestRPCResponse{OK: true, ExitCode: 0, Data: raw}
}

func (d *GuestDaemon) runTPMClear() GuestRPCResponse {
	if d.ReadOnlyDisks {
		return GuestRPCResponse{OK: false, ExitCode: 3, Error: "blocked: read-only guard active"}
	}
	client, err := tpm.OpenDefault()
	if err != nil {
		return GuestRPCResponse{OK: false, ExitCode: 6, Error: err.Error()}
	}
	defer func() { _ = client.Close() }()
	if err := client.Clear(); err != nil {
		return GuestRPCResponse{OK: false, ExitCode: 6, Error: err.Error()}
	}
	return GuestRPCResponse{OK: true, ExitCode: 0, Stdout: "TPM2_Clear completed"}
}

func (d *GuestDaemon) runSanitizeRPC(ctx context.Context, payload json.RawMessage) GuestRPCResponse {
	if d.ReadOnlyDisks {
		return GuestRPCResponse{OK: false, ExitCode: 3, Error: "blocked: job lease lacks allow_destructive (read-only disk guard active)"}
	}
	var req SanitizeRequest
	if len(bytes.TrimSpace(payload)) > 0 {
		if err := json.Unmarshal(payload, &req); err != nil {
			return GuestRPCResponse{OK: false, ExitCode: 2, Error: "invalid sanitize payload: " + err.Error()}
		}
	}
	sResp := runGuestSanitize(ctx, req)
	raw, _ := json.Marshal(sResp)
	code := 0
	if !sResp.Passed {
		code = 1
	}
	return GuestRPCResponse{OK: sResp.Passed, ExitCode: code, Data: raw, Error: sResp.Error}
}

func (d *GuestDaemon) collectHello() GuestHello {
	host, _ := os.Hostname()
	cdMount := d.CDROMDir
	if cdMount == "" {
		for _, cand := range []string{"/cdrom", "/mnt/cdrom"} {
			if st, err := os.Stat(cand); err == nil && st.IsDir() {
				cdMount = cand
				break
			}
		}
	}
	var files []string
	if cdMount != "" {
		if ents, err := os.ReadDir(cdMount); err == nil {
			for _, e := range ents {
				files = append(files, e.Name())
			}
		}
	}
	return GuestHello{
		Hostname:      host,
		OS:            runtime.GOOS,
		Arch:          runtime.GOARCH,
		CDROMMount:    cdMount,
		CDROMFiles:    files,
		ReadOnlyDisks: d.ReadOnlyDisks,
		HardwareTags:  discoverHardwareTags("/sys"),
	}
}

func discoverHardwareTags(sysRoot string) []string {
	seen := make(map[string]bool)
	var tags []string
	add := func(t string) {
		t = strings.ToLower(strings.TrimSpace(t))
		if t == "" || seen[t] || len(tags) >= 16 {
			return
		}
		seen[t] = true
		tags = append(tags, t)
	}

	if ents, err := os.ReadDir(filepath.Join(sysRoot, "bus", "pci", "devices")); err == nil {
		for _, ent := range ents {
			devDir := filepath.Join(sysRoot, "bus", "pci", "devices", ent.Name())
			clsRaw, err := os.ReadFile(filepath.Join(devDir, "class"))
			if err != nil {
				continue
			}
			cls := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(string(clsRaw))), "0x")
			var kind string
			switch {
			case strings.HasPrefix(cls, "01"):
				kind = "storage"
			case strings.HasPrefix(cls, "02"):
				kind = "nic"
			case strings.HasPrefix(cls, "03"):
				kind = "gpu"
			default:
				continue
			}
			vRaw, _ := os.ReadFile(filepath.Join(devDir, "vendor"))
			dRaw, _ := os.ReadFile(filepath.Join(devDir, "device"))
			vendor := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(string(vRaw))), "0x")
			device := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(string(dRaw))), "0x")
			if vendor != "" && device != "" {
				add(fmt.Sprintf("pci:%s:%s", vendor, device))
				add(fmt.Sprintf("%s:pci:%s", kind, vendor))
			}
		}
	}

	if ents, err := os.ReadDir(filepath.Join(sysRoot, "block")); err == nil {
		for _, ent := range ents {
			name := ent.Name()
			switch {
			case strings.HasPrefix(name, "nvme"):
				add("storage:nvme")
			case strings.HasPrefix(name, "sd"):
				add("storage:scsi")
			case strings.HasPrefix(name, "vd"):
				add("storage:virtio")
			}
		}
	}
	return tags
}

func applyLinuxReadOnlyBlockGuard(ctx context.Context) {
	if runtime.GOOS != "linux" {
		return
	}
	if _, err := exec.LookPath("blockdev"); err != nil {
		return
	}
	ents, err := os.ReadDir("/sys/block")
	if err != nil {
		return
	}
	for _, e := range ents {
		name := e.Name()
		if strings.HasPrefix(name, "loop") || strings.HasPrefix(name, "ram") || strings.HasPrefix(name, "sr") {
			continue
		}
		_ = exec.CommandContext(ctx, "blockdev", "--setro", "/dev/"+name).Run()
	}
}

type cappedBuffer struct {
	buf       bytes.Buffer
	max       int
	truncated bool
}

func (c *cappedBuffer) Write(p []byte) (int, error) {
	rem := c.max - c.buf.Len()
	if rem <= 0 {
		c.truncated = true
		return len(p), nil
	}
	if len(p) > rem {
		c.buf.Write(p[:rem])
		c.truncated = true
		return len(p), nil
	}
	return c.buf.Write(p)
}

func (c *cappedBuffer) String() string { return c.buf.String() }

func exitCodeFromErr(err error) int {
	if err == nil {
		return 0
	}
	if ee, ok := errors.AsType[*exec.ExitError](err); ok {
		return ee.ExitCode()
	}
	return 1
}

func errStr(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

func gzipBytes(b []byte) ([]byte, error) {
	var buf bytes.Buffer
	gw := gzip.NewWriter(&buf)
	if _, err := gw.Write(b); err != nil {
		return nil, err
	}
	if err := gw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func gunzipBytes(b []byte) ([]byte, error) {
	gr, err := gzip.NewReader(bytes.NewReader(b))
	if err != nil {
		return nil, err
	}
	defer func() { _ = gr.Close() }()
	return io.ReadAll(gr)
}

func splitFixed(s string, maxLen int) []string {
	if s == "" {
		return []string{""}
	}
	var out []string
	for len(s) > maxLen {
		out = append(out, s[:maxLen])
		s = s[maxLen:]
	}
	out = append(out, s)
	return out
}
