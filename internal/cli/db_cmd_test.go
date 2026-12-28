// SPDX-License-Identifier: AGPL-3.0-or-later

package cli

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/mattcburns/shoal/internal/api"
	"github.com/mattcburns/shoal/internal/common/config"
	"github.com/mattcburns/shoal/internal/common/sqlite"
)

func TestCmdDBBackup(t *testing.T) {
	dir := t.TempDir()
	pair, err := sqlite.OpenLayout(t.Context(), sqlite.Layout{DataDir: dir, StorageProfile: "standard"})
	if err != nil {
		t.Fatal(err)
	}
	defer pair.Close()
	srv := api.New(config.Config{}, nil).WithDBBackup(pair)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	dest := filepath.Join(dir, "backups", "out")
	if rc := cmdDB([]string{"backup", "-api", ts.URL, "-out", dest}); rc != 0 {
		t.Fatalf("db backup rc=%d", rc)
	}
	if _, err := os.Stat(filepath.Join(dest, "shoal.db")); err != nil {
		t.Fatalf("backup missing: %v", err)
	}
	if rc := cmdDB([]string{"backup", "-api", ts.URL}); rc != 2 {
		t.Fatalf("missing -out rc=%d, want 2", rc)
	}
	if rc := cmdDB(nil); rc != 2 {
		t.Fatalf("missing subcommand rc=%d, want 2", rc)
	}
}

func TestCmdDBBackupJSON(t *testing.T) {
	dir := t.TempDir()
	pair, err := sqlite.OpenLayout(t.Context(), sqlite.Layout{DataDir: dir, StorageProfile: "standard"})
	if err != nil {
		t.Fatal(err)
	}
	defer pair.Close()
	srv := api.New(config.Config{}, nil).WithDBBackup(pair)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		srv.Handler().ServeHTTP(w, r)
	}))
	defer ts.Close()

	dest := filepath.Join(dir, "backups", "json-out")
	if rc := cmdDB([]string{"backup", "-api", ts.URL, "-out", dest, "-json"}); rc != 0 {
		t.Fatalf("db backup -json rc=%d", rc)
	}
	raw, err := os.ReadFile(filepath.Join(dest, "shoal.db"))
	if err != nil || len(raw) == 0 {
		t.Fatalf("json backup file: %v len=%d", err, len(raw))
	}
}
