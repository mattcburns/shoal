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
	absRoot, rel, err := confineBackupRel(root, dest)
	if err != nil {
		return err
	}
	if rel == "." {
		return fmt.Errorf("%w: backup destination cannot be root directory", ErrBackupValidation)
	}
	if err := os.MkdirAll(absRoot, 0o700); err != nil {
		return fmt.Errorf("sqlite: mkdir backup root: %w", err)
	}
	evalRoot, err := filepath.EvalSymlinks(absRoot)
	if err != nil {
		return fmt.Errorf("%w: resolve backup root: %w", ErrBackupValidation, err)
	}
	rootDir, err := os.OpenRoot(evalRoot)
	if err != nil {
		return fmt.Errorf("sqlite: open backup root: %w", err)
	}
	defer func() { _ = rootDir.Close() }()

	relParent := filepath.Dir(rel)
	evalParent := evalRoot
	if relParent != "." {
		if err := ensureAncestorInsideRoot(evalRoot, filepath.Join(evalRoot, relParent)); err != nil {
			return err
		}
		if err := rootDir.MkdirAll(relParent, 0o700); err != nil {
			return fmt.Errorf("sqlite: mkdir backup dir: %w", err)
		}
		evalParent, err = filepath.EvalSymlinks(filepath.Join(evalRoot, relParent))
		if err != nil {
			return fmt.Errorf("%w: resolve backup parent: %w", ErrBackupValidation, err)
		}
		if err := pathInsideRoot(evalRoot, evalParent); err != nil {
			return err
		}
	}
	if _, err := rootDir.Lstat(rel); err == nil {
		return fmt.Errorf("%w: backup destination already exists", ErrBackupValidation)
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("sqlite: lstat backup destination: %w", err)
	}
	canonical := filepath.Join(evalParent, filepath.Base(rel))
	if _, err := w.ExecContext(ctx, `VACUUM INTO ?`, canonical); err != nil {
		return fmt.Errorf("sqlite: vacuum into: %w", err)
	}
	if err := rootDir.Chmod(rel, 0o600); err != nil {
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
	absRoot, relDir, err := confineBackupRel(p.BackupDir, destDir)
	if err != nil {
		return BackupResult{}, err
	}
	if err := os.MkdirAll(absRoot, 0o700); err != nil {
		return BackupResult{}, fmt.Errorf("sqlite: mkdir backup root: %w", err)
	}
	evalRoot, err := filepath.EvalSymlinks(absRoot)
	if err != nil {
		return BackupResult{}, fmt.Errorf("%w: resolve backup root: %w", ErrBackupValidation, err)
	}
	rootDir, err := os.OpenRoot(evalRoot)
	if err != nil {
		return BackupResult{}, fmt.Errorf("sqlite: open backup root: %w", err)
	}
	defer func() { _ = rootDir.Close() }()

	evalDest := evalRoot
	if relDir != "." {
		if err := ensureAncestorInsideRoot(evalRoot, filepath.Join(evalRoot, relDir)); err != nil {
			return BackupResult{}, err
		}
		if err := rootDir.MkdirAll(relDir, 0o700); err != nil {
			return BackupResult{}, fmt.Errorf("sqlite: mkdir backup dir: %w", err)
		}
		evalDest, err = filepath.EvalSymlinks(filepath.Join(evalRoot, relDir))
		if err != nil {
			return BackupResult{}, fmt.Errorf("%w: resolve backup destination: %w", ErrBackupValidation, err)
		}
		if err := pathInsideRoot(evalRoot, evalDest); err != nil {
			return BackupResult{}, err
		}
	}
	relShoal := shoalDBFile
	if relDir != "." {
		relShoal = filepath.Join(relDir, shoalDBFile)
	}
	out := BackupResult{ShoalPath: filepath.Join(evalDest, shoalDBFile)}
	if err := p.Shoal.Backup(ctx, relShoal, evalRoot); err != nil {
		return BackupResult{}, err
	}
	if p.Telemetry != nil && !p.Telemetry.Memory() {
		relTel := telemetryDBFile
		if relDir != "." {
			relTel = filepath.Join(relDir, telemetryDBFile)
		}
		out.TelemetryPath = filepath.Join(evalDest, telemetryDBFile)
		if err := p.Telemetry.Backup(ctx, relTel, evalRoot); err != nil {
			_ = rootDir.Remove(relShoal)
			return BackupResult{}, err
		}
	}
	return out, nil
}

func confineBackupRel(root, dest string) (absRoot, rel string, err error) {
	root = strings.TrimSpace(root)
	dest = strings.TrimSpace(dest)
	if root == "" {
		return "", "", fmt.Errorf("%w: empty backup root", ErrBackupValidation)
	}
	if dest == "" {
		return "", "", fmt.Errorf("%w: empty backup destination", ErrBackupValidation)
	}
	if strings.ContainsRune(root, 0) || strings.ContainsRune(dest, 0) {
		return "", "", fmt.Errorf("%w: invalid backup path", ErrBackupValidation)
	}
	absRoot, err = filepath.Abs(root)
	if err != nil {
		return "", "", fmt.Errorf("%w: resolve backup root: %w", ErrBackupValidation, err)
	}
	if filepath.IsAbs(dest) {
		rel, err = filepath.Rel(absRoot, filepath.Clean(dest))
		if err != nil {
			return "", "", fmt.Errorf("%w: backup destination escapes backup dir", ErrBackupValidation)
		}
	} else {
		rel = filepath.Clean(dest)
	}
	if rel != "." && !filepath.IsLocal(rel) {
		return "", "", fmt.Errorf("%w: backup destination escapes backup dir", ErrBackupValidation)
	}
	return absRoot, rel, nil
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
