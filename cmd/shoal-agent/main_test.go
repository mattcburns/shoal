// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/mattcburns/shoal/internal/agent"
)

func TestResolveBootConfigMergesFileAndCmdline(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "guestd.json")
	raw, _ := json.Marshal(agent.GuestBootConfig{
		Mode:          "guestd",
		ReadOnlyDisks: false,
		Transport:     "http",
		URL:           "https://10.0.0.5:8080",
		Token:         "gtok_from_file",
		CASHA256:      strings.Repeat("a", 64),
		Net: &agent.GuestNetConfig{
			Mode:    "static",
			Address: "10.20.30.40/24",
			Gateway: "10.20.30.1",
		},
	})
	if err := os.WriteFile(cfgPath, raw, 0o644); err != nil {
		t.Fatal(err)
	}

	// Auto-search picks up guestd.json; cmdline overrides token and sets ro=1.
	cfg, err := resolveBootConfig("", []string{cfgPath}, map[string]string{
		"shoal.token": "gtok_from_cmdline",
		"shoal.ro":    "1",
	}, false)
	if err != nil {
		t.Fatalf("resolveBootConfig: %v", err)
	}
	if cfg.URL != "https://10.0.0.5:8080" || cfg.Token != "gtok_from_cmdline" || !cfg.ReadOnlyDisks {
		t.Fatalf("unexpected merged cfg: %+v", cfg)
	}
	if cfg.Net == nil || cfg.Net.Address != "10.20.30.40/24" {
		t.Fatalf("expected file Net preserved when cmdline has no net args, got %+v", cfg.Net)
	}

	// Cmdline shoal.net=dhcp overrides file Net.
	cfg2, err := resolveBootConfig(cfgPath, nil, map[string]string{
		"shoal.net":  "dhcp",
		"shoal.vlan": "100",
	}, false)
	if err != nil {
		t.Fatalf("resolveBootConfig cmdline net: %v", err)
	}
	if cfg2.Net == nil || cfg2.Net.Mode != "dhcp" || cfg2.Net.VLAN != 100 {
		t.Fatalf("expected cmdline net override, got %+v", cfg2.Net)
	}
}

func TestRunHTTPModeSelectsNetworkAndServeHTTP(t *testing.T) {
	var readyCalled atomic.Bool
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/guest/ready", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer gtok_cli_test" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		readyCalled.Store(true)
		_ = json.NewEncoder(w).Encode(map[string]string{"session_token": "gsess_cli_test"})
	})
	mux.HandleFunc("GET /v1/guest/poll", func(w http.ResponseWriter, r *http.Request) {
		// Immediately signal revoked so ServeHTTP exits 0 cleanly.
		w.WriteHeader(http.StatusUnauthorized)
	})
	ts := httptest.NewTLSServer(mux)
	defer ts.Close()

	pinSum := sha256.Sum256(ts.TLS.Certificates[0].Certificate[0])
	pin := hex.EncodeToString(pinSum[:])

	cfgPath := filepath.Join(t.TempDir(), "guestd.json")
	raw, _ := json.Marshal(agent.GuestBootConfig{
		Mode:      "guestd",
		Transport: "http",
		URL:       ts.URL,
		Token:     "gtok_cli_test",
		CASHA256:  pin,
		Net: &agent.GuestNetConfig{
			Mode:    "static",
			Address: "10.99.0.10/24",
		},
	})
	if err := os.WriteFile(cfgPath, raw, 0o644); err != nil {
		t.Fatal(err)
	}

	var gotNet agent.GuestNetConfig
	var stderr bytes.Buffer
	code := runWithHooks(context.Background(), []string{"-config", cfgPath, "-work-dir", t.TempDir()}, runtimeHooks{
		readCmdline: func() map[string]string { return map[string]string{} },
		configureNet: func(_ context.Context, cfg agent.GuestNetConfig) error {
			gotNet = cfg
			return nil
		},
		stderr: &stderr,
	})
	if code != 0 {
		t.Fatalf("expected exit 0, got %d (stderr=%s)", code, stderr.String())
	}
	if !readyCalled.Load() {
		t.Fatalf("expected /v1/guest/ready to be called")
	}
	if gotNet.Mode != "static" || gotNet.Address != "10.99.0.10/24" {
		t.Fatalf("unexpected configured net: %+v", gotNet)
	}
}

func TestRunSOLModeFallbackWhenNoHTTPConfig(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code := runWithHooks(context.Background(), []string{"-work-dir", t.TempDir()}, runtimeHooks{
		readCmdline: func() map[string]string { return map[string]string{} },
		configPaths: []string{filepath.Join(t.TempDir(), "nonexistent.json")},
		stdin:       strings.NewReader(""),
		stdout:      &stdout,
		stderr:      &stderr,
	})
	if code != 0 {
		t.Fatalf("SOL mode exit code: want 0, got %d (stderr=%s)", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), "GUEST_READY") {
		t.Fatalf("expected GUEST_READY SOL banner, got %q", stdout.String())
	}
}

func TestRunFetchRootfsMode(t *testing.T) {
	want := []byte("SQUASHFS_IMAGE_BYTES_TEST")
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(want)
	}))
	defer ts.Close()

	pinSum := sha256.Sum256(ts.TLS.Certificates[0].Certificate[0])
	pin := hex.EncodeToString(pinSum[:])

	outPath := filepath.Join(t.TempDir(), "rootfs.squashfs")
	var netCalled bool
	var stderr bytes.Buffer
	code := runWithHooks(context.Background(), []string{"-mode", "fetch-rootfs", "-out", outPath}, runtimeHooks{
		readCmdline: func() map[string]string {
			return map[string]string{
				"shoal.rootfs":    ts.URL + "/v1/boot/squashfs",
				"shoal.ca_sha256": pin,
				"shoal.net":       "dhcp",
			}
		},
		configureNet: func(_ context.Context, cfg agent.GuestNetConfig) error {
			netCalled = true
			if cfg.Mode != "dhcp" {
				t.Errorf("expected dhcp netcfg, got %+v", cfg)
			}
			return nil
		},
		stderr: &stderr,
	})
	if code != 0 {
		t.Fatalf("fetch-rootfs exit code: want 0, got %d (stderr=%s)", code, stderr.String())
	}
	if !netCalled {
		t.Fatalf("expected configureNet called before fetch-rootfs")
	}
	got, err := os.ReadFile(outPath)
	if err != nil || !bytes.Equal(got, want) {
		t.Fatalf("fetched rootfs mismatch: err=%v got=%q", err, string(got))
	}
}
