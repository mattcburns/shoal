//go:build e2e

// SPDX-License-Identifier: AGPL-3.0-or-later

package ipmi

import (
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestVBMCInteropRMCPPlus(t *testing.T) {
	host := strings.TrimSpace(os.Getenv("SHOAL_E2E_IPMI_HOST"))
	if host == "" {
		t.Skip("SHOAL_E2E_IPMI_HOST not set")
	}
	port := 6230
	if raw := strings.TrimSpace(os.Getenv("SHOAL_E2E_IPMI_PORT")); raw != "" {
		p, err := strconv.Atoi(raw)
		if err != nil {
			t.Fatalf("invalid SHOAL_E2E_IPMI_PORT %q: %v", raw, err)
		}
		port = p
	}
	user := strings.TrimSpace(os.Getenv("SHOAL_E2E_IPMI_USER"))
	if user == "" {
		user = "admin"
	}
	pass := os.Getenv("SHOAL_E2E_IPMI_PASS")

	cfg := Config{
		Host:     host,
		Port:     port,
		Username: user,
		Password: pass,
		Timeout:  5 * time.Second,
	}
	addr := net.JoinHostPort(host, fmt.Sprintf("%d", port))
	var d net.Dialer
	conn, err := d.DialContext(t.Context(), "udp", addr)
	if err != nil {
		t.Fatalf("udp dial %s: %v", addr, err)
	}
	udp, ok := conn.(*net.UDPConn)
	if !ok {
		_ = conn.Close()
		t.Fatalf("expected *net.UDPConn, got %T", conn)
	}
	defer func() { _ = udp.Close() }()

	s := &sess{cfg: cfg, conn: udp}
	if err := s.getChannelAuth(t.Context()); err != nil {
		t.Fatalf("getChannelAuth: %v", err)
	}
	suite := suite3
	if err := s.openSession(t.Context(), suite); err != nil {
		if isOpenReject(err) {
			suite = suite17
			if err2 := s.openSession(t.Context(), suite); err2 != nil {
				t.Fatalf("openSession suite17: %v", err2)
			}
		} else {
			t.Fatalf("openSession suite3: %v", err)
		}
	}
	s.suite = suite
	if err := s.rakpAuth(t.Context()); err != nil {
		t.Fatalf("rakpAuth: %v", err)
	}
	if err := s.ipmiCmd(t.Context(), cmdClose, le32(s.sidm)); err != nil {
		t.Fatalf("close session: %v", err)
	}
}
