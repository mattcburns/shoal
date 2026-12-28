// SPDX-License-Identifier: AGPL-3.0-or-later

package sqlite

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

var ErrBackupValidation = errors.New("sqlite: backup validation error")

func (d *DB) Checkpoint(ctx context.Context) error {
	w := d.Writer()
	if w == nil {
		return fmt.Errorf("sqlite: database is closed")
	}
	if d.memory {
		return nil
	}
	var busy, logPages, checkpointed int
	if err := w.QueryRowContext(ctx, "PRAGMA wal_checkpoint(TRUNCATE)").Scan(&busy, &logPages, &checkpointed); err != nil {
		return fmt.Errorf("sqlite: wal_checkpoint: %w", err)
	}
	return restrictDBFiles(d.path)
}

func (d *DB) IncrementalVacuum(ctx context.Context) error {
	w := d.Writer()
	if w == nil {
		return fmt.Errorf("sqlite: database is closed")
	}
	if _, err := w.ExecContext(ctx, "PRAGMA incremental_vacuum"); err != nil {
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
	w := d.Writer()
	if w == nil {
		return fmt.Errorf("sqlite: database is closed")
	}
	abs, err := confineBackupPath(root, dest)
	if err != nil {
		return err
	}
	absRoot, err := filepath.Abs(strings.TrimSpace(root))
	if err != nil {
		return fmt.Errorf("%w: resolve backup root: %w", ErrBackupValidation, err)
	}
	if err := ensureAncestorInsideRoot(absRoot, filepath.Dir(abs)); err != nil {
		return err
	}
	if err := os.MkdirAll(absRoot, 0o700); err != nil {
		return fmt.Errorf("sqlite: mkdir backup root: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(abs), 0o700); err != nil {
		return fmt.Errorf("sqlite: mkdir backup dir: %w", err)
	}
	evalRoot, err := filepath.EvalSymlinks(absRoot)
	if err != nil {
		return fmt.Errorf("%w: resolve backup root: %w", ErrBackupValidation, err)
	}
	evalParent, err := filepath.EvalSymlinks(filepath.Dir(abs))
	if err != nil {
		return fmt.Errorf("%w: resolve backup parent: %w", ErrBackupValidation, err)
	}
	if err := pathInsideRoot(evalRoot, evalParent); err != nil {
		return err
	}
	canonical := filepath.Join(evalParent, filepath.Base(abs))
	if _, err := os.Lstat(canonical); err == nil {
		return fmt.Errorf("%w: backup destination already exists", ErrBackupValidation)
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("sqlite: lstat backup destination: %w", err)
	}
	if _, err := w.ExecContext(ctx, `VACUUM INTO ?`, canonical); err != nil {
		return fmt.Errorf("sqlite: vacuum into: %w", err)
	}
	if err := os.Chmod(canonical, 0o600); err != nil {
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
	absRoot, err := filepath.Abs(strings.TrimSpace(p.BackupDir))
	if err != nil {
		return BackupResult{}, fmt.Errorf("%w: resolve backup root: %w", ErrBackupValidation, err)
	}
	if err := ensureAncestorInsideRoot(absRoot, abs); err != nil {
		return BackupResult{}, err
	}
	if err := os.MkdirAll(absRoot, 0o700); err != nil {
		return BackupResult{}, fmt.Errorf("sqlite: mkdir backup root: %w", err)
	}
	if err := os.MkdirAll(abs, 0o700); err != nil {
		return BackupResult{}, fmt.Errorf("sqlite: mkdir backup dir: %w", err)
	}
	evalRoot, err := filepath.EvalSymlinks(absRoot)
	if err != nil {
		return BackupResult{}, fmt.Errorf("%w: resolve backup root: %w", ErrBackupValidation, err)
	}
	evalDest, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return BackupResult{}, fmt.Errorf("%w: resolve backup destination: %w", ErrBackupValidation, err)
	}
	if err := pathInsideRoot(evalRoot, evalDest); err != nil {
		return BackupResult{}, err
	}
	out := BackupResult{ShoalPath: filepath.Join(evalDest, shoalDBFile)}
	if err := p.Shoal.Backup(ctx, out.ShoalPath, evalRoot); err != nil {
		return BackupResult{}, err
	}
	if p.Telemetry != nil && !p.Telemetry.Memory() {
		out.TelemetryPath = filepath.Join(evalDest, telemetryDBFile)
		if err := p.Telemetry.Backup(ctx, out.TelemetryPath, evalRoot); err != nil {
			_ = os.Remove(out.ShoalPath)
			return BackupResult{}, err
		}
	}
	return out, nil
}

func confineBackupPath(root, dest string) (string, error) {
	root = strings.TrimSpace(root)
	dest = strings.TrimSpace(dest)
	if root == "" {
		return "", fmt.Errorf("%w: empty backup root", ErrBackupValidation)
	}
	if dest == "" {
		return "", fmt.Errorf("%w: empty backup destination", ErrBackupValidation)
	}
	if strings.ContainsRune(root, 0) || strings.ContainsRune(dest, 0) {
		return "", fmt.Errorf("%w: invalid backup path", ErrBackupValidation)
	}
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return "", fmt.Errorf("%w: resolve backup root: %w", ErrBackupValidation, err)
	}
	rel := dest
	if filepath.IsAbs(dest) {
		rel, err = filepath.Rel(absRoot, filepath.Clean(dest))
		if err != nil {
			return "", fmt.Errorf("%w: backup destination escapes backup dir", ErrBackupValidation)
		}
	}
	if rel != "." && !filepath.IsLocal(rel) {
		return "", fmt.Errorf("%w: backup destination escapes backup dir", ErrBackupValidation)
	}
	if rel == "." {
		return absRoot, nil
	}
	return filepath.Join(absRoot, rel), nil
}

func ensureAncestorInsideRoot(absRoot, target string) error {
	evalRoot, err := filepath.EvalSymlinks(absRoot)
	if err != nil {
		if os.IsNotExist(err) {
			return pathInsideRoot(absRoot, target)
		}
		return fmt.Errorf("%w: resolve backup root: %w", ErrBackupValidation, err)
	}
	cur := filepath.Clean(target)
	for {
		evalCur, err := filepath.EvalSymlinks(cur)
		if err == nil {
			return pathInsideRoot(evalRoot, evalCur)
		}
		if !os.IsNotExist(err) {
			return fmt.Errorf("%w: resolve backup path: %w", ErrBackupValidation, err)
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return fmt.Errorf("%w: backup destination escapes backup dir", ErrBackupValidation)
		}
		cur = parent
	}
}

func pathInsideRoot(root, dest string) error {
	rel, err := filepath.Rel(root, dest)
	if err != nil {
		return fmt.Errorf("%w: backup destination escapes backup dir", ErrBackupValidation)
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) || filepath.IsAbs(rel) {
		return fmt.Errorf("%w: backup destination escapes backup dir", ErrBackupValidation)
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
