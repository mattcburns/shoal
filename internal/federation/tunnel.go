// SPDX-License-Identifier: AGPL-3.0-or-later

package federation

import (
	"bufio"
	"bytes"
	"crypto/tls"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/hashicorp/yamux"
)

// YamuxConfig is the stream mux used on both ends of the tunnel.
// The relay is the yamux client and opens the control stream first.
// The hub is the yamux server and accepts that stream before it opens any proxy stream.
func YamuxConfig() *yamux.Config {
	cfg := yamux.DefaultConfig()
	cfg.LogOutput = io.Discard
	cfg.EnableKeepAlive = true
	cfg.KeepAliveInterval = 30 * time.Second
	return cfg
}

// TLSTransport is an HTTP/1.1 transport. HTTP/2 is disabled so the WebSocket
// upgrade is not negotiated onto h2.
func TLSTransport(cfg *tls.Config) *http.Transport {
	return &http.Transport{
		TLSClientConfig:       cfg,
		TLSNextProto:          map[string]func(string, *tls.Conn) http.RoundTripper{},
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: 20 * time.Second,
		DisableCompression:    true,
	}
}

var hopHeaders = map[string]struct{}{
	"connection":        {},
	"keep-alive":        {},
	"proxy-connection":  {},
	"transfer-encoding": {},
	"upgrade":           {},
	"te":                {},
	"trailer":           {},
	"content-length":    {},
}

// WriteHTTPRequest writes one HTTP/1.1 request. The relay retargets Host.
func WriteHTTPRequest(dst io.Writer, r *http.Request, body []byte) error {
	path := "/"
	rawQuery := ""
	method := http.MethodGet
	if r != nil {
		if r.URL != nil {
			if r.URL.Path != "" {
				path = r.URL.Path
			}
			rawQuery = r.URL.RawQuery
		}
		if r.Method != "" {
			method = r.Method
		}
	}
	u := &url.URL{Scheme: "http", Host: "shoal-site", Path: path, RawQuery: rawQuery}
	var reader io.Reader
	if len(body) > 0 {
		reader = bytes.NewReader(body)
	}
	out, err := http.NewRequest(method, u.String(), reader)
	if err != nil {
		return err
	}
	if r != nil {
		for k, vs := range r.Header {
			if _, hop := hopHeaders[strings.ToLower(k)]; hop {
				continue
			}
			for _, v := range vs {
				out.Header.Add(k, v)
			}
		}
	}
	if len(body) == 0 {
		out.ContentLength = 0
	}
	return out.Write(dst)
}

// CopyHTTPResponse reads an HTTP/1.1 response and streams the body.
// It flushes when the destination supports it so events/wait and SOL move.
func CopyHTTPResponse(src net.Conn, w http.ResponseWriter) error {
	resp, err := http.ReadResponse(bufio.NewReader(src), nil)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	for k, vs := range resp.Header {
		if _, hop := hopHeaders[strings.ToLower(k)]; hop {
			continue
		}
		for _, v := range vs {
			w.Header().Add(k, v)
		}
	}
	w.WriteHeader(resp.StatusCode)
	flusher, _ := w.(http.Flusher)
	buf := make([]byte, 32*1024)
	for {
		n, rerr := resp.Body.Read(buf)
		if n > 0 {
			if _, werr := w.Write(buf[:n]); werr != nil {
				return werr
			}
			if flusher != nil {
				flusher.Flush()
			}
		}
		if rerr == io.EOF {
			return nil
		}
		if rerr != nil {
			return rerr
		}
	}
}

// WriteStatus writes a bodyless HTTP response onto a proxy stream.
func WriteStatus(dst io.Writer, code int) error {
	resp := &http.Response{
		StatusCode:    code,
		Proto:         "HTTP/1.1",
		ProtoMajor:    1,
		ProtoMinor:    1,
		Header:        make(http.Header),
		ContentLength: 0,
		Body:          io.NopCloser(bytes.NewReader(nil)),
	}
	resp.Header.Set("Content-Type", "text/plain; charset=utf-8")
	return resp.Write(dst)
}
