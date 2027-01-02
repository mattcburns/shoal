// SPDX-License-Identifier: AGPL-3.0-or-later

package primitives

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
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
	"github.com/mattcburns/shoal/internal/common/observability"
	"github.com/mattcburns/shoal/internal/common/redfish"
	"github.com/mattcburns/shoal/internal/observe/sol"
)

var (
	ansiCSIRe          = regexp.MustCompile(`\x1b\[[0-9;?]*[\x20-\x2f]*[\x40-\x7e]`)
	ansiOSCRe          = regexp.MustCompile(`\x1b\][^\x07\x1b]*(?:\x07|\x1b\\)`)
	ansiESCRe          = regexp.MustCompile(`\x1b[\x40-\x5f]`)
	destructiveShellRe = regexp.MustCompile("(?i)(?:^|[\\s;|&`(\"'/])(wipefs|sgdisk|blkdiscard|sfdisk|mkfs(?:\\.[a-z0-9]+)?|mke2fs|mkswap|shred)(?:$|[\\s;|&`)\"'])|of=/dev/")
)

func isDestructiveGuestExec(cmd string, args []string) bool {
	base := strings.ToLower(filepath.Base(strings.TrimSpace(cmd)))
	if strings.HasPrefix(base, "mkfs.") {
		return true
	}
	switch base {
	case "wipefs", "sgdisk", "blkdiscard", "sfdisk", "mkswap", "shred", "mke2fs", "mkfs":
		return true
	case "dd":
		for _, a := range args {
			if strings.Contains(strings.ToLower(a), "of=/dev/") {
				return true
			}
		}
		return false
	case "parted", "fdisk":
		return !isReadOnlyPartitionCmd(base, args)
	case "nvme":
		for _, a := range args {
			switch strings.ToLower(strings.TrimSpace(a)) {
			case "format", "sanitize", "delete-ns", "create-ns":
				return true
			}
		}
		return false
	case "mdadm":
		for _, a := range args {
			t := strings.TrimSpace(a)
			lt := strings.ToLower(t)
			if t == "-C" || lt == "--zero-superblock" || lt == "--create" || lt == "--stop" {
				return true
			}
		}
		return false
	case "sh", "bash", "ash", "dash":
		return destructiveShellRe.MatchString(strings.Join(args, " "))
	default:
		return false
	}
}

func isReadOnlyPartitionCmd(base string, args []string) bool {
	hasList := false
	for _, raw := range args {
		a := strings.ToLower(strings.TrimSpace(raw))
		if a == "" {
			continue
		}
		if strings.HasPrefix(a, "-") {
			if a == "-l" || a == "--list" {
				hasList = true
				continue
			}
			if base == "parted" && (a == "-m" || a == "--machine" || a == "-s" || a == "--script") {
				continue
			}
			return false
		}
		if base == "parted" && a == "print" {
			hasList = true
			continue
		}
		if strings.HasPrefix(a, "/dev/") {
			continue
		}
		return false
	}
	return hasList
}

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

type ScreenCursor struct {
	Row int `json:"row"`
	Col int `json:"col"`
}

type HighlightedRegion struct {
	Row      int    `json:"row"`
	ColStart int    `json:"col_start"`
	ColEnd   int    `json:"col_end"`
	Text     string `json:"text"`
	Attr     string `json:"attr"`
}

type ConsoleScreenResult struct {
	Cols                int                 `json:"cols"`
	Rows                int                 `json:"rows"`
	Cursor              ScreenCursor        `json:"cursor"`
	Generation          uint64              `json:"generation"`
	ScreenHash          string              `json:"screen_hash"`
	Lines               []string            `json:"lines"`
	Text                string              `json:"text"`
	Highlighted         []HighlightedRegion `json:"highlighted,omitempty"`
	NonEmpty            bool                `json:"non_empty"`
	SOLConnected        bool                `json:"sol_connected"`
	LastActivityAgeS    float64             `json:"last_activity_age_s,omitempty"`
	ScreenshotSupported bool                `json:"screenshot_supported"`
	TerminalMode        string              `json:"terminal_mode"`
	LatestSeq           uint64              `json:"latest_seq"`
}

type ConsoleSendRequest struct {
	Text                 string   `json:"text,omitempty"`
	Key                  string   `json:"key,omitempty"`
	Keys                 []string `json:"keys,omitempty"`
	DelayMS              int      `json:"delay_ms,omitempty"`
	TerminalMode         string   `json:"terminal_mode,omitempty"`
	SecretBlobID         string   `json:"secret_blob_id,omitempty"`
	AppendEnter          bool     `json:"append_enter,omitempty"`
	ExpectScreenHash     string   `json:"expect_screen_hash,omitempty"`
	WaitSettleMS         int      `json:"wait_settle_ms,omitempty"`
	Destructive          bool     `json:"destructive,omitempty"`
	FallbackReason       string   `json:"fallback_reason,omitempty"`
	ForceMenu            bool     `json:"force_menu,omitempty"`
	TargetBIOSAttributes []string `json:"target_bios_attributes,omitempty"`
	SerialTarget         string   `json:"serial_target,omitempty"`
}

type ConsoleSendResult struct {
	BytesWritten     int                  `json:"bytes_written"`
	KeysSent         []string             `json:"keys_sent,omitempty"`
	TerminalMode     string               `json:"terminal_mode,omitempty"`
	BeforeScreenHash string               `json:"before_screen_hash,omitempty"`
	AfterScreenHash  string               `json:"after_screen_hash,omitempty"`
	Changed          bool                 `json:"changed,omitempty"`
	Screen           *ConsoleScreenResult `json:"screen,omitempty"`
	LatestSeq        uint64               `json:"latest_seq"`
}

type ConsoleReadResult struct {
	Text             string  `json:"text"`
	NextOffset       int     `json:"next_offset"`
	TotalBytes       int     `json:"total_bytes"`
	Connected        bool    `json:"connected"`
	LastActivityAgeS float64 `json:"last_activity_age_s,omitempty"`
	LatestSeq        uint64  `json:"latest_seq"`
}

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

type ConsoleScreenshotResult struct {
	Blob        blobstore.Meta `json:"blob"`
	Vendor      string         `json:"vendor,omitempty"`
	Kind        string         `json:"kind,omitempty"`
	Source      string         `json:"source,omitempty"`
	MediaType   string         `json:"media_type,omitempty"`
	ImageBase64 string         `json:"image_base64,omitempty"`
	LatestSeq   uint64         `json:"latest_seq"`
}

type GuestBootLiveRequest struct {
	JobID        string                    `json:"job_id"`
	Base         string                    `json:"base,omitempty"`
	Overlays     []OverlaySpec             `json:"overlays,omitempty"`
	SerialTarget string                    `json:"serial_target,omitempty"`
	Transport    string                    `json:"transport,omitempty"`
	BootDelivery string                    `json:"boot_delivery,omitempty"`
	Network      *agent.GuestNetworkConfig `json:"network,omitempty"`
	Timeout      time.Duration             `json:"-"`
	TimeoutStr   string                    `json:"timeout,omitempty"`
}

type GuestBootLiveResult struct {
	Mount        MountedVirtualISO `json:"mount,omitzero"`
	Hello        agent.GuestHello  `json:"hello"`
	Transport    string            `json:"transport,omitempty"`
	BootDelivery string            `json:"boot_delivery,omitempty"`
	Transports   []string          `json:"transports,omitempty"`
	LatestSeq    uint64            `json:"latest_seq"`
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

	mu              sync.Mutex
	trans           sol.Transport
	cancel          context.CancelFunc
	connected       bool
	cleanBytes      []byte
	lines           []string
	lastActivity    time.Time
	guestReady      bool
	guestMarkerSeen bool
	guestHello      agent.GuestHello
	pendingRPCs     map[string]*pendingGuestRPC
	rpcMu           sync.Mutex
	notify          chan struct{}
	linePace        time.Duration
	screen          *sol.Screen
	scrubber        *sol.Scrubber
	terminalMode    string
}

