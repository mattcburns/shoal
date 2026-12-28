// SPDX-License-Identifier: AGPL-3.0-or-later

package primitives

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/mattcburns/shoal/internal/common/sqlite"
)

func TestMemoryJobStoreRoundTrip(t *testing.T) {
	st := NewMemoryJobStore()
	job := AgentJob{ID: "job-1", DeviceID: "dev-1", State: JobStateActive, CreatedAt: time.Now().UTC()}
	if err := st.SaveJob(job); err != nil {
		t.Fatal(err)
	}
	got, err := st.GetJob("job-1")
	if err != nil || got.DeviceID != "dev-1" {
		t.Fatalf("GetJob: %v %+v", err, got)
	}
	list, err := st.ListJobs()
	if err != nil || len(list) != 1 {
		t.Fatalf("ListJobs: %v %+v", err, list)
	}
}

func TestSQLiteJobStoreReload(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "shoal.db")
	db, err := sqlite.Open(t.Context(), sqlite.Options{Path: path, Kind: sqlite.KindShoal})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	st, err := NewSQLiteJobStore(db)
	if err != nil {
		t.Fatal(err)
	}
	job := AgentJob{ID: "job-reload", DeviceID: "dev-r", State: JobStateActive, CreatedAt: time.Now().UTC(), IdempotencyKey: "idem-1"}
	if err := st.SaveJob(job); err != nil {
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
	st2, err := NewSQLiteJobStore(db2)
	if err != nil {
		t.Fatal(err)
	}
	got, err := st2.GetJob("job-reload")
	if err != nil || got.IdempotencyKey != "idem-1" {
		t.Fatalf("reload GetJob: %v %+v", err, got)
	}
}
