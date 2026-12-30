// SPDX-License-Identifier: AGPL-3.0-or-later

package redfish

import (
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/mattcburns/shoal/internal/common/redfish/internal/ipmi"
	"github.com/mattcburns/shoal/internal/common/redfish/profiles"
)

var (
	ipmiDial    = ipmi.DialSOL
	ipmiTimeout = 2 * time.Second
	ipmiPort    = 623
)

func (c *client) OpenSOL(ctx context.Context, systemID string) (SOLStream, error) {
	var dbg []CaptureDebugStep
	add := func(step CaptureDebugStep) {
		if step.At.IsZero() {
			step.At = time.Now().UTC()
		}
		if len(step.BodyPreview) > 400 {
			step.BodyPreview = step.BodyPreview[:400] + "…"
		}
		dbg = append(dbg, step)
	}

	sys, err := c.computerSystem(ctx, systemID)
	if err != nil {
		add(CaptureDebugStep{Phase: "detect", OK: false, Message: "get system: " + err.Error()})
		return SOLStream{}, err
	}
	add(CaptureDebugStep{
		Phase: "detect", OK: true,
		Message: fmt.Sprintf("system id=%s name=%s manufacturer=%s model=%s", sys.ID, sys.Name, sys.Manufacturer, sys.Model),
	})

	managers, mErr := c.managers(ctx)
	if mErr != nil {
		add(CaptureDebugStep{Phase: "detect", OK: false, Message: "list managers: " + mErr.Error()})
	} else {
		for _, m := range managers {
			add(CaptureDebugStep{
				Phase: "detect", OK: true,
				Message: fmt.Sprintf("manager id=%s name=%s model=%s odata=%s serial_console_types=%v",
					m.ID, m.Name, m.Model, m.ODataID, m.SerialConsole.ConnectTypesSupported),
			})
		}
	}

	match, vendor := c.matchProfile(sys, managers)
	add(CaptureDebugStep{
		Phase: "detect", Vendor: string(vendor), OK: true,
		Message: fmt.Sprintf("matched vendor_profile=%s layer=%s vendor=%s", match.Matched.ID, match.Matched.Layer, vendor),
	})

	observed := observedConnectTypes(sys.SerialConsole, managers)
	order := match.Profile.SOL.Order
	if len(order) == 0 {
		order = []string{string(SOLConnectSSH), string(SOLConnectIPMI)}
	}

	for _, transport := range order {
		switch transport {
		case string(SOLConnectWebSocket):
			if stream, wsErr := c.tryWebSocketSOL(ctx, vendor, match.Profile, sys, managers, add); wsErr == nil {
				stream.Debug = dbg
				return stream, nil
			}
		case string(SOLConnectSSH):
			hint := c.sshEligible(ctx, sys, managers, match.Profile, vendor, add)
			if !hint.eligible {
				continue
			}
			ps := strings.TrimSpace(sys.PowerState)
			if ps == "" || strings.EqualFold(ps, "Off") {
				add(CaptureDebugStep{
					Phase: "probe", Vendor: string(vendor), OK: true,
					Message: fmt.Sprintf("PowerState=%s; SOL attach expected silent until power-on", ps),
				})
			}
			stream, sshErr := c.trySSHSOL(ctx, vendor, match.Profile, hint, add)
			if sshErr == nil {
				stream.Debug = dbg
				return stream, nil
			}
			add(CaptureDebugStep{Phase: "probe", Vendor: string(vendor), OK: false, Message: "ssh fallback failed: " + sshErr.Error()})
		case string(SOLConnectIPMI):
			stream, ipmiErr := c.tryIPMISOL(ctx, sys, vendor, add)
			if ipmiErr == nil {
				stream.Debug = dbg
				return stream, nil
			}
			add(CaptureDebugStep{Phase: "probe", Vendor: string(vendor), OK: false, Method: "IPMI", Message: sanitizePreview(ipmiErr.Error())})
		}
	}

	add(CaptureDebugStep{
		Phase: "probe", Vendor: string(vendor), OK: false,
		Message: fmt.Sprintf("no supported SOL path (profile %s order %v); observed connect types: %v", match.Profile.ID, order, observed),
	})
	return SOLStream{}, &SOLUnsupportedError{Vendor: vendor, ConnectTypes: observed, Debug: dbg}
}

