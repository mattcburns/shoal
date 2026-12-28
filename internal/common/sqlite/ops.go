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

func (d *DB) Backup(ctx context.Context, dest, root string) error {
	if d == nil || d.writer == nil {
		return fmt.Errorf("sqlite: database is closed")
	}
	abs, err := confineBackupPath(root, dest)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(abs), 0o700); err != nil {
		return fmt.Errorf("sqlite: mkdir backup dir: %w", err)
	}
	if err := rejectEscapedBackupPath(root, abs); err != nil {
		return err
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
	abs, err := confineBackupPath(p.BackupDir, destDir)
	if err != nil {
		return BackupResult{}, err
	}
	if err := os.MkdirAll(p.BackupDir, 0o700); err != nil {
		return BackupResult{}, fmt.Errorf("sqlite: mkdir backup root: %w", err)
	}
	if err := os.MkdirAll(abs, 0o700); err != nil {
		return BackupResult{}, fmt.Errorf("sqlite: mkdir backup dir: %w", err)
	}
	if err := rejectEscapedBackupPath(p.BackupDir, abs); err != nil {
		return BackupResult{}, err
	}
	out := BackupResult{ShoalPath: filepath.Join(abs, shoalDBFile)}
	if err := p.Shoal.Backup(ctx, out.ShoalPath, p.BackupDir); err != nil {
		return BackupResult{}, err
	}
	if p.Telemetry != nil && !p.Telemetry.Memory() {
		out.TelemetryPath = filepath.Join(abs, telemetryDBFile)
		if err := p.Telemetry.Backup(ctx, out.TelemetryPath, p.BackupDir); err != nil {
			return BackupResult{}, err
		}
	}
	return out, nil
}

func confineBackupPath(root, dest string) (string, error) {
	root = strings.TrimSpace(root)
	dest = strings.TrimSpace(dest)
	if root == "" {
		return "", fmt.Errorf("sqlite: empty backup root")
	}
	if dest == "" {
		return "", fmt.Errorf("sqlite: empty backup destination")
	}
	if strings.ContainsRune(root, 0) || strings.ContainsRune(dest, 0) {
		return "", fmt.Errorf("sqlite: invalid backup path")
	}
	if strings.Contains(dest, "..") {
		return "", fmt.Errorf("sqlite: backup destination escapes backup dir")
	}
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return "", fmt.Errorf("sqlite: resolve backup root: %w", err)
	}
	rel := dest
	if filepath.IsAbs(dest) {
		rel, err = filepath.Rel(absRoot, filepath.Clean(dest))
		if err != nil {
			return "", fmt.Errorf("sqlite: backup destination escapes backup dir")
		}
	}
	if rel != "." && !filepath.IsLocal(rel) {
		return "", fmt.Errorf("sqlite: backup destination escapes backup dir")
	}
	if rel == "." {
		return absRoot, nil
	}
	return filepath.Join(absRoot, rel), nil
}

func rejectEscapedBackupPath(root, dest string) error {
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return fmt.Errorf("sqlite: resolve backup root: %w", err)
	}
	evalRoot, err := filepath.EvalSymlinks(absRoot)
	if err != nil {
		return fmt.Errorf("sqlite: resolve backup root: %w", err)
	}
	evalDest, err := filepath.EvalSymlinks(dest)
	if err != nil {
		if os.IsNotExist(err) {
			return pathInsideRoot(absRoot, dest)
		}
		return fmt.Errorf("sqlite: resolve backup destination: %w", err)
	}
	return pathInsideRoot(evalRoot, evalDest)
}

func pathInsideRoot(root, dest string) error {
	rel, err := filepath.Rel(root, dest)
	if err != nil {
		return fmt.Errorf("sqlite: backup destination escapes backup dir")
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) || filepath.IsAbs(rel) {
		return fmt.Errorf("sqlite: backup destination escapes backup dir")
	}
	return nil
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
