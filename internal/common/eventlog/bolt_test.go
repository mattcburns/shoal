// SPDX-License-Identifier: AGPL-3.0-or-later

package eventlog

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/mattcburns/shoal/internal/common/state"
)

func TestBoltReopenAndColdSince(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	path := filepath.Join(dir, "state.db")
	db, err := state.Open(path, state.Options{SiteID: "lab"})
	if err != nil {
		t.Fatal(err)
	}
	st, err := NewBolt(db, 2)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 4; i++ {
		if _, err := st.Append(ctx, Event{DeviceID: "n1", JobID: "j1", Type: "lease.acquired", Summary: "up"}); err != nil {
			t.Fatal(err)
		}
	}
	if st.LatestSeq() != 4 {
		t.Fatalf("seq=%d", st.LatestSeq())
	}
	cold, err := st.Since(ctx, SinceFilter{AfterSeq: 0, Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(cold.Events) != 4 || cold.Events[0].Seq != 1 {
		t.Fatalf("cold since = %+v", cold.Events)
	}
	if cold.Events[0].SiteID != "lab" {
		t.Fatalf("site_id = %q", cold.Events[0].SiteID)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	db2, err := state.Open(path, state.Options{SiteID: "lab"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db2.Close() })
	st2, err := NewBolt(db2, 2)
	if err != nil {
		t.Fatal(err)
	}
	if st2.LatestSeq() != 4 {
		t.Fatalf("reopen seq=%d", st2.LatestSeq())
	}
	ev, err := st2.Append(ctx, Event{DeviceID: "n1", Type: "guest.ready", Summary: "hi"})
	if err != nil {
		t.Fatal(err)
	}
	if ev.Seq != 5 {
		t.Fatalf("seq=%d", ev.Seq)
	}

	removed, err := st2.Prune(time.Now().Add(-time.Hour), nil)
	if err != nil {
		t.Fatal(err)
	}
	if removed != 0 {
		t.Fatalf("prune with no age removed %d", removed)
	}
	if err := db2.AckCursor("hub", 0); err != nil {
		t.Fatal(err)
	}
	removed, err = st2.Prune(time.Now().Add(time.Hour), nil)
	if err != nil {
		t.Fatal(err)
	}
	if removed != 0 {
		t.Fatalf("unacked cursor should block prune, removed %d", removed)
	}
	if err := db2.AckCursor("hub", 5); err != nil {
		t.Fatal(err)
	}
	removed, err = st2.Prune(time.Now().Add(time.Hour), map[string]struct{}{"j1": {}})
	if err != nil {
		t.Fatal(err)
	}
	if removed != 1 {
		t.Fatalf("removed=%d, want the unpinned guest.ready event", removed)
	}
}
