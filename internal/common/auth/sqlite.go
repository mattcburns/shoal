// SPDX-License-Identifier: AGPL-3.0-or-later

package auth

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"

	"github.com/mattcburns/shoal/internal/common/sqlite"
)

func (s *Store) loadSQLite(ctx context.Context) error {
	if s.db == nil {
		return nil
	}
	if err := loadJSONMap(ctx, s.db.Reader(), `SELECT key_id, data_json FROM auth_keys`, s.keys); err != nil {
		return fmt.Errorf("auth store: load keys: %w", err)
	}
	if err := loadJSONMap(ctx, s.db.Reader(), `SELECT id, data_json FROM auth_roles`, s.roles); err != nil {
		return fmt.Errorf("auth store: load roles: %w", err)
	}
	if err := loadJSONMap(ctx, s.db.Reader(), `SELECT id, data_json FROM auth_oidc_mappings`, s.oidcMappings); err != nil {
		return fmt.Errorf("auth store: load oidc mappings: %w", err)
	}
	return nil
}

func loadJSONMap[T any](ctx context.Context, db *sql.DB, query string, dst map[string]T) error {
	rows, err := db.QueryContext(ctx, query)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var id, raw string
		if err := rows.Scan(&id, &raw); err != nil {
			return err
		}
		var v T
		if err := json.Unmarshal([]byte(raw), &v); err != nil {
			return err
		}
		dst[id] = v
	}
	return rows.Err()
}

func (s *Store) persistTableLocked(ctx context.Context, table string) error {
	if s.db == nil {
		return nil
	}
	tx, err := s.db.Writer().BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	switch table {
	case "auth_keys":
		if _, err := tx.ExecContext(ctx, `DELETE FROM auth_keys`); err != nil {
			_ = tx.Rollback()
			return err
		}
		for id, rec := range s.keys {
			raw, err := json.Marshal(rec)
			if err != nil {
				_ = tx.Rollback()
				return err
			}
			var exp any
			if rec.ExpiresAt != nil {
				exp = sqlite.FormatTimestamp(*rec.ExpiresAt)
			}
			disabled := 0
			if rec.Disabled {
				disabled = 1
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO auth_keys (key_id, disabled, expires_at, data_json) VALUES (?, ?, ?, ?)`, id, disabled, exp, string(raw)); err != nil {
				_ = tx.Rollback()
				return err
			}
		}
	case "auth_roles":
		if _, err := tx.ExecContext(ctx, `DELETE FROM auth_roles`); err != nil {
			_ = tx.Rollback()
			return err
		}
		for id, rec := range s.roles {
			raw, err := json.Marshal(rec)
			if err != nil {
				_ = tx.Rollback()
				return err
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO auth_roles (id, data_json) VALUES (?, ?)`, id, string(raw)); err != nil {
				_ = tx.Rollback()
				return err
			}
		}
	case "auth_oidc_mappings":
		if _, err := tx.ExecContext(ctx, `DELETE FROM auth_oidc_mappings`); err != nil {
			_ = tx.Rollback()
			return err
		}
		for id, rec := range s.oidcMappings {
			raw, err := json.Marshal(rec)
			if err != nil {
				_ = tx.Rollback()
				return err
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO auth_oidc_mappings (id, claim, data_json) VALUES (?, ?, ?)`, id, rec.Claim, string(raw)); err != nil {
				_ = tx.Rollback()
				return err
			}
		}
	default:
		_ = tx.Rollback()
		return fmt.Errorf("auth store: unknown table %s", table)
	}
	return tx.Commit()
}

func (s *Store) persistKeyLastUsed(ctx context.Context, rec APIKeyRecord) {
	if s.db == nil {
		return
	}
	w := s.db.Writer()
	if w == nil {
		return
	}
	raw, err := json.Marshal(rec)
	if err != nil {
		return
	}
	_, _ = w.ExecContext(ctx, `UPDATE auth_keys SET data_json = ? WHERE key_id = ?`, string(raw), rec.KeyID)
}
