// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"errors"
	"log/slog"
	"maps"
	"net/http"

	"github.com/mattcburns/shoal/internal/common/auth"
	"github.com/mattcburns/shoal/internal/common/blobstore"
	"github.com/mattcburns/shoal/internal/common/directory"
	"github.com/mattcburns/shoal/internal/common/observability"
	"github.com/mattcburns/shoal/internal/common/redact"
	"github.com/mattcburns/shoal/internal/common/redfish"
	"github.com/mattcburns/shoal/internal/common/redfish/profiles"
	"github.com/mattcburns/shoal/internal/common/secrets"
	"github.com/mattcburns/shoal/internal/common/sqlite"
	"github.com/mattcburns/shoal/internal/observe"
	"github.com/mattcburns/shoal/internal/primitives"
	"github.com/mattcburns/shoal/internal/primitives/attest"
	"github.com/mattcburns/shoal/internal/primitives/bundle"
	"github.com/mattcburns/shoal/internal/primitives/guidance"
	"github.com/mattcburns/shoal/internal/primitives/sanitize"
	"github.com/mattcburns/shoal/internal/primitives/script"
	"github.com/mattcburns/shoal/internal/primitives/trustbundle"
)

const upstreamErrorMessage = "upstream request failed"

var ErrNotConfigured = errors.New("service not configured")

type ErrorEnvelope struct {
	Code      string         `json:"code"`
	Error     string         `json:"error"`
	Retryable bool           `json:"retryable,omitempty"`
	TraceID   string         `json:"trace_id,omitempty"`
	Details   map[string]any `json:"details,omitempty"`
	Hint      string         `json:"hint,omitempty"`
}

func requestTraceID(r *http.Request) string {
	if r == nil {
		return ""
	}
	if f := observability.LogFieldsFromContext(r.Context()); f.TraceID != "" {
		return f.TraceID
	}
	if tid, _, ok := observability.ParseTraceparent(r.Header.Get("traceparent")); ok {
		return tid
	}
	return ""
}

func writeErrorEnvelope(w http.ResponseWriter, r *http.Request, status int, env ErrorEnvelope) {
	if env.Code == "" {
		env.Code = "error"
	}
	env.Error = redact.Text(env.Error)
	if env.TraceID == "" {
		env.TraceID = requestTraceID(r)
	}
	if env.Hint != "" {
		env.Hint = redact.Text(env.Hint)
	}
	writeJSON(w, status, env)
}

func writeError(w http.ResponseWriter, status int, code, msg string) {
	writeErrorEnvelope(w, nil, status, ErrorEnvelope{
		Code:  code,
		Error: msg,
	})
}

