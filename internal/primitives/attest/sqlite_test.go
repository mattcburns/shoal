// SPDX-License-Identifier: AGPL-3.0-or-later

package attest

import (
	"path/filepath"
	"testing"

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
	rcpt, err := st.SaveReceipt(t.Context(), Receipt{Kind: "tpm", DeviceID: "node-1", Passed: true})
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
	got, err := st2.GetReceipt(t.Context(), rcpt.ReceiptID)
	if err != nil || !got.Passed {
		t.Fatalf("receipt reload: %v %+v", err, got)
	}
	if got.EventLogReplayed || got.EventLogCount != 0 {
		t.Fatalf("unexpected event log fields after reload: %+v", got)
	}
}
