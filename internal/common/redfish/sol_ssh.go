// SPDX-License-Identifier: AGPL-3.0-or-later

package redfish

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/mattcburns/shoal/internal/common/netvrf"
	"github.com/mattcburns/shoal/internal/common/redfish/profiles"
)

type sshHint struct {
	eligible bool
	port     int
	entryCmd string
	reason   string
}

func (c *client) sshEligible(ctx context.Context, sys *rfComputerSystem, managers []*rfManager, prof profiles.Profile, vendor VendorID, add func(CaptureDebugStep)) sshHint {
	h := sshHint{port: 22, entryCmd: strings.TrimSpace(sys.SerialConsole.SSH.ConsoleEntryCommand)}
	if p := sys.SerialConsole.SSH.Port; p > 0 {
		h.port = p
	}

	if sys.SerialConsole.SSH.ServiceEnabled {
		h.eligible = true
		h.reason = "system SerialConsole.SSH.ServiceEnabled"
	}
	for _, m := range managers {
		if m == nil {
			continue
		}
		if m.SerialConsole.ServiceEnabled {
			for _, ct := range m.SerialConsole.ConnectTypesSupported {
				if strings.EqualFold(ct, rfSerialConnectTypeSSH) {
					h.eligible = true
					if h.reason == "" {
						h.reason = "manager SerialConsole ConnectTypesSupported=SSH"
					}
				}
			}
		}
	}
	if prof.SOL.SSH != nil {
		for _, probe := range prof.SOL.SSH.EligibilityProbes {
			switch probe.Kind {
			case "network_protocol_ssh":
				if port, ok := c.managerNetworkProtocolSSH(ctx, managers, vendor, add); ok {
					h.eligible = true
					if h.reason == "" {
						h.reason = prof.ID + " NetworkProtocol.SSH.ProtocolEnabled"
					}
					if h.port == 22 && port > 0 {
						h.port = port
					}
				}
			case "manager_attributes_any":
				if c.managerAttributesAnyEnabled(ctx, sys, managers, probe, vendor, add) {
					h.eligible = true
					if h.reason == "" {
						h.reason = prof.ID + " OEM serial-redirection attributes matched"
					}
				}
			}
		}
	}
	if h.entryCmd != "" && !h.eligible {
		h.eligible = true
		h.reason = "ConsoleEntryCommand present"
	}
	if h.eligible {
		add(CaptureDebugStep{Phase: "probe", Vendor: string(vendor), OK: true, Message: "ssh eligible: " + h.reason + fmt.Sprintf(" port=%d", h.port)})
	} else {
		add(CaptureDebugStep{Phase: "probe", Vendor: string(vendor), OK: false, Message: "ssh ineligible"})
	}
	return h
}

func (c *client) managerNetworkProtocolSSH(ctx context.Context, managers []*rfManager, vendor VendorID, add func(CaptureDebugStep)) (port int, ok bool) {
	for _, m := range managers {
		if m == nil {
			continue
		}
		np, err := c.managerNetworkProtocol(ctx, m)
		if err != nil || np == nil {
			add(CaptureDebugStep{Phase: "probe", Vendor: string(vendor), OK: false, Message: "NetworkProtocol: not enabled (" + errString(err) + ")"})
			continue
		}
		if np.SSH.ProtocolEnabled {
			p := np.SSH.Port
			add(CaptureDebugStep{Phase: "probe", Vendor: string(vendor), OK: true, Message: fmt.Sprintf("NetworkProtocol.SSH enabled port=%d", p)})
			return p, true
		}
	}
	return 0, false
}

