// SPDX-License-Identifier: AGPL-3.0-or-later

package redfish

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha1"
	"crypto/tls"
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/mattcburns/shoal/internal/common/tlsutil"
)

const wsGUID = "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"

const (
	wsOpContinuation = 0x0
	wsOpText         = 0x1
	wsOpBinary       = 0x2
	wsOpClose        = 0x8
	wsOpPing         = 0x9
	wsOpPong         = 0xa
)

const wsStatusNormalClosure = 1000

const wsMaxFramePayload = 16 << 20

func wsAcceptKey(key string) string {
	h := sha1.New()
	h.Write([]byte(key))
	h.Write([]byte(wsGUID))
	return base64.StdEncoding.EncodeToString(h.Sum(nil))
}

func headerContainsToken(header, token string) bool {
	for part := range strings.SplitSeq(header, ",") {
		if strings.EqualFold(strings.TrimSpace(part), token) {
			return true
		}
	}
	return false
}

type wsFramer struct {
	writeMu sync.Mutex
	w       io.Writer
	br      *bufio.Reader
	mask    bool
}

func (f *wsFramer) readFrame() (fin bool, opcode byte, payload []byte, err error) {
	var hdr [2]byte
	if _, err = io.ReadFull(f.br, hdr[:]); err != nil {
		return false, 0, nil, err
	}
	fin = hdr[0]&0x80 != 0
	opcode = hdr[0] & 0x0f
	masked := hdr[1]&0x80 != 0
	length := uint64(hdr[1] & 0x7f)
	switch length {
	case 126:
		var ext [2]byte
		if _, err = io.ReadFull(f.br, ext[:]); err != nil {
			return false, 0, nil, err
		}
		length = uint64(binary.BigEndian.Uint16(ext[:]))
	case 127:
		var ext [8]byte
		if _, err = io.ReadFull(f.br, ext[:]); err != nil {
			return false, 0, nil, err
		}
		length = binary.BigEndian.Uint64(ext[:])
		if length > math.MaxInt64 {
			return false, 0, nil, fmt.Errorf("websocket: invalid frame length")
		}
	}
	if length > wsMaxFramePayload {
		return false, 0, nil, fmt.Errorf("websocket: frame payload too large (%d bytes)", length)
	}
	var maskKey [4]byte
	if masked {
		if _, err = io.ReadFull(f.br, maskKey[:]); err != nil {
			return false, 0, nil, err
		}
	}
	payload = make([]byte, length)
	if length > 0 {
		if _, err = io.ReadFull(f.br, payload); err != nil {
			return false, 0, nil, err
		}
	}
	if masked {
		for i := range payload {
			payload[i] ^= maskKey[i%4]
		}
	}
	return fin, opcode, payload, nil
}

func (f *wsFramer) ReadMessage() (opcode byte, payload []byte, err error) {
	var data []byte
	first := true
	var msgType byte
	for {
		fin, op, p, err := f.readFrame()
		if err != nil {
			return 0, nil, err
		}
		if op == wsOpPing || op == wsOpPong {
			continue
		}
		if op == wsOpClose {
			return op, p, nil
		}
		if first {
			if op == wsOpContinuation {
				return 0, nil, fmt.Errorf("websocket: unexpected continuation frame")
			}
			msgType = op
			first = false
		} else if op != wsOpContinuation {
			return 0, nil, fmt.Errorf("websocket: expected continuation frame, got opcode %d", op)
		}
		if len(data)+len(p) > wsMaxFramePayload {
			return 0, nil, fmt.Errorf("websocket: message payload too large")
		}
		data = append(data, p...)
		if fin {
			return msgType, data, nil
		}
	}
}

func (f *wsFramer) writeFrame(opcode byte, payload []byte) error {
	f.writeMu.Lock()
	defer f.writeMu.Unlock()
	n := len(payload)
	if n > wsMaxFramePayload {
		return fmt.Errorf("websocket: outbound frame payload too large (%d > %d)", n, wsMaxFramePayload)
	}
	b0 := byte(0x80) | (opcode & 0x0f)
	var hdrBuf [10]byte
	hdrBuf[0] = b0
	var hdr []byte
	switch {
	case n <= 125:
		hdrBuf[1] = byte(n)
		hdr = hdrBuf[:2]
	case n <= math.MaxUint16:
		hdrBuf[1] = 126
		binary.BigEndian.PutUint16(hdrBuf[2:4], uint16(n))
		hdr = hdrBuf[:4]
	default:
		hdrBuf[1] = 127
		binary.BigEndian.PutUint64(hdrBuf[2:10], uint64(n))
		hdr = hdrBuf[:10]
	}
	var buf bytes.Buffer
	if f.mask {
		hdr[1] |= 0x80
		buf.Write(hdr)
		var maskKey [4]byte
		if _, err := rand.Read(maskKey[:]); err != nil {
			return fmt.Errorf("websocket: generate mask key: %w", err)
		}
		buf.Write(maskKey[:])
		masked := make([]byte, n)
		for i := range n {
			masked[i] = payload[i] ^ maskKey[i%4]
		}
		buf.Write(masked)
	} else {
		buf.Write(hdr)
		buf.Write(payload)
	}
	_, err := f.w.Write(buf.Bytes())
	return err
}

type wsConn struct {
	conn net.Conn
	fr   *wsFramer
}

