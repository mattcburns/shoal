// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"log/slog"
	"maps"
	"net/http"
	"strings"
)

const upstreamErrorMessage = "upstream request failed"

func writeUpstreamError(w http.ResponseWriter, log *slog.Logger, msg string, err error, args ...any) {
	if log != nil {
		logArgs := make([]any, 0, len(args)+2)
		logArgs = append(logArgs, "err", err.Error())
		logArgs = append(logArgs, args...)
		log.Error(msg, logArgs...)
	}
	writeJSON(w, http.StatusBadGateway, map[string]any{"error": upstreamErrorMessage})
}

func writeUpstreamErrorBody(w http.ResponseWriter, log *slog.Logger, msg string, err error, extra map[string]any, args ...any) {
	if log != nil {
		logArgs := make([]any, 0, len(args)+2)
		logArgs = append(logArgs, "err", err.Error())
		logArgs = append(logArgs, args...)
		log.Error(msg, logArgs...)
	}
	body := map[string]any{"error": upstreamErrorMessage}
	maps.Copy(body, extra)
	writeJSON(w, http.StatusBadGateway, body)
}

func isNotConfiguredErr(err error) bool {
	if err == nil {
		return false
	}
	return strings.Contains(err.Error(), "not configured")
}
