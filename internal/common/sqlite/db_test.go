// SPDX-License-Identifier: AGPL-3.0-or-later

package sqlite

import (
	"database/sql"
	"path/filepath"
	"sync"
	"testing"
)

func TestOpenAppliesWALPragmasAndMigrates(t *testing.T) {
	dir := t.TempDir()
	db, err := Open(t.Context(), Options{Path: filepath.Join(dir, "shoal.db"), Kind: KindShoal})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer db.Close()

	assertPragma(t, db.Writer(), "PRAGMA journal_mode", "wal")
	assertPragma(t, db.Writer(), "PRAGMA synchronous", "1")
	assertPragma(t, db.Writer(), "PRAGMA foreign_keys", "1")
	assertPragma(t, db.Writer(), "PRAGMA busy_timeout", "5000")
	assertPragma(t, db.Writer(), "PRAGMA auto_vacuum", "2")
	assertPragma(t, db.Reader(), "PRAGMA query_only", "1")

	version, err := db.UserVersion(t.Context())
	if err != nil {
		t.Fatalf("UserVersion: %v", err)
	}
	if version != 5 {
		t.Fatalf("user_version=%d, want 5", version)
	}
	assertTable(t, db.Reader(), "devices")
	assertTable(t, db.Reader(), "jobs")
	assertTable(t, db.Reader(), "events")
	assertTable(t, db.Reader(), "job_console_traces")
	assertNoTable(t, db.Reader(), "rotation_runs")
	assertNoTable(t, db.Reader(), "rotation_items")
	assertNoTable(t, db.Reader(), "auth_roles")
	assertNoTable(t, db.Reader(), "auth_oidc_mappings")
	assertNoTable(t, db.Reader(), "attest_policies")
}

func TestOpenTelemetrySchema(t *testing.T) {
	dir := t.TempDir()
	db, err := Open(t.Context(), Options{Path: filepath.Join(dir, "telemetry.db"), Kind: KindTelemetry})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer db.Close()
	assertTable(t, db.Reader(), "telemetry_power")
	assertTable(t, db.Reader(), "telemetry_sensors_latest")
	assertTable(t, db.Reader(), "telemetry_sel")
}

func TestOpenRejectsInvalidOptions(t *testing.T) {
	if _, err := Open(t.Context(), Options{Path: "x.db"}); err == nil {
		t.Fatal("expected invalid kind error")
	}
	if _, err := Open(t.Context(), Options{Kind: KindShoal}); err == nil {
		t.Fatal("expected empty path error")
	}
}

func TestReaderRejectsWrites(t *testing.T) {
	dir := t.TempDir()
	db, err := Open(t.Context(), Options{Path: filepath.Join(dir, "shoal.db"), Kind: KindShoal})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer db.Close()
	_, err = db.Reader().ExecContext(t.Context(), `INSERT INTO devices(id, serial, lifecycle_state, updated_at, data_json) VALUES ('d1', 's1', 'ready', 't', '{}')`)
	if err == nil {
		t.Fatal("expected read-only reader to reject writes")
	}
}

func TestWriterSerializesAndReaderSeesCommit(t *testing.T) {
	dir := t.TempDir()
	db, err := Open(t.Context(), Options{Path: filepath.Join(dir, "shoal.db"), Kind: KindShoal})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer db.Close()

	_, err = db.Writer().ExecContext(t.Context(), `INSERT INTO devices(id, serial, lifecycle_state, updated_at, data_json) VALUES (?, ?, ?, ?, ?)`, "d1", "SN1", "ready", "2026-01-01T00:00:00Z", `{"id":"d1"}`)
	if err != nil {
		t.Fatalf("insert: %v", err)
	}
	var serial string
	if err := db.Reader().QueryRowContext(t.Context(), `SELECT serial FROM devices WHERE id = ?`, "d1").Scan(&serial); err != nil {
		t.Fatalf("select: %v", err)
	}
	if serial != "SN1" {
		t.Fatalf("serial=%q, want SN1", serial)
	}
}

