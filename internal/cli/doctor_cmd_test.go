// SPDX-License-Identifier: AGPL-3.0-or-later

package cli

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/mattcburns/shoal/internal/doctor"
)

func TestDoctorCLILocalAndStrictExitCodes(t *testing.T) {
	t.Setenv("SHOAL_DATA_DIR", t.TempDir())
	t.Setenv("SHOAL_ISO_BASE_URL", "http://127.0.0.1:8088/iso")
	t.Setenv("SHOAL_TELEMETRY_STORE", "memory")

	var out, errBuf bytes.Buffer
	code := runDoctor([]string{"-local", "-category", "config", "-json"}, &out, &errBuf)
	if code != 0 {
		t.Fatalf("expected exit 0 without -strict, got %d stderr=%s", code, errBuf.String())
	}
	var rep doctor.Report
	if err := json.Unmarshal(out.Bytes(), &rep); err != nil {
		t.Fatalf("unmarshal: %v out=%s", err, out.String())
	}
	if rep.Status != doctor.StatusWarn {
		t.Fatalf("expected warn status (loopback iso_base_url), got %s", rep.Status)
	}

	out.Reset()
	errBuf.Reset()
	code = runDoctor([]string{"-local", "-category", "config", "-strict"}, &out, &errBuf)
	if code != 2 {
		t.Fatalf("expected exit 2 with -strict on warn, got %d", code)
	}
	if !strings.Contains(out.String(), "Shoal Doctor (local)") {
		t.Fatalf("unexpected text output: %s", out.String())
	}
}

func TestDoctorCLIRemote(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/admin/doctor" {
			t.Fatalf("unexpected path %q", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(doctor.Report{
			Status: doctor.StatusFail,
			Mode:   "server",
			Counts: map[string]int{"fail": 1},
			Checks: []doctor.CheckResult{{ID: "x", Category: "config", Status: doctor.StatusFail, Summary: "boom"}},
		})
	}))
	defer srv.Close()

	var out, errBuf bytes.Buffer
	code := runDoctor([]string{"-server", srv.URL, "-json"}, &out, &errBuf)
	if code != 1 {
		t.Fatalf("expected exit 1 on fail, got %d", code)
	}
}
