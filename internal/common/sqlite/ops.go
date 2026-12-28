// SPDX-License-Identifier: AGPL-3.0-or-later

package sqlite

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

func (d *DB) Checkpoint(ctx context.Context) error {
	if d == nil || d.writer == nil {
		return fmt.Errorf("sqlite: database is closed")
	}
	if d.memory {
		return nil
	}
	if _, err := d.writer.ExecContext(ctx, "PRAGMA wal_checkpoint(TRUNCATE)"); err != nil {
		return fmt.Errorf("sqlite: wal_checkpoint: %w", err)
	}
	return restrictDBFiles(d.path)
}

func (d *DB) IncrementalVacuum(ctx context.Context) error {
	if d == nil || d.writer == nil {
		return fmt.Errorf("sqlite: database is closed")
	}
	if _, err := d.writer.ExecContext(ctx, "PRAGMA incremental_vacuum"); err != nil {
		return fmt.Errorf("sqlite: incremental_vacuum: %w", err)
	}
	if !d.memory {
		return restrictDBFiles(d.path)
	}
	return nil
}

func (d *DB) Compact(ctx context.Context) error {
	if err := d.Checkpoint(ctx); err != nil {
		return err
	}
	return d.IncrementalVacuum(ctx)
}

func (d *DB) Backup(ctx context.Context, dest string) error {
	if d == nil || d.writer == nil {
		return fmt.Errorf("sqlite: database is closed")
	}
	dest = strings.TrimSpace(dest)
	if dest == "" {
		return fmt.Errorf("sqlite: empty backup destination")
	}
	abs, err := filepath.Abs(dest)
	if err != nil {
		return fmt.Errorf("sqlite: resolve backup path: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(abs), 0o700); err != nil {
		return fmt.Errorf("sqlite: mkdir backup dir: %w", err)
	}
	if _, err := os.Stat(abs); err == nil {
		return fmt.Errorf("sqlite: backup destination already exists")
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("sqlite: stat backup destination: %w", err)
	}
	if _, err := d.writer.ExecContext(ctx, `VACUUM INTO ?`, abs); err != nil {
		return fmt.Errorf("sqlite: vacuum into: %w", err)
	}
	if err := os.Chmod(abs, 0o600); err != nil {
		return fmt.Errorf("sqlite: chmod backup: %w", err)
	}
	return nil
}

type BackupResult struct {
	ShoalPath     string `json:"shoal_path"`
	TelemetryPath string `json:"telemetry_path,omitempty"`
}

func (p *Pair) Backup(ctx context.Context, destDir string) (BackupResult, error) {
	if p == nil || p.Shoal == nil {
		return BackupResult{}, fmt.Errorf("sqlite: database pair is closed")
	}
	destDir = strings.TrimSpace(destDir)
	if destDir == "" {
		return BackupResult{}, fmt.Errorf("sqlite: empty backup destination")
	}
	abs, err := filepath.Abs(destDir)
	if err != nil {
		return BackupResult{}, fmt.Errorf("sqlite: resolve backup dir: %w", err)
	}
	if err := os.MkdirAll(abs, 0o700); err != nil {
		return BackupResult{}, fmt.Errorf("sqlite: mkdir backup dir: %w", err)
	}
	out := BackupResult{ShoalPath: filepath.Join(abs, shoalDBFile)}
	if err := p.Shoal.Backup(ctx, out.ShoalPath); err != nil {
		return BackupResult{}, err
	}
	if p.Telemetry != nil && !p.Telemetry.Memory() {
		out.TelemetryPath = filepath.Join(abs, telemetryDBFile)
		if err := p.Telemetry.Backup(ctx, out.TelemetryPath); err != nil {
			return BackupResult{}, err
		}
	}
	return out, nil
}

func (p *Pair) Compact(ctx context.Context) error {
	if p == nil {
		return nil
	}
	if p.Shoal != nil {
		if err := p.Shoal.Compact(ctx); err != nil {
			return err
		}
	}
	if p.Telemetry != nil {
		if err := p.Telemetry.Compact(ctx); err != nil {
			return err
		}
	}
	return nil
}
