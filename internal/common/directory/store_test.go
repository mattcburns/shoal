// SPDX-License-Identifier: AGPL-3.0-or-later

package directory

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/mattcburns/shoal/internal/common/models"
	"github.com/mattcburns/shoal/internal/common/sqlite"
)

func TestMemoryConformance(t *testing.T) {
	RunConformance(t, func() Store {
		return NewMemory()
	})
}

func TestSQLiteStoreConformance(t *testing.T) {
	RunConformance(t, func() Store {
		db := openTestShoalDB(t)
		st, err := NewSQLiteStore(db)
		if err != nil {
			t.Fatalf("NewSQLiteStore: %v", err)
		}
		return st
	})
}

func TestSQLiteStorePersistsAcrossReload(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "shoal.db")
	db1, err := sqlite.Open(t.Context(), sqlite.Options{Path: path, Kind: sqlite.KindShoal})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer db1.Close()
	st1, err := NewSQLiteStore(db1)
	if err != nil {
		t.Fatalf("NewSQLiteStore: %v", err)
	}
	ctx := context.Background()
	id, err := st1.UpsertDevice(ctx, models.DeviceIdentity{Serial: "SN-RELOAD", Name: "node-reload"})
	if err != nil {
		t.Fatalf("UpsertDevice: %v", err)
	}
	if err := db1.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}

	db2, err := sqlite.Open(t.Context(), sqlite.Options{Path: path, Kind: sqlite.KindShoal})
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer db2.Close()
	st2, err := NewSQLiteStore(db2)
	if err != nil {
		t.Fatalf("NewSQLiteStore reload: %v", err)
	}
	got, err := st2.GetDevice(ctx, id)
	if err != nil {
		t.Fatalf("GetDevice after reload: %v", err)
	}
	if got.Serial != "SN-RELOAD" {
		t.Fatalf("GetDevice after reload = %+v, want Serial=SN-RELOAD", got)
	}
}

func TestSQLiteStoreNameOnlyAndSerialUniqueness(t *testing.T) {
	db := openTestShoalDB(t)
	st, err := NewSQLiteStore(db)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	id1, err := st.UpsertDevice(ctx, models.DeviceIdentity{Name: "name-only-a"})
	if err != nil {
		t.Fatalf("first name-only: %v", err)
	}
	id2, err := st.UpsertDevice(ctx, models.DeviceIdentity{Name: "name-only-b"})
	if err != nil {
		t.Fatalf("second name-only: %v", err)
	}
	if id1 == "" || id2 == "" || id1 == id2 {
		t.Fatalf("name-only ids = %q %q", id1, id2)
	}
	if _, err := st.UpsertDevice(ctx, models.DeviceIdentity{ID: "dev-a", Serial: "SN-DUP", Name: "a"}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.UpsertDevice(ctx, models.DeviceIdentity{ID: "dev-b", Serial: "SN-DUP", Name: "b"}); err == nil {
		t.Fatal("expected duplicate serial rejection")
	}
}

func openTestShoalDB(t *testing.T) *sqlite.DB {
	t.Helper()
	db, err := sqlite.Open(t.Context(), sqlite.Options{Path: filepath.Join(t.TempDir(), "shoal.db"), Kind: sqlite.KindShoal})
	if err != nil {
		t.Fatalf("sqlite.Open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}
