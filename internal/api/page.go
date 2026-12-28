// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"net/http"
	"strconv"
	"strings"

	"github.com/mattcburns/shoal/internal/common/sqlite"
)

func parsePageLimit(r *http.Request) (int, error) {
	raw := strings.TrimSpace(r.URL.Query().Get("limit"))
	if raw == "" {
		return sqlite.ClampPageLimit(0, sqlite.DefaultPageLimit), nil
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n <= 0 {
		return 0, errInvalidLimit
	}
	return sqlite.ClampPageLimit(n, sqlite.DefaultPageLimit), nil
}

func parseCursor(r *http.Request) (string, error) {
	raw := strings.TrimSpace(r.URL.Query().Get("cursor"))
	if raw == "" {
		return "", nil
	}
	if _, err := sqlite.DecodeCursor(raw); err != nil {
		return "", errInvalidCursor
	}
	return raw, nil
}

var (
	errInvalidLimit  = errString("limit must be > 0")
	errInvalidCursor = errString("invalid cursor")
)

type errString string

func (e errString) Error() string { return string(e) }

func writePageError(w http.ResponseWriter, err error) {
	writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error(), "code": "validation_error"})
}
