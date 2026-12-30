// SPDX-License-Identifier: AGPL-3.0-or-later

package observability

import (
	"context"
	"encoding/hex"
	"log/slog"
	"strings"
)

type LogFields struct {
	TraceID  string
	SpanID   string
	JobID    string
	DeviceID string
}

type logFieldsKey struct{}

func WithLogFields(ctx context.Context, f LogFields) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	cur := LogFieldsFromContext(ctx)
	if v := strings.TrimSpace(f.TraceID); v != "" {
		cur.TraceID = v
	}
	if v := strings.TrimSpace(f.SpanID); v != "" {
		cur.SpanID = v
	}
	if v := strings.TrimSpace(f.JobID); v != "" {
		cur.JobID = v
	}
	if v := strings.TrimSpace(f.DeviceID); v != "" {
		cur.DeviceID = v
	}
	return context.WithValue(ctx, logFieldsKey{}, cur)
}

func LogFieldsFromContext(ctx context.Context) LogFields {
	if ctx == nil {
		return LogFields{}
	}
	f, _ := ctx.Value(logFieldsKey{}).(LogFields)
	return f
}

type contextHandler struct {
	inner slog.Handler
}

func NewContextHandler(inner slog.Handler) slog.Handler {
	if inner == nil {
		return nil
	}
	return &contextHandler{inner: inner}
}

func (h *contextHandler) Enabled(ctx context.Context, level slog.Level) bool {
	return h.inner.Enabled(ctx, level)
}

func (h *contextHandler) Handle(ctx context.Context, rec slog.Record) error {
	f := LogFieldsFromContext(ctx)
	if f.TraceID != "" || f.SpanID != "" || f.JobID != "" || f.DeviceID != "" {
		rec = rec.Clone()
		if f.TraceID != "" {
			rec.AddAttrs(slog.String("trace_id", f.TraceID))
		}
		if f.SpanID != "" {
			rec.AddAttrs(slog.String("span_id", f.SpanID))
		}
		if f.JobID != "" {
			rec.AddAttrs(slog.String("job_id", f.JobID))
		}
		if f.DeviceID != "" {
			rec.AddAttrs(slog.String("device_id", f.DeviceID))
		}
	}
	return h.inner.Handle(ctx, rec)
}

func (h *contextHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return &contextHandler{inner: h.inner.WithAttrs(attrs)}
}

func (h *contextHandler) WithGroup(name string) slog.Handler {
	return &contextHandler{inner: h.inner.WithGroup(name)}
}

func ParseTraceparent(header string) (traceID, parentSpanID string, ok bool) {
	parts := strings.Split(strings.TrimSpace(header), "-")
	if len(parts) != 4 {
		return "", "", false
	}
	ver := strings.ToLower(parts[0])
	if len(ver) != 2 || ver == "ff" {
		return "", "", false
	}
	if _, err := hex.DecodeString(ver); err != nil {
		return "", "", false
	}
	tid := strings.ToLower(parts[1])
	psid := strings.ToLower(parts[2])
	flags := strings.ToLower(parts[3])
	if len(tid) != 32 || len(psid) != 16 || len(flags) != 2 {
		return "", "", false
	}
	if isAllZeroHex(tid) || isAllZeroHex(psid) {
		return "", "", false
	}
	if _, err := hex.DecodeString(tid); err != nil {
		return "", "", false
	}
	if _, err := hex.DecodeString(psid); err != nil {
		return "", "", false
	}
	if _, err := hex.DecodeString(flags); err != nil {
		return "", "", false
	}
	return tid, psid, true
}

func isAllZeroHex(s string) bool {
	for i := range len(s) {
		if s[i] != '0' {
			return false
		}
	}
	return true
}
