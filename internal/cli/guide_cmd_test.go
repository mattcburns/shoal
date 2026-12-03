// SPDX-License-Identifier: AGPL-3.0-or-later

package cli

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestRunGuideOffline(t *testing.T) {
	var out, errOut bytes.Buffer
	code := runGuide(nil, &out, &errOut)
	if code != 0 {
		t.Fatalf("code=%d stderr=%s", code, errOut.String())
	}
	got := out.String()
	for _, want := range []string{
		"# Shoal Operator & AI Agent Guide",
		"flash_lock",
		"maintenance_mode",
		"shoal job start",
		"shoal verify bmc-hygiene",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("guide missing expected content %q", want)
		}
	}
	if strings.Contains(got, "## Live Server Snapshot") {
		t.Fatalf("offline guide should not include live snapshot")
	}
}

func TestRunGuideLiveSnapshot(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/readyz":
			_ = json.NewEncoder(w).Encode(map[string]any{"status": "ok"})
		case "/v1/devices":
			if r.Header.Get("Authorization") != "Bearer tok-123" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"devices": []map[string]any{
					{"id": "dev-1", "name": "node-1", "lifecycle_state": "available"},
				},
			})
		case "/v1/agent/jobs":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jobs": []map[string]any{
					{"job_id": "agjob_live1", "device_id": "node-1", "state": "active"},
				},
			})
		case "/v1/agent/scripts":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"scripts": []map[string]any{
					{"id": "inspect-hardware"},
					{"id": "deploy-ubuntu-cloud"},
				},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer ts.Close()

	var out, errOut bytes.Buffer
	code := runGuide([]string{"-live", "-api", ts.URL, "-token", "tok-123"}, &out, &errOut)
	if code != 0 {
		t.Fatalf("code=%d stderr=%s", code, errOut.String())
	}
	got := out.String()
	for _, want := range []string{
		"## Live Server Snapshot",
		"`ok`",
		"`node-1` (available)",
		"`agjob_live1` (active on `node-1`)",
		"`inspect-hardware`",
		"`deploy-ubuntu-cloud`",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("live guide missing %q in:\n%s", want, got)
		}
	}
}
