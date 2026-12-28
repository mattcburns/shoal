// SPDX-License-Identifier: AGPL-3.0-or-later

package sqlite

const (
	DefaultPageLimit = 50
	MaxPageLimit     = 200
)

func ClampPageLimit(limit, fallback int) int {
	if fallback <= 0 {
		fallback = DefaultPageLimit
	}
	if limit <= 0 {
		limit = fallback
	}
	if limit > MaxPageLimit {
		return MaxPageLimit
	}
	return limit
}

func NextCursor(hasMore bool, keys ...string) (string, error) {
	if !hasMore {
		return "", nil
	}
	return EncodeCursor(keys...)
}
