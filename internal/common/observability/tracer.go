// SPDX-License-Identifier: AGPL-3.0-or-later

// Package observability implements pure-Go (stdlib-only) W3C distributed tracing
// with an always-on in-memory job trace ring and an optional non-blocking
// OTLP/HTTP JSON exporter (/v1/traces) compatible with OpenTelemetry Collector
// and Grafana Tempo.
package observability

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/mattcburns/shoal/internal/common/redact"
)

const (
	// DefaultRingSize bounds how many distinct job traces are kept in RAM (~2 MB).
	DefaultRingSize = 200
	otlpBatchSize   = 256
	otlpFlushPeriod = 5 * time.Second
)

// Span is one recorded timing span for a Kernel operation or shoal-guestd RPC.
type Span struct {
	TraceID      string            `json:"trace_id"`
	SpanID       string            `json:"span_id"`
	ParentSpanID string            `json:"parent_span_id,omitempty"`
	JobID        string            `json:"job_id,omitempty"`
	DeviceID     string            `json:"device_id,omitempty"`
	Name         string            `json:"name"`
	Kind         string            `json:"kind"` // INTERNAL | CLIENT | SERVER
	StartTime    time.Time         `json:"start_time"`
	EndTime      time.Time         `json:"end_time"`
	DurationMS   int64             `json:"duration_ms"`
	Status       string            `json:"status"` // OK | ERROR
	Error        string            `json:"error,omitempty"`
	Attrs        map[string]string `json:"attrs,omitempty"`
}

// ActiveSpan tracks an in-flight span until End is called.
type ActiveSpan struct {
	tracer *Tracer
	span   Span
	ended  bool
}

// SetAttr records a redacted string attribute on the in-flight span.
func (a *ActiveSpan) SetAttr(k, v string) {
	if a == nil || a.ended || strings.TrimSpace(k) == "" {
		return
	}
	if redact.IsSensitiveKey(k) {
		v = "[REDACTED]"
	}
	if a.span.Attrs == nil {
		a.span.Attrs = make(map[string]string)
	}
	a.span.Attrs[k] = v
}

// End finishes the span, stores it in the local ring, and enqueues it for OTLP export.
func (a *ActiveSpan) End(err error) {
	if a == nil || a.ended {
		return
	}
	a.ended = true
	a.span.EndTime = time.Now().UTC()
	a.span.DurationMS = a.span.EndTime.Sub(a.span.StartTime).Milliseconds()
	if err != nil {
		a.span.Status = "ERROR"
		a.span.Error = err.Error()
	} else {
		a.span.Status = "OK"
	}
	a.tracer.record(a.span)
}

// Tracer maintains an in-memory per-job trace ring and an optional OTLP/HTTP exporter.
type Tracer struct {
	serviceVersion string
	endpoint       string
	ringSize       int
	httpClient     *http.Client
	log            *slog.Logger

	mu        sync.RWMutex
	jobOrder  []string
	jobTraces map[string][]Span

	exportCh chan Span
	stopCh   chan struct{}
	doneCh   chan struct{}
}

// NewTracer constructs a Tracer. When otlpEndpoint is empty, spans are stored only
// in the local in-memory ring (zero background network traffic).
func NewTracer(otlpEndpoint string, ringSize int, serviceVersion string, log *slog.Logger) *Tracer {
	if ringSize <= 0 {
		ringSize = DefaultRingSize
	}
	if log == nil {
		log = slog.Default()
	}
	ep := strings.TrimRight(strings.TrimSpace(otlpEndpoint), "/")
	t := &Tracer{
		serviceVersion: serviceVersion,
		endpoint:       ep,
		ringSize:       ringSize,
		httpClient:     &http.Client{Timeout: 5 * time.Second},
		log:            log,
		jobTraces:      make(map[string][]Span),
	}
	if ep != "" {
		t.exportCh = make(chan Span, 1024)
		t.stopCh = make(chan struct{})
		t.doneCh = make(chan struct{})
		go t.exportLoop()
	}
	return t
}

// NewTraceID returns a random 128-bit W3C trace ID (32 lowercase hex chars).
func NewTraceID() string { return randHex(16) }

// NewSpanID returns a random 64-bit W3C span ID (16 lowercase hex chars).
func NewSpanID() string { return randHex(8) }

// StartSpan starts a new timing span bound to traceID/parentSpanID.
func (t *Tracer) StartSpan(traceID, parentSpanID, jobID, deviceID, name, kind string, attrs map[string]string) *ActiveSpan {
	if t == nil {
		return nil
	}
	if traceID == "" {
		traceID = NewTraceID()
	}
	if kind == "" {
		kind = "INTERNAL"
	}
	cleanAttrs := make(map[string]string, len(attrs)+2)
	if jobID != "" {
		cleanAttrs["shoal.job_id"] = jobID
	}
	if deviceID != "" {
		cleanAttrs["shoal.device_id"] = deviceID
	}
	for k, v := range attrs {
		if redact.IsSensitiveKey(k) {
			cleanAttrs[k] = "[REDACTED]"
		} else {
			cleanAttrs[k] = v
		}
	}
	return &ActiveSpan{
		tracer: t,
		span: Span{
			TraceID:      traceID,
			SpanID:       NewSpanID(),
			ParentSpanID: parentSpanID,
			JobID:        jobID,
			DeviceID:     deviceID,
			Name:         name,
			Kind:         kind,
			StartTime:    time.Now().UTC(),
			Attrs:        cleanAttrs,
		},
	}
}

