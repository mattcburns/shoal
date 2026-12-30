// SPDX-License-Identifier: AGPL-3.0-or-later

package directory

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/mattcburns/shoal/internal/common/models"
	"github.com/mattcburns/shoal/internal/common/sqlite"
)

func TestS4ScaleDevicesPagination(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "shoal.db")
	db, err := sqlite.Open(t.Context(), sqlite.Options{Path: dbPath, Kind: sqlite.KindShoal})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	st, err := NewSQLiteStore(db)
	if err != nil {
		t.Fatal(err)
	}

	const n = 2000
	ctx := t.Context()
	for i := range n {
		d := models.DeviceIdentity{
			Name:           fmt.Sprintf("s4-dev-%04d", i),
			BMCIP:          "192.0.2.10",
			LifecycleState: models.StateDiscovered,
			Labels:         map[string]string{"rack": "s4", "parity": fmt.Sprintf("%d", i%2)},
		}
		if i%2 == 0 {
			d.Serial = fmt.Sprintf("SN-S4-%04d", i)
		}
		if _, err := st.UpsertDevice(ctx, d); err != nil {
			t.Fatalf("upsert %d: %v", i, err)
		}
	}

	if runtime.GOOS != "windows" {
		info, err := os.Stat(dbPath)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0o600 {
			t.Fatalf("shoal.db mode=%o, want 0600", info.Mode().Perm())
		}
	}

	if _, err := st.UpsertDevice(ctx, models.DeviceIdentity{
		ID:     "s4-dup-serial",
		Name:   "s4-dup-serial",
		Serial: "SN-S4-0000",
		BMCIP:  "192.0.2.11",
	}); err == nil {
		t.Fatal("expected duplicate serial to fail")
	}

	seen := map[string]struct{}{}
	cursor := ""
	pages := 0
	deadline := time.Now().Add(15 * time.Second)
	for {
		if time.Now().After(deadline) {
			t.Fatal("device pagination stalled")
		}
		page, err := st.ListDevicesPage(ctx, ListPageQuery{Limit: 200, Cursor: cursor})
		if err != nil {
			t.Fatal(err)
		}
		pages++
		for _, d := range page.Devices {
			if _, ok := seen[d.ID]; ok {
				t.Fatalf("duplicate device %s", d.ID)
			}
			seen[d.ID] = struct{}{}
		}
		if page.NextCursor == "" {
			break
		}
		cursor = page.NextCursor
	}
	if len(seen) != n {
		t.Fatalf("paginated devices=%d, want %d (pages=%d)", len(seen), n, pages)
	}

	filtered := 0
	cursor = ""
	for {
		page, err := st.ListDevicesPage(ctx, ListPageQuery{
			Limit:  200,
			Cursor: cursor,
			Labels: map[string]string{"rack": "s4", "parity": "0"},
		})
		if err != nil {
			t.Fatal(err)
		}
		filtered += len(page.Devices)
		if page.NextCursor == "" {
			break
		}
		cursor = page.NextCursor
	}
	if filtered != n/2 {
		t.Fatalf("label filter count=%d, want %d", filtered, n/2)
	}

	nameOnly, err := st.ResolveDeviceID(ctx, "s4-dev-0001")
	if err != nil || nameOnly == "" {
		t.Fatalf("name-only resolve: %v %q", err, nameOnly)
	}
}

func TestS4ScaleDevicesConcurrentPagination(t *testing.T) {
	dir := t.TempDir()
	db, err := sqlite.Open(t.Context(), sqlite.Options{Path: filepath.Join(dir, "shoal.db"), Kind: sqlite.KindShoal})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	st, err := NewSQLiteStore(db)
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	for i := range 500 {
		if _, err := st.UpsertDevice(ctx, models.DeviceIdentity{
			Name:           fmt.Sprintf("s4-race-%03d", i),
			Serial:         fmt.Sprintf("SN-S4-RACE-%03d", i),
			BMCIP:          "192.0.2.20",
			LifecycleState: models.StateDiscovered,
			Labels:         map[string]string{"rack": "s4"},
		}); err != nil {
			t.Fatal(err)
		}
	}

	var wg sync.WaitGroup
	errCh := make(chan error, 16)
	for range 6 {
		wg.Go(func() {
			cursor := ""
			count := 0
			for {
				page, err := st.ListDevicesPage(ctx, ListPageQuery{Limit: 50, Cursor: cursor, Labels: map[string]string{"rack": "s4"}})
				if err != nil {
					errCh <- err
					return
				}
				count += len(page.Devices)
				if page.NextCursor == "" {
					if count < 500 {
						errCh <- fmt.Errorf("expected at least 500 devices, got %d", count)
					}
					return
				}
				cursor = page.NextCursor
			}
		})
	}
	for w := range 2 {
		wg.Go(func() {
			for i := range 25 {
				if _, err := st.UpsertDevice(ctx, models.DeviceIdentity{
					Name:           fmt.Sprintf("s4-race-w%d-%02d", w, i),
					Serial:         fmt.Sprintf("SN-S4-RACE-W%d-%02d", w, i),
					BMCIP:          "192.0.2.21",
					LifecycleState: models.StateDiscovered,
					Labels:         map[string]string{"rack": "s4"},
				}); err != nil {
					errCh <- err
					return
				}
			}
		})
	}
	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(20 * time.Second):
		t.Fatal("concurrent device pagination stalled")
	}
	close(errCh)
	for err := range errCh {
		t.Fatal(err)
	}
}

func BenchmarkS4DeviceListPage(b *testing.B) {
	for _, n := range []int{2000, 5000} {
		b.Run(fmt.Sprintf("devices-%d", n), func(b *testing.B) {
			dir := b.TempDir()
			db, err := sqlite.Open(b.Context(), sqlite.Options{Path: filepath.Join(dir, "shoal.db"), Kind: sqlite.KindShoal})
			if err != nil {
				b.Fatal(err)
			}
			defer db.Close()
			st, err := NewSQLiteStore(db)
			if err != nil {
				b.Fatal(err)
			}
			ctx := b.Context()
			for i := range n {
				if _, err := st.UpsertDevice(ctx, models.DeviceIdentity{
					Name:           fmt.Sprintf("s4-bench-%04d", i),
					Serial:         fmt.Sprintf("SN-S4-BENCH-%04d", i),
					BMCIP:          "192.0.2.30",
					LifecycleState: models.StateDiscovered,
					Labels:         map[string]string{"rack": "s4", "parity": fmt.Sprintf("%d", i%2)},
				}); err != nil {
					b.Fatal(err)
				}
			}
			b.ResetTimer()
			for range b.N {
				cursor := ""
				listed := 0
				for {
					page, err := st.ListDevicesPage(ctx, ListPageQuery{
						Limit:  200,
						Cursor: cursor,
						Labels: map[string]string{"rack": "s4"},
					})
					if err != nil {
						b.Fatal(err)
					}
					listed += len(page.Devices)
					if page.NextCursor == "" {
						break
					}
					cursor = page.NextCursor
				}
				if listed != n {
					b.Fatalf("listed=%d want %d", listed, n)
				}
			}
		})
	}
}
