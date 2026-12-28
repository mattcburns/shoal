// SPDX-License-Identifier: AGPL-3.0-or-later

package sqlite

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const (
	shoalDBFile        = "shoal.db"
	telemetryDBFile    = "telemetry.db"
	profileStandard    = "standard"
	profileSwitch      = "switch"
	MemoryTelemetryURI = memoryTelemetryDSN
)

type Layout struct {
	DataDir        string
	StorageProfile string
	EphemeralDir   string
	BackupDir      string
}

type Paths struct {
	ShoalPath       string
	TelemetryPath   string
	TelemetryMemory bool
}

type Pair struct {
	Shoal     *DB
	Telemetry *DB
	BackupDir string
}

func ResolvePaths(layout Layout) (Paths, error) {
	dataDir := strings.TrimSpace(layout.DataDir)
	if dataDir == "" {
		return Paths{}, fmt.Errorf("sqlite: empty data dir")
	}
	profile := strings.ToLower(strings.TrimSpace(layout.StorageProfile))
	if profile == "" {
		profile = profileStandard
	}
	switch profile {
	case profileStandard, profileSwitch:
	default:
		return Paths{}, fmt.Errorf("sqlite: invalid storage profile %q", layout.StorageProfile)
	}
	absData, err := filepath.Abs(dataDir)
	if err != nil {
		return Paths{}, fmt.Errorf("sqlite: resolve data dir: %w", err)
	}
	paths := Paths{
		ShoalPath: filepath.Join(absData, shoalDBFile),
	}
	if profile == profileSwitch {
		paths.TelemetryPath = MemoryTelemetryURI
		paths.TelemetryMemory = true
		return paths, nil
	}
	telemDir := absData
	if eph := strings.TrimSpace(layout.EphemeralDir); eph != "" {
		absEph, err := filepath.Abs(eph)
		if err != nil {
			return Paths{}, fmt.Errorf("sqlite: resolve ephemeral dir: %w", err)
		}
		telemDir = absEph
	}
	paths.TelemetryPath = filepath.Join(telemDir, telemetryDBFile)
	return paths, nil
}

func OpenLayout(ctx context.Context, layout Layout) (*Pair, error) {
	paths, err := ResolvePaths(layout)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(paths.ShoalPath), 0o700); err != nil {
		return nil, fmt.Errorf("sqlite: mkdir data dir: %w", err)
	}
	if !paths.TelemetryMemory {
		if err := os.MkdirAll(filepath.Dir(paths.TelemetryPath), 0o700); err != nil {
			return nil, fmt.Errorf("sqlite: mkdir telemetry dir: %w", err)
		}
	}
	shoal, err := Open(ctx, Options{Path: paths.ShoalPath, Kind: KindShoal})
	if err != nil {
		return nil, err
	}
	telem, err := Open(ctx, Options{Path: paths.TelemetryPath, Memory: paths.TelemetryMemory, Kind: KindTelemetry})
	if err != nil {
		_ = shoal.Close()
		return nil, err
	}
	backupDir := strings.TrimSpace(layout.BackupDir)
	if backupDir == "" {
		backupDir = filepath.Join(filepath.Dir(paths.ShoalPath), "backups")
	}
	absBackup, err := filepath.Abs(backupDir)
	if err != nil {
		_ = telem.Close()
		_ = shoal.Close()
		return nil, fmt.Errorf("sqlite: resolve backup dir: %w", err)
	}
	return &Pair{Shoal: shoal, Telemetry: telem, BackupDir: absBackup}, nil
}

func (p *Pair) Close() error {
	if p == nil {
		return nil
	}
	var first error
	if p.Telemetry != nil {
		if err := p.Telemetry.Close(); err != nil {
			first = err
		}
		p.Telemetry = nil
	}
	if p.Shoal != nil {
		if err := p.Shoal.Close(); err != nil && first == nil {
			first = err
		}
		p.Shoal = nil
	}
	return first
}

func ensureParentDir(path string) error {
	dir := filepath.Dir(path)
	if dir == "" || dir == "." {
		return nil
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("sqlite: mkdir %s: %w", dir, err)
	}
	return nil
}

func ensureDBFile(path string) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return fmt.Errorf("sqlite: create %s: %w", path, err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("sqlite: close %s: %w", path, err)
	}
	if err := os.Chmod(path, 0o600); err != nil {
		return fmt.Errorf("sqlite: chmod %s: %w", path, err)
	}
	return nil
}

func restrictDBFiles(path string) error {
	for _, p := range []string{path, path + "-wal", path + "-shm"} {
		if err := os.Chmod(p, 0o600); err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return fmt.Errorf("sqlite: chmod %s: %w", p, err)
		}
	}
	return nil
}
