// SPDX-License-Identifier: AGPL-3.0-or-later

package sqlite

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestBackupAndCompact(t *testing.T) {
	dir := t.TempDir()
	pair, err := OpenLayout(t.Context(), Layout{DataDir: dir, StorageProfile: "standard"})
	if err != nil {
		t.Fatalf("OpenLayout: %v", err)
	}
	defer pair.Close()

	if _, err := pair.Shoal.Writer().ExecContext(t.Context(), `INSERT INTO devices (id, serial, lifecycle_state, maintenance_mode, cleanup_pending, updated_at, data_json) VALUES ('dev-1', 'SN-1', 'ready', 0, 0, '2026-01-01T00:00:00Z', '{}')`); err != nil {
		t.Fatalf("insert: %v", err)
	}
	if err := pair.Compact(t.Context()); err != nil {
		t.Fatalf("Compact: %v", err)
	}

	dest := filepath.Join(dir, "backups", "backup")
	got, err := pair.Backup(t.Context(), dest)
	if err != nil {
		t.Fatalf("Backup: %v", err)
	}
	if _, err := os.Stat(got.ShoalPath); err != nil {
		t.Fatalf("shoal backup missing: %v", err)
	}
	if got.TelemetryPath == "" {
		t.Fatal("expected telemetry backup on standard profile")
	}
	if runtime.GOOS != "windows" {
		for _, p := range []string{got.ShoalPath, got.TelemetryPath} {
			st, err := os.Stat(p)
			if err != nil {
				t.Fatalf("stat %s: %v", p, err)
			}
			if st.Mode().Perm() != 0o600 {
				t.Fatalf("%s mode=%o, want 0600", p, st.Mode().Perm())
			}
		}
	}

	bak, err := Open(t.Context(), Options{Path: got.ShoalPath, Kind: KindShoal})
	if err != nil {
		t.Fatalf("open backup: %v", err)
	}
	defer bak.Close()
	var n int
	if err := bak.Reader().QueryRowContext(t.Context(), `SELECT COUNT(*) FROM devices`).Scan(&n); err != nil {
		t.Fatalf("count: %v", err)
	}
	if n != 1 {
		t.Fatalf("backup devices=%d, want 1", n)
	}
}

func TestBackupRejectsExistingDestination(t *testing.T) {
	dir := t.TempDir()
	db, err := Open(t.Context(), Options{Path: filepath.Join(dir, "shoal.db"), Kind: KindShoal})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer db.Close()
	dest := filepath.Join(dir, "copy.db")
	if err := db.Backup(t.Context(), dest, dir); err != nil {
		t.Fatalf("first backup: %v", err)
	}
	if err := db.Backup(t.Context(), dest, dir); err == nil {
		t.Fatal("expected error backing up onto existing file")
	}
}

func TestBackupRejectsPathEscape(t *testing.T) {
	dir := t.TempDir()
	pair, err := OpenLayout(t.Context(), Layout{DataDir: dir, StorageProfile: "standard"})
	if err != nil {
		t.Fatalf("OpenLayout: %v", err)
	}
	defer pair.Close()
	if _, err := pair.Backup(t.Context(), filepath.Join(dir, "outside")); err == nil {
		t.Fatal("expected escape outside backup dir to fail")
	}
	if _, err := pair.Backup(t.Context(), filepath.Join(pair.BackupDir, "..", "escape")); err == nil {
		t.Fatal("expected parent traversal to fail")
	}
	got, err := pair.Backup(t.Context(), "manual")
	if err != nil {
		t.Fatalf("relative dest inside backup dir: %v", err)
	}
	if _, err := os.Stat(got.ShoalPath); err != nil {
		t.Fatalf("relative backup missing: %v", err)
	}
}