func mapErrorToHTTP(err error) (status int, env ErrorEnvelope) {
	var httpErr *redfish.HTTPError
	hasRF := errors.As(err, &httpErr)

	switch {
	case errors.Is(err, sqlite.ErrInvalidCursor),
		errors.Is(err, primitives.ErrValidation),
		errors.Is(err, bundle.ErrValidation),
		errors.Is(err, profiles.ErrValidation),
		errors.Is(err, auth.ErrValidation),
		errors.Is(err, script.ErrValidation),
		errors.Is(err, attest.ErrValidation),
		errors.Is(err, trustbundle.ErrValidation),
		errors.Is(err, sqlite.ErrBackupValidation):
		return http.StatusBadRequest, ErrorEnvelope{Code: "validation_error", Error: err.Error()}
	case errors.Is(err, primitives.ErrUnauthorized),
		errors.Is(err, auth.ErrUnauthorized):
		return http.StatusUnauthorized, ErrorEnvelope{Code: "unauthorized", Error: err.Error()}
	case errors.Is(err, primitives.ErrPolicyBlocked),
		errors.Is(err, auth.ErrForbidden),
		errors.Is(err, profiles.ErrBuiltinReadOnly),
		errors.Is(err, guidance.ErrBundleReadOnly),
		errors.Is(err, script.ErrBuiltinReadOnly),
		errors.Is(err, auth.ErrBuiltinReadOnly):
		return http.StatusForbidden, ErrorEnvelope{Code: "policy_blocked", Error: err.Error()}
	case errors.Is(err, primitives.ErrNotFound),
		errors.Is(err, directory.ErrNotFound),
		errors.Is(err, bundle.ErrNotFound),
		errors.Is(err, profiles.ErrNotFound),
		errors.Is(err, guidance.ErrNotFound),
		errors.Is(err, script.ErrNotFound),
		errors.Is(err, auth.ErrNotFound),
		errors.Is(err, secrets.ErrNotFound),
		errors.Is(err, attest.ErrNotFound),
		errors.Is(err, sanitize.ErrNotFound),
		errors.Is(err, trustbundle.ErrNotFound):
		return http.StatusNotFound, ErrorEnvelope{Code: "not_found", Error: err.Error()}
	case errors.Is(err, primitives.ErrLeaseConflict):
		return http.StatusConflict, ErrorEnvelope{Code: "lease_conflict", Error: err.Error()}
	case errors.Is(err, primitives.ErrFlashLocked):
		return http.StatusConflict, ErrorEnvelope{Code: "flash_lock_active", Error: err.Error(), Retryable: true}
	case errors.Is(err, bundle.ErrIncompatible):
		return http.StatusConflict, ErrorEnvelope{Code: "incompatible", Error: err.Error()}
	case errors.Is(err, profiles.ErrBundleReadOnly),
		errors.Is(err, blobstore.ErrBlobPinned):
		return http.StatusConflict, ErrorEnvelope{Code: "conflict", Error: err.Error()}
	case errors.Is(err, blobstore.ErrBlobTooLarge):
		return http.StatusRequestEntityTooLarge, ErrorEnvelope{Code: "payload_too_large", Error: err.Error()}
	case errors.Is(err, primitives.ErrAdmissionLimited):
		return http.StatusTooManyRequests, ErrorEnvelope{Code: "admission_limited", Error: err.Error(), Retryable: true}
	case errors.Is(err, secrets.ErrReadOnly):
		return http.StatusNotImplemented, ErrorEnvelope{Code: "read_only", Error: err.Error()}
	case errors.Is(err, primitives.ErrHardware), hasRF:
		env = ErrorEnvelope{
			Code:      "hardware_error",
			Error:     err.Error(),
			Retryable: true,
		}
		if hasRF {
			env.Retryable = httpErr.Retryable()
			details := map[string]any{"status_code": httpErr.StatusCode}
			if httpErr.MessageID != "" {
				details["message_id"] = httpErr.MessageID
			}
			env.Details = details
			if httpErr.Resolution != "" {
				env.Hint = httpErr.Resolution
			}
		}
		return http.StatusBadGateway, env
	case errors.Is(err, primitives.ErrDraining):
		return http.StatusServiceUnavailable, ErrorEnvelope{Code: "draining", Error: err.Error(), Retryable: true}
	case errors.Is(err, ErrNotConfigured),
		errors.Is(err, observe.ErrNotConfigured):
		return http.StatusServiceUnavailable, ErrorEnvelope{Code: "not_configured", Error: err.Error(), Retryable: true}
	case errors.Is(err, primitives.ErrTimeout),
		errors.Is(err, context.DeadlineExceeded):
		return http.StatusGatewayTimeout, ErrorEnvelope{Code: "timeout", Error: err.Error(), Retryable: true}
	default:
		return http.StatusInternalServerError, ErrorEnvelope{Code: "internal_error", Error: "internal server error"}
	}
}

func writeAPIError(w http.ResponseWriter, r *http.Request, log *slog.Logger, err error) {
	status, env := mapErrorToHTTP(err)
	env.TraceID = requestTraceID(r)
	if status == http.StatusServiceUnavailable && env.Code == "draining" {
		w.Header().Set("Retry-After", "30")
	}
	if status == http.StatusInternalServerError {
		if log == nil {
			log = slog.Default()
		}
		args := []any{"err", redact.Text(err.Error())}
		if env.TraceID != "" {
			args = append(args, "trace_id", env.TraceID)
		}
		log.Error("internal api error", args...)
	}
	writeErrorEnvelope(w, r, status, env)
}

func writeUpstreamError(w http.ResponseWriter, log *slog.Logger, msg string, err error, args ...any) {
	if log != nil {
		logArgs := make([]any, 0, len(args)+2)
		logArgs = append(logArgs, "err", redact.Text(err.Error()))
		logArgs = append(logArgs, args...)
		log.Error(msg, logArgs...)
	}
	env := ErrorEnvelope{
		Code:      "upstream_error",
		Error:     upstreamErrorMessage,
		Retryable: true,
	}
	if httpErr, ok := errors.AsType[*redfish.HTTPError](err); ok {
		env.Retryable = httpErr.Retryable()
		details := map[string]any{"status_code": httpErr.StatusCode}
		if httpErr.MessageID != "" {
			details["message_id"] = httpErr.MessageID
		}
		env.Details = details
		if httpErr.Resolution != "" {
			env.Hint = httpErr.Resolution
		}
	}
	writeErrorEnvelope(w, nil, http.StatusBadGateway, env)
}

func writeUpstreamErrorBody(w http.ResponseWriter, log *slog.Logger, msg string, err error, extra map[string]any, args ...any) {
	if log != nil {
		logArgs := make([]any, 0, len(args)+2)
		logArgs = append(logArgs, "err", redact.Text(err.Error()))
		logArgs = append(logArgs, args...)
		log.Error(msg, logArgs...)
	}
	body := map[string]any{
		"code":      "upstream_error",
		"error":     upstreamErrorMessage,
		"retryable": true,
	}
	maps.Copy(body, extra)
	writeJSON(w, http.StatusBadGateway, body)
}
