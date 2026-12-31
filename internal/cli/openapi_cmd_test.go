// SPDX-License-Identifier: AGPL-3.0-or-later

package cli

import (
	"bytes"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"testing"
)

func TestOpenAPIExportAndValidateCLI(t *testing.T) {
	dir := t.TempDir()
	outPath := filepath.Join(dir, "openapi.json")
	var out, errBuf bytes.Buffer
	if code := cmdOpenAPIExport([]string{"-out", outPath}, &out, &errBuf); code != 0 {
		t.Fatalf("export code=%d stderr=%s", code, errBuf.String())
	}
	if _, err := os.Stat(outPath); err != nil {
		t.Fatalf("expected exported file: %v", err)
	}
	out.Reset()
	errBuf.Reset()
	if code := cmdOpenAPIValidate([]string{"-file", outPath}, &out, &errBuf); code != 0 {
		t.Fatalf("validate code=%d stderr=%s", code, errBuf.String())
	}
}

func TestWriteCLIErrorEscapesJSON(t *testing.T) {
	var buf bytes.Buffer
	writeCLIError(&buf, "not_found", "bad \"quote\" and\nnewline")
	var parsed map[string]string
	if err := json.Unmarshal(buf.Bytes(), &parsed); err != nil {
		t.Fatalf("invalid JSON %q: %v", buf.String(), err)
	}
	if parsed["code"] != "not_found" {
		t.Fatalf("got code=%q", parsed["code"])
	}
	if parsed["error"] != "bad \"quote\" and\nnewline" {
		t.Fatalf("got error=%q", parsed["error"])
	}
}

func TestMapStatusToExitCodeRateLimit(t *testing.T) {
	if got := mapStatusToExitCode(http.StatusTooManyRequests); got != 7 {
		t.Fatalf("429 exit code = %d, want 7", got)
	}
}
