// SPDX-License-Identifier: AGPL-3.0-or-later

package sqlite

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestResolvePathsStandard(t *testing.T) {
	dir := t.TempDir()
	paths, err := ResolvePaths(Layout{DataDir: dir, StorageProfile: "standard"})
	if err != nil {
		t.Fatalf("ResolvePaths: %v", err)
	}
	if paths.ShoalPath != filepath.Join(dir, "shoal.db") {
		t.Fatalf("ShoalPath=%q", paths.ShoalPath)
	}
	if paths.TelemetryPath != filepath.Join(dir, "telemetry.db") {
		t.Fatalf("TelemetryPath=%q", paths.TelemetryPath)
	}
	if paths.TelemetryMemory {
		t.Fatal("standard telemetry should be durable")
	}
}

func TestResolvePathsStandardEphemeralTelemetry(t *testing.T) {
	data := t.TempDir()
	eph := t.TempDir()
	paths, err := ResolvePaths(Layout{DataDir: data, StorageProfile: "standard", EphemeralDir: eph})
	if err != nil {
		t.Fatalf("ResolvePaths: %v", err)
	}
	if paths.TelemetryPath != filepath.Join(eph, "telemetry.db") {
		t.Fatalf("TelemetryPath=%q", paths.TelemetryPath)
	}
}

func TestResolvePathsSwitchUsesMemoryTelemetry(t *testing.T) {
	dir := t.TempDir()
	paths, err := ResolvePaths(Layout{DataDir: dir, StorageProfile: "switch"})
	if err != nil {
		t.Fatalf("ResolvePaths: %v", err)
	}
	if paths.ShoalPath != filepath.Join(dir, "shoal.db") {
		t.Fatalf("ShoalPath=%q", paths.ShoalPath)
	}
	if paths.TelemetryPath != MemoryTelemetryURI {
		t.Fatalf("TelemetryPath=%q, want %q", paths.TelemetryPath, MemoryTelemetryURI)
	}
	if !paths.TelemetryMemory {
		t.Fatal("switch telemetry should be memory")
	}
}

func TestResolvePathsRejectsInvalidInput(t *testing.T) {
	if _, err := ResolvePaths(Layout{}); err == nil {
		t.Fatal("expected empty data dir error")
	}
	if _, err := ResolvePaths(Layout{DataDir: t.TempDir(), StorageProfile: "nfs"}); err == nil {
		t.Fatal("expected invalid profile error")
	}
}

func TestOpenLayoutStandardCreatesBothFiles(t *testing.T) {
	dir := t.TempDir()
	pair, err := OpenLayout(t.Context(), Layout{DataDir: dir, StorageProfile: "standard"})
	if err != nil {
		t.Fatalf("OpenLayout: %v", err)
	}
	defer pair.Close()
	if _, err := os.Stat(filepath.Join(dir, "shoal.db")); err != nil {
		t.Fatalf("shoal.db: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "telemetry.db")); err != nil {
		t.Fatalf("telemetry.db: %v", err)
	}
	if pair.Shoal.Kind() != KindShoal || pair.Telemetry.Kind() != KindTelemetry {
		t.Fatal("unexpected database kinds")
	}
	if pair.Shoal.Path() != filepath.Join(dir, "shoal.db") {
		t.Fatalf("Shoal.Path=%q", pair.Shoal.Path())
	}
	if pair.Telemetry.Path() != filepath.Join(dir, "telemetry.db") {
		t.Fatalf("Telemetry.Path=%q", pair.Telemetry.Path())
	}
}

func TestOpenLayoutRestrictsDBFileModes(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("windows does not expose unix 0600 permission bits")
	}
	dir := t.TempDir()
	pair, err := OpenLayout(t.Context(), Layout{DataDir: dir, StorageProfile: "standard"})
	if err != nil {
		t.Fatalf("OpenLayout: %v", err)
	}
	defer pair.Close()

	for _, name := range []string{"shoal.db", "shoal.db-wal", "shoal.db-shm", "telemetry.db", "telemetry.db-wal", "telemetry.db-shm"} {
		path := filepath.Join(dir, name)
		info, err := os.Stat(path)
		if err != nil {
			t.Fatalf("stat %s: %v", name, err)
		}
		if perm := info.Mode().Perm(); perm != 0o600 {
			t.Fatalf("%s mode %o, want 0600", name, perm)
		}
	}
}

func TestOpenLayoutSwitchKeepsTelemetryInMemory(t *testing.T) {
	dir := t.TempDir()
	pair, err := OpenLayout(t.Context(), Layout{DataDir: dir, StorageProfile: "switch"})
	if err != nil {
		t.Fatalf("OpenLayout: %v", err)
	}
	defer pair.Close()
	if _, err := os.Stat(filepath.Join(dir, "shoal.db")); err != nil {
		t.Fatalf("shoal.db: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "telemetry.db")); !os.IsNotExist(err) {
		t.Fatalf("switch profile wrote telemetry.db: %v", err)
	}
	if !pair.Telemetry.Memory() {
		t.Fatal("expected in-memory telemetry")
	}
}