func (c *client) managerAttributesAnyEnabled(ctx context.Context, sys *rfComputerSystem, managers []*rfManager, probe profiles.SSHEligibilityProbe, vendor VendorID, add func(CaptureDebugStep)) bool {
	api, err := c.apiClient()
	if err != nil {
		return false
	}
	for _, m := range managers {
		if m == nil {
			continue
		}
		vars := profiles.TemplateVars{
			System:    sys.ODataID,
			SystemID:  sys.ID,
			Manager:   m.ODataID,
			ManagerID: m.ID,
		}
		for _, tpl := range probe.Paths {
			u, ok := profiles.ExpandPath(tpl, vars)
			if !ok {
				continue
			}
			resp, gerr := api.Get(ctx, u)
			if gerr != nil {
				statusCode := 0
				if httpErr, ok := errors.AsType[*HTTPError](gerr); ok {
					statusCode = httpErr.StatusCode
				}
				add(CaptureDebugStep{Phase: "probe", Vendor: string(vendor), URL: u, StatusCode: statusCode, OK: false, Message: "oem attributes: " + gerr.Error()})
				continue
			}
			body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
			_ = resp.Body.Close()
			var payload struct {
				Attributes map[string]any `json:"Attributes"`
			}
			if json.Unmarshal(body, &payload) != nil || payload.Attributes == nil {
				continue
			}
			for k, v := range payload.Attributes {
				for _, want := range probe.Keys {
					if strings.EqualFold(k, want) && strings.EqualFold(fmt.Sprint(v), probe.ExpectValue) {
						add(CaptureDebugStep{Phase: "probe", Vendor: string(vendor), URL: u, OK: true, Message: "oem " + k + "=" + probe.ExpectValue})
						return true
					}
				}
			}
		}
	}
	return false
}

func errString(err error) string {
	if err == nil {
		return "empty"
	}
	return err.Error()
}

