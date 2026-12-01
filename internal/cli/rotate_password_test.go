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

func TestCLIRedfishRotatePassword(t *testing.T) {
	var gotPath string
	var gotBody map[string]any
	status := http.StatusOK

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotBody = nil
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		if status == http.StatusOK {
			_, _ = w.Write([]byte(`{"rotated":true,"latest_seq":7}`))
			return
		}
		_, _ = w.Write([]byte(`{"error":"secrets: not implemented","code":"not_implemented"}`))
	}))
	defer srv.Close()

	code := Run([]string{"redfish", "rotate-password", "-api", srv.URL, "-job", "agjob_1", "-generate", "-length", "24"})
	if code != 0 {
		t.Fatalf("exit code = %d, want 0", code)
	}
	if gotPath != "/v1/agent/jobs/agjob_1/redfish/rotate-password" {
		t.Fatalf("path = %q", gotPath)
	}
	if gotBody["generate"] != true || gotBody["length"] != float64(24) {
		t.Fatalf("body = %+v", gotBody)
	}

	code = Run([]string{"redfish", "rotate-password", "-api", srv.URL, "-job", "agjob_1", "-from-secret", "ram:abc"})
	if code != 0 {
		t.Fatalf("from-secret exit code = %d, want 0", code)
	}
	if gotBody["from_secret"] != "ram:abc" {
		t.Fatalf("from-secret body = %+v", gotBody)
	}

	status = http.StatusNotImplemented
	code = Run([]string{"redfish", "rotate-password", "-api", srv.URL, "-job", "agjob_1"})
	if code == 0 {
		t.Fatal("expected nonzero exit code on 501")
	}

	var usage bytes.Buffer
	printUsage(&usage)
	if !strings.Contains(usage.String(), "rotate-password") {
		t.Fatal("CLI usage does not mention rotate-password")
	}
}
