// SPDX-License-Identifier: AGPL-3.0-or-later

package state_test

import (
	"bytes"
	"path/filepath"
	"testing"

	"github.com/mattcburns/shoal/internal/common/state"
	bolt "go.etcd.io/bbolt"
)

func TestOpenBackupRoundTrip(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "state.db")
	db, err := state.Open(path, state.Options{SiteID: "lab", TenantID: "default"})
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })

	if db.SiteID() != "lab" || db.TenantID() != "default" {
		t.Fatalf("scope = %s/%s", db.SiteID(), db.TenantID())
	}
	if err := db.Update(func(tx *bolt.Tx) error {
		return tx.Bucket([]byte(state.BucketDevices)).Put([]byte("dev-1"), []byte(`{"id":"dev-1"}`))
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.AckCursor("hub", 4); err != nil {
		t.Fatal(err)
	}
	if err := db.AckCursor("hub", 2); err != nil {
		t.Fatal(err)
	}
	seq, ok := db.MinCursor()
	if !ok || seq != 4 {
		t.Fatalf("cursor = %d ok=%v, want 4", seq, ok)
	}

	snap := filepath.Join(dir, "snap.db")
	if err := db.Backup(snap); err != nil {
		t.Fatalf("backup: %v", err)
	}

	db2, err := state.Open(snap, state.Options{})
	if err != nil {
		t.Fatalf("reopen snap: %v", err)
	}
	t.Cleanup(func() { _ = db2.Close() })
	var got []byte
	if err := db2.View(func(tx *bolt.Tx) error {
		got = append([]byte(nil), tx.Bucket([]byte(state.BucketDevices)).Get([]byte("dev-1"))...)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, []byte(`{"id":"dev-1"}`)) {
		t.Fatalf("snap device = %s", got)
	}
	seq, ok = db2.MinCursor()
	if !ok || seq != 4 {
		t.Fatalf("snap cursor = %d ok=%v", seq, ok)
	}
}

func TestUUIDv7Shape(t *testing.T) {
	id := state.NewUUIDv7()
	if len(id) != 36 || id[14] != '7' {
		t.Fatalf("uuid = %q", id)
	}
}
