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
	"github.com/mattcburns/shoal/internal/common/eventlog"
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

	secret := "s4-bmc-password-must-not-land-in-sqlite"
	if _, err := pair.Shoal.Writer().ExecContext(t.Context(), `INSERT INTO devices (id, serial, lifecycle_state, maintenance_mode, cleanup_pending, updated_at, data_json) VALUES ('s4-dev', 'SN-S4-BACKUP', 'discovered', 0, 0, ?, ?)`, time.Now().UTC().Format(time.RFC3339Nano), `{"id":"s4-dev","name":"s4-dev","serial":"SN-S4-BACKUP","bmc_ip":"192.0.2.40","credential_ref":"cred:s4"}`); err != nil {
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
	if _, err := ev.Append(t.Context(), eventlog.Event{TS: old, DeviceID: "s4-dev", Type: "s4.old", Summary: "old event"}); err != nil {
		t.Fatal(err)
	}
	if _, err := ev.Append(t.Context(), eventlog.Event{TS: time.Now().UTC(), DeviceID: "s4-dev", Type: "s4.new", Summary: "new event"}); err != nil {
		t.Fatal(err)
	}
	if _, err := aud.Append(t.Context(), audit.Record{TS: old, PrincipalID: "static:api-token", Action: "s4.old", Resource: "devices", Decision: audit.DecisionAllow, Surface: "http"}); err != nil {
		t.Fatal(err)
	}
	if _, err := aud.Append(t.Context(), audit.Record{TS: time.Now().UTC(), PrincipalID: "static:api-token", Action: "s4.new", Resource: "devices", Decision: audit.DecisionAllow, Surface: "http"}); err != nil {
		t.Fatal(err)
	}
	if _, err := pair.Telemetry.Writer().ExecContext(t.Context(), `INSERT INTO telemetry_sensors_history (device_id, ts, data_json) VALUES (?, ?, ?)`, "s4-dev", old.Format(time.RFC3339Nano), `{"sensor":"temp"}`); err != nil {
		t.Fatal(err)
	}
	if _, err := pair.Telemetry.Writer().ExecContext(t.Context(), `INSERT INTO telemetry_sensors_history (device_id, ts, data_json) VALUES (?, ?, ?)`, "s4-dev", time.Now().UTC().Format(time.RFC3339Nano), `{"sensor":"temp"}`); err != nil {
		t.Fatal(err)
	}

	cutoff := time.Now().UTC().Add(-7 * 24 * time.Hour)
	if n, err := ev.PruneOlderThan(t.Context(), cutoff, 0); err != nil || n == 0 {
		t.Fatalf("event prune n=%d err=%v", n, err)
	}
	if n, err := aud.PruneOlderThan(t.Context(), cutoff); err != nil || n == 0 {
		t.Fatalf("audit prune n=%d err=%v", n, err)
	}
	if n, err := tel.PruneOlderThan(t.Context(), cutoff); err != nil || n == 0 {
		t.Fatalf("telemetry prune n=%d err=%v", n, err)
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

	raw, err := os.ReadFile(got.ShoalPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), secret) {
		t.Fatal("secret material landed in shoal.db backup")
	}
}