func (c *client) tryIPMISOL(ctx context.Context, sys *rfComputerSystem, vendor VendorID, add func(CaptureDebugStep)) (SOLStream, error) {
	host, err := sshHost(c.cfg.BaseURL)
	if err != nil {
		return SOLStream{}, err
	}
	ps := strings.TrimSpace(sys.PowerState)
	if ps == "" || strings.EqualFold(ps, "Off") {
		add(CaptureDebugStep{
			Phase: "probe", Vendor: string(vendor), OK: true,
			Message: fmt.Sprintf("PowerState=%s; SOL attach expected silent until power-on", ps),
		})
	}
	cfg := ipmi.Config{
		Host:     host,
		Port:     ipmiPort,
		Username: c.cfg.Username,
		Password: c.cfg.Password,
		VRF:      c.cfg.VRF,
		Timeout:  ipmiTimeout,
	}
	add(CaptureDebugStep{
		Phase: "request", Vendor: string(vendor), Method: "IPMI", URL: net.JoinHostPort(host, fmt.Sprintf("%d", cfg.Port)),
		Message: "dial IPMI 2.0 SOL (last resort, suite 3 then 17)",
	})
	rc, err := ipmiDial(ctx, cfg)
	if err != nil {
		return SOLStream{}, err
	}
	add(CaptureDebugStep{Phase: "request", Vendor: string(vendor), Method: "IPMI", OK: true, Message: "ipmi sol session started"})
	return SOLStream{ReadCloser: rc, Vendor: vendor, Kind: SOLConnectIPMI}, nil
}

func observedConnectTypes(host rfHostSerialConsole, managers []*rfManager) []string {
	var out []string
	if host.SSH.ServiceEnabled {
		out = append(out, "SSH")
	}
	if host.Telnet.ServiceEnabled {
		out = append(out, "Telnet")
	}
	if host.IPMI.ServiceEnabled {
		out = append(out, "IPMI")
	}
	for _, m := range managers {
		for _, ct := range m.SerialConsole.ConnectTypesSupported {
			out = append(out, "Manager:"+ct)
		}
	}
	return out
}