func (c *client) trySSHSOL(ctx context.Context, vendor VendorID, prof profiles.Profile, hint sshHint, add func(CaptureDebugStep)) (SOLStream, error) {
	host, err := sshHost(c.cfg.BaseURL)
	if err != nil {
		add(CaptureDebugStep{Phase: "probe", Vendor: string(vendor), OK: false, Message: "resolve BMC host: " + err.Error()})
		return SOLStream{}, err
	}
	port := hint.port
	if port <= 0 {
		port = 22
	}
	addr := net.JoinHostPort(host, strconv.Itoa(port))

	add(CaptureDebugStep{
		Phase: "request", Vendor: string(vendor), Method: "SSH", URL: addr,
		Message: fmt.Sprintf("dial SSH SOL (%s; console_entry_command=%q)", hint.reason, hint.entryCmd),
	})

	sshCfg := c.sshClientConfig(add)

	dialer, err := netvrf.Dialer(c.cfg.VRF, sshCfg.Timeout)
	if err != nil {
		add(CaptureDebugStep{Phase: "request", Vendor: string(vendor), Method: "SSH", URL: addr, OK: false, Message: err.Error()})
		return SOLStream{}, fmt.Errorf("redfish: ssh sol dialer: %w", err)
	}
	conn, err := dialer.DialContext(ctx, "tcp", addr)
	if err != nil {
		add(CaptureDebugStep{Phase: "request", Vendor: string(vendor), Method: "SSH", URL: addr, OK: false, Message: err.Error()})
		return SOLStream{}, fmt.Errorf("redfish: ssh sol dial: %w", err)
	}
	sshConn, chans, reqs, err := ssh.NewClientConn(conn, addr, sshCfg)
	if err != nil {
		_ = conn.Close()
		add(CaptureDebugStep{Phase: "request", Vendor: string(vendor), Method: "SSH", URL: addr, OK: false, Message: err.Error()})
		return SOLStream{}, fmt.Errorf("redfish: ssh sol handshake: %w", err)
	}
	cl := ssh.NewClient(sshConn, chans, reqs)

	openSess := func() (*ssh.Session, io.Reader, io.WriteCloser, error) {
		session, serr := cl.NewSession()
		if serr != nil {
			return nil, nil, nil, serr
		}
		if perr := session.RequestPty("vt100", 24, 80, ssh.TerminalModes{}); perr != nil {
			_ = session.Close()
			return nil, nil, nil, fmt.Errorf("pty: %w", perr)
		}
		stdout, oerr := session.StdoutPipe()
		if oerr != nil {
			_ = session.Close()
			return nil, nil, nil, oerr
		}
		if stderr, eerr := session.StderrPipe(); eerr == nil {
			go func() { _, _ = io.Copy(io.Discard, stderr) }()
		}
		stdin, ierr := session.StdinPipe()
		if ierr != nil {
			_ = session.Close()
			return nil, nil, nil, ierr
		}
		return session, stdout, stdin, nil
	}

	startCmd := func(cmd string) (*ssh.Session, io.Reader, io.WriteCloser, error) {
		session, stdout, stdin, oerr := openSess()
		if oerr != nil {
			return nil, nil, nil, oerr
		}
		if serr := session.Start(cmd); serr != nil {
			_ = session.Close()
			return nil, nil, nil, serr
		}
		return session, stdout, stdin, nil
	}

	var (
		session *ssh.Session
		stdout  io.Reader
		stdin   io.WriteCloser
	)

	var detachSeqs [][]byte
	if prof.SOL.SSH != nil && len(prof.SOL.SSH.DetachSequencesHex) > 0 {
		if decoded, derr := profiles.DecodeDetachSequences(prof.SOL.SSH.DetachSequencesHex); derr == nil {
			detachSeqs = decoded
		}
	}

	cmd := strings.TrimSpace(hint.entryCmd)
	switch {
	case cmd != "":
		session, stdout, stdin, err = startCmd(cmd)
	case prof.SOL.SSH != nil && (len(prof.SOL.SSH.EntryCommands) > 0 || prof.SOL.SSH.ShellFallbackStdin != ""):
		err = fmt.Errorf("no entry command succeeded")
		for _, entryCmd := range prof.SOL.SSH.EntryCommands {
			if session != nil {
				_ = session.Close()
			}
			session, stdout, stdin, err = startCmd(entryCmd)
			if err == nil {
				break
			}
			add(CaptureDebugStep{Phase: "probe", Vendor: string(vendor), Method: "SSH", URL: addr, OK: false, Message: entryCmd + " rejected"})
		}
		if err != nil && prof.SOL.SSH.ShellFallbackStdin != "" {
			if session != nil {
				_ = session.Close()
			}
			add(CaptureDebugStep{Phase: "probe", Vendor: string(vendor), Method: "SSH", URL: addr, OK: false, Message: "entry commands failed; trying shell + write"})
			session, stdout, stdin, err = openSess()
			if err == nil {
				err = session.Shell()
			}
			if err == nil && stdin != nil {
				_, _ = io.WriteString(stdin, prof.SOL.SSH.ShellFallbackStdin)
			}
		}
	default:
		add(CaptureDebugStep{Phase: "probe", Vendor: string(vendor), Method: "SSH", URL: addr, OK: false, Message: "ssh: no ConsoleEntryCommand; falling back to direct interactive shell"})
		session, stdout, stdin, err = openSess()
		if err == nil {
			err = session.Shell()
		}
	}
	if err != nil {
		if session != nil {
			_ = session.Close()
		}
		_ = cl.Close()
		add(CaptureDebugStep{Phase: "request", Vendor: string(vendor), Method: "SSH", URL: addr, OK: false, Message: "start console: " + err.Error()})
		return SOLStream{}, fmt.Errorf("redfish: ssh sol start: %w", err)
	}
	add(CaptureDebugStep{Phase: "request", Vendor: string(vendor), Method: "SSH", URL: addr, OK: true, Message: "ssh sol session started"})

	return SOLStream{
		ReadCloser: &sshSOLReadCloser{stdout: stdout, stdin: stdin, session: session, client: cl, vendor: vendor, detachSeqs: detachSeqs},
		Vendor:     vendor,
		Kind:       SOLConnectSSH,
	}, nil
}

