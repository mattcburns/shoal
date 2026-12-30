// SPDX-License-Identifier: AGPL-3.0-or-later

package sqlite

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
)

var ErrInvalidCursor = errors.New("sqlite: invalid cursor")

const (
	TimestampFormat   = "2006-01-02T15:04:05.000000000Z"
	maxCursorTokenLen = 4096
)

func FormatTimestamp(t time.Time) string {
	return t.UTC().Format(TimestampFormat)
}

func ParseTimestamp(s string) (time.Time, error) {
	if t, err := time.Parse(TimestampFormat, s); err == nil {
		return t.UTC(), nil
	}
	if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return t.UTC(), nil
	}
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return time.Time{}, err
	}
	return t.UTC(), nil
}

type Cursor struct {
	Keys []string `json:"k"`
}

func EncodeCursor(keys ...string) (string, error) {
	if len(keys) == 0 {
		return "", fmt.Errorf("sqlite: empty cursor")
	}
	if slices.Contains(keys, "") {
		return "", fmt.Errorf("sqlite: empty cursor key")
	}
	raw, err := json.Marshal(Cursor{Keys: keys})
	if err != nil {
		return "", fmt.Errorf("sqlite: encode cursor: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(raw), nil
}

func DecodeCursor(token string) (Cursor, error) {
	token = strings.TrimSpace(token)
	if token == "" {
		return Cursor{}, fmt.Errorf("%w: empty cursor token", ErrInvalidCursor)
	}
	if len(token) > maxCursorTokenLen {
		return Cursor{}, fmt.Errorf("%w: cursor token too large", ErrInvalidCursor)
	}
	raw, err := base64.RawURLEncoding.DecodeString(token)
	if err != nil {
		return Cursor{}, fmt.Errorf("%w: decode cursor: %w", ErrInvalidCursor, err)
	}
	var cur Cursor
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&cur); err != nil {
		return Cursor{}, fmt.Errorf("%w: parse cursor: %w", ErrInvalidCursor, err)
	}
	if len(cur.Keys) == 0 {
		return Cursor{}, fmt.Errorf("%w: cursor has no keys", ErrInvalidCursor)
	}
	if slices.Contains(cur.Keys, "") {
		return Cursor{}, fmt.Errorf("%w: empty cursor key", ErrInvalidCursor)
	}
	return cur, nil
}

func KeysetPredicate(columns []string, descending bool) (string, error) {
	if len(columns) == 0 {
		return "", fmt.Errorf("sqlite: keyset requires columns")
	}
	for _, col := range columns {
		if !validIdent(col) {
			return "", fmt.Errorf("sqlite: invalid keyset column %q", col)
		}
	}
	op := ">"
	if descending {
		op = "<"
	}
	parts := make([]string, 0, len(columns))
	for i, col := range columns {
		eq := make([]string, 0, i)
		for _, prev := range columns[:i] {
			eq = append(eq, prev+" = ?")
		}
		cmp := col + " " + op + " ?"
		if len(eq) == 0 {
			parts = append(parts, cmp)
			continue
		}
		parts = append(parts, "("+strings.Join(eq, " AND ")+" AND "+cmp+")")
	}
	return "(" + strings.Join(parts, " OR ") + ")", nil
}

func KeysetArgs(keys []string) []any {
	args := make([]any, 0, len(keys)*(len(keys)+1)/2)
	for i, key := range keys {
		for _, prev := range keys[:i] {
			args = append(args, prev)
		}
		args = append(args, key)
	}
	return args
}

func validIdent(name string) bool {
	if name == "" {
		return false
	}
	for i, r := range name {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r == '_' {
			continue
		}
		if i > 0 && r >= '0' && r <= '9' {
			continue
		}
		return false
	}
	return true
}