func (c *client) tryWebSocketSOL(ctx context.Context, vendor VendorID, prof profiles.Profile, sys *rfComputerSystem, managers []*rfManager, add func(CaptureDebugStep)) (SOLStream, error) {
	authMode := strings.ToLower(strings.TrimSpace(c.cfg.AuthMode))
	switch authMode {
	case "", "basic", "session":
	default:
		add(CaptureDebugStep{
			Phase: "probe", Vendor: string(vendor), OK: false,
			Message: fmt.Sprintf("websocket SOL auth for redfish_auth_mode=%q not supported; skipping WS candidates", c.cfg.AuthMode),
		})
		return SOLStream{}, fmt.Errorf("redfish: websocket sol: unsupported auth mode %q", c.cfg.AuthMode)
	}

	candidates := solWSCandidates(prof, c.cfg.BaseURL, sys, managers)
	if len(candidates) == 0 {
		return SOLStream{}, fmt.Errorf("redfish: no websocket SOL candidates for profile %q", prof.ID)
	}

	api, err := c.apiClient()
	if err != nil {
		return SOLStream{}, err
	}
	httpClient, err := c.httpClient()
	if err != nil {
		return SOLStream{}, err
	}
	header := http.Header{}
	if authMode == "session" {
		if api.sessionToken == "" {
			add(CaptureDebugStep{
				Phase: "probe", Vendor: string(vendor), OK: false,
				Message: "websocket SOL session auth requires an active X-Auth-Token session",
			})
			return SOLStream{}, fmt.Errorf("redfish: websocket sol: session token unavailable")
		}
		header.Set("X-Auth-Token", api.sessionToken)
	} else {
		if api.sessionToken != "" {
			header.Set("X-Auth-Token", api.sessionToken)
		} else if c.cfg.Username != "" || c.cfg.Password != "" {
			header.Set("Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte(c.cfg.Username+":"+c.cfg.Password)))
		}
	}

	var lastErr error
	for _, candURL := range candidates {
		start := time.Now()
		add(CaptureDebugStep{Phase: "request", Vendor: string(vendor), Method: http.MethodGet, URL: candURL, Message: "websocket SOL dial (unverified candidate)"})
		dialCtx, cancelDial := context.WithTimeout(ctx, 3*time.Second)
		conn, status, dialErr := wsDial(dialCtx, candURL, httpClient, header)
		cancelDial()
		elapsed := time.Since(start).Milliseconds()
		if dialErr != nil {
			add(CaptureDebugStep{
				Phase: "request", Vendor: string(vendor), Method: http.MethodGet, URL: candURL,
				StatusCode: status, OK: false, Message: sanitizePreview(dialErr.Error()), ElapsedMS: elapsed,
			})
			lastErr = dialErr
			continue
		}
		_ = conn.SetReadDeadline(time.Now().Add(500 * time.Millisecond))
		opcode, frame, sniffErr := conn.ReadMessage()
		_ = conn.SetReadDeadline(time.Time{})
		if sniffErr != nil || opcode != wsOpText || !looksLikeSOLText(frame) {
			why := "sniff timeout/silence"
			if sniffErr == nil && opcode != wsOpText {
				if opcode == wsOpClose {
					why = "websocket closed by server"
				} else {
					why = "binary websocket frame"
				}
			} else if sniffErr == nil {
				why = "html or non-SOL text"
			}
			add(CaptureDebugStep{
				Phase: "parse", Vendor: string(vendor), URL: candURL, OK: false,
				Message:   "websocket not line-oriented SOL (" + why + "); falling through",
				ElapsedMS: time.Since(start).Milliseconds(),
			})
			_ = conn.Close()
			lastErr = fmt.Errorf("websocket sol sniff: %s", why)
			continue
		}
		add(CaptureDebugStep{Phase: "request", Vendor: string(vendor), Method: http.MethodGet, URL: candURL, OK: true, Message: "websocket connected (SOL text)", ElapsedMS: elapsed})
		rest := conn.Reader()
		return SOLStream{
			ReadCloser: &wsSOLCloser{r: io.MultiReader(bytes.NewReader(frame), rest), c: conn},
			Vendor:     vendor,
			Kind:       SOLConnectWebSocket,
		}, nil
	}
	if lastErr == nil {
		lastErr = fmt.Errorf("no candidates")
	}
	return SOLStream{}, fmt.Errorf("redfish: websocket sol: %w", lastErr)
}

func solWSCandidates(prof profiles.Profile, base string, sys *rfComputerSystem, managers []*rfManager) []string {
	if prof.SOL.WebSocket == nil || len(prof.SOL.WebSocket.Paths) == 0 {
		return nil
	}
	u, err := url.Parse(base)
	if err != nil {
		return nil
	}
	wsScheme := "ws"
	if strings.EqualFold(u.Scheme, "https") {
		wsScheme = "wss"
	}
	wsBase := wsScheme + "://" + u.Host

	if len(managers) == 0 {
		managers = []*rfManager{nil}
	}
	seen := make(map[string]bool)
	var out []string
	for _, m := range managers {
		vars := profiles.TemplateVars{}
		if sys != nil {
			vars.System = sys.ODataID
			vars.SystemID = sys.ID
		}
		if m != nil {
			vars.Manager = m.ODataID
			vars.ManagerID = m.ID
		}
		for _, tpl := range prof.SOL.WebSocket.Paths {
			expanded, ok := profiles.ExpandPath(tpl, vars)
			if !ok {
				continue
			}
			full := wsBase + expanded
			if !seen[full] {
				seen[full] = true
				out = append(out, full)
			}
		}
	}
	return out
}

type wsSOLCloser struct {
	r io.Reader
	c *wsConn
}

func (w *wsSOLCloser) Read(p []byte) (int, error)  { return w.r.Read(p) }
func (w *wsSOLCloser) Write(p []byte) (int, error) { return w.c.WriteText(p) }
func (w *wsSOLCloser) Close() error                { return w.c.Close() }

func looksLikeSOLText(b []byte) bool {
	if len(b) == 0 {
		return false
	}
	s := strings.ToLower(string(b))
	if strings.Contains(s, "<!doctype") || strings.Contains(s, "<html") {
		return false
	}
	if bytes.Contains(b, []byte("SHOAL|")) {
		return true
	}
	printable := 0
	for i := 0; i < len(b); {
		r, size := utf8.DecodeRune(b[i:])
		i += size
		if r == utf8.RuneError && size == 1 {
			continue
		}
		if r == '\n' || r == '\r' || r == '\t' || (r >= 32 && r < 127) {
			printable++
		}
	}
	runes := utf8.RuneCount(b)
	if runes == 0 {
		return false
	}
	return printable*10 >= runes*8
}
