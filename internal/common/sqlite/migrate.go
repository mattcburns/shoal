// SPDX-License-Identifier: AGPL-3.0-or-later

package sqlite

import (
	"context"
	"database/sql"
	"fmt"
)

type migration struct {
	version int
	stmts   []string
}

func migrate(ctx context.Context, db *sql.DB, kind Kind) error {
	steps, err := migrationsFor(kind)
	if err != nil {
		return err
	}
	var current int
	if err := db.QueryRowContext(ctx, "PRAGMA user_version").Scan(&current); err != nil {
		return fmt.Errorf("sqlite: read user_version: %w", err)
	}
	for _, step := range steps {
		if current >= step.version {
			continue
		}
		if err := applyMigration(ctx, db, step); err != nil {
			return err
		}
		current = step.version
	}
	return nil
}

func applyMigration(ctx context.Context, db *sql.DB, step migration) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("sqlite: begin migration %d: %w", step.version, err)
	}
	for _, stmt := range step.stmts {
		if _, err := tx.ExecContext(ctx, stmt); err != nil {
			_ = tx.Rollback()
			return fmt.Errorf("sqlite: migration %d: %w", step.version, err)
		}
	}
	if _, err := tx.ExecContext(ctx, fmt.Sprintf("PRAGMA user_version = %d", step.version)); err != nil {
		_ = tx.Rollback()
		return fmt.Errorf("sqlite: set user_version %d: %w", step.version, err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("sqlite: commit migration %d: %w", step.version, err)
	}
	return nil
}

func migrationsFor(kind Kind) ([]migration, error) {
	switch kind {
	case KindShoal:
		return shoalMigrations, nil
	case KindTelemetry:
		return telemetryMigrations, nil
	default:
		return nil, fmt.Errorf("sqlite: invalid database kind")
	}
}
