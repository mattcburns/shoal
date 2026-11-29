// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"fmt"
	"net/http"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
)

// Process-wide counters (stdlib only; Prometheus text exposition).
var (
	metricHTTPRequests atomic.Uint64
	metricJobsStarted  atomic.Uint64
	metricJobsCancel   atomic.Uint64
)

// MetricsSnapshot is a point-in-time view for tests.
type MetricsSnapshot struct {
	HTTPRequests uint64
	JobsStarted  uint64
	JobsCancel   uint64
}

// SnapshotMetrics returns current counter values.
func SnapshotMetrics() MetricsSnapshot {
	return MetricsSnapshot{
		HTTPRequests: metricHTTPRequests.Load(),
		JobsStarted:  metricJobsStarted.Load(),
		JobsCancel:   metricJobsCancel.Load(),
	}
}

// ResetMetricsForTest zeroes counters (tests only).
func ResetMetricsForTest() {
	metricHTTPRequests.Store(0)
	metricJobsStarted.Store(0)
	metricJobsCancel.Store(0)
}

func (s *Server) handleMetrics(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	var b strings.Builder
	b.WriteString("# HELP shoal_http_requests_total Total HTTP requests handled by the API server.\n")
	b.WriteString("# TYPE shoal_http_requests_total counter\n")
	fmt.Fprintf(&b, "shoal_http_requests_total %d\n", metricHTTPRequests.Load())
	b.WriteString("# HELP shoal_jobs_started_total Jobs leased via POST /v1/agent/jobs.\n")
	b.WriteString("# TYPE shoal_jobs_started_total counter\n")
	fmt.Fprintf(&b, "shoal_jobs_started_total %d\n", metricJobsStarted.Load())
	b.WriteString("# HELP shoal_jobs_cancel_total Job cancel requests accepted via POST /v1/agent/jobs/{id}/cancel.\n")
	b.WriteString("# TYPE shoal_jobs_cancel_total counter\n")
	fmt.Fprintf(&b, "shoal_jobs_cancel_total %d\n", metricJobsCancel.Load())

	drainingVal := 0
	activeJobs := 0
	var cacheBytes int64
	if s.primitives != nil {
		if s.primitives.IsDraining() {
			drainingVal = 1
		}
		activeJobs = s.primitives.ActiveJobCount()
		if bs := s.primitives.Blobs(); bs != nil {
			cacheBytes = bs.CacheBytes()
		}
	}
	b.WriteString("# HELP shoal_draining Whether the server is in graceful drain mode (1=draining, 0=normal).\n")
	b.WriteString("# TYPE shoal_draining gauge\n")
	fmt.Fprintf(&b, "shoal_draining %d\n", drainingVal)
	b.WriteString("# HELP shoal_agent_jobs_active Currently active or paused agent jobs holding a device lease.\n")
	b.WriteString("# TYPE shoal_agent_jobs_active gauge\n")
	fmt.Fprintf(&b, "shoal_agent_jobs_active %d\n", activeJobs)
	b.WriteString("# HELP shoal_blob_cache_bytes Total bytes occupied by cached disk blobs.\n")
	b.WriteString("# TYPE shoal_blob_cache_bytes gauge\n")
	fmt.Fprintf(&b, "shoal_blob_cache_bytes %d\n", cacheBytes)
	b.WriteString("# HELP go_goroutines Number of goroutines that currently exist.\n")
	b.WriteString("# TYPE go_goroutines gauge\n")
	fmt.Fprintf(&b, "go_goroutines %d\n", runtime.NumGoroutine())
	_, _ = w.Write([]byte(b.String()))
}

type statusRecorder struct {
	http.ResponseWriter
	code int
}

func (r *statusRecorder) WriteHeader(code int) {
	r.code = code
	r.ResponseWriter.WriteHeader(code)
}

func withHTTPMetrics(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec := &statusRecorder{ResponseWriter: w, code: http.StatusOK}
		next.ServeHTTP(rec, r)
		metricHTTPRequests.Add(1)
		// Touch path/code so labels can be added later without changing the metric name.
		_ = r.Method
		_ = strconv.Itoa(rec.code)
	})
}
