// SPDX-License-Identifier: AGPL-3.0-or-later

package cli

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mattcburns/shoal/internal/common/directory"
	"github.com/mattcburns/shoal/internal/common/models"
	"github.com/mattcburns/shoal/internal/common/state"
)

func TestAdminBackupOffline(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "state.db")
	db, err := state.Open(dbPath, state.Options{SiteID: "lab"})
	if err != nil {
		t.Fatal(err)
	}
	id, err := directory.NewBolt(db).UpsertDevice(context.Background(), models.DeviceIdentity{Serial: "SN-OFFLINE", Name: "n1"})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	out := filepath.Join(dir, "snap.db")
	rc := cmdAdmin([]string{"backup", "-db", dbPath, "-out", out})
	if rc != 0 {
		t.Fatalf("backup rc %d", rc)
	}
	snap, err := state.Open(out, state.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = snap.Close() })
	got, err := directory.NewBolt(snap).GetDevice(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	if got.Serial != "SN-OFFLINE" || !strings.Contains(got.SiteID, "lab") {
		t.Fatalf("device %+v", got)
	}
}
