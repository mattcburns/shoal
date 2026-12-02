// SPDX-License-Identifier: AGPL-3.0-or-later

package primitives

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/mattcburns/shoal/internal/agent"
	"github.com/mattcburns/shoal/internal/common/blobstore"
	"github.com/mattcburns/shoal/internal/common/eventlog"
	"github.com/mattcburns/shoal/internal/common/models"
	"github.com/mattcburns/shoal/internal/common/redfish"
	"github.com/mattcburns/shoal/internal/core/ocr"
	"github.com/mattcburns/shoal/internal/observe/sol"
)

var (
	ansiCSIRe = regexp.MustCompile(`\x1b\[[0-9;?]*[ -/]*[@-~]`)
	ansiOSCRe = regexp.MustCompile(`\x1b\][^\x07\x1b]*(?:\x07|\x1b\\)`)
	ansiESCRe = regexp.MustCompile(`\x1b[@-_]`)
)

// StripANSI removes VT100/ANSI cursor, color, and OSC sequences and resolves
// carriage-return line overwrites so BIOS/UEFI TUI output stays readable.
func StripANSI(s string) string {
	s = ansiOSCRe.ReplaceAllString(s, "")
	s = ansiCSIRe.ReplaceAllString(s, "")
	s = ansiESCRe.ReplaceAllString(s, "")
	s = strings.ReplaceAll(s, "\x00", "")
	if idx := strings.LastIndexByte(s, '\r'); idx >= 0 && idx < len(s)-1 {
		s = s[idx+1:]
	}
	return strings.TrimRight(s, "\r")
}

var namedConsoleKeys = map[string]string{
	"ENTER":        "\r",
	"RETURN":       "\r",
	"ESC":          "\x1b",
	"ESCAPE":       "\x1b",
	"TAB":          "\t",
	"SPACE":        " ",
	"BACKSPACE":    "\x7f",
	"UP":           "\x1b[A",
	"DOWN":         "\x1b[B",
	"RIGHT":        "\x1b[C",
	"LEFT":         "\x1b[D",
	"F1":           "\x1bOP",
	"F2":           "\x1bOQ",
	"F3":           "\x1bOR",
	"F4":           "\x1bOS",
	"F5":           "\x1b[15~",
	"F6":           "\x1b[17~",
	"F7":           "\x1b[18~",
	"F8":           "\x1b[19~",
	"F9":           "\x1b[20~",
	"F10":          "\x1b[21~",
	"F11":          "\x1b[23~",
	"F12":          "\x1b[24~",
	"CTRL_C":       "\x03",
	"CTRL_D":       "\x04",
	"CTRL_ALT_DEL": "\x1b\x5b\x33\x7e",
}

// ConsoleReadResult returns buffered serial output from a job's SOL session.
type ConsoleReadResult struct {
	Text             string  `json:"text"`
	NextOffset       int     `json:"next_offset"`
	TotalBytes       int     `json:"total_bytes"`
	Connected        bool    `json:"connected"`
	LastActivityAgeS float64 `json:"last_activity_age_s,omitempty"`
	LatestSeq        uint64  `json:"latest_seq"`
}

// ConsoleExpectResult describes the outcome of blocking for a console pattern.
type ConsoleExpectResult struct {
	Matched        bool   `json:"matched"`
	MatchedPattern string `json:"matched_pattern,omitempty"`
	MatchedLine    string `json:"matched_line,omitempty"`
	ErrorMatched   bool   `json:"error_matched,omitempty"`
	Stalled        bool   `json:"stalled,omitempty"`
	TimedOut       bool   `json:"timed_out,omitempty"`
	TailText       string `json:"tail_text,omitempty"`
	NextOffset     int    `json:"next_offset"`
	LatestSeq      uint64 `json:"latest_seq"`
}

// ConsoleScreenshotResult returns metadata (and optional OCR) for a BMC KVM frame capture.
type ConsoleScreenshotResult struct {
	Blob       blobstore.Meta `json:"blob"`
	Vendor     string         `json:"vendor,omitempty"`
	MediaType  string         `json:"media_type,omitempty"`
	OCR        *ocr.Result    `json:"ocr,omitempty"`
	LatestSeq  uint64         `json:"latest_seq"`
}

// GuestBootLiveRequest configures `guest.boot_live`.
type GuestBootLiveRequest struct {
	JobID          string                `json:"job_id"`
	Overlays       []OverlaySpec         `json:"overlays,omitempty"`
	SerialTarget   string                `json:"serial_target,omitempty"`   // optional host:port for tcp_sol
	BootDelivery   string                `json:"boot_delivery,omitempty"`   // "virtual_media" (default) | "ipxe"
	GuestTransport string                `json:"guest_transport,omitempty"` // "sol" (default) | "http"
	Net            *agent.GuestNetConfig `json:"net,omitempty"`             // optional static/DHCP/VLAN config (HTTP transport)
	Timeout        time.Duration         `json:"-"`
	TimeoutStr     string                `json:"timeout,omitempty"`
}

// GuestBootLiveResult returns the mounted VirtualISO and live guest handshake details.
type GuestBootLiveResult struct {
	Mount     MountedVirtualISO `json:"mount,omitempty"`
	Hello     agent.GuestHello  `json:"hello"`
	LatestSeq uint64            `json:"latest_seq"`
}

type pendingGuestRPC struct {
	reqID  string
	chunks map[int]string
	done   chan guestRPCOutcome
}

type guestRPCOutcome struct {
	resp agent.GuestRPCResponse
	err  error
}

type jobSOLSession struct {
	jobID    string
	deviceID string
	rawFile  *os.File

	mu           sync.Mutex
	trans        sol.Transport
	cancel       context.CancelFunc
	connected    bool
	cleanBytes   []byte
	lines        []string
	lastActivity time.Time
	guestReady   bool
	guestHello   agent.GuestHello
	pendingRPCs  map[string]*pendingGuestRPC
	rpcMu        sync.Mutex // serializes concurrent CallGuestRPC writes/waits on the single UART
	notify       chan struct{}
	linePace     time.Duration
}