func (t *Tracer) record(sp Span) {
	if sp.JobID != "" {
		t.mu.Lock()
		if _, exists := t.jobTraces[sp.JobID]; !exists {
			t.jobOrder = append(t.jobOrder, sp.JobID)
			for len(t.jobOrder) > t.ringSize {
				evict := t.jobOrder[0]
				t.jobOrder = t.jobOrder[1:]
				delete(t.jobTraces, evict)
			}
		}
		t.jobTraces[sp.JobID] = append(t.jobTraces[sp.JobID], sp)
		t.mu.Unlock()
	}
	if t.exportCh != nil {
		select {
		case t.exportCh <- sp:
		default:
			// Never block bare-metal operations if the OTLP collector is slow or down.
		}
	}
}

// JobTrace returns a copy of all recorded spans for jobID from the local ring.
func (t *Tracer) JobTrace(jobID string) []Span {
	if t == nil || strings.TrimSpace(jobID) == "" {
		return nil
	}
	t.mu.RLock()
	defer t.mu.RUnlock()
	src := t.jobTraces[jobID]
	if len(src) == 0 {
		return []Span{}
	}
	out := make([]Span, len(src))
	copy(out, src)
	return out
}

// Close flushes pending OTLP spans and stops the background exporter goroutine.
func (t *Tracer) Close(ctx context.Context) {
	if t == nil || t.stopCh == nil {
		return
	}
	select {
	case <-t.stopCh:
		return
	default:
		close(t.stopCh)
	}
	select {
	case <-t.doneCh:
	case <-ctx.Done():
	}
}

func (t *Tracer) exportLoop() {
	defer close(t.doneCh)
	ticker := time.NewTicker(otlpFlushPeriod)
	defer ticker.Stop()

	batch := make([]Span, 0, otlpBatchSize)
	flush := func() {
		if len(batch) == 0 {
			return
		}
		t.sendOTLP(batch)
		batch = batch[:0]
	}

	for {
		select {
		case sp := <-t.exportCh:
			batch = append(batch, sp)
			if len(batch) >= otlpBatchSize {
				flush()
			}
		case <-ticker.C:
			flush()
		case <-t.stopCh:
			for {
				select {
				case sp := <-t.exportCh:
					batch = append(batch, sp)
					if len(batch) >= otlpBatchSize {
						flush()
					}
				default:
					flush()
					return
				}
			}
		}
	}
}

func (t *Tracer) sendOTLP(spans []Span) {
	otlpSpans := make([]map[string]any, 0, len(spans))
	for _, sp := range spans {
		attrs := make([]map[string]any, 0, len(sp.Attrs))
		for k, v := range sp.Attrs {
			attrs = append(attrs, map[string]any{
				"key":   k,
				"value": map[string]any{"stringValue": v},
			})
		}
		kindCode := 1 // SPAN_KIND_INTERNAL
		switch strings.ToUpper(sp.Kind) {
		case "SERVER":
			kindCode = 2
		case "CLIENT":
			kindCode = 3
		}
		statusCode := 1 // STATUS_CODE_OK
		if sp.Status == "ERROR" {
			statusCode = 2
		}
		entry := map[string]any{
			"traceId":           sp.TraceID,
			"spanId":            sp.SpanID,
			"name":              sp.Name,
			"kind":              kindCode,
			"startTimeUnixNano": strconv.FormatInt(sp.StartTime.UnixNano(), 10),
			"endTimeUnixNano":   strconv.FormatInt(sp.EndTime.UnixNano(), 10),
			"attributes":        attrs,
			"status": map[string]any{
				"code":    statusCode,
				"message": sp.Error,
			},
		}
		if sp.ParentSpanID != "" {
			entry["parentSpanId"] = sp.ParentSpanID
		}
		otlpSpans = append(otlpSpans, entry)
	}

	payload := map[string]any{
		"resourceSpans": []map[string]any{{
			"resource": map[string]any{
				"attributes": []map[string]any{
					{"key": "service.name", "value": map[string]any{"stringValue": "shoal"}},
					{"key": "service.version", "value": map[string]any{"stringValue": t.serviceVersion}},
				},
			},
			"scopeSpans": []map[string]any{{
				"scope": map[string]any{"name": "shoal.primitives"},
				"spans": otlpSpans,
			}},
		}},
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return
	}
	req, err := http.NewRequest(http.MethodPost, t.endpoint+"/v1/traces", bytes.NewReader(raw))
	if err != nil {
		return
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := t.httpClient.Do(req)
	if err != nil {
		t.log.Debug("otlp export failed", "err", err.Error())
		return
	}
	_ = resp.Body.Close()
}

func randHex(nBytes int) string {
	b := make([]byte, nBytes)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}
