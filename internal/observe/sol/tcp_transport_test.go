// SPDX-License-Identifier: AGPL-3.0-or-later

package sol_test

import (
	"context"
	"io"
	"net"
	"testing"
	"time"

	"github.com/mattcburns/shoal/internal/common/models"
	"github.com/mattcburns/shoal/internal/common/redfish"
	"github.com/mattcburns/shoal/internal/common/secrets"
	"github.com/mattcburns/shoal/internal/observe/sol"
)

func TestTCPTransportStreamsLinesAndActivity(t *testing.T) {
	var lc net.ListenConfig
	ln, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		_, _ = io.WriteString(conn, "BIOS POST...\nSHOAL|1|1|2026-11-25T10:00:00Z|BOOT|0|OK|started\nSHOAL|1|2|2026-11-25T10:00:05Z|DONE|100|OK|ok\n")
	}()

	tr := &sol.TCPTransport{DialTimeout: 2 * time.Second}
	lines, err := tr.Open(context.Background(), ln.Addr().String())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() { _ = tr.Close() }()

	var got []string
	for line := range lines {
		got = append(got, line)
	}
	if len(got) != 3 {
		t.Fatalf("expected 3 lines, got %d: %v", len(got), got)
	}
	m, ok := sol.ParseLine(got[2])
	if !ok || m.Phase != "DONE" {
		t.Fatalf("unexpected last marker: ok=%v m=%+v", ok, m)
	}
	select {
	case <-tr.Activity():
	default:
		t.Fatal("expected Activity() ping after reading bytes")
	}
}

func TestTransportFactoryDispatchesTCPSOL(t *testing.T) {
	factory := sol.NewTransportFactory(sol.RedfishSOLConfig{
		NewBMC:  func(redfish.Config) (redfish.BMC, error) { return redfish.NewFake(), nil },
		Secrets: secrets.NewMemory(),
	})
	tr := factory(models.WatchSession{Transport: "tcp_sol", Target: "127.0.0.1:4401"})
	if _, ok := tr.(*sol.TCPTransport); !ok {
		t.Fatalf("got %T, want *sol.TCPTransport", tr)
	}
}