const maxRAMConsoleBytes = 512 << 10 // retain last 512 KiB clean console text in RAM

func newJobSOLSession(jobID, deviceID, jobsDir string, pace time.Duration) *jobSOLSession {
	var rf *os.File
	if jobsDir != "" {
		_ = os.MkdirAll(jobsDir, 0o700)
		rf, _ = os.OpenFile(filepath.Join(jobsDir, jobID+".sol.raw"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	}
	return &jobSOLSession{
		jobID:       jobID,
		deviceID:    deviceID,
		rawFile:     rf,
		pendingRPCs: make(map[string]*pendingGuestRPC),
		notify:      make(chan struct{}),
		linePace:    pace,
	}
}

func (s *jobSOLSession) broadcastLocked() {
	ch := s.notify
	s.notify = make(chan struct{})
	close(ch)
}

func (s *jobSOLSession) close() {
	s.mu.Lock()
	cancel := s.cancel
	s.cancel = nil
	tr := s.trans
	s.trans = nil
	s.connected = false
	rf := s.rawFile
	s.rawFile = nil
	for _, p := range s.pendingRPCs {
		select {
		case p.done <- guestRPCOutcome{err: fmt.Errorf("SOL session closed")}:
		default:
		}
	}
	s.pendingRPCs = map[string]*pendingGuestRPC{}
	s.broadcastLocked()
	s.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	if tr != nil {
		_ = tr.Close()
	}
	if rf != nil {
		_ = rf.Close()
	}
}

func (s *jobSOLSession) writeBytes(p []byte) (int, error) {
	s.mu.Lock()
	tr := s.trans
	conn := s.connected
	s.mu.Unlock()
	if !conn || tr == nil {
		return 0, fmt.Errorf("SOL session is not connected")
	}
	wt, ok := tr.(sol.WritableTransport)
	if !ok {
		return 0, fmt.Errorf("active SOL transport does not support outbound writes")
	}
	return wt.Write(p)
}

func (k *Kernel) ingestSOLLine(sess *jobSOLSession, rawLine string) {
	now := time.Now().UTC()
	clean := StripANSI(rawLine)
	mk, isMarker := sol.ParseLine(clean)
	isInternalFrame := isMarker && (mk.Phase == "DATA" || mk.Phase == "RPC_DONE" || mk.State == "HEARTBEAT")

	sess.mu.Lock()
	sess.lastActivity = now
	if sess.rawFile != nil {
		_, _ = sess.rawFile.WriteString(rawLine + "\n")
	}
	if clean != "" && !isInternalFrame {
		sess.lines = append(sess.lines, clean)
		if len(sess.lines) > 2000 {
			sess.lines = sess.lines[len(sess.lines)-2000:]
		}
		sess.cleanBytes = append(sess.cleanBytes, (clean + "\n")...)
		if len(sess.cleanBytes) > maxRAMConsoleBytes {
			sess.cleanBytes = sess.cleanBytes[len(sess.cleanBytes)-maxRAMConsoleBytes:]
		}
	}
	sess.mu.Unlock()

	// Check for structured SHOAL|1|... protocol markers.
	if isMarker {
		switch mk.Phase {
		case "GUEST_READY":
			var hello agent.GuestHello
			if b, err := base64.StdEncoding.DecodeString(strings.TrimSpace(mk.Detail)); err == nil {
				_ = json.Unmarshal(b, &hello)
			}
			sess.mu.Lock()
			sess.guestReady = true
			sess.guestHello = hello
			sess.broadcastLocked()
			sess.mu.Unlock()
			_, _ = k.events.Append(context.Background(), eventlog.Event{
				DeviceID: sess.deviceID,
				JobID:    sess.jobID,
				Source:   "guest",
				Type:     "guest.ready",
				Summary:  fmt.Sprintf("shoal-guestd ready (%s/%s, ro_disks=%v)", hello.OS, hello.Arch, hello.ReadOnlyDisks),
				Data: map[string]any{
					"hostname":        hello.Hostname,
					"os":              hello.OS,
					"arch":            hello.Arch,
					"cdrom_mount":     hello.CDROMMount,
					"cdrom_files":     hello.CDROMFiles,
					"read_only_disks": hello.ReadOnlyDisks,
				},
			})
			return

		case "DATA":
			if reqID, idx, _, chunk, ok := agent.ParseUplinkDataDetail(mk.Detail); ok {
				sess.mu.Lock()
				if p, exists := sess.pendingRPCs[reqID]; exists {
					p.chunks[idx] = chunk
				}
				sess.broadcastLocked()
				sess.mu.Unlock()
				return
			}

		case "RPC_DONE":
			if reqID, total, shaHex, ok := agent.ParseUplinkRPCDoneDetail(mk.Detail); ok {
				sess.mu.Lock()
				p := sess.pendingRPCs[reqID]
				if p == nil {
					sess.mu.Unlock()
					return
				}
				var missing []string
				ordered := make([]string, total)
				for i := 0; i < total; i++ {
					ch, has := p.chunks[i]
					if !has {
						missing = append(missing, strconv.Itoa(i))
					} else {
						ordered[i] = ch
					}
				}
				if len(missing) > 0 {
					sess.mu.Unlock()
					// Request selective retransmit over full-duplex SOL!
					_, _ = sess.writeBytes([]byte("SHOAL_NACK|" + reqID + "|" + strings.Join(missing, ",") + "\n"))
					return
				}
				delete(sess.pendingRPCs, reqID)
				sess.broadcastLocked()
				sess.mu.Unlock()

				resp, err := agent.DecodeUplinkChunks(ordered, shaHex)
				_, _ = sess.writeBytes([]byte("SHOAL_ACK|" + reqID + "|OK\n"))
				select {
				case p.done <- guestRPCOutcome{resp: resp, err: err}:
				default:
				}
				return
			}
		}

		// Standard SHOAL|1|... marker (BOOT, IMAGE_WRITE, FIRSTBOOT_OK, DONE, HEARTBEAT, ERROR).
		if mk.State != "HEARTBEAT" {
			sev := eventlog.SeverityInfo
			if mk.State == "ERROR" {
				sev = eventlog.SeverityError
			} else if mk.State == "WARN" {
				sev = eventlog.SeverityWarn
			}
			_, _ = k.events.Append(context.Background(), eventlog.Event{
				DeviceID: sess.deviceID,
				JobID:    sess.jobID,
				Source:   "console",
				Type:     "sol.marker",
				Severity: sev,
				Summary:  fmt.Sprintf("SOL %s (%s) %s", mk.Phase, mk.State, mk.Detail),
				Data: map[string]any{
					"phase":   mk.Phase,
					"state":   mk.State,
					"percent": mk.Percent,
					"detail":  mk.Detail,
				},
			})
		}
	}

	sess.mu.Lock()
	sess.broadcastLocked()
	sess.mu.Unlock()
}

// ensureSOLSession opens (or returns the already-connected) SOL multiplexer for an active job.
func (k *Kernel) ensureSOLSession(ctx context.Context, j AgentJob, serialTargetOverride string) (*jobSOLSession, error) {
	k.mu.Lock()
	if k.solSessions == nil {
		k.solSessions = map[string]*jobSOLSession{}
	}
	sess := k.solSessions[j.ID]
	if sess == nil {
		pace := k.solLinePace
		if pace < 0 {
			pace = 0
		}
		sess = newJobSOLSession(j.ID, j.DeviceID, k.jobsDir, pace)
		k.solSessions[j.ID] = sess
	}
	k.mu.Unlock()

	sess.mu.Lock()
	if sess.connected && sess.trans != nil {
		sess.mu.Unlock()
		return sess, nil
	}
	sess.mu.Unlock()

	transportKind := k.serialTransport
	if transportKind == "" {
		transportKind = "redfish_sol"
	}
	target := j.BMCEndpoint
	if strings.TrimSpace(serialTargetOverride) != "" {
		transportKind = "tcp_sol"
		target = strings.TrimSpace(serialTargetOverride)
	} else if transportKind == "tcp_sol" && j.SerialTarget != "" {
		target = j.SerialTarget
	}

	ws := models.WatchSession{
		ID:              "agsol-" + j.ID,
		JobID:           j.ID,
		DeviceID:        j.DeviceID,
		Transport:       transportKind,
		Target:          target,
		RedfishSystemID: j.SystemID,
		CredentialRef:   j.CredentialRef,
	}
	var tr sol.Transport
	if k.newSOLTransport != nil {
		tr = k.newSOLTransport(ws)
	} else {
		factory := sol.NewTransportFactory(sol.RedfishSOLConfig{
			NewBMC:          k.newBMC,
			Secrets:         k.secrets,
			AuthMode:        k.authMode,
			TLSMode:         k.tlsMode,
			CAFile:          k.caFile,
			DefaultUsername: k.defBMCUser,
			DefaultPassword: k.defBMCPass,
		})
		tr = factory(ws)
	}

	runCtx, cancel := context.WithCancel(context.Background())
	lineCh, err := tr.Open(runCtx, target)
	if err != nil {
		cancel()
		return nil, fmt.Errorf("%w: attach SOL (%s %s): %v", ErrHardware, transportKind, target, err)
	}

	var rawAct <-chan struct{}
	if ar, ok := tr.(sol.ActivityReporter); ok {
		rawAct = ar.Activity()
	}

	sess.mu.Lock()
	sess.trans = tr
	sess.cancel = cancel
	sess.connected = true
	sess.lastActivity = time.Now().UTC()
	sess.mu.Unlock()

	_, _ = k.events.Append(ctx, eventlog.Event{
		DeviceID: j.DeviceID,
		JobID:    j.ID,
		Source:   "console",
		Type:     "sol.connected",
		Summary:  fmt.Sprintf("attached %s SOL stream (%s)", transportKind, target),
	})

	go func() {
		defer func() {
			sess.mu.Lock()
			sess.connected = false
			sess.broadcastLocked()
			sess.mu.Unlock()
			_ = tr.Close()
		}()
		for {
			select {
			case <-runCtx.Done():
				return
			case <-rawAct:
				sess.mu.Lock()
				sess.lastActivity = time.Now().UTC()
				sess.mu.Unlock()
			case ln, ok := <-lineCh:
				if !ok {
					_, _ = k.events.Append(context.Background(), eventlog.Event{
						DeviceID: j.DeviceID,
						JobID:    j.ID,
						Source:   "console",
						Type:     "sol.disconnected",
						Severity: eventlog.SeverityWarn,
						Summary:  "SOL stream closed",
					})
					return
				}
				k.ingestSOLLine(sess, ln)
			}
		}
	}()
	return sess, nil
}

// ConsoleRead returns ANSI-sanitized serial output from the job's SOL session,
// attaching on-demand if not yet connected.
func (k *Kernel) ConsoleRead(ctx context.Context, jobID string, sinceOffset, tailLines int, serialTarget string) (ConsoleReadResult, error) {
	j, err := k.getActiveOrPausedJob(jobID)
	if err != nil {
		return ConsoleReadResult{}, err
	}
	sess, err := k.ensureSOLSession(ctx, j, serialTarget)
	if err != nil {
		return ConsoleReadResult{}, err
	}

	sess.mu.Lock()
	total := len(sess.cleanBytes)
	conn := sess.connected
	lastAct := sess.lastActivity
	var text string
	if tailLines > 0 && sinceOffset == 0 {
		n := len(sess.lines)
		start := 0
		if n > tailLines {
			start = n - tailLines
		}
		text = strings.Join(sess.lines[start:], "\n")
	} else {
		off := sinceOffset
		if off < 0 {
			off = 0
		}
		if off > total {
			off = total
		}
		text = string(sess.cleanBytes[off:])
	}
	sess.mu.Unlock()

	var age float64
	if !lastAct.IsZero() {
		age = time.Since(lastAct).Seconds()
	}
	return ConsoleReadResult{
		Text:             text,
		NextOffset:       total,
		TotalBytes:       total,
		Connected:        conn,
		LastActivityAgeS: age,
		LatestSeq:        k.events.LatestSeq(),
	}, nil
}

// ConsoleExpect blocks until one of patterns (or errorPatterns) matches the SOL console,
// or until stallTimeout / ctx expires.
func (k *Kernel) ConsoleExpect(ctx context.Context, jobID string, patterns, errorPatterns []string, stallTimeout time.Duration, serialTarget string) (ConsoleExpectResult, error) {
	if len(patterns) == 0 {
		return ConsoleExpectResult{}, fmt.Errorf("%w: at least one pattern regex is required", ErrValidation)
	}
	wantRes := make([]*regexp.Regexp, 0, len(patterns))
	for _, p := range patterns {
		re, err := regexp.Compile(p)
		if err != nil {
			return ConsoleExpectResult{}, fmt.Errorf("%w: invalid pattern %q: %v", ErrValidation, p, err)
		}
		wantRes = append(wantRes, re)
	}
	errRes := make([]*regexp.Regexp, 0, len(errorPatterns))
	for _, p := range errorPatterns {
		re, err := regexp.Compile(p)
		if err != nil {
			return ConsoleExpectResult{}, fmt.Errorf("%w: invalid error_pattern %q: %v", ErrValidation, p, err)
		}
		errRes = append(errRes, re)
	}

	j, err := k.getActiveOrPausedJob(jobID)
	if err != nil {
		return ConsoleExpectResult{}, err
	}
	sess, err := k.ensureSOLSession(ctx, j, serialTarget)
	if err != nil {
		return ConsoleExpectResult{}, err
	}

	scanIdx := 0
	for {
		sess.mu.Lock()
		nLines := len(sess.lines)
		totalBytes := len(sess.cleanBytes)
		lastAct := sess.lastActivity
		if scanIdx > nLines {
			scanIdx = 0
		}
		for i := scanIdx; i < nLines; i++ {
			ln := sess.lines[i]
			for idx, re := range errRes {
				if re.MatchString(ln) {
					tail := tailSlice(sess.lines, 20)
					sess.mu.Unlock()
					_, _ = k.events.Append(ctx, eventlog.Event{
						DeviceID: j.DeviceID,
						JobID:    jobID,
						Source:   "console",
						Type:     "sol.error_pattern_matched",
						Severity: eventlog.SeverityError,
						Summary:  fmt.Sprintf("console matched error pattern %q: %s", errorPatterns[idx], ln),
					})
					return ConsoleExpectResult{
						ErrorMatched:   true,
						MatchedPattern: errorPatterns[idx],
						MatchedLine:    ln,
						TailText:       tail,
						NextOffset:     totalBytes,
						LatestSeq:      k.events.LatestSeq(),
					}, nil
				}
			}
			for idx, re := range wantRes {
				if re.MatchString(ln) {
					tail := tailSlice(sess.lines, 20)
					sess.mu.Unlock()
					_, _ = k.events.Append(ctx, eventlog.Event{
						DeviceID: j.DeviceID,
						JobID:    jobID,
						Source:   "console",
						Type:     "sol.pattern_matched",
						Summary:  fmt.Sprintf("console matched %q: %s", patterns[idx], ln),
						Data:     map[string]any{"pattern": patterns[idx], "line": ln},
					})
					return ConsoleExpectResult{
						Matched:        true,
						MatchedPattern: patterns[idx],
						MatchedLine:    ln,
						TailText:       tail,
						NextOffset:     totalBytes,
						LatestSeq:      k.events.LatestSeq(),
					}, nil
				}
			}
		}
		scanIdx = nLines
		tail := tailSlice(sess.lines, 20)
		ch := sess.notify
		sess.mu.Unlock()

		if stallTimeout > 0 && !lastAct.IsZero() && time.Since(lastAct) >= stallTimeout {
			_, _ = k.events.Append(ctx, eventlog.Event{
				DeviceID: j.DeviceID,
				JobID:    jobID,
				Source:   "console",
				Type:     "sol.stalled",
				Severity: eventlog.SeverityWarn,
				Summary:  fmt.Sprintf("SOL console stalled for %s", stallTimeout),
			})
			return ConsoleExpectResult{
				Stalled:    true,
				TailText:   tail,
				NextOffset: totalBytes,
				LatestSeq:  k.events.LatestSeq(),
			}, nil
		}

		var stallTimer <-chan time.Time
		if stallTimeout > 0 {
			rem := stallTimeout - time.Since(lastAct)
			if rem <= 0 {
				rem = time.Millisecond
			}
			t := time.NewTimer(rem)
			stallTimer = t.C
			defer t.Stop()
		}

		select {
		case <-ctx.Done():
			return ConsoleExpectResult{
				TimedOut:   true,
				TailText:   tail,
				NextOffset: totalBytes,
				LatestSeq:  k.events.LatestSeq(),
			}, nil
		case <-stallTimer:
		case <-ch:
		}
	}
}

// ConsoleSend writes text or a named key sequence over full-duplex SOL.
func (k *Kernel) ConsoleSend(ctx context.Context, jobID, text, key, serialTarget string) (int, uint64, error) {
	k.mu.Lock()
	j, err := k.requireActiveJobLocked(jobID)
	if err != nil {
		k.mu.Unlock()
		return 0, 0, err
	}
	if !j.AllowDisruptive {
		k.mu.Unlock()
		return 0, 0, fmt.Errorf("%w: console.send requires allow_disruptive", ErrPolicyBlocked)
	}
	jobCopy := cloneJob(j)
	k.mu.Unlock()

	var payload []byte
	if strings.TrimSpace(key) != "" {
		seq, ok := namedConsoleKeys[strings.ToUpper(strings.TrimSpace(key))]
		if !ok {
			return 0, 0, fmt.Errorf("%w: unknown key %q (supported: ENTER, ESC, TAB, F1..F12, UP, DOWN, CTRL_C, CTRL_ALT_DEL)", ErrValidation, key)
		}
		payload = []byte(seq)
	} else if text != "" {
		payload = []byte(text)
	} else {
		return 0, 0, fmt.Errorf("%w: either text or key is required", ErrValidation)
	}

	sess, err := k.ensureSOLSession(ctx, jobCopy, serialTarget)
	if err != nil {
		return 0, 0, err
	}
	n, err := sess.writeBytes(payload)
	if err != nil {
		return 0, 0, fmt.Errorf("%w: %v", ErrHardware, err)
	}
	ev, _ := k.events.Append(ctx, eventlog.Event{
		DeviceID: jobCopy.DeviceID,
		JobID:    jobID,
		Source:   "console",
		Type:     "console.sent",
		Summary:  fmt.Sprintf("sent %d byte(s) over SOL", n),
		Data:     map[string]any{"bytes": n, "key": strings.ToUpper(strings.TrimSpace(key))},
	})
	return n, ev.Seq, nil
}

// ConsoleScreenshot captures a BMC virtual KVM frame into blobstore and optionally runs vision OCR.
func (k *Kernel) ConsoleScreenshot(ctx context.Context, jobID string, kind redfish.ScreenshotKind, runOCR bool) (ConsoleScreenshotResult, error) {
	j, err := k.getActiveOrPausedJob(jobID)
	if err != nil {
		return ConsoleScreenshotResult{}, err
	}
	if kind == "" {
		kind = redfish.ScreenshotCurrent
	}
	bmc, err := k.openJobBMC(ctx, j)
	if err != nil {
		return ConsoleScreenshotResult{}, fmt.Errorf("%w: %v", ErrHardware, err)
	}
	defer func() { _ = bmc.Close(context.Background()) }()

	sys, err := bmc.GetSystem(ctx, j.SystemID)
	if err != nil {
		return ConsoleScreenshotResult{}, fmt.Errorf("%w: get system: %v", ErrHardware, err)
	}
	shot, err := bmc.CaptureScreenshot(ctx, sys.ID, kind)
	if err != nil {
		return ConsoleScreenshotResult{}, fmt.Errorf("%w: capture screenshot: %v", ErrHardware, err)
	}
	ext := ".png"
	if strings.Contains(strings.ToLower(shot.MediaType), "jpeg") || strings.Contains(strings.ToLower(shot.MediaType), "jpg") {
		ext = ".jpg"
	}
	meta, err := k.blobs.Put(ctx, blobstore.PutRequest{
		JobID:    jobID,
		Filename: "screenshot-" + string(kind) + ext,
		Data:     shot.Image,
	})
	if err != nil {
		return ConsoleScreenshotResult{}, fmt.Errorf("%w: save screenshot blob: %v", ErrHardware, err)
	}

	var ocrRes *ocr.Result
	if runOCR {
		if k.ocrSvc == nil {
			return ConsoleScreenshotResult{}, fmt.Errorf("%w: -ocr requested but AI vision service is not configured", ErrValidation)
		}
		res, oerr := k.ocrSvc.AnalyzeFailureScreen(ctx, shot.Image, shot.MediaType)
		if oerr != nil {
			return ConsoleScreenshotResult{}, fmt.Errorf("%w: vision OCR: %v", ErrHardware, oerr)
		}
		ocrRes = &res
	}

	ev, _ := k.events.Append(ctx, eventlog.Event{
		DeviceID: j.DeviceID,
		JobID:    jobID,
		Source:   "console",
		Type:     "kvm.screenshot_captured",
		Summary:  fmt.Sprintf("captured KVM screenshot (%d bytes, %s)", meta.SizeBytes, shot.MediaType),
		Data: map[string]any{
			"blob_id":    meta.ID,
			"media_type": shot.MediaType,
			"vendor":     string(shot.Vendor),
			"ocr":        ocrRes,
		},
	})
	return ConsoleScreenshotResult{
		Blob:      meta,
		Vendor:    string(shot.Vendor),
		MediaType: shot.MediaType,
		OCR:       ocrRes,
		LatestSeq: ev.Seq,
	}, nil
}

// GuestBootLive composes a shoal-live VirtualISO (with optional extra overlays), mounts it,
// boots the host into shoal-guestd, and waits for guest readiness over SOL or in-band HTTPS.
func (k *Kernel) GuestBootLive(ctx context.Context, req GuestBootLiveRequest) (_ GuestBootLiveResult, retErr error) {
	sp := k.startSpan(req.JobID, "guest.boot_live", "CLIENT", nil)
	defer func() { sp.End(retErr) }()

	bootDelivery := strings.ToLower(strings.TrimSpace(req.BootDelivery))
	if bootDelivery == "" {
		bootDelivery = "virtual_media"
	}
	if bootDelivery != "virtual_media" && bootDelivery != "ipxe" {
		return GuestBootLiveResult{}, fmt.Errorf("%w: invalid boot_delivery %q (want virtual_media or ipxe)", ErrValidation, req.BootDelivery)
	}

	guestTransport := strings.ToLower(strings.TrimSpace(req.GuestTransport))
	if guestTransport == "" {
		if bootDelivery == "ipxe" {
			guestTransport = GuestTransportHTTP
		} else {
			guestTransport = GuestTransportSOL
		}
	}
	if guestTransport != GuestTransportSOL && guestTransport != GuestTransportHTTP {
		return GuestBootLiveResult{}, fmt.Errorf("%w: invalid guest_transport %q (want sol or http)", ErrValidation, req.GuestTransport)
	}
	if bootDelivery == "ipxe" && guestTransport != GuestTransportHTTP {
		return GuestBootLiveResult{}, fmt.Errorf("%w: boot_delivery=ipxe requires guest_transport=http", ErrValidation)
	}
	if err := agent.ValidateGuestNetConfig(req.Net); err != nil {
		return GuestBootLiveResult{}, fmt.Errorf("%w: %v", ErrValidation, err)
	}
	if guestTransport == GuestTransportHTTP && strings.TrimSpace(k.guestBaseURL) == "" {
		return GuestBootLiveResult{}, fmt.Errorf("%w: guest_transport=http requires SHOAL_GUEST_URL or SHOAL_ISO_BASE_URL", ErrValidation)
	}

	k.mu.Lock()
	j, err := k.requireActiveJobLocked(req.JobID)
	if err != nil {
		k.mu.Unlock()
		return GuestBootLiveResult{}, err
	}
	if !j.AllowDisruptive {
		k.mu.Unlock()
		return GuestBootLiveResult{}, fmt.Errorf("%w: guest.boot-live requires allow_disruptive", ErrPolicyBlocked)
	}
	if strings.TrimSpace(req.SerialTarget) != "" {
		j.SerialTarget = strings.TrimSpace(req.SerialTarget)
	}
	j.GuestTransport = guestTransport
	_ = k.persistJobLocked(j)
	roDisks := !j.AllowDestructive
	jobCopy := cloneJob(j)
	k.mu.Unlock()

	var (
		devRec   models.DeviceIdentity
		hasDev   bool
		netCfg   = req.Net
	)
	if k.dir != nil {
		if dev, derr := k.dir.GetDevice(ctx, jobCopy.DeviceID); derr == nil {
			devRec = dev
			hasDev = true
			if guestTransport == GuestTransportHTTP && netCfg == nil && dev.GuestNet != nil {
				if verr := agent.ValidateGuestNetConfig(dev.GuestNet); verr != nil {
					return GuestBootLiveResult{}, fmt.Errorf("%w: device %q guest_net: %v", ErrValidation, jobCopy.DeviceID, verr)
				}
				netCfg = dev.GuestNet
			}
		}
	}

	if bootDelivery == "ipxe" {
		return k.guestBootLiveIPXE(ctx, req, jobCopy, roDisks, netCfg, devRec, hasDev)
	}

	bootCfg := agent.GuestBootConfig{
		Mode:          "guestd",
		ReadOnlyDisks: roDisks,
	}
	var transport GuestTransport
	if guestTransport == GuestTransportHTTP {
		gtok, merr := k.guestBroker.MintBootstrap(req.JobID, jobCopy.DeviceID, DefaultGuestBootstrapTTL)
		if merr != nil {
			return GuestBootLiveResult{}, merr
		}
		bootCfg.Transport = GuestTransportHTTP
		bootCfg.URL = k.guestBaseURL
		bootCfg.Token = gtok
		bootCfg.CASHA256 = k.guestCASHA256
		bootCfg.Net = netCfg
		transport = &httpGuestTransport{
			broker: k.guestBroker,
			jobID:  req.JobID,
		}
	}

	bootCfgJSON, err := json.Marshal(bootCfg)
	if err != nil {
		return GuestBootLiveResult{}, fmt.Errorf("marshal guestd.json: %w", err)
	}

	overlays := append([]OverlaySpec(nil), req.Overlays...)
	overlays = append(overlays, OverlaySpec{
		ISOPath:    "shoal/guestd.json",
		InlineText: string(bootCfgJSON),
	})

	comp, err := k.ComposeISO(ctx, ComposeISORequest{
		JobID:       req.JobID,
		Base:        "shoal-live",
		Overlays:    overlays,
		VolumeLabel: "SHOAL_GUESTD",
	})
	if err != nil {
		return GuestBootLiveResult{}, err
	}
	if _, err := k.MediaInsert(ctx, req.JobID, comp.Mount.BMCURL, true); err != nil {
		return GuestBootLiveResult{}, err
	}

	if guestTransport == GuestTransportSOL {
		// Open SOL before triggering host reset so no early GUEST_READY banner is missed.
		sess, err := k.ensureSOLSession(ctx, jobCopy, req.SerialTarget)
		if err != nil {
			return GuestBootLiveResult{}, err
		}
		sess.mu.Lock()
		sess.guestReady = false
		sess.mu.Unlock()
		transport = &solGuestTransport{
			k:            k,
			job:          jobCopy,
			serialTarget: req.SerialTarget,
			sess:         sess,
		}
	}

	bmc, err := k.openJobBMC(ctx, jobCopy)
	if err != nil {
		return GuestBootLiveResult{}, fmt.Errorf("%w: %v", ErrHardware, err)
	}
	sys, err := bmc.GetSystem(ctx, jobCopy.SystemID)
	if err != nil {
		_ = bmc.Close(context.Background())
		return GuestBootLiveResult{}, fmt.Errorf("%w: %v", ErrHardware, err)
	}
	// bmc.Power(..., "On") automatically rewrites On -> ForceRestart when the host
	// is already powered on, while cleanly powering on cold (PowerState=Off) hosts
	// where ForceRestart is a no-op or rejected on some BMCs/emulators.
	if err := bmc.Power(ctx, sys.ID, "On"); err != nil {
		if err2 := bmc.Power(ctx, sys.ID, "ForceRestart"); err2 != nil {
			_ = bmc.Close(context.Background())
			return GuestBootLiveResult{}, fmt.Errorf("%w: power on/restart: %v", ErrHardware, err)
		}
	}
	_ = bmc.Close(context.Background())

	hello, err := transport.WaitReady(ctx)
	if err != nil {
		return GuestBootLiveResult{}, err
	}
	k.mergeJobHardwareTags(req.JobID, hello.HardwareTags)
	return GuestBootLiveResult{
		Mount:     comp.Mount,
		Hello:     hello,
		LatestSeq: k.events.LatestSeq(),
	}, nil
}

func (k *Kernel) guestBootLiveIPXE(
	ctx context.Context,
	req GuestBootLiveRequest,
	jobCopy AgentJob,
	roDisks bool,
	netCfg *agent.GuestNetConfig,
	devRec models.DeviceIdentity,
	hasDev bool,
) (GuestBootLiveResult, error) {
	bmc, err := k.openJobBMC(ctx, jobCopy)
	if err != nil {
		return GuestBootLiveResult{}, fmt.Errorf("%w: %v", ErrHardware, err)
	}
	sys, err := bmc.GetSystem(ctx, jobCopy.SystemID)
	if err != nil {
		_ = bmc.Close(context.Background())
		return GuestBootLiveResult{}, fmt.Errorf("%w: get system: %v", ErrHardware, err)
	}

	smbiosUUID := strings.ToLower(strings.TrimSpace(devRec.SMBIOSUUID))
	macs := append([]string(nil), devRec.MACs...)
	if smbiosUUID == "" || len(macs) == 0 {
		probedUUID, probedMACs := probeSystemIdentity(ctx, bmc, sys)
		updated := false
		if smbiosUUID == "" && probedUUID != "" {
			smbiosUUID = probedUUID
			devRec.SMBIOSUUID = probedUUID
			updated = true
		}
		if len(macs) == 0 && len(probedMACs) > 0 {
			macs = probedMACs
			devRec.MACs = probedMACs
			updated = true
		}
		if updated && hasDev && k.dir != nil {
			_, _ = k.dir.UpsertDevice(ctx, devRec)
		}
	}
	if smbiosUUID == "" && len(macs) == 0 {
		_ = bmc.Close(context.Background())
		return GuestBootLiveResult{}, fmt.Errorf("%w: boot_delivery=ipxe requires at least one MAC address or SMBIOS UUID on device %q", ErrValidation, jobCopy.DeviceID)
	}

	if _, err := k.guestBroker.MintBootstrap(req.JobID, jobCopy.DeviceID, DefaultGuestBootstrapTTL); err != nil {
		_ = bmc.Close(context.Background())
		return GuestBootLiveResult{}, err
	}
	if err := k.guestBroker.ArmPXEBoot(req.JobID, PXEBootSpec{
		MACs:          macs,
		SMBIOSUUID:    smbiosUUID,
		ReadOnlyDisks: roDisks,
		Net:           netCfg,
	}); err != nil {
		_ = bmc.Close(context.Background())
		return GuestBootLiveResult{}, err
	}

	if err := bmc.SetBootOverrideOncePXE(ctx, sys.ID); err != nil {
		_ = bmc.Close(context.Background())
		return GuestBootLiveResult{}, fmt.Errorf("%w: set PXE boot override: %v", ErrHardware, err)
	}

	_, _ = k.events.Append(ctx, eventlog.Event{
		DeviceID: jobCopy.DeviceID,
		JobID:    req.JobID,
		Source:   "guest",
		Type:     "guest.pxe_boot_armed",
		Summary:  fmt.Sprintf("armed one-time PXE boot for device %s", jobCopy.DeviceID),
		Data: map[string]any{
			"macs":        macs,
			"smbios_uuid": smbiosUUID,
			"ro_disks":    roDisks,
		},
	})

	if err := bmc.Power(ctx, sys.ID, "On"); err != nil {
		if err2 := bmc.Power(ctx, sys.ID, "ForceRestart"); err2 != nil {
			_ = bmc.Close(context.Background())
			return GuestBootLiveResult{}, fmt.Errorf("%w: power on/restart: %v", ErrHardware, err)
		}
	}
	_ = bmc.Close(context.Background())

	transport := &httpGuestTransport{
		broker: k.guestBroker,
		jobID:  req.JobID,
	}
	hello, err := transport.WaitReady(ctx)
	if err != nil {
		return GuestBootLiveResult{}, err
	}
	k.mergeJobHardwareTags(req.JobID, hello.HardwareTags)
	return GuestBootLiveResult{
		Hello:     hello,
		LatestSeq: k.events.LatestSeq(),
	}, nil
}

func (k *Kernel) waitForGuestReady(ctx context.Context, sess *jobSOLSession, j AgentJob, serialTarget string) (agent.GuestHello, error) {
	pingTicker := time.NewTicker(3 * time.Second)
	defer pingTicker.Stop()

	for {
		sess.mu.Lock()
		if sess.guestReady {
			h := sess.guestHello
			sess.mu.Unlock()
			return h, nil
		}
		conn := sess.connected
		ch := sess.notify
		sess.mu.Unlock()

		if !conn {
			// Transient SOL drop across host UEFI reset: best-effort reconnect.
			if newSess, err := k.ensureSOLSession(ctx, j, serialTarget); err == nil {
				sess = newSess
			}
		}

		select {
		case <-ctx.Done():
			return agent.GuestHello{}, fmt.Errorf("%w: timed out waiting for shoal-guestd GUEST_READY over SOL", ErrTimeout)
		case <-pingTicker.C:
			// Also probe via lightweight ping RPC in case GUEST_READY fired during a brief SOL reconnect.
			pctx, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
			if resp, err := k.sendGuestRPCOnSession(pctx, sess, agent.GuestRPCRequest{Method: "ping"}); err == nil && resp.OK && resp.Hello != nil {
				cancel()
				sess.mu.Lock()
				sess.guestReady = true
				sess.guestHello = *resp.Hello
				sess.mu.Unlock()
				return *resp.Hello, nil
			}
			cancel()
		case <-ch:
		}
	}
}

// CallGuestRPC sends a framed JSON-RPC command over SOL to shoal-guestd and returns the verified response.
func (k *Kernel) CallGuestRPC(ctx context.Context, jobID string, req agent.GuestRPCRequest, firmwareFlash bool, serialTarget string) (_ agent.GuestRPCResponse, _ uint64, retErr error) {
	method := strings.ToLower(strings.TrimSpace(req.Method))
	sp := k.startSpan(jobID, "guest.rpc."+method, "CLIENT", map[string]string{
		"shoal.rpc_method":     method,
		"shoal.firmware_flash": fmt.Sprintf("%v", firmwareFlash),
	})
	defer func() { sp.End(retErr) }()
	k.mu.Lock()
	j, err := k.requireActiveJobLocked(jobID)
	if err != nil {
		k.mu.Unlock()
		return agent.GuestRPCResponse{}, 0, err
	}
	if method != "ping" && method != "get_file" && method != "inband_check" && !j.AllowDisruptive {
		k.mu.Unlock()
		return agent.GuestRPCResponse{}, 0, fmt.Errorf("%w: guest.%s requires allow_disruptive", ErrPolicyBlocked, method)
	}
	if method == "stream_image" && !j.AllowDestructive {
		k.mu.Unlock()
		return agent.GuestRPCResponse{}, 0, fmt.Errorf("%w: guest.stream-image requires allow_destructive", ErrPolicyBlocked)
	}
	if firmwareFlash {
		j.FlashLock = true
		j.FlashTaskURI = "inband:guest.exec"
		_ = k.persistJobLocked(j)
	}
	jobCopy := cloneJob(j)
	k.mu.Unlock()

	if firmwareFlash {
		_, _ = k.events.Append(ctx, eventlog.Event{
			DeviceID: jobCopy.DeviceID,
			JobID:    jobID,
			Source:   "lease",
			Type:     "lease.flash_lock_changed",
			Severity: eventlog.SeverityWarn,
			Summary:  "engaged anti-bricking flash_lock during in-band guest firmware flash",
			Data:     map[string]any{"flash_lock": true},
		})
		defer k.clearFlashLockIfMatch(context.Background(), jobID, jobCopy.DeviceID, "inband:guest.exec")
	}

	transport, err := k.guestTransportForJob(ctx, jobCopy, serialTarget)
	if err != nil {
		return agent.GuestRPCResponse{}, 0, err
	}

	// Ensure any operator-referenced non-secret blob:// URI in this RPC is pinned
	// to jobID so shoal-guestd can fetch it via GET /v1/guest/blobs/{blob_id}.
	for _, ref := range []string{req.Source, req.ContainerTar} {
		if strings.HasPrefix(ref, "blob://") {
			blobID := strings.TrimSpace(strings.TrimPrefix(ref, "blob://"))
			if blobID != "" {
				if res, rerr := k.blobs.Resolve(blobID); rerr == nil && !res.Meta.EphemeralRAM {
					k.blobs.Pin(jobID, blobID)
				}
			}
		}
	}

	req.ID = "rpc_" + randToken(5)
	_, _ = k.events.Append(ctx, eventlog.Event{
		DeviceID: jobCopy.DeviceID,
		JobID:    jobID,
		Source:   "guest",
		Type:     "guest.rpc_started",
		Summary:  fmt.Sprintf("guest.%s (%s) started", method, summarizeGuestReq(req)),
		Data:     map[string]any{"req_id": req.ID, "method": method, "transport": transport.Name()},
	})

	resp, err := transport.CallRPC(ctx, req)
	if err != nil {
		return agent.GuestRPCResponse{}, k.events.LatestSeq(), err
	}

	// Offload large stdout (>512 bytes) into blobstore so eventlog stays compact.
	evData := map[string]any{
		"req_id":        req.ID,
		"method":        method,
		"ok":            resp.OK,
		"exit_code":     resp.ExitCode,
		"bytes_written": resp.BytesWritten,
		"duration_ms":   resp.DurationMS,
	}
	if len(resp.Stdout) > 512 {
		if bm, berr := k.blobs.Put(ctx, blobstore.PutRequest{
			JobID:    jobID,
			Filename: req.ID + "-stdout.txt",
			Data:     []byte(resp.Stdout),
		}); berr == nil {
			evData["stdout_blob_id"] = bm.ID
		}
		evData["stdout_preview"] = resp.Stdout[:512]
	} else if resp.Stdout != "" {
		evData["stdout_preview"] = resp.Stdout
	}
	if resp.Error != "" {
		evData["error"] = resp.Error
	}

	sev := eventlog.SeverityInfo
	if !resp.OK {
		sev = eventlog.SeverityWarn
	}
	ev, _ := k.events.Append(ctx, eventlog.Event{
		DeviceID: jobCopy.DeviceID,
		JobID:    jobID,
		Source:   "guest",
		Type:     "guest.rpc_completed",
		Severity: sev,
		Summary:  fmt.Sprintf("guest.%s finished (exit=%d, %dms)", method, resp.ExitCode, resp.DurationMS),
		Data:     evData,
	})
	return resp, ev.Seq, nil
}

func (k *Kernel) sendGuestRPCOnSession(ctx context.Context, sess *jobSOLSession, req agent.GuestRPCRequest) (agent.GuestRPCResponse, error) {
	if req.ID == "" {
		req.ID = "rpc_" + randToken(5)
	}
	lines, err := agent.EncodeDownlinkRPC(req)
	if err != nil {
		return agent.GuestRPCResponse{}, fmt.Errorf("%w: %v", ErrValidation, err)
	}

	sess.rpcMu.Lock()
	defer sess.rpcMu.Unlock()

	waiter := &pendingGuestRPC{
		reqID:  req.ID,
		chunks: make(map[int]string),
		done:   make(chan guestRPCOutcome, 1),
	}
	sess.mu.Lock()
	sess.pendingRPCs[req.ID] = waiter
	pace := sess.linePace
	sess.mu.Unlock()

	defer func() {
		sess.mu.Lock()
		delete(sess.pendingRPCs, req.ID)
		sess.mu.Unlock()
	}()

	for _, ln := range lines {
		if _, err := sess.writeBytes([]byte(ln + "\n")); err != nil {
			return agent.GuestRPCResponse{}, fmt.Errorf("%w: write SOL RPC: %v", ErrHardware, err)
		}
		if pace > 0 {
			time.Sleep(pace)
		}
	}

	select {
	case <-ctx.Done():
		return agent.GuestRPCResponse{}, fmt.Errorf("%w: waiting for guest.%s RPC reply: %v", ErrTimeout, req.Method, ctx.Err())
	case out := <-waiter.done:
		if out.err != nil {
			return agent.GuestRPCResponse{}, fmt.Errorf("%w: %v", ErrHardware, out.err)
		}
		return out.resp, nil
	}
}

func summarizeGuestReq(r agent.GuestRPCRequest) string {
	switch r.Method {
	case "exec":
		return strings.TrimSpace(r.Command + " " + strings.Join(r.Args, " "))
	case "stream_image":
		return r.Source + " -> " + r.Target
	case "put_file", "get_file":
		return r.Path
	default:
		return r.Method
	}
}

func tailSlice(lines []string, max int) string {
	if len(lines) == 0 {
		return ""
	}
	start := 0
	if len(lines) > max {
		start = len(lines) - max
	}
	return strings.Join(lines[start:], "\n")
}
