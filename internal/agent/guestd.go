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
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
)

// MaxGuestChunkBase64Len keeps both downlink SHOAL_RPC_PART and uplink SHOAL|1|...|DATA
// lines strictly under 80 columns so 80x24 BMC SSH PTYs never line-wrap frames.
const MaxGuestChunkBase64Len = 36

const maxExecCaptureBytes = 128 << 10 // 128 KiB raw stdout/stderr cap before gzip

// GuestHello is broadcast in GUEST_READY and returned by the "ping" RPC.
type GuestHello struct {
	Hostname      string   `json:"hostname,omitempty"`
	OS            string   `json:"os"`
	Arch          string   `json:"arch"`
	CDROMMount    string   `json:"cdrom_mount,omitempty"`
	CDROMFiles    []string `json:"cdrom_files,omitempty"`
	ReadOnlyDisks bool     `json:"read_only_disks"`
	HardwareTags  []string `json:"hardware_tags,omitempty"`
}

// InbandCheckSpec describes one deterministic read-only assertion evaluated inside shoal-guestd.
type InbandCheckSpec struct {
	Kind    string   `json:"kind"`              // file_exists | file_sha256 | file_contains | json_valid | gpt_or_mbr | partlabel_exists | cmd_zero
	Path    string   `json:"path,omitempty"`    // file or block device path
	Expect  string   `json:"expect,omitempty"`  // expected sha256, regex, or partition label
	Command string   `json:"command,omitempty"` // for cmd_zero
	Args    []string `json:"args,omitempty"`    // for cmd_zero
}

// InbandCheckResult reports the outcome of one InbandCheckSpec.
type InbandCheckResult struct {
	Kind   string `json:"kind"`
	Target string `json:"target"`
	Passed bool   `json:"passed"`
	Detail string `json:"detail"`
}

// GuestRPCRequest is one framed command sent from Shoal -> shoal-guestd over SOL.
type GuestRPCRequest struct {
	ID            string            `json:"id"`
	Method        string            `json:"method"` // ping | exec | stream_image | put_file | get_file | inband_check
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
	Timeout       string            `json:"timeout,omitempty"`
}

// GuestRPCResponse is gzip+base64 chunked back from shoal-guestd -> Shoal over SOL.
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
	Error         string              `json:"error,omitempty"`
}

// EncodeDownlinkRPC serializes req with gzip+base64 and splits it into <80-col
// CRC32-protected SHOAL_RPC_PART lines suitable for writing over BMC SOL.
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

// ParseUplinkDataDetail parses the <detail> field of a SHOAL|1|...|DATA marker:
// "<req_id>|<idx>/<total>|<crc32hex>|<b64_chunk>".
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
	if crc32.ChecksumIEEE([]byte(chunk)) != uint32(wantCRC) {
		return "", 0, 0, "", false
	}
	return reqID, idx, total, chunk, true
}

// ParseUplinkRPCDoneDetail parses "<req_id>|<total>|<sha256hex>" from RPC_DONE.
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

// DecodeUplinkChunks verifies the whole-payload SHA-256 and decodes GuestRPCResponse.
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

// GuestDaemon is the interactive in-guest JSON-RPC responder (`shoal-agent -mode guestd`)
// supporting both Serial-over-LAN (Serve) and in-band HTTPS (ServeHTTP).
type GuestDaemon struct {
	In                io.Reader
	Emitter           *Emitter
	Runner            ContainerRunner
	WorkDir           string
	CDROMDir          string
	ReadOnlyDisks     bool
	LinePace          time.Duration // inter-line delay on uplink DATA chunks (default 5ms)
	HeartbeatInterval time.Duration
	// BlobOpener opens a server-hosted blob:// stream (wired automatically by ServeHTTP).
	BlobOpener func(ctx context.Context, blobID string) (io.ReadCloser, error)

	mu      sync.Mutex
	history []cachedReply // last 4 replies for SHOAL_NACK selective retransmit
}