func TestConcurrentReaders(t *testing.T) {
	dir := t.TempDir()
	db, err := Open(t.Context(), Options{Path: filepath.Join(dir, "shoal.db"), Kind: KindShoal})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer db.Close()
	_, err = db.Writer().ExecContext(t.Context(), `INSERT INTO devices(id, serial, lifecycle_state, updated_at, data_json) VALUES ('d1', 'SN1', 'ready', 't', '{}')`)
	if err != nil {
		t.Fatalf("insert: %v", err)
	}

	var wg sync.WaitGroup
	errCh := make(chan error, 16)
	for range 16 {
		wg.Go(func() {
			var n int
			if err := db.Reader().QueryRowContext(t.Context(), `SELECT COUNT(*) FROM devices`).Scan(&n); err != nil {
				errCh <- err
				return
			}
			if n != 1 {
				errCh <- sql.ErrNoRows
			}
		})
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatalf("concurrent read: %v", err)
	}
}

func TestMigrateV2DropsRotationTables(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "shoal.db")
	raw, err := sql.Open(driverName, buildWriterDSN(path, false))
	if err != nil {
		t.Fatalf("open raw: %v", err)
	}
	if err := applyWriterPragmas(t.Context(), raw, false); err != nil {
		_ = raw.Close()
		t.Fatalf("pragmas: %v", err)
	}
	for _, step := range shoalMigrations {
		if step.version > 2 {
			break
		}
		if err := applyMigration(t.Context(), raw, step); err != nil {
			_ = raw.Close()
			t.Fatalf("apply v%d: %v", step.version, err)
		}
	}
	if _, err := raw.ExecContext(t.Context(), `INSERT INTO rotation_runs(id, kind, mode, state, created_at, updated_at, data_json) VALUES ('run-1', 'password', 'canary', 'completed', 't', 't', '{}')`); err != nil {
		_ = raw.Close()
		t.Fatalf("insert rotation run: %v", err)
	}
	if err := raw.Close(); err != nil {
		t.Fatalf("close raw: %v", err)
	}

	db, err := Open(t.Context(), Options{Path: path, Kind: KindShoal})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer db.Close()
	version, err := db.UserVersion(t.Context())
	if err != nil {
		t.Fatalf("UserVersion: %v", err)
	}
	if version != 5 {
		t.Fatalf("user_version=%d, want 5", version)
	}
	assertNoTable(t, db.Reader(), "rotation_runs")
	assertNoTable(t, db.Reader(), "rotation_items")
}

func TestReopenKeepsSchemaVersion(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "shoal.db")
	db, err := Open(t.Context(), Options{Path: path, Kind: KindShoal})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	db, err = Open(t.Context(), Options{Path: path, Kind: KindShoal})
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer db.Close()
	version, err := db.UserVersion(t.Context())
	if err != nil {
		t.Fatalf("UserVersion: %v", err)
	}
	if version != 5 {
		t.Fatalf("user_version=%d, want 5", version)
	}
}

func TestMemoryTelemetryOpen(t *testing.T) {
	db, err := Open(t.Context(), Options{Path: MemoryTelemetryURI, Memory: true, Kind: KindTelemetry})
	if err != nil {
		t.Fatalf("Open memory: %v", err)
	}
	defer db.Close()
	db2, err := Open(t.Context(), Options{Path: MemoryTelemetryURI, Memory: true, Kind: KindTelemetry})
	if err != nil {
		t.Fatalf("Open second memory: %v", err)
	}
	defer db2.Close()
	assertTable(t, db.Reader(), "telemetry_firmware_latest")
	assertTable(t, db2.Reader(), "telemetry_firmware_latest")
	_, err = db.Writer().ExecContext(t.Context(), `INSERT INTO telemetry_power(device_id, ts, data_json) VALUES ('d1', 't', '{}')`)
	if err != nil {
		t.Fatalf("insert: %v", err)
	}
	var n int
	if err := db.Reader().QueryRowContext(t.Context(), `SELECT COUNT(*) FROM telemetry_power`).Scan(&n); err != nil {
		t.Fatalf("select: %v", err)
	}
	if n != 1 {
		t.Fatalf("count=%d, want 1", n)
	}
	var n2 int
	if err := db2.Reader().QueryRowContext(t.Context(), `SELECT COUNT(*) FROM telemetry_power`).Scan(&n2); err != nil {
		t.Fatalf("select db2: %v", err)
	}
	if n2 != 0 {
		t.Fatalf("memory db isolation violated: db2 count=%d, want 0", n2)
	}
}

