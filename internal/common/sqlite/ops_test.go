// SPDX-License-Identifier: AGPL-3.0-or-later

package sqlite

import (
	"errors"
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

func TestBackupRejectsSymlinkEscapeAndDanglingSymlink(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlinks require privileges on Windows")
	}
	root := t.TempDir()
	outside := t.TempDir()
	dataDir := filepath.Join(root, "data")
	pair, err := OpenLayout(t.Context(), Layout{DataDir: dataDir, StorageProfile: "standard"})
	if err != nil {
		t.Fatalf("OpenLayout: %v", err)
	}
	defer pair.Close()
	if err := os.MkdirAll(pair.BackupDir, 0o700); err != nil {
		t.Fatal(err)
	}
	linkDir := filepath.Join(pair.BackupDir, "link")
	if err := os.Symlink(outside, linkDir); err != nil {
		t.Fatal(err)
	}
	if err := pair.Shoal.Backup(t.Context(), filepath.Join(linkDir, "escape.db"), pair.BackupDir); err == nil {
		t.Fatal("expected symlink parent escape in DB.Backup to fail")
	}
	if _, err := pair.Backup(t.Context(), filepath.Join("link", "newsub")); err == nil {
		t.Fatal("expected symlink escape in Pair.Backup to fail")
	}
	if _, err := os.Stat(filepath.Join(outside, "newsub")); !os.IsNotExist(err) {
		t.Fatalf("Pair.Backup created directory outside backup root: err=%v", err)
	}
	dangling := filepath.Join(pair.BackupDir, "dangling.db")
	if err := os.Symlink(filepath.Join(outside, "dangling-target.db"), dangling); err != nil {
		t.Fatal(err)
	}
	if err := pair.Shoal.Backup(t.Context(), dangling, pair.BackupDir); err == nil {
		t.Fatal("expected dangling symlink backup to fail")
	}
	if _, err := os.Stat(filepath.Join(outside, "dangling-target.db")); !os.IsNotExist(err) {
		t.Fatalf("DB.Backup followed dangling symlink: err=%v", err)
	}
}

func TestBackupAllowsDoubleDotInFilename(t *testing.T) {
	dir := t.TempDir()
	pair, err := OpenLayout(t.Context(), Layout{DataDir: dir, StorageProfile: "standard"})
	if err != nil {
		t.Fatalf("OpenLayout: %v", err)
	}
	defer pair.Close()
	got, err := pair.Backup(t.Context(), "snap..1")
	if err != nil {
		t.Fatalf("expected snap..1 to succeed: %v", err)
	}
	if _, err := os.Stat(got.ShoalPath); err != nil {
		t.Fatalf("backup missing: %v", err)
	}
}

func TestBackupCleansUpPartialBackupOnTelemetryFailure(t *testing.T) {
	dir := t.TempDir()
	pair, err := OpenLayout(t.Context(), Layout{DataDir: dir, StorageProfile: "standard"})
	if err != nil {
		t.Fatalf("OpenLayout: %v", err)
	}
	defer pair.Close()
	partialDir := filepath.Join(pair.BackupDir, "partial")
	if err := os.MkdirAll(partialDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(partialDir, telemetryDBFile), []byte("existing"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := pair.Backup(t.Context(), "partial"); !errors.Is(err, ErrBackupValidation) {
		t.Fatalf("expected ErrBackupValidation, got %v", err)
	}
	if _, err := os.Stat(filepath.Join(partialDir, shoalDBFile)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected partial shoal.db to be removed, err=%v", err)
	}
}