// Serve emits GUEST_READY and processes framed SHOAL_RPC_PART / SHOAL_NACK commands until EOF or ctx cancel.
func (d *GuestDaemon) Serve(ctx context.Context) error {
	if d.In == nil || d.Emitter == nil {
		return fmt.Errorf("guestd: reader and emitter are required")
	}
	if d.WorkDir != "" {
		_ = os.MkdirAll(d.WorkDir, 0o755)
	}
	if d.ReadOnlyDisks {
		applyLinuxReadOnlyBlockGuard(ctx)
	}

	hello := d.collectHello()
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
				d.handlePartLine(ctx, line[idx:], pending, &activePhase)
			} else if idx := strings.Index(line, "SHOAL_NACK|"); idx >= 0 {
				d.handleNackLine(line[idx:])
			}
		}
	}
}

func (d *GuestDaemon) handlePartLine(ctx context.Context, line string, pending map[string]*inboundRPCBuffer, activePhase *sync.Map) {
	// Format: SHOAL_RPC_PART|1|<req_id>|<idx>/<total>|<crc32hex>|<b64_chunk>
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
	if crc32.ChecksumIEEE([]byte(chunk)) != uint32(wantCRC) {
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
	for i := 0; i < tot; i++ {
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
	resp := d.dispatch(ctx, req)
	activePhase.Store("p", "GUEST_IDLE")
	d.sendResponse(resp)
}

func (d *GuestDaemon) handleNackLine(line string) {
	// Format: SHOAL_NACK|<req_id>|<comma_indices>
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
	for _, s := range strings.Split(parts[2], ",") {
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

func (d *GuestDaemon) dispatch(ctx context.Context, req GuestRPCRequest) GuestRPCResponse {
	start := time.Now()
	timeout := 15 * time.Minute
	if strings.TrimSpace(req.Timeout) != "" {
		if dur, err := time.ParseDuration(strings.TrimSpace(req.Timeout)); err == nil && dur > 0 {
			timeout = dur
		}
	}
	rctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	var resp GuestRPCResponse
	switch strings.ToLower(strings.TrimSpace(req.Method)) {
	case "ping":
		h := d.collectHello()
		resp = GuestRPCResponse{ID: req.ID, OK: true, ExitCode: 0, Hello: &h}
	case "exec":
		resp = d.execCmd(rctx, req)
	case "stream_image":
		resp = d.streamImage(rctx, req)
	case "put_file":
		resp = d.putFile(req)
	case "get_file":
		resp = d.getFile(req)
	case "inband_check":
		resp = d.runInbandChecks(rctx, req.Checks)
	default:
		resp = GuestRPCResponse{ID: req.ID, OK: false, ExitCode: 2, Error: "unknown method " + req.Method}
	}
	resp.ID = req.ID
	resp.DurationMS = time.Since(start).Milliseconds()
	return resp
}

func (d *GuestDaemon) execCmd(ctx context.Context, req GuestRPCRequest) GuestRPCResponse {
	var outBuf, errBuf cappedBuffer
	outBuf.max = maxExecCaptureBytes
	errBuf.max = maxExecCaptureBytes

	if strings.TrimSpace(req.ContainerTar) != "" {
		imagePath := strings.TrimSpace(req.ContainerTar)
		if strings.HasPrefix(imagePath, "blob://") {
			if d.BlobOpener == nil {
				return GuestRPCResponse{OK: false, ExitCode: 2, Error: "blob:// container_tar requires HTTP guest transport"}
			}
			blobID := strings.TrimSpace(strings.TrimPrefix(imagePath, "blob://"))
			rc, berr := d.BlobOpener(ctx, blobID)
			if berr != nil {
				return GuestRPCResponse{OK: false, ExitCode: 1, Error: "open blob container_tar: " + berr.Error()}
			}
			tmpDir := d.WorkDir
			if tmpDir == "" {
				tmpDir = os.TempDir()
			}
			_ = os.MkdirAll(tmpDir, 0o755)
			tmpFile, terr := os.CreateTemp(tmpDir, "shoal-container-*.tar")
			if terr != nil {
				_ = rc.Close()
				return GuestRPCResponse{OK: false, ExitCode: 1, Error: "create temp container tar: " + terr.Error()}
			}
			tmpPath := tmpFile.Name()
			_, cerr := io.Copy(tmpFile, rc)
			_ = rc.Close()
			closeErr := tmpFile.Close()
			if cerr != nil || closeErr != nil {
				_ = os.Remove(tmpPath)
				if cerr != nil {
					return GuestRPCResponse{OK: false, ExitCode: 1, Error: "download blob container_tar: " + cerr.Error()}
				}
				return GuestRPCResponse{OK: false, ExitCode: 1, Error: "close temp container tar: " + closeErr.Error()}
			}
			defer os.Remove(tmpPath)
			imagePath = tmpPath
		}
		spec := ContainerSpec{
			Name:  req.ID,
			Image: imagePath,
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
		rawClose io.Closer
		reader   io.Reader
		zstdCmd  *exec.Cmd
		totalRaw int64
	)
	if strings.HasPrefix(src, "blob://") {
		if d.BlobOpener == nil {
			return GuestRPCResponse{OK: false, ExitCode: 2, Error: "blob:// source requires HTTP guest transport"}
		}
		blobID := strings.TrimSpace(strings.TrimPrefix(src, "blob://"))
		rc, berr := d.BlobOpener(ctx, blobID)
		if berr != nil {
			return GuestRPCResponse{OK: false, ExitCode: 1, Error: "open blob source: " + berr.Error()}
		}
		rawClose = rc
		defer rawClose.Close()

		br := bufio.NewReaderSize(rc, 64<<10)
		magic, _ := br.Peek(4)
		switch {
		case len(magic) >= 2 && magic[0] == 0x1f && magic[1] == 0x8b:
			gz, gerr := gzip.NewReader(br)
			if gerr != nil {
				return GuestRPCResponse{OK: false, ExitCode: 1, Error: gerr.Error()}
			}
			defer gz.Close()
			reader = gz
		case len(magic) >= 3 && magic[0] == 'B' && magic[1] == 'Z' && magic[2] == 'h':
			reader = bzip2.NewReader(br)
		case len(magic) >= 4 && magic[0] == 0x28 && magic[1] == 0xb5 && magic[2] == 0x2f && magic[3] == 0xfd:
			zstdCmd = exec.CommandContext(ctx, "zstdcat")
			zstdCmd.Stdin = br
			pipe, perr := zstdCmd.StdoutPipe()
			if perr != nil {
				return GuestRPCResponse{OK: false, ExitCode: 1, Error: perr.Error()}
			}
			if serr := zstdCmd.Start(); serr != nil {
				return GuestRPCResponse{OK: false, ExitCode: 1, Error: "zstdcat: " + serr.Error()}
			}
			reader = pipe
		default:
			reader = br
		}
	} else {
		inFile, err := os.Open(src)
		if err != nil {
			return GuestRPCResponse{OK: false, ExitCode: 1, Error: err.Error()}
		}
		defer inFile.Close()
		st, err := inFile.Stat()
		if err != nil {
			return GuestRPCResponse{OK: false, ExitCode: 1, Error: err.Error()}
		}

		reader = inFile
		totalRaw = st.Size()
		lower := strings.ToLower(src)
		switch {
		case strings.HasSuffix(lower, ".gz"):
			gz, gerr := gzip.NewReader(inFile)
			if gerr != nil {
				return GuestRPCResponse{OK: false, ExitCode: 1, Error: gerr.Error()}
			}
			defer gz.Close()
			reader = gz
			totalRaw = 0
		case strings.HasSuffix(lower, ".bz2"):
			reader = bzip2.NewReader(inFile)
			totalRaw = 0
		case strings.HasSuffix(lower, ".zst") || strings.HasSuffix(lower, ".zstd"):
			zstdCmd = exec.CommandContext(ctx, "zstdcat", src)
			pipe, perr := zstdCmd.StdoutPipe()
			if perr != nil {
				return GuestRPCResponse{OK: false, ExitCode: 1, Error: perr.Error()}
			}
			if serr := zstdCmd.Start(); serr != nil {
				return GuestRPCResponse{OK: false, ExitCode: 1, Error: "zstdcat: " + serr.Error()}
			}
			reader = pipe
			totalRaw = 0
		}
	}

	outFile, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return GuestRPCResponse{OK: false, ExitCode: 1, Error: err.Error()}
	}
	defer outFile.Close()

	if d.Emitter != nil {
		_ = d.Emitter.Emit("IMAGE_WRITE", 0, "OK", fmt.Sprintf("streaming %s -> %s", filepath.Base(src), filepath.Base(dst)))
	}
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
					if d.Emitter != nil {
						_ = d.Emitter.Emit("IMAGE_WRITE", pct, "OK", fmt.Sprintf("wrote %d bytes", written))
					}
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
	if zstdCmd != nil {
		if werr := zstdCmd.Wait(); werr != nil {
			return GuestRPCResponse{OK: false, ExitCode: 1, Error: "zstdcat: " + werr.Error()}
		}
	}
	if err := outFile.Sync(); err != nil {
		return GuestRPCResponse{OK: false, ExitCode: 1, Error: err.Error()}
	}
	if _, err := exec.LookPath("partprobe"); err == nil {
		_ = exec.CommandContext(ctx, "partprobe", dst).Run()
	}
	defaultUdevSettle(ctx)
	if d.Emitter != nil {
		_ = d.Emitter.Emit("IMAGE_WRITE", 100, "OK", fmt.Sprintf("streamed %d bytes to %s", written, filepath.Base(dst)))
	}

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
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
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

func (d *GuestDaemon) getFile(req GuestRPCRequest) GuestRPCResponse {
	src := strings.TrimSpace(req.Path)
	if src == "" {
		return GuestRPCResponse{OK: false, ExitCode: 2, Error: "path is required"}
	}
	maxB := req.MaxBytes
	if maxB <= 0 {
		maxB = maxExecCaptureBytes
	}
	f, err := os.Open(src)
	if err != nil {
		return GuestRPCResponse{OK: false, ExitCode: 1, Error: err.Error()}
	}
	defer f.Close()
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
		defer f.Close()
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
		byPart := filepath.Join("/dev/disk/by-partlabel", label)
		if _, err := os.Stat(byPart); err == nil {
			return InbandCheckResult{Kind: kind, Target: label, Passed: true, Detail: byPart + " present"}
		}
		// Fallback: scan /sys/class/block/*/uevent for PARTNAME=<label>.
		matches, _ := filepath.Glob("/sys/class/block/*/uevent")
		for _, uev := range matches {
			if b, err := os.ReadFile(uev); err == nil {
				for _, ln := range strings.Split(string(b), "\n") {
					if strings.TrimSpace(ln) == "PARTNAME="+label {
						return InbandCheckResult{Kind: kind, Target: label, Passed: true, Detail: filepath.Dir(uev) + " has PARTNAME=" + label}
					}
				}
			}
		}
		return InbandCheckResult{Kind: kind, Target: label, Passed: false, Detail: "partition label not found"}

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

// discoverHardwareTags scans sysfs PCI storage/network/display classes and block
// devices to produce compact, vendor-neutral discovery tags (e.g. "pci:1af4:1000",
// "storage:nvme", "nic:1af4") for guidance & script matching.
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
			// 01xxxx = Mass storage, 02xxxx = Network controller, 03xxxx = Display/GPU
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
	var ee *exec.ExitError
	if errors.As(err, &ee) {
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
	defer gr.Close()
	return io.ReadAll(gr)
}

func splitFixed(s string, maxLen int) []string {
	if len(s) == 0 {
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
