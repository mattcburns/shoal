// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/mattcburns/shoal/internal/common/audit"
	"github.com/mattcburns/shoal/internal/common/config"
	"github.com/mattcburns/shoal/internal/common/eventlog"
	"github.com/mattcburns/shoal/internal/common/observability"
	"github.com/mattcburns/shoal/internal/common/redfish"
	"github.com/mattcburns/shoal/internal/common/sqlite"
	"github.com/mattcburns/shoal/internal/primitives"
)

func TestWriteAPIErrorMappingsAndSanitization(t *testing.T) {
	rfErr := &redfish.HTTPError{
		Method:     http.MethodPatch,
		URL:        "https://bmc/redfish/v1/Systems/1",
		StatusCode: http.StatusServiceUnavailable,
		MessageID:  "Base.1.8.ServiceTemporarilyUnavailable",
		Message:    "BMC busy",
		Resolution: "Retry after 30 seconds",
	}

	tests := []struct {
		name          string
		err           error
		wantStatus    int
		wantCode      string
		wantRetryable bool
		wantHint      string
		wantNotSub    string
	}{
		{
			name:       "invalid cursor",
			err:        fmt.Errorf("directory: %w", sqlite.ErrInvalidCursor),
			wantStatus: http.StatusBadRequest,
			wantCode:   "validation_error",
		},
		{
			name:          "admission limited",
			err:           primitives.ErrAdmissionLimited,
			wantStatus:    http.StatusTooManyRequests,
			wantCode:      "admission_limited",
			wantRetryable: true,
		},
		{
			name:          "timeout",
			err:           context.DeadlineExceeded,
			wantStatus:    http.StatusGatewayTimeout,
			wantCode:      "timeout",
			wantRetryable: true,
		},
		{
			name:          "redfish structured error",
			err:           fmt.Errorf("%w: %w", primitives.ErrHardware, rfErr),
			wantStatus:    http.StatusBadGateway,
			wantCode:      "hardware_error",
			wantRetryable: true,
			wantHint:      "Retry after 30 seconds",
		},
		{
			name:       "internal 500 sanitized",
			err:        errors.New("sqlite secret password=supersecret leaked"),
			wantStatus: http.StatusInternalServerError,
			wantCode:   "internal_error",
			wantNotSub: "supersecret",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/v1/test", http.NoBody)
			req = req.WithContext(observability.WithLogFields(req.Context(), observability.LogFields{TraceID: "0123456789abcdef0123456789abcdef"}))
			w := httptest.NewRecorder()
			writeAPIError(w, req, nil, tc.err)
			if w.Code != tc.wantStatus {
				t.Fatalf("status=%d want %d body=%s", w.Code, tc.wantStatus, w.Body.String())
			}
			var env ErrorEnvelope
			if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil {
				t.Fatalf("unmarshal: %v", err)
			}
			if env.Code != tc.wantCode {
				t.Fatalf("code=%q want %q", env.Code, tc.wantCode)
			}
			if env.Retryable != tc.wantRetryable {
				t.Fatalf("retryable=%v want %v", env.Retryable, tc.wantRetryable)
			}
			if env.TraceID != "0123456789abcdef0123456789abcdef" {
				t.Fatalf("trace_id=%q", env.TraceID)
			}
			if tc.wantHint != "" && env.Hint != tc.wantHint {
				t.Fatalf("hint=%q want %q", env.Hint, tc.wantHint)
			}
			if tc.wantNotSub != "" && strings.Contains(w.Body.String(), tc.wantNotSub) {
				t.Fatalf("response leaked %q: %s", tc.wantNotSub, w.Body.String())
			}
		})
	}
}

func TestMCPAuditDecisionOnOperationalVsPolicyErrors(t *testing.T) {
	ev := eventlog.NewMemoryStore(64)
	defer func() { _ = ev.Close() }()
	k, err := primitives.NewKernel(primitives.KernelOptions{
		Events: ev,
	})
	if err != nil {
		t.Fatalf("NewKernel: %v", err)
	}
	aud := audit.NewMemoryStore(64)
	srv := New(config.Config{APIToken: "tok-1"}, nil).
		WithPrimitives(k).
		WithAudit(aud)
	h := srv.Handler()

	call := func(name string, args map[string]any) map[string]any {
		rawArgs, _ := json.Marshal(args)
		body, _ := json.Marshal(map[string]any{
			"jsonrpc": "2.0",
			"id":      1,
			"method":  "tools/call",
			"params":  map[string]any{"name": name, "arguments": json.RawMessage(rawArgs)},
		})
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/mcp", bytes.NewReader(body))
		req.Header.Set("Authorization", "Bearer tok-1")
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		var out map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		return out
	}

	_ = call("job_manage", map[string]any{"action": "status", "job_id": "agjob_missing"})
	recs, err := aud.Query(t.Context(), audit.QueryFilter{Limit: 10})
	if err != nil || len(recs) == 0 {
		t.Fatalf("expected audit record, err=%v len=%d", err, len(recs))
	}
	if recs[0].Decision != audit.DecisionAllow {
		t.Fatalf("expected DecisionAllow for non-auth operational 404 error, got %q", recs[0].Decision)
	}
	if recs[0].StatusCode != http.StatusNotFound {
		t.Fatalf("expected status 404 in audit log, got %d", recs[0].StatusCode)
	}
}
