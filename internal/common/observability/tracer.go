// SPDX-License-Identifier: AGPL-3.0-or-later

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
	"github.com/mattcburns/shoal/internal/common/tlsutil"
)

const (
	DefaultRingSize = 200
	otlpBatchSize   = 256
	otlpFlushPeriod = 5 * time.Second
)

type Span struct {
	TraceID      string            `json:"trace_id"`
	SpanID       string            `json:"span_id"`
	ParentSpanID string            `json:"parent_span_id,omitempty"`
	JobID        string            `json:"job_id,omitempty"`
	DeviceID     string            `json:"device_id,omitempty"`
	Name         string            `json:"name"`
	Kind         string            `json:"kind"`
	StartTime    time.Time         `json:"start_time"`
	EndTime      time.Time         `json:"end_time"`
	DurationMS   int64             `json:"duration_ms"`
	Status       string            `json:"status"`
	Error        string            `json:"error,omitempty"`
	Attrs        map[string]string `json:"attrs,omitempty"`
}

type ActiveSpan struct {
	tracer *Tracer
	span   Span
	ended  bool
}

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
		httpClient:     newOTLPHTTPClient(tlsutil.PQCModeHybrid, log),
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

func newOTLPHTTPClient(mode tlsutil.PQCMode, log *slog.Logger) *http.Client {
	client := &http.Client{Timeout: 5 * time.Second}
	if baseTr, ok := http.DefaultTransport.(*http.Transport); ok {
		tr := baseTr.Clone()
		if tlsCfg, err := tlsutil.ClientConfig(tlsutil.ClientOptions{
			Surface: "otlp",
			Mode:    mode,
			Logger:  log,
		}); err == nil {
			tr.TLSClientConfig = tlsCfg
			client.Transport = tr
		}
	}
	return client
}

func (t *Tracer) SetTLSPQCMode(mode tlsutil.PQCMode) error {
	if t == nil {
		return nil
	}
	parsed, err := tlsutil.ParsePQCMode(string(mode))
	if err != nil {
		return err
	}
	t.mu.Lock()
	t.httpClient = newOTLPHTTPClient(parsed, t.log)
	t.mu.Unlock()
	return nil
}

func NewTraceID() string { return randHex(16) }

func NewSpanID() string { return randHex(8) }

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
	cleanAttrs := make(map[string]string)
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

func (t *Tracer) RecordCompletedSpan(sp Span) {
	if t == nil {
		return
	}
	if sp.TraceID == "" {
		sp.TraceID = NewTraceID()
	}
	if sp.SpanID == "" {
		sp.SpanID = NewSpanID()
	}
	if sp.Kind == "" {
		sp.Kind = "INTERNAL"
	}
	if sp.Status == "" {
		if sp.Error != "" {
			sp.Status = "ERROR"
		} else {
			sp.Status = "OK"
		}
	}
	cleanAttrs := make(map[string]string, len(sp.Attrs)+2)
	if sp.JobID != "" {
		cleanAttrs["shoal.job_id"] = sp.JobID
	}
	if sp.DeviceID != "" {
		cleanAttrs["shoal.device_id"] = sp.DeviceID
	}
	for k, v := range sp.Attrs {
		if redact.IsSensitiveKey(k) {
			cleanAttrs[k] = "[REDACTED]"
		} else {
			cleanAttrs[k] = v
		}
	}
	sp.Attrs = cleanAttrs
	if sp.DurationMS == 0 && !sp.EndTime.IsZero() && !sp.StartTime.IsZero() {
		sp.DurationMS = sp.EndTime.Sub(sp.StartTime).Milliseconds()
	}
	t.record(sp)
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
		}
	}
}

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
		kindCode := 1
		switch strings.ToUpper(sp.Kind) {
		case "SERVER":
			kindCode = 2
		case "CLIENT":
			kindCode = 3
		}
		statusCode := 1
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
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, t.endpoint+"/v1/traces", bytes.NewReader(raw))
	if err != nil {
		return
	}
	req.Header.Set("Content-Type", "application/json")
	t.mu.RLock()
	hc := t.httpClient
	t.mu.RUnlock()
	resp, err := hc.Do(req)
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
