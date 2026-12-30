// SPDX-License-Identifier: AGPL-3.0-or-later

package sqlite

import (
	"errors"
	"path/filepath"
	"testing"
	"time"
)

func TestCursorRoundTrip(t *testing.T) {
	token, err := EncodeCursor("2026-01-02T00:00:00Z", "job-9")
	if err != nil {
		t.Fatalf("EncodeCursor: %v", err)
	}
	cur, err := DecodeCursor(token)
	if err != nil {
		t.Fatalf("DecodeCursor: %v", err)
	}
	if len(cur.Keys) != 2 || cur.Keys[0] != "2026-01-02T00:00:00Z" || cur.Keys[1] != "job-9" {
		t.Fatalf("unexpected cursor %#v", cur)
	}
}

func TestCursorRejectsInvalidTokens(t *testing.T) {
	if _, err := EncodeCursor(); err == nil {
		t.Fatal("expected empty cursor error")
	}
	if _, err := EncodeCursor("ok", ""); err == nil {
		t.Fatal("expected empty key error")
	}
	if _, err := DecodeCursor(""); !errors.Is(err, ErrInvalidCursor) {
		t.Fatalf("expected ErrInvalidCursor for empty token, got %v", err)
	}
	if _, err := DecodeCursor("%%%"); !errors.Is(err, ErrInvalidCursor) {
		t.Fatalf("expected ErrInvalidCursor for decode error, got %v", err)
	}
}

func TestKeysetPredicateAndArgs(t *testing.T) {
	pred, err := KeysetPredicate([]string{"created_at", "id"}, true)
	if err != nil {
		t.Fatalf("KeysetPredicate: %v", err)
	}
	want := "(created_at < ? OR (created_at = ? AND id < ?))"
	if pred != want {
		t.Fatalf("predicate=%q, want %q", pred, want)
	}
	args := KeysetArgs([]string{"t1", "id1"})
	if len(args) != 3 || args[0] != "t1" || args[1] != "t1" || args[2] != "id1" {
		t.Fatalf("args=%v", args)
	}
	if _, err := KeysetPredicate([]string{"created_at;drop"}, false); err == nil {
		t.Fatal("expected invalid column error")
	}
}

func TestKeysetQueryOnJobs(t *testing.T) {
	dir := t.TempDir()
	db, err := Open(t.Context(), Options{Path: filepath.Join(dir, "shoal.db"), Kind: KindShoal})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer db.Close()
	rows := [][2]string{
		{"2026-01-03T00:00:00Z", "j3"},
		{"2026-01-02T00:00:00Z", "j2"},
		{"2026-01-01T00:00:00Z", "j1"},
	}
	for _, row := range rows {
		_, err := db.Writer().ExecContext(t.Context(), `INSERT INTO jobs(id, device_id, state, created_at, data_json) VALUES (?, 'd1', 'succeeded', ?, '{}')`, row[1], row[0])
		if err != nil {
			t.Fatalf("insert: %v", err)
		}
	}
	pred, err := KeysetPredicate([]string{"created_at", "id"}, true)
	if err != nil {
		t.Fatalf("KeysetPredicate: %v", err)
	}
	args := KeysetArgs([]string{"2026-01-03T00:00:00Z", "j3"})
	q := `SELECT id FROM jobs WHERE ` + pred + ` ORDER BY created_at DESC, id DESC LIMIT 2`
	got, err := db.Reader().QueryContext(t.Context(), q, args...)
	if err != nil {
		t.Fatalf("query: %v", err)
	}
	defer got.Close()
	var ids []string
	for got.Next() {
		var id string
		if err := got.Scan(&id); err != nil {
			t.Fatalf("scan: %v", err)
		}
		ids = append(ids, id)
	}
	if err := got.Err(); err != nil {
		t.Fatalf("rows: %v", err)
	}
	if len(ids) != 2 || ids[0] != "j2" || ids[1] != "j1" {
		t.Fatalf("ids=%v", ids)
	}
}

func TestFormatTimestampOrdersSubSecondProperly(t *testing.T) {
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	samples := []time.Time{
		base,
		base.Add(100 * time.Millisecond),
		base.Add(150 * time.Millisecond),
		base.Add(999999999 * time.Nanosecond),
	}
	for i := 1; i < len(samples); i++ {
		prev := FormatTimestamp(samples[i-1])
		cur := FormatTimestamp(samples[i])
		if prev >= cur {
			t.Fatalf("expected %q < %q", prev, cur)
		}
		parsed, err := ParseTimestamp(cur)
		if err != nil || !parsed.Equal(samples[i]) {
			t.Fatalf("ParseTimestamp(%q)=%v,%v want %v", cur, parsed, err, samples[i])
		}
	}
}
