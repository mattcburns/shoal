// SPDX-License-Identifier: AGPL-3.0-or-later

package cli

import (
	"bytes"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/mattcburns/shoal/internal/api"
	"github.com/mattcburns/shoal/internal/common/config"
	"github.com/mattcburns/shoal/internal/common/eventlog"
	"github.com/mattcburns/shoal/internal/primitives"
	"github.com/mattcburns/shoal/internal/primitives/guidance"
)

func TestRunMCPBridge(t *testing.T) {
	evStore := eventlog.NewMemoryStore(64)
	defer func() { _ = evStore.Close() }()
	guid, err := guidance.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	kern, err := primitives.NewKernel(primitives.KernelOptions{
		JobsDir:  t.TempDir(),
		Events:   evStore,
		Guidance: guid,
	})
	if err != nil {
		t.Fatal(err)
	}
	srv := api.New(config.Config{APIToken: "tok-mcp"}, nil).
		WithVersion("1.2.3").
		WithPrimitives(kern)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	input := strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":2,"method":"ping"}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":4,"method":"resources/read","params":{"uri":"shoal://guide"}}`,
	}, "\n") + "\n"

	var out, errOut bytes.Buffer
	code := runMCPBridge(t.Context(), strings.NewReader(input), &out, &errOut, ts.URL, "tok-mcp", 10*time.Second)
	if code != 0 {
		t.Fatalf("runMCPBridge failed code=%d stderr=%s", code, errOut.String())
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 4 {
		t.Fatalf("expected 4 JSON-RPC responses (notification omitted), got %d:\n%s", len(lines), out.String())
	}
	for _, want := range []string{`"protocolVersion"`, `"device_list"`, `# Shoal Agent Guide`} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("bridge output missing %q:\n%s", want, out.String())
		}
	}

	var badOut, badErr bytes.Buffer
	code = runMCPBridge(t.Context(), strings.NewReader(`{"jsonrpc":"2.0","id":9,"method":"ping"}`+"\n"), &badOut, &badErr, "http://127.0.0.1:1", "", 2*time.Second)
	if code != 0 || !strings.Contains(badOut.String(), "-32000") {
		t.Fatalf("expected JSON-RPC -32000 on unreachable daemon, code=%d out=%s err=%s", code, badOut.String(), badErr.String())
	}
}
