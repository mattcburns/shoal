// SPDX-License-Identifier: AGPL-3.0-or-later

package directory

import (
	"path/filepath"
	"testing"

	"github.com/mattcburns/shoal/internal/common/models"
	"github.com/mattcburns/shoal/internal/common/state"
)

func modelsDevice() models.DeviceIdentity {
	return models.DeviceIdentity{Serial: "SN-REOPEN", Name: "node-reopen", BMCIP: "10.0.0.8"}
}

func TestBoltConformance(t *testing.T) {
	RunConformance(t, func() Store {
		dir := t.TempDir()
		db, err := state.Open(filepath.Join(dir, "state.db"), state.Options{})
		if err != nil {
			t.Fatalf("open: %v", err)
		}
		t.Cleanup(func() { _ = db.Close() })
		return NewBolt(db)
	})
}

func TestBoltReopenKeepsDevices(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "state.db")
	db, err := state.Open(path, state.Options{SiteID: "iad1"})
	if err != nil {
		t.Fatal(err)
	}
	st := NewBolt(db)
	id, err := st.UpsertDevice(t.Context(), modelsDevice())
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db2, err := state.Open(path, state.Options{SiteID: "iad1"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db2.Close() })
	got, err := NewBolt(db2).GetDevice(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	if got.Serial != "SN-REOPEN" || got.SiteID != "iad1" || got.TenantID != "default" {
		t.Fatalf("reopen = %+v", got)
	}
}
