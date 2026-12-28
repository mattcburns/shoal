// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/mattcburns/shoal/internal/common/config"
	"github.com/mattcburns/shoal/internal/common/sqlite"
)

func TestDBBackupHTTP(t *testing.T) {
	dir := t.TempDir()
	pair, err := sqlite.OpenLayout(t.Context(), sqlite.Layout{DataDir: dir, StorageProfile: "standard"})
	if err != nil {
		t.Fatal(err)
	}
	defer pair.Close()

	srv := New(config.Config{}, nil).WithDBBackup(pair)
	dest := filepath.Join(dir, "backups", "backup")
	body, _ := json.Marshal(map[string]string{"dest_dir": dest})
	rr := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/admin/db/backup", bytes.NewReader(body))
	srv.Handler().ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("status %d body=%s", rr.Code, rr.Body.String())
	}
	var got sqlite.BackupResult
	if err := json.Unmarshal(rr.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(got.ShoalPath); err != nil {
		t.Fatalf("shoal backup missing: %v", err)
	}
	if got.TelemetryPath == "" {
		t.Fatal("expected telemetry backup")
	}

	rr = httptest.NewRecorder()
	req = httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/admin/db/backup", bytes.NewReader([]byte(`{}`)))
	srv.Handler().ServeHTTP(rr, req)
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("missing dest_dir status %d", rr.Code)
	}

	escape, _ := json.Marshal(map[string]string{"dest_dir": filepath.Join(dir, "outside")})
	rr = httptest.NewRecorder()
	req = httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/admin/db/backup", bytes.NewReader(escape))
	srv.Handler().ServeHTTP(rr, req)
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("escaped dest_dir status %d body=%s", rr.Code, rr.Body.String())
	}

	srv2 := New(config.Config{}, nil)
	rr = httptest.NewRecorder()
	req = httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/admin/db/backup", bytes.NewReader(body))
	srv2.Handler().ServeHTTP(rr, req)
	if rr.Code != http.StatusServiceUnavailable {
		t.Fatalf("unconfigured backup status %d", rr.Code)
	}
}