const (
	maxRAMConsoleBytes = 512 << 10
	maxConsoleKeys     = 32
	maxConsoleDelayMS  = 2000
	maxConsoleSettleMS = 10000
)

func newJobSOLSession(jobID, deviceID, jobsDir string, pace time.Duration) *jobSOLSession {
	var rf *os.File
	if jobsDir != "" {
		_ = os.MkdirAll(jobsDir, 0o700)
		rf, _ = os.OpenFile(filepath.Join(jobsDir, jobID+".sol.raw"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	}
	return &jobSOLSession{
		jobID:        jobID,
		deviceID:     deviceID,
		rawFile:      rf,
		pendingRPCs:  make(map[string]*pendingGuestRPC),
		notify:       make(chan struct{}),
		linePace:     pace,
		screen:       sol.NewScreen(80, 25),
		scrubber:     sol.NewScrubber(),
		terminalMode: sol.TerminalVT100,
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
	if s.scrubber != nil {
		s.scrubber.Close()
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

func (k *Kernel) ingestSOLLine(runCtx context.Context, sess *jobSOLSession, rawLine string) {
	now := time.Now().UTC()
	clean := StripANSI(rawLine)
	mk, isMarker := sol.ParseLine(clean)
	isInternalFrame := isMarker && (mk.Phase == "DATA" || mk.Phase == "RPC_DONE" || mk.State == "HEARTBEAT")

	sess.mu.Lock()
	sess.lastActivity = now
	if isMarker {
		sess.guestMarkerSeen = true
		sess.broadcastLocked()
	}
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
			transports := k.activeGuestTransports(sess.jobID)
			_, _ = k.events.Append(runCtx, eventlog.Event{
				DeviceID: sess.deviceID,
				JobID:    sess.jobID,
				Source:   "guest",
				Type:     "guest.ready",
				Summary:  fmt.Sprintf("shoal-guestd ready (%s/%s, ro_disks=%v)", hello.OS, hello.Arch, hello.ReadOnlyDisks),
				Data: map[string]any{
					"transport":       string(agent.TransportSOL),
					"transports":      transports,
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
				for i := range total {
					ch, has := p.chunks[i]
					if !has {
						missing = append(missing, strconv.Itoa(i))
					} else {
						ordered[i] = ch
					}
				}
				if len(missing) > 0 {
					sess.mu.Unlock()
					observability.IncSOLNackRetransmit()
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

		if mk.State != "HEARTBEAT" {
			sev := eventlog.SeverityInfo
			switch mk.State {
			case "ERROR":
				sev = eventlog.SeverityError
			case "WARN":
				sev = eventlog.SeverityWarn
			}
			_, _ = k.events.Append(runCtx, eventlog.Event{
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

func (k *Kernel) ensureSOLSession(ctx context.Context, j AgentJob, serialTargetOverride string) (*jobSOLSession, error) {
	k.mu.Lock()
	if k.solSessions == nil {
		k.solSessions = map[string]*jobSOLSession{}
	}
	created := false
	sess := k.solSessions[j.ID]
	if sess == nil {
		pace := max(k.solLinePace, 0)
		solLogDir := k.jobsDir
		if k.ephemeralDir != "" {
			solLogDir = filepath.Join(k.ephemeralDir, "sol")
		}
		sess = newJobSOLSession(j.ID, j.DeviceID, solLogDir, pace)
		k.solSessions[j.ID] = sess
		created = true
	}
	k.mu.Unlock()

	sess.mu.Lock()
	if sess.connected && sess.trans != nil {
		sess.mu.Unlock()
		return sess, nil
	}
	reconnecting := sess.trans != nil
	sess.mu.Unlock()
	if reconnecting {
		observability.IncSOLReconnect()
	}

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
			NewBMC:                k.newBMC,
			Secrets:               k.secrets,
			VendorProfiles:        k.vendorProfiles,
			AuthMode:              k.authMode,
			InsecureSkipVerify:    k.redfishInsecure,
			TLSPQCMode:            k.tlsPQCMode,
			CAFile:                k.caFile,
			CADir:                 k.caDir,
			SSHHostKeyFingerprint: k.sshHostKeyFP,
			SSHStrictHostKey:      k.sshStrictKey,
			SSHRequirePQKEX:       k.sshRequirePQKEX,
			VRF:                   k.bmcVRF,
		})
		tr = factory(ws)
	}

	if rs, ok := tr.(sol.RawStreamTransport); ok {
		if sess.scrubber != nil {
			rs.SetByteFilter(sess.scrubber.Scrub)
		}
		if sess.screen != nil {
			rs.SetRawObserver(sess.screen.Write)
		}
	}
	runCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	lineCh, err := tr.Open(runCtx, target)
	if err != nil {
		cancel()
		if created {
			k.mu.Lock()
			if k.solSessions[j.ID] == sess {
				delete(k.solSessions, j.ID)
			}
			k.mu.Unlock()
			sess.close()
		}
		return nil, fmt.Errorf("%w: attach SOL (%s %s): %w", ErrHardware, transportKind, target, err)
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

	metricKind := "sol"
	switch strings.ToLower(transportKind) {
	case "tcp_sol":
		metricKind = "tcp"
	case "redfish_sol":
		metricKind = "redfish_ws"
	case "ipmi_sol":
		metricKind = "ipmi"
	}
	observability.AddSOLSession(metricKind, 1)

	go func() {
		defer func() {
			observability.AddSOLSession(metricKind, -1)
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
					_, _ = k.events.Append(runCtx, eventlog.Event{
						DeviceID: j.DeviceID,
						JobID:    j.ID,
						Source:   "console",
						Type:     "sol.disconnected",
						Severity: eventlog.SeverityWarn,
						Summary:  "SOL stream closed",
					})
					return
				}
				k.ingestSOLLine(runCtx, sess, ln)
			}
		}
	}()
	return sess, nil
}

func (k *Kernel) ConsoleRead(ctx context.Context, jobID string, sinceOffset, tailLines int, serialTarget string) (ConsoleReadResult, error) {
	j, err := k.getActiveOrPausedJob(ctx, jobID)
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
		off := min(max(sinceOffset, 0), total)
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

func (k *Kernel) ConsoleExpect(ctx context.Context, jobID string, patterns, errorPatterns []string, stallTimeout time.Duration, serialTarget string) (ret ConsoleExpectResult, retErr error) {
	started := time.Now()
	sp := k.startSpan(jobID, "console.expect", "CLIENT", map[string]string{"shoal.pattern_count": fmt.Sprintf("%d", len(patterns))})
	defer func() {
		sp.End(retErr)
		if retErr != nil {
			return
		}
		outcome := "ok"
		switch {
		case ret.ErrorMatched:
			outcome = "error"
		case ret.Stalled:
			outcome = "stalled"
		case ret.TimedOut:
			outcome = "timed_out"
		}
		pat := ret.MatchedPattern
		if pat == "" && len(patterns) > 0 {
			pat = patterns[0]
		}
		k.recordConsoleTraceStep(ctx, jobID, ConsoleTraceStep{
			Op:         "expect",
			AccessMode: "serial_tui",
			Input:      &ConsoleTraceInput{Pattern: pat},
			EventSeq:   ret.LatestSeq,
			Outcome:    outcome,
			DurationMS: time.Since(started).Milliseconds(),
		})
	}()
	if len(patterns) == 0 {
		return ConsoleExpectResult{}, fmt.Errorf("%w: at least one pattern regex is required", ErrValidation)
	}
	wantRes := make([]*regexp.Regexp, 0, len(patterns))
	for _, p := range patterns {
		re, err := regexp.Compile(p)
		if err != nil {
			return ConsoleExpectResult{}, fmt.Errorf("%w: invalid pattern %q: %w", ErrValidation, p, err)
		}
		wantRes = append(wantRes, re)
	}
	errRes := make([]*regexp.Regexp, 0, len(errorPatterns))
	for _, p := range errorPatterns {
		re, err := regexp.Compile(p)
		if err != nil {
			return ConsoleExpectResult{}, fmt.Errorf("%w: invalid error_pattern %q: %w", ErrValidation, p, err)
		}
		errRes = append(errRes, re)
	}

	j, err := k.getActiveOrPausedJob(ctx, jobID)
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
				if !re.MatchString(ln) {
					continue
				}
				matchedPat := ""
				if idx < len(errorPatterns) {
					matchedPat = errorPatterns[idx]
				}
				tail := tailSlice(sess.lines, 20)
				sess.mu.Unlock()
				_, _ = k.events.Append(ctx, eventlog.Event{
					DeviceID: j.DeviceID,
					JobID:    jobID,
					Source:   "console",
					Type:     "sol.error_pattern_matched",
					Severity: eventlog.SeverityError,
					Summary:  fmt.Sprintf("console matched error pattern %q: %s", matchedPat, ln),
				})
				return ConsoleExpectResult{
					ErrorMatched:   true,
					MatchedPattern: matchedPat,
					MatchedLine:    ln,
					TailText:       tail,
					NextOffset:     totalBytes,
					LatestSeq:      k.events.LatestSeq(),
				}, nil
			}
			for idx, re := range wantRes {
				if !re.MatchString(ln) {
					continue
				}
				matchedPat := ""
				if idx < len(patterns) {
					matchedPat = patterns[idx]
				}
				tail := tailSlice(sess.lines, 20)
				sess.mu.Unlock()
				_, _ = k.events.Append(ctx, eventlog.Event{
					DeviceID: j.DeviceID,
					JobID:    jobID,
					Source:   "console",
					Type:     "sol.pattern_matched",
					Summary:  fmt.Sprintf("console matched %q: %s", matchedPat, ln),
					Data:     map[string]any{"pattern": matchedPat, "line": ln},
				})
				return ConsoleExpectResult{
					Matched:        true,
					MatchedPattern: matchedPat,
					MatchedLine:    ln,
					TailText:       tail,
					NextOffset:     totalBytes,
					LatestSeq:      k.events.LatestSeq(),
				}, nil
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

		sess.mu.Lock()
		isConnected := sess.connected
		sess.mu.Unlock()
		if !isConnected {
			reconnected := false
			for range 3 {
				select {
				case <-ctx.Done():
					return ConsoleExpectResult{
						TimedOut:   true,
						TailText:   tail,
						NextOffset: totalBytes,
						LatestSeq:  k.events.LatestSeq(),
					}, nil
				case <-time.After(500 * time.Millisecond):
				}
				if newSess, rerr := k.ensureSOLSession(ctx, j, serialTarget); rerr == nil {
					sess = newSess
					reconnected = true
					break
				}
			}
			if reconnected {
				continue
			}
		}

		var stallTimer <-chan time.Time
		var timer *time.Timer
		if stallTimeout > 0 {
			rem := stallTimeout - time.Since(lastAct)
			if rem <= 0 {
				rem = time.Millisecond
			}
			timer = time.NewTimer(rem)
			stallTimer = timer.C
		}

		select {
		case <-ctx.Done():
			if timer != nil {
				timer.Stop()
			}
			return ConsoleExpectResult{
				TimedOut:   true,
				TailText:   tail,
				NextOffset: totalBytes,
				LatestSeq:  k.events.LatestSeq(),
			}, nil
		case <-stallTimer:
		case <-ch:
			if timer != nil {
				timer.Stop()
			}
		}
	}
}

func (k *Kernel) screenshotSupportedForJob(j AgentJob) bool {
	if k.vendorProfiles == nil || j.MatchedVendorProfile == nil {
		return false
	}
	rec, err := k.vendorProfiles.Get(j.MatchedVendorProfile.ID)
	if err != nil {
		return false
	}
	return len(rec.Profile.Screenshot.Current) > 0
}

func (k *Kernel) buildConsoleScreenResult(j AgentJob, sess *jobSOLSession, cols, rows int) ConsoleScreenResult {
	prof, _ := k.matchedProfileForJob(j)
	if cols == 0 && prof.FirmwareMenu.ScreenCols > 0 {
		cols = prof.FirmwareMenu.ScreenCols
	}
	if rows == 0 && prof.FirmwareMenu.ScreenRows > 0 {
		rows = prof.FirmwareMenu.ScreenRows
	}
	if cols > 0 || rows > 0 {
		sess.screen.Resize(cols, rows)
	}
	snap := sess.screen.Snapshot()
	highlights := make([]HighlightedRegion, 0, len(snap.Highlighted))
	for _, h := range snap.Highlighted {
		highlights = append(highlights, HighlightedRegion{
			Row:      h.Row,
			ColStart: h.ColStart,
			ColEnd:   h.ColEnd,
			Text:     h.Text,
			Attr:     h.Attr,
		})
	}
	sess.mu.Lock()
	conn := sess.connected
	lastAct := sess.lastActivity
	tmode := sess.terminalMode
	sess.mu.Unlock()
	if tmode == "" || tmode == sol.TerminalVT100 {
		if prof.FirmwareMenu.TerminalMode != "" {
			tmode = prof.FirmwareMenu.TerminalMode
		} else if tmode == "" {
			tmode = sol.TerminalVT100
		}
	}
	var age float64
	if !lastAct.IsZero() {
		age = time.Since(lastAct).Seconds()
	}
	return ConsoleScreenResult{
		Cols:                snap.Cols,
		Rows:                snap.Rows,
		Cursor:              ScreenCursor{Row: snap.Cursor.Row, Col: snap.Cursor.Col},
		Generation:          snap.Generation,
		ScreenHash:          snap.ScreenHash,
		Lines:               snap.Lines,
		Text:                snap.Text,
		Highlighted:         highlights,
		NonEmpty:            snap.NonEmpty,
		SOLConnected:        conn,
		LastActivityAgeS:    age,
		ScreenshotSupported: k.screenshotSupportedForJob(j),
		TerminalMode:        tmode,
		LatestSeq:           k.events.LatestSeq(),
	}
}

func (k *Kernel) ConsoleScreen(ctx context.Context, jobID string, cols, rows int, serialTarget string) (ConsoleScreenResult, error) {
	started := time.Now()
	j, err := k.getActiveOrPausedJob(ctx, jobID)
	if err != nil {
		return ConsoleScreenResult{}, err
	}
	sess, err := k.ensureSOLSession(ctx, j, serialTarget)
	if err != nil {
		k.recordConsoleTraceStep(ctx, j.ID, ConsoleTraceStep{
			Op:         "screen",
			AccessMode: "serial_tui",
			Outcome:    "error",
			ErrorCode:  "hardware_error",
			DurationMS: time.Since(started).Milliseconds(),
		})
		return ConsoleScreenResult{}, err
	}
	res := k.buildConsoleScreenResult(j, sess, cols, rows)
	cur := res.Cursor
	k.recordConsoleTraceStep(ctx, j.ID, ConsoleTraceStep{
		Op:              "screen",
		Transport:       k.serialTransport,
		AccessMode:      "serial_tui",
		TerminalMode:    res.TerminalMode,
		AfterScreenHash: res.ScreenHash,
		AfterHighlight:  highlightTexts(res.Highlighted),
		Cursor:          &cur,
		AfterScreenText: res.Text,
		EventSeq:        res.LatestSeq,
		Outcome:         "ok",
		DurationMS:      time.Since(started).Milliseconds(),
	})
	return res, nil
}

func (k *Kernel) ConsoleSend(ctx context.Context, jobID, text, key, serialTarget string) (bytesSent int, latestSeq uint64, err error) {
	res, err := k.ConsoleSendWithOptions(ctx, jobID, ConsoleSendRequest{
		Text:         text,
		Key:          key,
		SerialTarget: serialTarget,
	})
	if err != nil {
		return 0, 0, err
	}
	return res.BytesWritten, res.LatestSeq, nil
}

func (k *Kernel) ConsoleSendWithOptions(ctx context.Context, jobID string, req ConsoleSendRequest) (ConsoleSendResult, error) {
	started := time.Now()
	if err := k.AuthorizeJob(ctx, jobID); err != nil {
		return ConsoleSendResult{}, err
	}
	k.mu.Lock()
	j, err := k.requireActiveJobLocked(jobID)
	if err != nil {
		k.mu.Unlock()
		return ConsoleSendResult{}, err
	}
	if !j.AllowDisruptive {
		k.mu.Unlock()
		return ConsoleSendResult{}, fmt.Errorf("%w: console.send requires allow_disruptive", ErrPolicyBlocked)
	}
	if req.Destructive && !j.AllowDestructive {
		k.mu.Unlock()
		k.recordConsoleTraceStep(ctx, jobID, ConsoleTraceStep{
			Op:         "send",
			AccessMode: "serial_tui",
			Input:      &ConsoleTraceInput{Keys: req.Keys, Destructive: true, Fallback: req.FallbackReason},
			Outcome:    "blocked",
			ErrorCode:  "policy_blocked",
			DurationMS: time.Since(started).Milliseconds(),
		})
		return ConsoleSendResult{}, fmt.Errorf("%w: console.send with destructive=true requires allow_destructive", ErrPolicyBlocked)
	}
	jobCopy := cloneJob(j)
	k.mu.Unlock()

	prof, _ := k.matchedProfileForJob(jobCopy)
	policy := k.effectiveMenuFallbackPolicy()
	fallbackReason := strings.TrimSpace(req.FallbackReason)
	switch policy {
	case "require_reason":
		if fallbackReason == "" {
			k.recordConsoleTraceStep(ctx, jobID, ConsoleTraceStep{
				Op:         "send",
				AccessMode: "serial_tui",
				Input:      &ConsoleTraceInput{Keys: req.Keys, Destructive: req.Destructive},
				Decision:   &ConsoleTraceDecision{FallbackPolicy: policy, Reason: "missing_fallback_reason"},
				Outcome:    "blocked",
				ErrorCode:  "policy_blocked",
				DurationMS: time.Since(started).Milliseconds(),
			})
			return ConsoleSendResult{}, fmt.Errorf("%w: SHOAL_MENU_FALLBACK_POLICY=require_reason requires fallback_reason", ErrPolicyBlocked)
		}
	case "strict_redfish_first":
		k.mu.Lock()
		lastCaps, hasCaps := k.lastCapabilities[jobID]
		k.mu.Unlock()
		if hasCaps && len(req.TargetBIOSAttributes) > 0 && lastCaps.BIOS.Writable && !lastCaps.BIOS.LicenseBlocked {
			var writable []string
			for _, rawAttr := range req.TargetBIOSAttributes {
				name := strings.TrimSpace(rawAttr)
				if attr, ok := lastCaps.BIOS.RequestedAttributes[name]; ok && attr.Writable {
					writable = append(writable, name)
				}
			}
			if len(writable) > 0 && (!req.ForceMenu || fallbackReason == "") {
				k.recordConsoleTraceStep(ctx, jobID, ConsoleTraceStep{
					Op:         "send",
					AccessMode: "serial_tui",
					Input:      &ConsoleTraceInput{Keys: req.Keys, Target: strings.Join(writable, ","), Fallback: fallbackReason},
					Decision:   &ConsoleTraceDecision{FallbackPolicy: policy, RedfishStatus: "writable", Reason: "redfish_writable_attributes"},
					Outcome:    "blocked",
					ErrorCode:  "policy_blocked",
					DurationMS: time.Since(started).Milliseconds(),
				})
				return ConsoleSendResult{}, fmt.Errorf("%w: BIOS attribute(s) %s are writable via Redfish; pass force_menu=true and fallback_reason to override", ErrPolicyBlocked, strings.Join(writable, ","))
			}
		}
	}

	rawTermMode := strings.TrimSpace(req.TerminalMode)
	if rawTermMode == "" && prof.FirmwareMenu.TerminalMode != "" {
		rawTermMode = prof.FirmwareMenu.TerminalMode
	}
	termMode, err := sol.NormalizeTerminalMode(rawTermMode)
	if err != nil {
		return ConsoleSendResult{}, fmt.Errorf("%w: %w", ErrValidation, err)
	}
	modeCount := 0
	hasKey := strings.TrimSpace(req.Key) != ""
	hasKeys := len(req.Keys) > 0
	hasSecret := strings.TrimSpace(req.SecretBlobID) != ""
	hasText := req.Text != ""
	if hasKey {
		modeCount++
	}
	if hasKeys {
		modeCount++
	}
	if hasSecret {
		modeCount++
	}
	if hasText {
		modeCount++
	}
	if modeCount != 1 {
		return ConsoleSendResult{}, fmt.Errorf("%w: specify exactly one of text, key, keys, or secret_blob_id", ErrValidation)
	}
	if hasKeys && len(req.Keys) > maxConsoleKeys {
		return ConsoleSendResult{}, fmt.Errorf("%w: keys batch exceeds max %d", ErrValidation, maxConsoleKeys)
	}

	var encodedItems [][]byte
	var keysSent []string
	var secretBytes []byte
	var secretBlobID string
	var textPreview string

	switch {
	case hasKey || hasKeys:
		inputKeys := req.Keys
		if hasKey {
			inputKeys = []string{req.Key}
		}
		for _, rk := range inputKeys {
			b, _, kerr := sol.EncodeKey(rk, termMode, prof.FirmwareMenu.KeyOverrides)
			if kerr != nil {
				return ConsoleSendResult{}, fmt.Errorf("%w: %w", ErrValidation, kerr)
			}
			encodedItems = append(encodedItems, b)
			keysSent = append(keysSent, strings.ToUpper(strings.TrimSpace(rk)))
		}
	case hasSecret:
		secretBlobID = strings.TrimSpace(req.SecretBlobID)
		resolved, rerr := k.blobs.Resolve(secretBlobID)
		if rerr != nil {
			return ConsoleSendResult{}, fmt.Errorf("%w: secret_blob_id %q: %w", ErrNotFound, secretBlobID, rerr)
		}
		if !resolved.Meta.EphemeralRAM || resolved.DiskPath != "" {
			return ConsoleSendResult{}, fmt.Errorf("%w: secret_blob_id %q must be a RAM-only secret blob", ErrValidation, secretBlobID)
		}
		if resolved.Meta.JobID != "" && resolved.Meta.JobID != jobID {
			return ConsoleSendResult{}, fmt.Errorf("%w: secret_blob_id %q belongs to a different job", ErrPolicyBlocked, secretBlobID)
		}
		secretBytes = append([]byte(nil), resolved.RAMData...)
		encodedItems = append(encodedItems, secretBytes)
		if req.AppendEnter {
			encodedItems = append(encodedItems, []byte("\r"))
		}
	case hasText:
		encodedItems = append(encodedItems, []byte(req.Text))
		textPreview = req.Text
		if len(textPreview) > 64 {
			textPreview = textPreview[:64] + "..."
		}
	}

	sess, err := k.ensureSOLSession(ctx, jobCopy, req.SerialTarget)
	if err != nil {
		return ConsoleSendResult{}, err
	}
	sess.mu.Lock()
	sess.terminalMode = termMode
	sess.mu.Unlock()

	if hasSecret && sess.scrubber != nil {
		if rerr := sess.scrubber.Register(secretBytes); rerr != nil {
			return ConsoleSendResult{}, fmt.Errorf("%w: %w", ErrValidation, rerr)
		}
	}

	before := k.buildConsoleScreenResult(jobCopy, sess, 0, 0)
	if want := strings.TrimSpace(req.ExpectScreenHash); want != "" && before.ScreenHash != want {
		k.recordConsoleTraceStep(ctx, jobID, ConsoleTraceStep{
			Op:               "send",
			Transport:        k.serialTransport,
			AccessMode:       "serial_tui",
			TerminalMode:     termMode,
			Input:            &ConsoleTraceInput{Keys: keysSent, SecretBlobID: secretBlobID, SecretBytes: len(secretBytes), AppendEnter: req.AppendEnter, TextPreview: textPreview, Destructive: req.Destructive, Fallback: req.FallbackReason},
			BeforeScreenHash: before.ScreenHash,
			BeforeHighlight:  highlightTexts(before.Highlighted),
			BeforeScreenText: before.Text,
			Outcome:          "screen_changed",
			ErrorCode:        "screen_changed",
			DurationMS:       time.Since(started).Milliseconds(),
		})
		return ConsoleSendResult{}, fmt.Errorf("%w: expected screen_hash %s, current is %s", ErrScreenChanged, want, before.ScreenHash)
	}

	delayMS := min(max(req.DelayMS, 0), maxConsoleDelayMS)
	totalWritten := 0
	for i, item := range encodedItems {
		n, werr := sess.writeBytes(item)
		if werr != nil {
			return ConsoleSendResult{}, fmt.Errorf("%w: %w", ErrHardware, werr)
		}
		totalWritten += n
		if delayMS > 0 && i < len(encodedItems)-1 {
			select {
			case <-ctx.Done():
				return ConsoleSendResult{}, fmt.Errorf("%w: %w", ErrTimeout, ctx.Err())
			case <-time.After(time.Duration(delayMS) * time.Millisecond):
			}
		}
	}

	settleMS := min(max(req.WaitSettleMS, 0), maxConsoleSettleMS)
	after := before
	if settleMS > 0 {
		deadline := time.Now().Add(time.Duration(settleMS) * time.Millisecond)
		lastGen := before.Generation
		quietSince := time.Time{}
		for time.Now().Before(deadline) {
			select {
			case <-ctx.Done():
				deadline = time.Now()
			case <-time.After(25 * time.Millisecond):
			}
			cur := k.buildConsoleScreenResult(jobCopy, sess, 0, 0)
			if cur.Generation != lastGen {
				lastGen = cur.Generation
				quietSince = time.Now()
			} else if !quietSince.IsZero() && time.Since(quietSince) >= 75*time.Millisecond {
				after = cur
				break
			}
			after = cur
		}
	} else {
		after = k.buildConsoleScreenResult(jobCopy, sess, 0, 0)
	}

	changed := after.ScreenHash != before.ScreenHash
	evData := map[string]any{
		"bytes":         totalWritten,
		"terminal_mode": termMode,
		"changed":       changed,
	}
	if len(keysSent) == 1 {
		evData["key"] = keysSent[0]
	} else if len(keysSent) > 1 {
		evData["keys"] = keysSent
	}
	if secretBlobID != "" {
		evData["secret_blob_id"] = secretBlobID
	}
	if req.Destructive {
		evData["destructive"] = true
	}
	ev, _ := k.events.Append(ctx, eventlog.Event{
		DeviceID: jobCopy.DeviceID,
		JobID:    jobID,
		Source:   "console",
		Type:     "console.sent",
		Summary:  fmt.Sprintf("sent %d byte(s) over SOL", totalWritten),
		Data:     evData,
	})
	cur := after.Cursor
	k.recordConsoleTraceStep(ctx, jobID, ConsoleTraceStep{
		Op:               "send",
		Transport:        k.serialTransport,
		AccessMode:       "serial_tui",
		TerminalMode:     termMode,
		EventSeq:         ev.Seq,
		Input:            &ConsoleTraceInput{Keys: keysSent, TextPreview: textPreview, SecretBlobID: secretBlobID, SecretBytes: len(secretBytes), AppendEnter: req.AppendEnter, DelayMS: delayMS, Destructive: req.Destructive, Fallback: req.FallbackReason},
		BeforeScreenHash: before.ScreenHash,
		AfterScreenHash:  after.ScreenHash,
		Changed:          changed,
		BeforeHighlight:  highlightTexts(before.Highlighted),
		AfterHighlight:   highlightTexts(after.Highlighted),
		Cursor:           &cur,
		BeforeScreenText: before.Text,
		AfterScreenText:  after.Text,
		Outcome:          "ok",
		DurationMS:       time.Since(started).Milliseconds(),
	})

	res := ConsoleSendResult{
		BytesWritten:     totalWritten,
		KeysSent:         keysSent,
		TerminalMode:     termMode,
		BeforeScreenHash: before.ScreenHash,
		AfterScreenHash:  after.ScreenHash,
		Changed:          changed,
		LatestSeq:        ev.Seq,
	}
	if settleMS > 0 {
		res.Screen = &after
	}
	return res, nil
}

func (k *Kernel) ConsoleScreenshot(ctx context.Context, jobID string, kind redfish.ScreenshotKind, inline bool) (ConsoleScreenshotResult, error) {
	return k.ConsoleScreenshotWithOptions(ctx, jobID, kind, inline, false)
}

func (k *Kernel) ConsoleScreenshotWithOptions(ctx context.Context, jobID string, kind redfish.ScreenshotKind, inline, ephemeral bool) (ConsoleScreenshotResult, error) {
	started := time.Now()
	j, err := k.getActiveOrPausedJob(ctx, jobID)
	if err != nil {
		return ConsoleScreenshotResult{}, err
	}
	if kind == "" {
		kind = redfish.ScreenshotCurrent
	}
	bmc, err := k.openJobBMC(ctx, j)
	if err != nil {
		return ConsoleScreenshotResult{}, fmt.Errorf("%w: %w", ErrHardware, err)
	}
	defer func() { _ = bmc.Close(context.WithoutCancel(ctx)) }()

	sys, err := bmc.GetSystem(ctx, j.SystemID)
	if err != nil {
		return ConsoleScreenshotResult{}, fmt.Errorf("%w: get system: %w", ErrHardware, err)
	}
	shot, err := bmc.CaptureScreenshot(ctx, sys.ID, kind)
	if err != nil {
		return ConsoleScreenshotResult{}, fmt.Errorf("%w: capture screenshot: %w", ErrHardware, err)
	}
	var meta blobstore.Meta
	if !ephemeral {
		ext := ".png"
		if strings.Contains(strings.ToLower(shot.MediaType), "jpeg") || strings.Contains(strings.ToLower(shot.MediaType), "jpg") {
			ext = ".jpg"
		}
		meta, err = k.blobs.Put(ctx, blobstore.PutRequest{
			JobID:    jobID,
			Filename: "screenshot-" + string(kind) + ext,
			Data:     shot.Image,
		})
		if err != nil {
			return ConsoleScreenshotResult{}, fmt.Errorf("%w: save screenshot blob: %w", ErrHardware, err)
		}
	}

	evData := map[string]any{
		"media_type": shot.MediaType,
		"vendor":     string(shot.Vendor),
		"kind":       string(kind),
		"source":     shot.Source,
		"ephemeral":  ephemeral,
	}
	if meta.ID != "" {
		evData["blob_id"] = meta.ID
	}
	ev, _ := k.events.Append(ctx, eventlog.Event{
		DeviceID: j.DeviceID,
		JobID:    jobID,
		Source:   "console",
		Type:     "kvm.screenshot_captured",
		Summary:  fmt.Sprintf("captured KVM screenshot (%d bytes, %s)", len(shot.Image), shot.MediaType),
		Data:     evData,
	})
	k.recordConsoleTraceStep(ctx, jobID, ConsoleTraceStep{
		Op:                  "screenshot",
		AccessMode:          "screenshot_only",
		EventSeq:            ev.Seq,
		ScreenshotBlobID:    meta.ID,
		EphemeralScreenshot: ephemeral,
		Outcome:             "ok",
		DurationMS:          time.Since(started).Milliseconds(),
	})
	res := ConsoleScreenshotResult{
		Blob:      meta,
		Vendor:    string(shot.Vendor),
		Kind:      string(kind),
		Source:    shot.Source,
		MediaType: shot.MediaType,
		LatestSeq: ev.Seq,
	}
	if (inline || ephemeral) && len(shot.Image) > 0 {
		res.ImageBase64 = base64.StdEncoding.EncodeToString(shot.Image)
	}
	return res, nil
}

func (k *Kernel) GuestBootLive(ctx context.Context, req GuestBootLiveRequest) (_ GuestBootLiveResult, retErr error) {
	transport, err := parseGuestTransport(req.Transport, k.defaultGuestTransport)
	if err != nil {
		return GuestBootLiveResult{}, err
	}
	bootDelivery, err := parseBootDelivery(req.BootDelivery)
	if err != nil {
		return GuestBootLiveResult{}, err
	}
	if bootDelivery == BootDeliveryIPXE && transport == string(agent.TransportSOL) {
		return GuestBootLiveResult{}, fmt.Errorf("%w: boot_delivery=ipxe requires transport dual or https", ErrValidation)
	}

	sp := k.startSpan(req.JobID, "guest.boot_live", "CLIENT", map[string]string{
		"shoal.guest_transport": transport,
		"shoal.boot_delivery":   bootDelivery,
	})
	defer func() { sp.End(retErr) }()
	if err := k.AuthorizeJob(ctx, req.JobID); err != nil {
		return GuestBootLiveResult{}, err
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
	if k.maxConcurrentBoots > 0 && len(j.Mounts) == 0 && strings.TrimSpace(j.GuestTransport) == "" && k.activeBootCountLocked() >= k.maxConcurrentBoots {
		k.mu.Unlock()
		return GuestBootLiveResult{}, fmt.Errorf("%w: concurrent boot limit %d reached", ErrAdmissionLimited, k.maxConcurrentBoots)
	}
	prevTransport := j.GuestTransport
	prevDelivery := j.BootDelivery
	if strings.TrimSpace(req.SerialTarget) != "" {
		j.SerialTarget = strings.TrimSpace(req.SerialTarget)
	}
	j.GuestTransport = transport
	j.BootDelivery = bootDelivery
	rollbackTransport := func() {
		k.mu.Lock()
		if cur, ok := k.jobs[req.JobID]; ok && len(cur.Mounts) == 0 {
			cur.GuestTransport = prevTransport
			cur.BootDelivery = prevDelivery
			_ = k.persistJobLocked(cur)
		}
		k.mu.Unlock()
	}
	roDisks := !j.AllowDestructive
	var bootstrapToken string
	if transport == string(agent.TransportDual) || transport == string(agent.TransportHTTPS) {
		bootstrapToken = k.mintGuestBootstrapTokenLocked(j.ID, j.DeviceID, transport, roDisks)
	}
	if bootDelivery == BootDeliveryIPXE {
		if j.SystemUUID == "" && len(j.SystemMACs) == 0 {
			k.mu.Unlock()
			return GuestBootLiveResult{}, fmt.Errorf("%w: boot_delivery=ipxe requires a known system UUID or MAC address (set uuid/mac device labels or ensure Redfish exposes them)", ErrValidation)
		}
		if k.ipxeBindings == nil {
			k.ipxeBindings = make(map[string]*ipxeBootBinding)
		}
		k.ipxeBindings[j.ID] = &ipxeBootBinding{
			jobID:          j.ID,
			deviceID:       j.DeviceID,
			uuid:           j.SystemUUID,
			macs:           append([]string(nil), j.SystemMACs...),
			bootstrapToken: bootstrapToken,
			transport:      transport,
			roDisks:        roDisks,
			expiresAt:      time.Now().UTC().Add(defaultGuestBootstrapTTL),
		}
	}
	_ = k.persistJobLocked(j)
	jobCopy := cloneJob(j)
	k.mu.Unlock()

	var mount MountedVirtualISO
	if bootDelivery == BootDeliveryVirtualMedia {
		overlays := append([]OverlaySpec(nil), req.Overlays...)
		gcfg := agent.GuestConfig{
			Mode:          "guestd",
			Transport:     transport,
			ReadOnlyDisks: roDisks,
		}
		if transport == string(agent.TransportDual) || transport == string(agent.TransportHTTPS) {
			gcfg.APIURL = k.GuestBaseURL()
			gcfg.BootstrapToken = bootstrapToken
			gcfg.CASHA256 = k.tlsCertSHA256
			if req.Network != nil {
				gcfg.Network = req.Network
			} else {
				gcfg.Network = &agent.GuestNetworkConfig{Mode: "dhcp"}
			}
		}
		cfgJSON, merr := json.Marshal(gcfg)
		if merr != nil {
			return GuestBootLiveResult{}, merr
		}
		overlays = append(overlays, OverlaySpec{
			ISOPath:    "shoal/guestd.json",
			InlineText: string(cfgJSON),
		})

		compBase := strings.TrimSpace(req.Base)
		if compBase == "" {
			compBase = "shoal-live"
		}
		comp, err := k.ComposeISO(ctx, ComposeISORequest{
			JobID:       req.JobID,
			Base:        compBase,
			Overlays:    overlays,
			VolumeLabel: "SHOAL_GUESTD",
		})
		if err != nil {
			rollbackTransport()
			return GuestBootLiveResult{}, err
		}
		mount = comp.Mount
		if _, err := k.MediaInsert(ctx, req.JobID, comp.Mount.BMCURL, true); err != nil {
			rollbackTransport()
			return GuestBootLiveResult{}, err
		}
	} else {
		if k.liveImgDir == "" {
			rollbackTransport()
			return GuestBootLiveResult{}, fmt.Errorf("%w: boot_delivery=ipxe requires SHOAL_LIVE_IMAGE_DIR", ErrValidation)
		}
		if !strings.HasPrefix(k.liveImgDir, "http://") && !strings.HasPrefix(k.liveImgDir, "https://") {
			if _, err := os.Stat(filepath.Join(k.liveImgDir, "vmlinuz")); err != nil {
				rollbackTransport()
				return GuestBootLiveResult{}, fmt.Errorf("%w: live image vmlinuz missing in SHOAL_LIVE_IMAGE_DIR", ErrValidation)
			}
			if _, err := os.Stat(filepath.Join(k.liveImgDir, "initrd.gz")); err != nil {
				rollbackTransport()
				return GuestBootLiveResult{}, fmt.Errorf("%w: live image initrd.gz missing in SHOAL_LIVE_IMAGE_DIR", ErrValidation)
			}
		}
	}

	var solSess *jobSOLSession
	if transport == string(agent.TransportSOL) || transport == string(agent.TransportDual) {
		solSess, err = k.ensureSOLSession(ctx, jobCopy, req.SerialTarget)
		if err != nil {
			return GuestBootLiveResult{}, err
		}
		solSess.mu.Lock()
		solSess.guestReady = false
		solSess.mu.Unlock()
	}

	bmc, err := k.openJobBMC(ctx, jobCopy)
	if err != nil {
		return GuestBootLiveResult{}, fmt.Errorf("%w: %w", ErrHardware, err)
	}
	sys, err := bmc.GetSystem(ctx, jobCopy.SystemID)
	if err != nil {
		_ = bmc.Close(context.WithoutCancel(ctx))
		return GuestBootLiveResult{}, fmt.Errorf("%w: %w", ErrHardware, err)
	}
	if bootDelivery == BootDeliveryIPXE {
		if err := bmc.SetBootOverrideOncePXE(ctx, sys.ID); err != nil {
			_ = bmc.Close(context.WithoutCancel(ctx))
			return GuestBootLiveResult{}, fmt.Errorf("%w: set one-time PXE boot override: %w", ErrHardware, err)
		}
		ev, _ := k.events.Append(ctx, eventlog.Event{
			DeviceID: jobCopy.DeviceID,
			JobID:    req.JobID,
			Source:   "media",
			Type:     "boot.ipxe_armed",
			Summary:  fmt.Sprintf("armed one-time PXE boot override for %s (transport=%s)", jobCopy.DeviceID, transport),
			Data: map[string]any{
				"boot_delivery": bootDelivery,
				"transport":     transport,
				"system_uuid":   jobCopy.SystemUUID,
				"system_macs":   jobCopy.SystemMACs,
			},
		})
		k.mu.Lock()
		if live, ok := k.jobs[req.JobID]; ok {
			live.LastMediaBootMutSeq = ev.Seq
			live.LatestSeq = ev.Seq
			live.UpdatedAt = time.Now().UTC()
			_ = k.persistJobLocked(live)
		}
		k.mu.Unlock()
	}
	if err := bmc.Power(ctx, sys.ID, "On"); err != nil {
		if err2 := bmc.Power(ctx, sys.ID, "ForceRestart"); err2 != nil {
			_ = bmc.Close(context.WithoutCancel(ctx))
			return GuestBootLiveResult{}, fmt.Errorf("%w: power on/restart: %w", ErrHardware, err)
		}
	}
	_ = bmc.Close(context.WithoutCancel(ctx))

	var hello agent.GuestHello
	switch transport {
	case string(agent.TransportHTTPS):
		hello, err = k.waitForHTTPSGuestReady(ctx, req.JobID)
	case string(agent.TransportDual):
		hello, err = k.waitForDualGuestReady(ctx, solSess, jobCopy, req.SerialTarget)
	default:
		hello, err = k.waitForGuestReady(ctx, solSess, jobCopy, req.SerialTarget)
	}
	if err != nil {
		return GuestBootLiveResult{}, err
	}

	k.mu.Lock()
	if live, ok := k.jobs[req.JobID]; ok {
		k.mergeHardwareTagsLocked(live, hello.HardwareTags)
	}
	transports := k.activeGuestTransportsLocked(req.JobID)
	k.mu.Unlock()

	return GuestBootLiveResult{
		Mount:        mount,
		Hello:        hello,
		Transport:    transport,
		BootDelivery: bootDelivery,
		Transports:   transports,
		LatestSeq:    k.events.LatestSeq(),
	}, nil
}

func (k *Kernel) waitForHTTPSGuestReady(ctx context.Context, jobID string) (agent.GuestHello, error) {
	ch := k.httpsReadyWaitChan(jobID)
	select {
	case <-ch:
		k.mu.Lock()
		sess := k.httpSessions[jobID]
		k.mu.Unlock()
		if sess == nil {
			return agent.GuestHello{}, fmt.Errorf("%w: HTTPS guest session disappeared", ErrHardware)
		}
		sess.mu.Lock()
		h := sess.hello
		sess.mu.Unlock()
		return h, nil
	case <-ctx.Done():
		return agent.GuestHello{}, fmt.Errorf("%w: timed out waiting for shoal-guestd READY over HTTPS", ErrTimeout)
	}
}

func (k *Kernel) waitForDualGuestReady(ctx context.Context, solSess *jobSOLSession, j AgentJob, serialTarget string) (agent.GuestHello, error) {
	httpCh := k.httpsReadyWaitChan(j.ID)
	solCtx, cancelSOL := context.WithCancel(ctx)
	defer cancelSOL()
	type solRes struct {
		hello agent.GuestHello
		err   error
	}
	solCh := make(chan solRes, 1)
	go func() {
		h, err := k.waitForGuestReady(solCtx, solSess, j, serialTarget)
		solCh <- solRes{hello: h, err: err}
	}()

	select {
	case <-httpCh:
		solGrace := min(k.dualHTTPSGraceDuration(), 5*time.Second)
		timer := time.NewTimer(solGrace)
		select {
		case <-solCh:
			timer.Stop()
		case <-timer.C:
			cancelSOL()
		case <-ctx.Done():
			timer.Stop()
			cancelSOL()
		}
		k.mu.Lock()
		sess := k.httpSessions[j.ID]
		k.mu.Unlock()
		if sess != nil {
			sess.mu.Lock()
			h := sess.hello
			sess.mu.Unlock()
			return h, nil
		}
		sr := <-solCh
		return sr.hello, sr.err
	case sr := <-solCh:
		if sr.err != nil {
			return agent.GuestHello{}, sr.err
		}
		grace := k.dualHTTPSGraceDuration()
		timer := time.NewTimer(grace)
		defer timer.Stop()
		select {
		case <-httpCh:
			return sr.hello, nil
		case <-timer.C:
			_, _ = k.events.Append(ctx, eventlog.Event{
				DeviceID: j.DeviceID,
				JobID:    j.ID,
				Source:   "guest",
				Type:     "guest.transport_fallback",
				Severity: eventlog.SeverityWarn,
				Summary:  fmt.Sprintf("HTTPS side-channel did not connect within %s; continuing on SOL", grace),
				Data: map[string]any{
					"from":   string(agent.TransportHTTPS),
					"to":     string(agent.TransportSOL),
					"reason": "https_ready_grace_expired",
				},
			})
			return sr.hello, nil
		case <-ctx.Done():
			return sr.hello, nil
		}
	case <-ctx.Done():
		cancelSOL()
		return agent.GuestHello{}, fmt.Errorf("%w: timed out waiting for shoal-guestd READY in dual mode", ErrTimeout)
	}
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
		markerSeen := sess.guestMarkerSeen
		ch := sess.notify
		sess.mu.Unlock()

		if !conn {
			if newSess, err := k.ensureSOLSession(ctx, j, serialTarget); err == nil {
				sess = newSess
			}
		}

		select {
		case <-ctx.Done():
			return agent.GuestHello{}, fmt.Errorf("%w: timed out waiting for shoal-guestd GUEST_READY over SOL", ErrTimeout)
		case <-pingTicker.C:
			if !markerSeen {
				continue
			}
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

func (k *Kernel) CallGuestRPC(ctx context.Context, jobID string, req agent.GuestRPCRequest, firmwareFlash bool, serialTarget string) (_ agent.GuestRPCResponse, _ uint64, retErr error) {
	method := strings.ToLower(strings.TrimSpace(req.Method))
	sp := k.startSpan(jobID, "guest.rpc."+method, "CLIENT", map[string]string{
		"shoal.rpc_method":     method,
		"shoal.firmware_flash": fmt.Sprintf("%v", firmwareFlash),
	})
	defer func() { sp.End(retErr) }()
	if err := k.AuthorizeJob(ctx, jobID); err != nil {
		return agent.GuestRPCResponse{}, 0, err
	}
	k.mu.Lock()
	j, err := k.requireActiveJobLocked(jobID)
	if err != nil {
		k.mu.Unlock()
		return agent.GuestRPCResponse{}, 0, err
	}
	if method != "ping" && method != "get_file" && method != "inband_check" && method != "tpm_attest" && method != "cc_probe" && method != "cc_attest" && !j.AllowDisruptive {
		k.mu.Unlock()
		return agent.GuestRPCResponse{}, 0, fmt.Errorf("%w: guest.%s requires allow_disruptive", ErrPolicyBlocked, method)
	}
	if method == "stream_image" && !j.AllowDestructive {
		k.mu.Unlock()
		return agent.GuestRPCResponse{}, 0, fmt.Errorf("%w: guest.stream-image requires allow_destructive", ErrPolicyBlocked)
	}
	if method == "stream_image" && j.RequireAttestation && !j.Attested {
		k.mu.Unlock()
		return agent.GuestRPCResponse{}, 0, fmt.Errorf("%w: guest.stream-image requires passing attestation (require_attestation=true)", ErrPolicyBlocked)
	}
	if (method == "sanitize" || method == "tpm_clear") && (!j.AllowDestructive || !j.AllowSanitize) {
		k.mu.Unlock()
		return agent.GuestRPCResponse{}, 0, fmt.Errorf("%w: guest.%s requires allow_destructive and allow_sanitize", ErrPolicyBlocked, method)
	}
	if method == "exec" && !j.AllowDestructive && isDestructiveGuestExec(req.Command, req.Args) {
		k.mu.Unlock()
		return agent.GuestRPCResponse{}, 0, fmt.Errorf("%w: guest.exec (%s) requires allow_destructive", ErrPolicyBlocked, strings.TrimSpace(req.Command))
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
		defer k.clearFlashLockIfMatch(context.WithoutCancel(ctx), jobID, jobCopy.DeviceID, "inband:guest.exec")
	}

	req.ID = "rpc_" + randToken(5)
	needsBlob := strings.HasPrefix(strings.TrimSpace(req.Source), "blob:") ||
		strings.HasPrefix(strings.TrimSpace(req.Target), "blob:") ||
		strings.HasPrefix(strings.TrimSpace(req.ContainerTar), "blob:")

	k.mu.Lock()
	mode := jobCopy.GuestTransport
	if mode == "" {
		mode = k.defaultGuestTransport
	}
	if mode == "" {
		mode = string(agent.TransportSOL)
	}
	httpSess := k.httpSessions[jobID]
	k.mu.Unlock()

	usedTransport := string(agent.TransportSOL)
	useHTTPS := false
	fallbackReason := ""
	switch mode {
	case string(agent.TransportHTTPS):
		if httpSess == nil || !httpSess.isHealthy(k.guestHeartbeatTimeout()) {
			return agent.GuestRPCResponse{}, k.events.LatestSeq(), fmt.Errorf("%w: HTTPS guest session is not connected", ErrHardware)
		}
		useHTTPS = true
		usedTransport = string(agent.TransportHTTPS)
	case string(agent.TransportDual):
		if httpSess != nil && httpSess.isHealthy(k.guestHeartbeatTimeout()) {
			useHTTPS = true
			usedTransport = string(agent.TransportHTTPS)
		} else {
			if needsBlob {
				return agent.GuestRPCResponse{}, k.events.LatestSeq(), fmt.Errorf("%w: blob transfer requires active HTTPS guest session", ErrHardware)
			}
			fallbackReason = "https_disconnected"
		}
	default:
		if httpSess != nil && httpSess.isHealthy(k.guestHeartbeatTimeout()) && needsBlob {
			useHTTPS = true
			usedTransport = string(agent.TransportHTTPS)
		} else if needsBlob {
			return agent.GuestRPCResponse{}, k.events.LatestSeq(), fmt.Errorf("%w: blob transfer requires dual or https guest transport", ErrValidation)
		}
	}

	if fallbackReason != "" {
		_, _ = k.events.Append(ctx, eventlog.Event{
			DeviceID: jobCopy.DeviceID,
			JobID:    jobID,
			Source:   "guest",
			Type:     "guest.transport_fallback",
			Severity: eventlog.SeverityWarn,
			Summary:  fmt.Sprintf("falling back guest.%s from https to sol (%s)", method, fallbackReason),
			Data: map[string]any{
				"from":   string(agent.TransportHTTPS),
				"to":     string(agent.TransportSOL),
				"reason": fallbackReason,
				"method": method,
				"req_id": req.ID,
			},
		})
	}

	_, _ = k.events.Append(ctx, eventlog.Event{
		DeviceID: jobCopy.DeviceID,
		JobID:    jobID,
		Source:   "guest",
		Type:     "guest.rpc_started",
		Summary:  fmt.Sprintf("guest.%s (%s) started", method, summarizeGuestReq(req)),
		Data:     map[string]any{"req_id": req.ID, "method": method, "transport": usedTransport},
	})

	var resp agent.GuestRPCResponse
	if useHTTPS {
		resp, err = k.sendGuestRPCOnHTTPS(ctx, httpSess, req)
		if errors.Is(err, errHTTPSDisconnected) && mode == string(agent.TransportDual) && !needsBlob {
			usedTransport = string(agent.TransportSOL)
			_, _ = k.events.Append(ctx, eventlog.Event{
				DeviceID: jobCopy.DeviceID,
				JobID:    jobID,
				Source:   "guest",
				Type:     "guest.transport_fallback",
				Severity: eventlog.SeverityWarn,
				Summary:  fmt.Sprintf("HTTPS dropped mid-RPC; retrying guest.%s over SOL", method),
				Data: map[string]any{
					"from":   string(agent.TransportHTTPS),
					"to":     string(agent.TransportSOL),
					"reason": "https_dropped_mid_rpc",
					"method": method,
					"req_id": req.ID,
				},
			})
			sess, serr := k.ensureSOLSession(ctx, jobCopy, serialTarget)
			if serr != nil {
				return agent.GuestRPCResponse{}, k.events.LatestSeq(), serr
			}
			resp, err = k.sendGuestRPCOnSession(ctx, sess, req)
		}
	} else {
		var sess *jobSOLSession
		sess, err = k.ensureSOLSession(ctx, jobCopy, serialTarget)
		if err != nil {
			return agent.GuestRPCResponse{}, 0, err
		}
		resp, err = k.sendGuestRPCOnSession(ctx, sess, req)
		if err != nil && !errors.Is(err, ErrTimeout) && !errors.Is(err, ErrValidation) && ctx.Err() == nil {
			if retrySess, rerr := k.ensureSOLSession(ctx, jobCopy, serialTarget); rerr == nil {
				resp, err = k.sendGuestRPCOnSession(ctx, retrySess, req)
			}
		}
	}
	if err != nil {
		return agent.GuestRPCResponse{}, k.events.LatestSeq(), err
	}

	evData := map[string]any{
		"req_id":        req.ID,
		"method":        method,
		"transport":     usedTransport,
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
		return agent.GuestRPCResponse{}, fmt.Errorf("%w: %w", ErrValidation, err)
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
			return agent.GuestRPCResponse{}, fmt.Errorf("%w: write SOL RPC: %w", ErrHardware, err)
		}
		if pace > 0 {
			time.Sleep(pace)
		}
	}

	select {
	case <-ctx.Done():
		return agent.GuestRPCResponse{}, fmt.Errorf("%w: waiting for guest.%s RPC reply: %w", ErrTimeout, req.Method, ctx.Err())
	case out := <-waiter.done:
		if out.err != nil {
			return agent.GuestRPCResponse{}, fmt.Errorf("%w: %w", ErrHardware, out.err)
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

func tailSlice(lines []string, limit int) string {
	if len(lines) == 0 {
		return ""
	}
	start := 0
	if len(lines) > limit {
		start = len(lines) - limit
	}
	return strings.Join(lines[start:], "\n")
}
