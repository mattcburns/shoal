// SPDX-License-Identifier: AGPL-3.0-or-later

package sanitize

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/mattcburns/shoal/internal/common/sqlite"
)

func TestSQLiteStoreReload(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "shoal.db")
	db, err := sqlite.Open(t.Context(), sqlite.Options{Path: path, Kind: sqlite.KindShoal})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	st, err := NewSQLiteStore(db)
	if err != nil {
		t.Fatal(err)
	}
	saved, err := st.Save(t.Context(), Certificate{
		JobID:       "agjob_reload",
		Device:      DeviceMetadata{DeviceID: "node-1"},
		Level:       "clear",
		Plane:       "inband",
		CompletedAt: time.Now().UTC(),
		Passed:      true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db2, err := sqlite.Open(t.Context(), sqlite.Options{Path: path, Kind: sqlite.KindShoal})
	if err != nil {
		t.Fatal(err)
	}
	defer db2.Close()
	st2, err := NewSQLiteStore(db2)
	if err != nil {
		t.Fatal(err)
	}
	got, err := st2.Get(t.Context(), saved.CertID)
	if err != nil || got.JobID != "agjob_reload" {
		t.Fatalf("cert reload: %v %+v", err, got)
	}
}
