// SPDX-License-Identifier: AGPL-3.0-or-later

package primitives

import (
	"fmt"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/mattcburns/shoal/internal/common/sqlite"
)

func TestS4HistoricalJobsHotRAM(t *testing.T) {
	dir := t.TempDir()
	db, err := sqlite.Open(t.Context(), sqlite.Options{Path: filepath.Join(dir, "shoal.db"), Kind: sqlite.KindShoal})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	st, err := NewSQLiteJobStore(db)
	if err != nil {
		t.Fatal(err)
	}

	const n = 10000
	now := time.Now().UTC()
	for i := range n {
		job := AgentJob{
			ID:        fmt.Sprintf("s4-job-%05d", i),
			DeviceID:  fmt.Sprintf("s4-dev-%05d", i),
			State:     JobStateCompleted,
			CreatedAt: now.Add(time.Duration(i) * time.Millisecond),
		}
		if err := st.SaveJob(job); err != nil {
			t.Fatalf("save job %d: %v", i, err)
		}
	}

	runtime.GC()
	var before runtime.MemStats
	runtime.ReadMemStats(&before)

	start := time.Now()
	k, err := NewKernel(KernelOptions{JobStore: st, HotTerminalJobs: 500})
	if err != nil {
		t.Fatal(err)
	}
	startup := time.Since(start)
	if startup > 10*time.Second {
		t.Fatalf("startup recovery too slow: %s", startup)
	}
	if got := k.HotJobCount(); got != 500 {
		t.Fatalf("hot jobs=%d, want 500", got)
	}

	cold, err := k.GetJob("s4-job-00000")
	if err != nil || cold.ID != "s4-job-00000" {
		t.Fatalf("cold GetJob: %v %+v", err, cold)
	}
	if got := k.HotJobCount(); got > 500 {
		t.Fatalf("hot jobs grew after cold load: %d", got)
	}

	page, err := k.ListJobsPage(JobListQuery{Limit: 200})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Jobs) != 200 || page.NextCursor == "" {
		t.Fatalf("job page: %+v", page)
	}

	runtime.GC()
	var after runtime.MemStats
	runtime.ReadMemStats(&after)
	if after.HeapAlloc > before.HeapAlloc+64<<20 {
		t.Fatalf("hot/cold kernel heap grew too far: before=%d after=%d", before.HeapAlloc, after.HeapAlloc)
	}
}

func BenchmarkS4HistoricalJobStartup(b *testing.B) {
	dir := b.TempDir()
	db, err := sqlite.Open(b.Context(), sqlite.Options{Path: filepath.Join(dir, "shoal.db"), Kind: sqlite.KindShoal})
	if err != nil {
		b.Fatal(err)
	}
	defer db.Close()
	st, err := NewSQLiteJobStore(db)
	if err != nil {
		b.Fatal(err)
	}
	now := time.Now().UTC()
	for i := range 10000 {
		if err := st.SaveJob(AgentJob{
			ID:        fmt.Sprintf("s4-bench-job-%05d", i),
			DeviceID:  fmt.Sprintf("s4-bench-dev-%05d", i),
			State:     JobStateCompleted,
			CreatedAt: now.Add(time.Duration(i) * time.Millisecond),
		}); err != nil {
			b.Fatal(err)
		}
	}
	b.ResetTimer()
	for range b.N {
		k, err := NewKernel(KernelOptions{JobStore: st, HotTerminalJobs: 500})
		if err != nil {
			b.Fatal(err)
		}
		if k.HotJobCount() != 500 {
			b.Fatalf("hot jobs=%d", k.HotJobCount())
		}
		if _, err := k.GetJob("s4-bench-job-00000"); err != nil {
			b.Fatal(err)
		}
	}
}
