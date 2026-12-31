// SPDX-License-Identifier: AGPL-3.0-or-later

package cli

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestCmdRotateFlagsAndRouting(t *testing.T) {
	var gotMethod, gotPath, gotBody string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod = r.Method
		gotPath = r.URL.RequestURI()
		buf := make([]byte, 4096)
		n, _ := r.Body.Read(buf)
		gotBody = string(buf[:n])
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer ts.Close()

	code := cmdRotate([]string{"passwords", "-api-url", ts.URL, "-selector", "env=prod", "-mode", "emergency", "-split-shared-refs", "-dry-run", "-json"})
	if code != 0 || gotMethod != http.MethodPost || gotPath != "/v1/security/rotations" {
		t.Fatalf("rotate passwords: code=%d %s %s", code, gotMethod, gotPath)
	}
	var payload map[string]any
	if err := json.Unmarshal([]byte(gotBody), &payload); err != nil {
		t.Fatal(err)
	}
	if payload["mode"] != "emergency" || payload["dry_run"] != true || payload["split_shared_refs"] != true {
		t.Fatalf("unexpected payload: %+v", payload)
	}

	if code := cmdRotate([]string{"list", "-api-url", ts.URL, "-state", "completed", "-limit", "5", "-json"}); code != 0 || !strings.HasPrefix(gotPath, "/v1/security/rotations?") {
		t.Fatalf("rotate list: code=%d path=%s", code, gotPath)
	}
	if code := cmdRotate([]string{"get", "-api-url", ts.URL, "rot-123", "-json"}); code != 0 || gotPath != "/v1/security/rotations/rot-123" {
		t.Fatalf("rotate get: code=%d path=%s", code, gotPath)
	}
	if code := cmdRotate([]string{"items", "-api-url", ts.URL, "-id", "rot-123", "-state", "failed", "-json"}); code != 0 || !strings.HasPrefix(gotPath, "/v1/security/rotations/rot-123/items?") {
		t.Fatalf("rotate items: code=%d path=%s", code, gotPath)
	}
	if code := cmdRotate([]string{"retry", "-api-url", ts.URL, "-devices", "dev-1,dev-2", "rot-123", "-json"}); code != 0 || gotPath != "/v1/security/rotations/rot-123/retry" || !strings.Contains(gotBody, "dev-1") {
		t.Fatalf("rotate retry: code=%d path=%s body=%s", code, gotPath, gotBody)
	}
	if code := cmdRotate([]string{"delete", "-api-url", ts.URL, "rot-123", "-json"}); code != 0 || gotMethod != http.MethodDelete || gotPath != "/v1/security/rotations/rot-123" {
		t.Fatalf("rotate delete: code=%d %s %s", code, gotMethod, gotPath)
	}

	t.Setenv("SHOAL_API_URL", ts.URL)
	if code := cmdRotate([]string{"list", "-json"}); code != 0 || gotMethod != http.MethodGet || gotPath != "/v1/security/rotations" {
		t.Fatalf("rotate list via SHOAL_API_URL: code=%d %s %s", code, gotMethod, gotPath)
	}
}
