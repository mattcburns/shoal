// SPDX-License-Identifier: AGPL-3.0-or-later

package audit

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/mattcburns/shoal/internal/common/tlsutil"
)

type WebhookForwarder struct {
	url    string
	token  string
	client *http.Client
	log    *slog.Logger

	ch   chan Record
	done chan struct{}
	once sync.Once
}

func NewWebhookForwarder(endpoint, bearerToken string, pqcMode tlsutil.PQCMode, log *slog.Logger) *WebhookForwarder {
	if log == nil {
		log = slog.Default()
	}
	client := &http.Client{Timeout: 5 * time.Second}
	if baseTr, ok := http.DefaultTransport.(*http.Transport); ok {
		tr := baseTr.Clone()
		if tlsCfg, err := tlsutil.ClientConfig(tlsutil.ClientOptions{
			Surface: "audit_webhook",
			Mode:    pqcMode,
		}); err == nil {
			tr.TLSClientConfig = tlsCfg
			client.Transport = tr
		} else {
			log.Warn("audit webhook tlsutil config failed; using default transport", "err", err.Error())
		}
	}
	f := &WebhookForwarder{
		url:    strings.TrimSpace(endpoint),
		token:  strings.TrimSpace(bearerToken),
		client: client,
		log:    log,
		ch:     make(chan Record, 512),
		done:   make(chan struct{}),
	}
	go f.loop()
	return f
}

func (f *WebhookForwarder) Enqueue(rec Record) {
	select {
	case f.ch <- rec:
	default:
		f.log.Warn("audit webhook queue full; dropping record", "audit_id", rec.AuditID)
	}
}

func (f *WebhookForwarder) Close() {
	f.once.Do(func() {
		close(f.ch)
		<-f.done
	})
}

func (f *WebhookForwarder) loop() {
	defer close(f.done)
	ticker := time.NewTicker(500 * time.Millisecond)
	defer ticker.Stop()
	var batch []Record
	flush := func() {
		if len(batch) == 0 {
			return
		}
		f.sendBatch(batch)
		batch = batch[:0]
	}
	for {
		select {
		case rec, ok := <-f.ch:
			if !ok {
				flush()
				return
			}
			batch = append(batch, rec)
			if len(batch) >= 32 {
				flush()
			}
		case <-ticker.C:
			flush()
		}
	}
}

func (f *WebhookForwarder) sendBatch(batch []Record) {
	payload, err := json.Marshal(map[string]any{"events": batch})
	if err != nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, f.url, bytes.NewReader(payload))
	if err != nil {
		f.log.Warn("audit webhook request build failed", "err", err.Error())
		return
	}
	req.Header.Set("Content-Type", "application/json")
	if f.token != "" {
		req.Header.Set("Authorization", "Bearer "+f.token)
	}
	resp, err := f.client.Do(req)
	if err != nil {
		f.log.Warn("audit webhook send failed", "err", err.Error())
		return
	}
	_ = resp.Body.Close()
	if resp.StatusCode >= 300 {
		f.log.Warn("audit webhook rejected batch", "status", resp.StatusCode)
	}
}

type SyslogForwarder struct {
	network string
	addr    string
	useTLS  bool
	pqcMode tlsutil.PQCMode
	log     *slog.Logger

	ch   chan Record
	done chan struct{}
	once sync.Once
}

func NewSyslogForwarder(rawAddr string, pqcMode tlsutil.PQCMode, log *slog.Logger) (*SyslogForwarder, error) {
	if log == nil {
		log = slog.Default()
	}
	parsedMode, err := tlsutil.ParsePQCMode(string(pqcMode))
	if err != nil {
		return nil, fmt.Errorf("audit: %w", err)
	}
	rawAddr = strings.TrimSpace(rawAddr)
	var network, addr string
	var useTLS bool
	switch {
	case strings.HasPrefix(rawAddr, "udp://"):
		network = "udp"
		addr = strings.TrimPrefix(rawAddr, "udp://")
	case strings.HasPrefix(rawAddr, "tcp://"):
		network = "tcp"
		addr = strings.TrimPrefix(rawAddr, "tcp://")
	case strings.HasPrefix(rawAddr, "tls://"):
		network = "tcp"
		addr = strings.TrimPrefix(rawAddr, "tls://")
		useTLS = true
	default:
		return nil, fmt.Errorf("audit: syslog addr %q must start with udp://, tcp://, or tls://", rawAddr)
	}
	if addr == "" {
		return nil, fmt.Errorf("audit: syslog addr host:port required")
	}
	f := &SyslogForwarder{
		network: network,
		addr:    addr,
		useTLS:  useTLS,
		pqcMode: parsedMode,
		log:     log,
		ch:      make(chan Record, 512),
		done:    make(chan struct{}),
	}
	go f.loop()
	return f, nil
}

func (f *SyslogForwarder) Enqueue(rec Record) {
	select {
	case f.ch <- rec:
	default:
		f.log.Warn("audit syslog queue full; dropping record", "audit_id", rec.AuditID)
	}
}

func (f *SyslogForwarder) Close() {
	f.once.Do(func() {
		close(f.ch)
		<-f.done
	})
}

func (f *SyslogForwarder) loop() {
	defer close(f.done)
	for rec := range f.ch {
		raw, err := json.Marshal(rec)
		if err != nil {
			continue
		}
		msg := fmt.Sprintf("<134>1 %s shoal shoal - %s - %s\n",
			rec.TS.UTC().Format(time.RFC3339), rec.AuditID, string(raw))
		f.send(msg)
	}
}

func (f *SyslogForwarder) send(msg string) {
	var conn net.Conn
	var err error
	dialer := &net.Dialer{Timeout: 3 * time.Second}
	if f.useTLS {
		tlsCfg, terr := tlsutil.ClientConfig(tlsutil.ClientOptions{
			Surface: "audit_syslog",
			Mode:    f.pqcMode,
			Logger:  f.log,
		})
		if terr != nil {
			f.log.Warn("audit syslog tls config failed", "err", terr.Error())
			return
		}
		td := &tls.Dialer{NetDialer: dialer, Config: tlsCfg}
		conn, err = td.DialContext(context.Background(), f.network, f.addr)
	} else {
		conn, err = dialer.DialContext(context.Background(), f.network, f.addr)
	}
	if err != nil {
		f.log.Warn("audit syslog dial failed", "err", err.Error())
		return
	}
	defer func() { _ = conn.Close() }()
	_ = conn.SetWriteDeadline(time.Now().Add(3 * time.Second))
	if _, err := conn.Write([]byte(msg)); err != nil {
		f.log.Warn("audit syslog write failed", "err", err.Error())
	}
}

var (
	_ Forwarder = (*WebhookForwarder)(nil)
	_ Forwarder = (*SyslogForwarder)(nil)
)