func wsDial(ctx context.Context, rawURL string, httpClient *http.Client, header http.Header) (*wsConn, int, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return nil, 0, fmt.Errorf("websocket: parse url: %w", err)
	}
	var useTLS bool
	switch strings.ToLower(u.Scheme) {
	case "ws":
	case "wss":
		useTLS = true
	default:
		return nil, 0, fmt.Errorf("websocket: unsupported scheme %q", u.Scheme)
	}

	host := u.Host
	if _, _, splitErr := net.SplitHostPort(host); splitErr != nil {
		if useTLS {
			host = net.JoinHostPort(host, "443")
		} else {
			host = net.JoinHostPort(host, "80")
		}
	}

	dialFn := (&net.Dialer{}).DialContext
	if httpClient != nil {
		if t, ok := httpClient.Transport.(*http.Transport); ok && t.DialContext != nil {
			dialFn = t.DialContext
		}
	}
	rawConn, err := dialFn(ctx, "tcp", host)
	if err != nil {
		return nil, 0, fmt.Errorf("websocket: dial: %w", err)
	}
	if deadline, ok := ctx.Deadline(); ok {
		_ = rawConn.SetDeadline(deadline)
	}

	conn := rawConn
	if useTLS {
		var tlsConfig *tls.Config
		if httpClient != nil {
			if t, ok := httpClient.Transport.(*http.Transport); ok && t.TLSClientConfig != nil {
				tlsConfig = t.TLSClientConfig.Clone()
			}
		}
		if tlsConfig == nil {
			var terr error
			tlsConfig, terr = tlsutil.ClientConfig(tlsutil.ClientOptions{Surface: "redfish_ws"})
			if terr != nil {
				_ = rawConn.Close()
				return nil, 0, fmt.Errorf("websocket: tls config: %w", terr)
			}
		}
		if tlsConfig.ServerName == "" {
			tlsConfig = tlsConfig.Clone()
			tlsConfig.ServerName = u.Hostname()
		}
		tlsC := tls.Client(rawConn, tlsConfig)
		if hsErr := tlsC.HandshakeContext(ctx); hsErr != nil {
			_ = rawConn.Close()
			return nil, 0, fmt.Errorf("websocket: tls handshake: %w", hsErr)
		}
		conn = tlsC
	}

	keyRaw := make([]byte, 16)
	if _, err := rand.Read(keyRaw); err != nil {
		_ = conn.Close()
		return nil, 0, fmt.Errorf("websocket: generate key: %w", err)
	}
	key := base64.StdEncoding.EncodeToString(keyRaw)

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, http.NoBody)
	if err != nil {
		_ = conn.Close()
		return nil, 0, fmt.Errorf("websocket: build request: %w", err)
	}
	req.Header.Set("Upgrade", "websocket")
	req.Header.Set("Connection", "Upgrade")
	req.Header.Set("Sec-WebSocket-Key", key)
	req.Header.Set("Sec-WebSocket-Version", "13")
	for k, vv := range header {
		for _, v := range vv {
			req.Header.Add(k, v)
		}
	}

	if err := req.Write(conn); err != nil {
		_ = conn.Close()
		return nil, 0, fmt.Errorf("websocket: write handshake request: %w", err)
	}

	br := bufio.NewReader(conn)
	resp, err := http.ReadResponse(br, req)
	if err != nil {
		_ = conn.Close()
		return nil, 0, fmt.Errorf("websocket: read handshake response: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	status := resp.StatusCode
	if status != http.StatusSwitchingProtocols {
		_ = conn.Close()
		return nil, status, fmt.Errorf("websocket: unexpected handshake status %s", resp.Status)
	}
	if !strings.EqualFold(resp.Header.Get("Upgrade"), "websocket") ||
		!headerContainsToken(resp.Header.Get("Connection"), "upgrade") {
		_ = conn.Close()
		return nil, status, fmt.Errorf("websocket: handshake response missing Upgrade/Connection headers")
	}
	if got, want := resp.Header.Get("Sec-WebSocket-Accept"), wsAcceptKey(key); got != want {
		_ = conn.Close()
		return nil, status, fmt.Errorf("websocket: Sec-WebSocket-Accept mismatch")
	}

	_ = conn.SetDeadline(time.Time{})

	return &wsConn{conn: conn, fr: &wsFramer{w: conn, br: br, mask: true}}, status, nil
}

func (c *wsConn) SetReadDeadline(t time.Time) error { return c.conn.SetReadDeadline(t) }

func (c *wsConn) ReadMessage() (opcode byte, payload []byte, err error) { return c.fr.ReadMessage() }

func (c *wsConn) Close() error {
	payload := make([]byte, 2)
	binary.BigEndian.PutUint16(payload, wsStatusNormalClosure)
	_ = c.fr.writeFrame(wsOpClose, payload)
	return c.conn.Close()
}

func (c *wsConn) WriteText(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if err := c.fr.writeFrame(wsOpText, p); err != nil {
		return 0, err
	}
	return len(p), nil
}

func (c *wsConn) Reader() io.Reader { return &wsStreamReader{fr: c.fr} }

type wsStreamReader struct {
	fr  *wsFramer
	buf []byte
}

func (r *wsStreamReader) Read(p []byte) (int, error) {
	for len(r.buf) == 0 {
		opcode, payload, err := r.fr.ReadMessage()
		if err != nil {
			return 0, err
		}
		switch opcode {
		case wsOpClose:
			return 0, io.EOF
		case wsOpText, wsOpBinary:
			if len(payload) == 0 {
				continue
			}
			r.buf = payload
		default:
			continue
		}
	}
	n := copy(p, r.buf)
	r.buf = r.buf[n:]
	return n, nil
}