func (c *client) sshClientConfig(add func(CaptureDebugStep)) *ssh.ClientConfig {
	password := c.cfg.Password
	cfg := &ssh.ClientConfig{
		User: c.cfg.Username,
		Auth: []ssh.AuthMethod{
			ssh.Password(password),
			ssh.KeyboardInteractive(func(_, _ string, questions []string, _ []bool) ([]string, error) {
				answers := make([]string, len(questions))
				for i := range questions {
					answers[i] = password
				}
				return answers, nil
			}),
		},
		HostKeyCallback: c.sshHostKeyCallback(add),
		Timeout:         10 * time.Second,
	}
	cnsa2 := strings.EqualFold(strings.TrimSpace(c.cfg.TLSPQCMode), "cnsa2")
	if c.cfg.SSHRequirePQKEX || cnsa2 {
		cfg.HostKeyAlgorithms = []string{
			ssh.KeyAlgoMLDSA87,
			ssh.KeyAlgoMLDSA65,
			ssh.KeyAlgoMLDSA44,
			ssh.KeyAlgoECDSA384,
			ssh.KeyAlgoECDSA521,
			ssh.KeyAlgoRSASHA512,
			ssh.KeyAlgoRSASHA256,
		}
	} else {
		cfg.HostKeyAlgorithms = []string{
			ssh.KeyAlgoMLDSA87,
			ssh.KeyAlgoMLDSA65,
			ssh.KeyAlgoMLDSA44,
			ssh.KeyAlgoECDSA384,
			ssh.KeyAlgoECDSA521,
			ssh.KeyAlgoRSASHA512,
			ssh.KeyAlgoRSASHA256,
			ssh.KeyAlgoED25519,
			ssh.KeyAlgoECDSA256,
		}
	}
	switch {
	case c.cfg.SSHRequirePQKEX:
		cfg.KeyExchanges = []string{ssh.KeyExchangeMLKEM768X25519}
	case cnsa2:
		cfg.KeyExchanges = []string{
			ssh.KeyExchangeMLKEM768X25519,
			ssh.KeyExchangeECDHP384,
			ssh.KeyExchangeECDHP521,
		}
	}
	return cfg
}

func (c *client) sshHostKeyCallback(add func(CaptureDebugStep)) ssh.HostKeyCallback {
	want := strings.TrimSpace(c.cfg.SSHHostKeyFingerprint)
	return func(_ string, _ net.Addr, key ssh.PublicKey) error {
		got := ssh.FingerprintSHA256(key)
		if want != "" {
			if subtle.ConstantTimeCompare([]byte(got), []byte(want)) != 1 {
				add(CaptureDebugStep{Phase: "probe", Method: "SSH", OK: false, Message: "host key fingerprint mismatch: got " + got})
				return fmt.Errorf("redfish: ssh host key fingerprint mismatch (got %s, want %s)", got, want)
			}
			add(CaptureDebugStep{Phase: "probe", Method: "SSH", OK: true, Message: "host key fingerprint verified: " + got})
			return nil
		}
		if c.cfg.SSHStrictHostKey {
			add(CaptureDebugStep{Phase: "probe", Method: "SSH", OK: false, Message: "host key fingerprint required in strict mode (observed " + got + ")"})
			return fmt.Errorf("redfish: ssh host key fingerprint required in strict mode (observed %s)", got)
		}
		add(CaptureDebugStep{Phase: "probe", Method: "SSH", OK: true, Message: "host key fingerprint observed (unpinned): " + got})
		return nil
	}
}

func sshHost(base string) (string, error) {
	u, err := url.Parse(base)
	if err != nil {
		return "", fmt.Errorf("parse BaseURL: %w", err)
	}
	host := u.Hostname()
	if host == "" {
		return "", fmt.Errorf("BaseURL %q has no host", base)
	}
	return host, nil
}

type sshSOLReadCloser struct {
	mu         sync.Mutex
	closed     bool
	stdout     io.Reader
	stdin      io.WriteCloser
	session    *ssh.Session
	client     *ssh.Client
	vendor     VendorID
	detachSeqs [][]byte
}

func (r *sshSOLReadCloser) Read(p []byte) (int, error) { return r.stdout.Read(p) }

func (r *sshSOLReadCloser) Write(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed || r.stdin == nil {
		return 0, fmt.Errorf("redfish: ssh sol stdin closed")
	}
	return r.stdin.Write(p)
}

func (r *sshSOLReadCloser) Close() error {
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return nil
	}
	r.closed = true
	stdin := r.stdin
	r.stdin = nil
	r.mu.Unlock()

	if stdin != nil {
		seqs := r.detachSeqs
		if len(seqs) == 0 {
			seqs = [][]byte{[]byte("\r\x1c."), []byte("\x1d.")}
		}
		for i, seq := range seqs {
			if i > 0 {
				time.Sleep(50 * time.Millisecond)
			}
			_, _ = stdin.Write(seq)
		}
		if len(seqs) == 1 {
			time.Sleep(50 * time.Millisecond)
		}
		_ = stdin.Close()
	}
	_ = r.session.Close()
	return r.client.Close()
}
