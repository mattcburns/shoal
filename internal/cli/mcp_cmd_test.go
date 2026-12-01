// SPDX-License-Identifier: AGPL-3.0-or-later

package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/mattcburns/shoal/internal/api"
	"github.com/mattcburns/shoal/internal/common/config"
	"github.com/mattcburns/shoal/internal/common/eventlog"
	"github.com/mattcburns/shoal/internal/primitives"
)

func TestMCPStdioBridgeRoundTripNotificationAndServerDown(t *testing.T) {
	k, err := primitives.NewKernel(primitives.KernelOptions{
		JobsDir: t.TempDir(),
		Events:  eventlog.NewMemoryStore(64),
	})
	if err != nil {
		t.Fatalf("NewKernel: %v", err)
	}
	srv := api.New(config.Config{APIToken: "bridge-tok"}, slog.Default()).WithVersion("v1.0.0")
	srv.WithPrimitives(k)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	input := strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18"}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":"two","method":"ping"}`,
		``,
	}, "\n")

	var out bytes.Buffer
	code := runMCPBridge(context.Background(), ts.URL, "bridge-tok", strings.NewReader(input), &out, ts.Client())
	if code != 0 {
		t.Fatalf("bridge exit code = %d, want 0", code)
	}

	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	// Notification (202) must produce no output, so exactly 2 response lines.
	if len(lines) != 2 {
		t.Fatalf("got %d lines, want 2: %q", len(lines), out.String())
	}
	var resp1 struct {
		ID     int            `json:"id"`
		Result map[string]any `json:"result"`
	}
	if err := json.Unmarshal([]byte(lines[0]), &resp1); err != nil {
		t.Fatalf("decode line 1: %v", err)
	}
	if resp1.ID != 1 || resp1.Result["protocolVersion"] != "2025-06-18" {
		t.Fatalf("line 1 = %+v", resp1)
	}
	var resp2 struct {
		ID     string         `json:"id"`
		Result map[string]any `json:"result"`
	}
	if err := json.Unmarshal([]byte(lines[1]), &resp2); err != nil {
		t.Fatalf("decode line 2: %v", err)
	}
	if resp2.ID != "two" || resp2.Result == nil {
		t.Fatalf("line 2 = %+v", resp2)
	}

	// Server-down case: close server and verify bridge synthesizes JSON-RPC error with request id.
	ts.Close()
	out.Reset()
	code = runMCPBridge(context.Background(), ts.URL, "bridge-tok", strings.NewReader(`{"jsonrpc":"2.0","id":99,"method":"ping"}`+"\n"), &out, &http.Client{})
	if code != 0 {
		t.Fatalf("bridge server-down exit code = %d, want 0", code)
	}
	var errResp struct {
		ID    int `json:"id"`
		Error *struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(bytes.TrimSpace(out.Bytes()), &errResp); err != nil {
		t.Fatalf("decode server-down error: %v (raw=%q)", err, out.String())
	}
	if errResp.ID != 99 || errResp.Error == nil || errResp.Error.Code != -32000 {
		t.Fatalf("server-down resp = %+v, want id=99 error.code=-32000", errResp)
	}

	var usage bytes.Buffer
	printUsage(&usage)
	if !strings.Contains(usage.String(), "mcp") {
		t.Fatal("CLI usage does not mention mcp")
	}
}
