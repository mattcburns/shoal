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

func TestCLIRedfishPushFirmware(t *testing.T) {
	var gotPath string
	var gotBody map[string]any
	status := http.StatusOK

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotBody = nil
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		w.WriteHeader(status)
		if status == http.StatusOK {
			_, _ = w.Write([]byte(`{"task_uri":"/redfish/v1/TaskService/Tasks/1","latest_seq":9}`))
			return
		}
		_, _ = w.Write([]byte(`{"error":"policy_blocked","code":"policy_blocked"}`))
	}))
	defer srv.Close()

	code := Run([]string{
		"redfish", "push-firmware",
		"-api", srv.URL,
		"-job", "agjob_1",
		"-blob", "sha256:deadbeef",
		"-targets", "/redfish/v1/Managers/1, /redfish/v1/Systems/1/Bios",
	})
	if code != 0 {
		t.Fatalf("exit code = %d, want 0", code)
	}
	if gotPath != "/v1/agent/jobs/agjob_1/redfish/push-firmware" {
		t.Fatalf("path = %q", gotPath)
	}
	if gotBody["blob_id"] != "sha256:deadbeef" {
		t.Fatalf("body = %+v", gotBody)
	}
	targets, _ := gotBody["targets"].([]any)
	if len(targets) != 2 || targets[0] != "/redfish/v1/Managers/1" || targets[1] != "/redfish/v1/Systems/1/Bios" {
		t.Fatalf("targets = %+v", gotBody["targets"])
	}

	// Missing required -blob returns exit code 2.
	if code := Run([]string{"redfish", "push-firmware", "-api", srv.URL, "-job", "agjob_1"}); code != 2 {
		t.Fatalf("missing -blob exit code = %d, want 2", code)
	}

	// Non-2xx returns nonzero exit code.
	status = http.StatusForbidden
	if code := Run([]string{"redfish", "push-firmware", "-api", srv.URL, "-job", "agjob_1", "-blob", "sha256:deadbeef"}); code == 0 {
		t.Fatal("expected nonzero exit code on 403")
	}

	var usage bytes.Buffer
	printUsage(&usage)
	if !strings.Contains(usage.String(), "push-firmware") {
		t.Fatal("CLI usage does not mention push-firmware")
	}
}
