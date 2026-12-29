// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"fmt"
	"net/http"
	"runtime"
	"sort"
	"strings"
	"sync/atomic"

	"github.com/mattcburns/shoal/internal/common/observability"
	"github.com/mattcburns/shoal/internal/common/tlsutil"
)

var (
	metricHTTPRequests atomic.Uint64
	metricJobsStarted  atomic.Uint64
	metricJobsCancel   atomic.Uint64
)

func ResetMetricsForTest() {
	metricHTTPRequests.Store(0)
	metricJobsStarted.Store(0)
	metricJobsCancel.Store(0)
	observability.ResetMetrics()
}

func (s *Server) handleMetrics(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	var b strings.Builder

	observability.WritePrometheusMetrics(&b)

	b.WriteString("# HELP shoal_jobs_started_total Jobs leased via POST /v1/agent/jobs.\n")
	b.WriteString("# TYPE shoal_jobs_started_total counter\n")
	fmt.Fprintf(&b, "shoal_jobs_started_total %d\n", metricJobsStarted.Load())
	b.WriteString("# HELP shoal_jobs_cancel_total Job cancel requests accepted via POST /v1/agent/jobs/{id}/cancel.\n")
	b.WriteString("# TYPE shoal_jobs_cancel_total counter\n")
	fmt.Fprintf(&b, "shoal_jobs_cancel_total %d\n", metricJobsCancel.Load())

	drainingVal := 0
	activeJobs := 0
	virtualISOs := 0
	var cacheBytes int64
	if s.primitives != nil {
		if s.primitives.IsDraining() {
			drainingVal = 1
		}
		activeJobs = s.primitives.ActiveJobCount()
		virtualISOs = s.primitives.VirtualISOCount()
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
	b.WriteString("# HELP shoal_virtual_isos_active Currently mounted zero-copy VirtualISOs.\n")
	b.WriteString("# TYPE shoal_virtual_isos_active gauge\n")
	fmt.Fprintf(&b, "shoal_virtual_isos_active %d\n", virtualISOs)
	b.WriteString("# HELP shoal_blob_cache_bytes Total bytes occupied by cached disk blobs.\n")
	b.WriteString("# TYPE shoal_blob_cache_bytes gauge\n")
	fmt.Fprintf(&b, "shoal_blob_cache_bytes %d\n", cacheBytes)

	if s.directory != nil {
		if devs, err := s.directory.ListDevices(r.Context()); err == nil {
			byState := make(map[string]int)
			maintCount := 0
			cleanupCount := 0
			for _, d := range devs {
				st := strings.TrimSpace(string(d.LifecycleState))
				if st == "" {
					st = "unknown"
				}
				byState[st]++
				if d.MaintenanceMode {
					maintCount++
				}
				if d.CleanupPending {
					cleanupCount++
				}
			}
			states := make([]string, 0, len(byState))
			for st := range byState {
				states = append(states, st)
			}
			sort.Strings(states)
			b.WriteString("# HELP shoal_devices_by_state Managed devices grouped by resting lifecycle state.\n")
			b.WriteString("# TYPE shoal_devices_by_state gauge\n")
			for _, st := range states {
				fmt.Fprintf(&b, "shoal_devices_by_state{state=%q} %d\n", st, byState[st])
			}
			b.WriteString("# HELP shoal_devices_maintenance_mode Managed devices currently in maintenance mode.\n")
			b.WriteString("# TYPE shoal_devices_maintenance_mode gauge\n")
			fmt.Fprintf(&b, "shoal_devices_maintenance_mode %d\n", maintCount)
			b.WriteString("# HELP shoal_devices_cleanup_pending Managed devices awaiting BMC cleanup retry.\n")
			b.WriteString("# TYPE shoal_devices_cleanup_pending gauge\n")
			fmt.Fprintf(&b, "shoal_devices_cleanup_pending %d\n", cleanupCount)
		}
	}

	var mem runtime.MemStats
	runtime.ReadMemStats(&mem)
	b.WriteString("# HELP go_goroutines Number of goroutines that currently exist.\n")
	b.WriteString("# TYPE go_goroutines gauge\n")
	fmt.Fprintf(&b, "go_goroutines %d\n", runtime.NumGoroutine())
	b.WriteString("# HELP go_memstats_heap_inuse_bytes Number of heap bytes that are in use.\n")
	b.WriteString("# TYPE go_memstats_heap_inuse_bytes gauge\n")
	fmt.Fprintf(&b, "go_memstats_heap_inuse_bytes %d\n", mem.HeapInuse)
	b.WriteString("# HELP process_uptime_seconds Seconds since the Shoal process started.\n")
	b.WriteString("# TYPE process_uptime_seconds gauge\n")
	fmt.Fprintf(&b, "process_uptime_seconds %.3f\n", observability.ProcessUptimeSeconds())

	hsStats := tlsutil.SnapshotHandshakes()
	if len(hsStats) > 0 {
		b.WriteString("# HELP shoal_tls_handshakes_total TLS handshakes observed by surface, TLS version, and negotiated key exchange group.\n")
		b.WriteString("# TYPE shoal_tls_handshakes_total counter\n")
		for _, st := range hsStats {
			fmt.Fprintf(&b, "shoal_tls_handshakes_total{surface=%q,tls_version=%q,curve_id=%q} %d\n", st.Surface, st.TLSVersion, st.CurveID, st.Count)
		}
	}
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

func routeLabel(r *http.Request) string {
	pat := strings.TrimSpace(r.Pattern)
	if pat != "" {
		if _, rest, ok := strings.Cut(pat, " "); ok && strings.HasPrefix(rest, "/") {
			return rest
		}
		return pat
	}
	if strings.HasPrefix(r.URL.Path, "/iso/") {
		return "/iso/*"
	}
	return "unmatched"
}

func withHTTPMetrics(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if tid, psid, ok := observability.ParseTraceparent(r.Header.Get("traceparent")); ok {
			r = r.WithContext(observability.WithLogFields(r.Context(), observability.LogFields{
				TraceID: tid,
				SpanID:  psid,
			}))
		}
		rec := &statusRecorder{ResponseWriter: w, code: http.StatusOK}
		next.ServeHTTP(rec, r)
		metricHTTPRequests.Add(1)
		observability.IncHTTPRequest(r.Method, routeLabel(r), fmt.Sprintf("%dxx", rec.code/100))
	})
}