func TestTwoNameOnlyDevicesPersist(t *testing.T) {
	dir := t.TempDir()
	db, err := Open(t.Context(), Options{Path: filepath.Join(dir, "shoal.db"), Kind: KindShoal})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer db.Close()

	insert := `INSERT INTO devices(id, serial, lifecycle_state, updated_at, data_json) VALUES (?, ?, 'discovered', 't', ?)`
	if _, err := db.Writer().ExecContext(t.Context(), insert, "d1", "", `{"id":"d1","name":"node-a"}`); err != nil {
		t.Fatalf("insert first name-only device: %v", err)
	}
	if _, err := db.Writer().ExecContext(t.Context(), insert, "d2", "", `{"id":"d2","name":"node-b"}`); err != nil {
		t.Fatalf("insert second name-only device: %v", err)
	}
	if _, err := db.Writer().ExecContext(t.Context(), insert, "d3", nil, `{"id":"d3","name":"node-c"}`); err != nil {
		t.Fatalf("insert null-serial device: %v", err)
	}
	var n int
	if err := db.Reader().QueryRowContext(t.Context(), `SELECT COUNT(*) FROM devices WHERE serial IS NULL OR serial = ''`).Scan(&n); err != nil {
		t.Fatalf("count: %v", err)
	}
	if n != 3 {
		t.Fatalf("name-only devices=%d, want 3", n)
	}
	if _, err := db.Writer().ExecContext(t.Context(), insert, "d4", "SN-DUP", `{"id":"d4"}`); err != nil {
		t.Fatalf("insert serial device: %v", err)
	}
	if _, err := db.Writer().ExecContext(t.Context(), insert, "d5", "SN-DUP", `{"id":"d5"}`); err == nil {
		t.Fatal("expected unique serial constraint")
	}
}

func TestForeignKeysEnforced(t *testing.T) {
	dir := t.TempDir()
	db, err := Open(t.Context(), Options{Path: filepath.Join(dir, "shoal.db"), Kind: KindShoal})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer db.Close()
	_, err = db.Writer().ExecContext(t.Context(), `INSERT INTO device_labels(device_id, key, value) VALUES ('missing', 'rack', 'a1')`)
	if err == nil {
		t.Fatal("expected foreign key violation")
	}
}

func TestCloseIsIdempotent(t *testing.T) {
	dir := t.TempDir()
	db, err := Open(t.Context(), Options{Path: filepath.Join(dir, "shoal.db"), Kind: KindShoal})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}
}

func assertPragma(t *testing.T, db *sql.DB, query, want string) {
	t.Helper()
	var got string
	if err := db.QueryRowContext(t.Context(), query).Scan(&got); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	if got != want {
		t.Fatalf("%s=%q, want %q", query, got, want)
	}
}

func assertTable(t *testing.T, db *sql.DB, name string) {
	t.Helper()
	var got string
	err := db.QueryRowContext(t.Context(), `SELECT name FROM sqlite_master WHERE type = 'table' AND name = ?`, name).Scan(&got)
	if err != nil {
		t.Fatalf("table %s: %v", name, err)
	}
}

func assertNoTable(t *testing.T, db *sql.DB, name string) {
	t.Helper()
	var got string
	err := db.QueryRowContext(t.Context(), `SELECT name FROM sqlite_master WHERE type = 'table' AND name = ?`, name).Scan(&got)
	if err == nil {
		t.Fatalf("table %s still exists", name)
	}
	if err != sql.ErrNoRows {
		t.Fatalf("table %s lookup: %v", name, err)
	}
}
