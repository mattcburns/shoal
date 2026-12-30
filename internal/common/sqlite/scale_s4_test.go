// SPDX-License-Identifier: AGPL-3.0-or-later

package sqlite_test

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/mattcburns/shoal/internal/common/audit"
	"github.com/mattcburns/shoal/internal/common/directory"
	"github.com/mattcburns/shoal/internal/common/eventlog"
	"github.com/mattcburns/shoal/internal/common/models"
	"github.com/mattcburns/shoal/internal/common/secrets"
	"github.com/mattcburns/shoal/internal/common/sqlite"
	"github.com/mattcburns/shoal/internal/common/telemetry"
)

func TestS4BackupRetentionAndSecretIsolation(t *testing.T) {
	dir := t.TempDir()
	pair, err := sqlite.OpenLayout(t.Context(), sqlite.Layout{DataDir: dir, StorageProfile: "standard"})
	if err != nil {
		t.Fatal(err)
	}
	defer pair.Close()

	sec, err := secrets.NewEncryptedFile(secrets.EncryptedFileOptions{Dir: filepath.Join(dir, "secrets")})
	if err != nil {
		t.Fatal(err)
	}
	secret := "s4-bmc-password-must-not-land-in-sqlite"
	if err := sec.Put(t.Context(), "cred-s4", secrets.Credential{Username: "admin", Password: secret}); err != nil {
		t.Fatal(err)
	}

	dirStore, err := directory.NewSQLiteStore(pair.Shoal)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := dirStore.UpsertDevice(t.Context(), models.DeviceIdentity{
		ID:            "s4-dev",
		Name:          "s4-dev",
		Serial:        "SN-S4-BACKUP",
		BMCIP:         "192.0.2.40",
		CredentialRef: "cred-s4",
	}); err != nil {
		t.Fatal(err)
	}

	ev, err := eventlog.NewSQLiteStore(pair.Shoal, 64)
	if err != nil {
		t.Fatal(err)
	}
	defer ev.Close()
	aud, err := audit.NewSQLiteStore(pair.Shoal)
	if err != nil {
		t.Fatal(err)
	}
	defer aud.Close()
	tel, err := telemetry.NewSQLiteStore(pair.Telemetry)
	if err != nil {
		t.Fatal(err)
	}

	old := time.Now().UTC().Add(-40 * 24 * time.Hour)
	now := time.Now().UTC()
	if _, err := ev.Append(t.Context(), eventlog.Event{TS: old, DeviceID: "s4-dev", Type: "s4.old", Summary: "old event", Data: map[string]any{"password": secret}}); err != nil {
		t.Fatal(err)
	}
	if _, err := ev.Append(t.Context(), eventlog.Event{TS: now, DeviceID: "s4-dev", Type: "s4.new", Summary: "new event"}); err != nil {
		t.Fatal(err)
	}
	if _, err := aud.Append(t.Context(), audit.Record{TS: old, PrincipalID: "static:api-token", Action: "s4.old", Resource: "devices", Decision: audit.DecisionAllow, Surface: "http", Reason: "password=" + secret}); err != nil {
		t.Fatal(err)
	}
	if _, err := aud.Append(t.Context(), audit.Record{TS: now, PrincipalID: "static:api-token", Action: "s4.new", Resource: "devices", Decision: audit.DecisionAllow, Surface: "http"}); err != nil {
		t.Fatal(err)
	}
	if _, err := pair.Telemetry.Writer().ExecContext(t.Context(), `INSERT INTO telemetry_sensors_history (device_id, ts, data_json) VALUES (?, ?, ?)`, "s4-dev", sqlite.FormatTimestamp(old), `{"sensor":"temp"}`); err != nil {
		t.Fatal(err)
	}
	if _, err := pair.Telemetry.Writer().ExecContext(t.Context(), `INSERT INTO telemetry_sensors_history (device_id, ts, data_json) VALUES (?, ?, ?)`, "s4-dev", sqlite.FormatTimestamp(now), `{"sensor":"temp"}`); err != nil {
		t.Fatal(err)
	}

	cutoff := time.Now().UTC().Add(-7 * 24 * time.Hour)
	if n, err := ev.PruneOlderThan(t.Context(), cutoff, 0); err != nil || n != 1 {
		t.Fatalf("event prune n=%d err=%v, want 1", n, err)
	}
	if n, err := aud.PruneOlderThan(t.Context(), cutoff); err != nil || n != 1 {
		t.Fatalf("audit prune n=%d err=%v, want 1", n, err)
	}
	if n, err := tel.PruneOlderThan(t.Context(), cutoff); err != nil || n != 1 {
		t.Fatalf("telemetry prune n=%d err=%v, want 1", n, err)
	}

	var evLeft, audLeft, telLeft int
	if err := pair.Shoal.Reader().QueryRowContext(t.Context(), `SELECT COUNT(*) FROM events`).Scan(&evLeft); err != nil || evLeft != 1 {
		t.Fatalf("events left=%d err=%v, want 1", evLeft, err)
	}
	if err := pair.Shoal.Reader().QueryRowContext(t.Context(), `SELECT COUNT(*) FROM audit_log`).Scan(&audLeft); err != nil || audLeft != 1 {
		t.Fatalf("audit left=%d err=%v, want 1", audLeft, err)
	}
	if err := pair.Telemetry.Reader().QueryRowContext(t.Context(), `SELECT COUNT(*) FROM telemetry_sensors_history`).Scan(&telLeft); err != nil || telLeft != 1 {
		t.Fatalf("telemetry left=%d err=%v, want 1", telLeft, err)
	}

	if _, err := pair.Backup(t.Context(), filepath.Join(dir, "outside")); err == nil {
		t.Fatal("expected backup path escape to fail")
	}
	got, err := pair.Backup(t.Context(), "s4-stress")
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" {
		for _, p := range []string{filepath.Join(dir, "shoal.db"), got.ShoalPath, got.TelemetryPath} {
			st, err := os.Stat(p)
			if err != nil {
				t.Fatal(err)
			}
			if st.Mode().Perm() != 0o600 {
				t.Fatalf("%s mode=%o, want 0600", p, st.Mode().Perm())
			}
		}
	}

	for _, p := range []string{filepath.Join(dir, "shoal.db"), got.ShoalPath} {
		raw, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(raw), secret) {
			t.Fatalf("secret material landed in %s", p)
		}
	}
}
