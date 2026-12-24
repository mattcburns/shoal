// SPDX-License-Identifier: AGPL-3.0-or-later

package cli_test

import (
	"bytes"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/mattcburns/shoal/internal/cli"
)

func TestVersion(t *testing.T) {
	if cli.Version == "" {
		t.Fatal("empty version")
	}
}

func TestServeHealthzIntegration(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "shoal")
	if runtime.GOOS == "windows" {
		bin += ".exe"
	}
	cmd := exec.CommandContext(t.Context(), "go", "build", "-o", bin, "github.com/mattcburns/shoal/cmd/shoal")
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}

	var lc net.ListenConfig
	ln, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()

	serve := exec.CommandContext(t.Context(), bin, "serve", "-addr", addr)
	serve.Env = append(os.Environ(), "SHOAL_LOG_LEVEL=error", "SHOAL_DATA_DIR="+t.TempDir())
	stderr, _ := serve.StderrPipe()
	if err := serve.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = serve.Process.Kill()
		_, _ = serve.Process.Wait()
	}()

	deadline := time.Now().Add(5 * time.Second)
	var lastErr error
	client := &http.Client{Timeout: time.Second}
	for time.Now().Before(deadline) {
		req, reqErr := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://"+addr+"/healthz", http.NoBody)
		if reqErr != nil {
			t.Fatal(reqErr)
		}
		resp, err := client.Do(req)
		if err == nil {
			body, _ := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			if resp.StatusCode != 200 {
				t.Fatalf("healthz status %d body %s", resp.StatusCode, body)
			}
			if !bytes.Contains(body, []byte(`"status"`)) {
				t.Fatalf("body %s", body)
			}
			vOut, err := exec.CommandContext(t.Context(), bin, "version").Output()
			if err != nil {
				t.Fatal(err)
			}
			if len(bytes.TrimSpace(vOut)) == 0 {
				t.Fatal("empty version output")
			}
			return
		}
		lastErr = err
		time.Sleep(50 * time.Millisecond)
	}
	errBytes, _ := io.ReadAll(stderr)
	t.Fatalf("server never became ready: %v\nstderr=%s", lastErr, errBytes)
}
