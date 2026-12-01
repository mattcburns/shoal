// SPDX-License-Identifier: AGPL-3.0-or-later

package cli_test

import (
	"bytes"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/mattcburns/shoal/internal/cli"
)

func TestServeRejectsBadSecretsConfig(t *testing.T) {
	const (
		token    = "hvs.startup-token-sentinel"
		secretID = "startup-secret-id-sentinel"
	)
	t.Setenv("SHOAL_LOG_LEVEL", "error")
	t.Setenv("SHOAL_LOG_FORMAT", "text")
	t.Setenv("SHOAL_DATA_DIR", t.TempDir())
	t.Setenv("SHOAL_SECRETS_BACKEND", "vault")
	t.Setenv("SHOAL_VAULT_ADDR", "")
	t.Setenv("SHOAL_VAULT_TOKEN", token)
	t.Setenv("SHOAL_VAULT_TOKEN_FILE", "")
	t.Setenv("SHOAL_VAULT_ROLE_ID", "")
	t.Setenv("SHOAL_VAULT_SECRET_ID", secretID)
	t.Setenv("SHOAL_SECRETS_KEY", "")
	t.Setenv("SHOAL_SECRETS_CMD", "")

	prev := slog.Default()
	t.Cleanup(func() { slog.SetDefault(prev) })

	code, out, errOut := runCLI(t, "serve", "-addr", "127.0.0.1:0")
	combined := out + errOut
	if strings.Contains(combined, token) || strings.Contains(combined, secretID) {
		t.Fatal("secret material leaked into serve output")
	}
	if code == 0 {
		t.Fatal("bad secrets config exited 0")
	}
	if !strings.Contains(combined, "empty vault address") {
		t.Fatalf("code=%d output=%s", code, combined)
	}
}

func TestVersion(t *testing.T) {
	// cmdVersion writes to stdout via Run only for "version" — use Run with captured stdout.
	// Run uses os.Stdout directly for version; test the Version var and binary instead.
	if cli.Version == "" {
		t.Fatal("empty version")
	}
}

func TestServeHealthzIntegration(t *testing.T) {
	// Build binary once for a black-box serve smoke (stdlib only).
	bin := filepath.Join(t.TempDir(), "shoal")
	if runtime.GOOS == "windows" {
		bin += ".exe"
	}
	cmd := exec.Command("go", "build", "-o", bin, "github.com/mattcburns/shoal/cmd/shoal")
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()

	serve := exec.Command(bin, "serve", "-addr", addr)
	serve.Env = append(os.Environ(), "SHOAL_LOG_LEVEL=error", "SHOAL_DATA_DIR="+t.TempDir())
	stderr, _ := serve.StderrPipe()
	if err := serve.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = serve.Process.Kill()
		_, _ = serve.Process.Wait()
	}()

	// Wait until listening
	deadline := time.Now().Add(5 * time.Second)
	var lastErr error
	for time.Now().Before(deadline) {
		resp, err := http.Get("http://" + addr + "/healthz")
		if err == nil {
			defer resp.Body.Close()
			body, _ := io.ReadAll(resp.Body)
			if resp.StatusCode != 200 {
				t.Fatalf("healthz status %d body %s", resp.StatusCode, body)
			}
			if !bytes.Contains(body, []byte(`"status"`)) {
				t.Fatalf("body %s", body)
			}
			// version subcommand
			vOut, err := exec.Command(bin, "version").Output()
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
	// drain stderr for diagnosis
	errBytes, _ := io.ReadAll(stderr)
	t.Fatalf("server never became ready: %v\nstderr=%s", lastErr, errBytes)
}
