// SPDX-License-Identifier: AGPL-3.0-or-later

package telemetry

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/mattcburns/shoal/internal/common/sqlite"
)

func TestInventoryMemoryAndSQLite(t *testing.T) {
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Second)

	mem := NewMemory()
	empty, err := mem.GetInventory(ctx, "d1", "bios")
	if err != nil || len(empty.Data) != 0 {
		t.Fatalf("mem empty get: %+v err=%v", empty, err)
	}
	if err := mem.WriteInventory(ctx, InventorySnapshot{
		DeviceID: "d1",
		Kind:     "bios",
		TS:       now,
		Data:     map[string]any{"boot_mode": "Uefi"},
	}); err != nil {
		t.Fatal(err)
	}
	got, err := mem.GetInventory(ctx, "d1", "bios")
	if err != nil || got.Data["boot_mode"] != "Uefi" {
		t.Fatalf("mem get: %+v err=%v", got, err)
	}

	dbPath := filepath.Join(t.TempDir(), "telemetry.db")
	db, err := sqlite.Open(ctx, sqlite.Options{Path: dbPath, Kind: sqlite.KindTelemetry})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	ver, err := db.UserVersion(ctx)
	if err != nil || ver < 2 {
		t.Fatalf("expected telemetry schema version >= 2, got %d err=%v", ver, err)
	}
	st, err := NewSQLiteStore(db)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.WriteInventory(ctx, InventorySnapshot{
		DeviceID: "d1",
		Kind:     "storage",
		TS:       now,
		Data:     map[string]any{"controllers": []any{map[string]any{"id": "0"}}},
	}); err != nil {
		t.Fatal(err)
	}
	sGot, err := st.GetInventory(ctx, "d1", "storage")
	if err != nil || len(sGot.Data["controllers"].([]any)) != 1 {
		t.Fatalf("sqlite get: %+v err=%v", sGot, err)
	}
	sEmpty, err := st.GetInventory(ctx, "d1", "network")
	if err != nil || len(sEmpty.Data) != 0 {
		t.Fatalf("sqlite empty get: %+v err=%v", sEmpty, err)
	}
}
