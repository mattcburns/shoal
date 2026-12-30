// SPDX-License-Identifier: AGPL-3.0-or-later

package observability

import (
	"fmt"
	"io"
	"sort"
	"strconv"
	"sync"
	"sync/atomic"
	"time"
)

var (
	processStartTime     = time.Now()
	scriptDurationBounds = []float64{0.1, 0.5, 1, 5, 15, 30, 60, 180, 600}
	redfishDurBounds     = []float64{0.01, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 15}
)

type httpReqKey struct {
	method      string
	route       string
	statusClass string
}

type scriptKey struct {
	script  string
	outcome string
}

type isoReqKey struct {
	kind        string
	method      string
	statusClass string
}

type redfishKey struct {
	op      string
	vendor  string
	outcome string
}

type redfishDurKey struct {
	op     string
	vendor string
}

type histogram struct {
	bounds  []float64
	buckets []uint64
	count   uint64
	sum     float64
}

func newHistogram(bounds []float64) *histogram {
	return &histogram{
		bounds:  bounds,
		buckets: make([]uint64, len(bounds)),
	}
}

func (h *histogram) observe(v float64) {
	if v < 0 {
		v = 0
	}
	h.count++
	h.sum += v
	for i, b := range h.bounds {
		if v <= b {
			h.buckets[i]++
		}
	}
}

type metricsRegistry struct {
	mu               sync.Mutex
	httpReqs         map[httpReqKey]uint64
	agentJobs        map[string]uint64
	scriptRuns       map[scriptKey]uint64
	scriptDur        map[scriptKey]*histogram
	isoBytes         map[string]uint64
	isoReqs          map[isoReqKey]uint64
	blobPulls        map[string]uint64
	ociPulls         map[string]uint64
	persistErrors    map[string]uint64
	redfishReqs      map[redfishKey]uint64
	redfishDur       map[redfishDurKey]*histogram
	solSessions      map[string]int64
	solReconnects    atomic.Uint64
	solNackRetransmt atomic.Uint64
}

func newMetricsRegistry() *metricsRegistry {
	return &metricsRegistry{
		httpReqs:      make(map[httpReqKey]uint64),
		agentJobs:     make(map[string]uint64),
		scriptRuns:    make(map[scriptKey]uint64),
		scriptDur:     make(map[scriptKey]*histogram),
		isoBytes:      make(map[string]uint64),
		isoReqs:       make(map[isoReqKey]uint64),
		blobPulls:     make(map[string]uint64),
		ociPulls:      make(map[string]uint64),
		persistErrors: make(map[string]uint64),
		redfishReqs:   make(map[redfishKey]uint64),
		redfishDur:    make(map[redfishDurKey]*histogram),
		solSessions:   make(map[string]int64),
	}
}

var defaultMetrics = newMetricsRegistry()

func ResetMetrics() {
	defaultMetrics.mu.Lock()
	clear(defaultMetrics.httpReqs)
	clear(defaultMetrics.agentJobs)
	clear(defaultMetrics.scriptRuns)
	clear(defaultMetrics.scriptDur)
	clear(defaultMetrics.isoBytes)
	clear(defaultMetrics.isoReqs)
	clear(defaultMetrics.blobPulls)
	clear(defaultMetrics.ociPulls)
	clear(defaultMetrics.persistErrors)
	clear(defaultMetrics.redfishReqs)
	clear(defaultMetrics.redfishDur)
	clear(defaultMetrics.solSessions)
	defaultMetrics.mu.Unlock()
	defaultMetrics.solReconnects.Store(0)
	defaultMetrics.solNackRetransmt.Store(0)
}

func ProcessUptimeSeconds() float64 {
	return time.Since(processStartTime).Seconds()
}

func IncHTTPRequest(method, route, statusClass string) {
	defaultMetrics.mu.Lock()
	defaultMetrics.httpReqs[httpReqKey{method: method, route: route, statusClass: statusClass}]++
	defaultMetrics.mu.Unlock()
}

func IncAgentJob(outcome string) {
	if outcome == "" {
		outcome = "unknown"
	}
	defaultMetrics.mu.Lock()
	defaultMetrics.agentJobs[outcome]++
	defaultMetrics.mu.Unlock()
}

func ObserveScriptRun(script, outcome string, d time.Duration) {
	k := scriptKey{script: script, outcome: outcome}
	defaultMetrics.mu.Lock()
	defaultMetrics.scriptRuns[k]++
	h := defaultMetrics.scriptDur[k]
	if h == nil {
		h = newHistogram(scriptDurationBounds)
		defaultMetrics.scriptDur[k] = h
	}
	h.observe(d.Seconds())
	defaultMetrics.mu.Unlock()
}

func AddISOBytesServed(kind string, n uint64) {
	if n == 0 {
		return
	}
	defaultMetrics.mu.Lock()
	defaultMetrics.isoBytes[kind] += n
	defaultMetrics.mu.Unlock()
}

func IncISORequest(kind, method, statusClass string) {
	defaultMetrics.mu.Lock()
	defaultMetrics.isoReqs[isoReqKey{kind: kind, method: method, statusClass: statusClass}]++
	defaultMetrics.mu.Unlock()
}

func IncBlobPull(outcome string) {
	defaultMetrics.mu.Lock()
	defaultMetrics.blobPulls[outcome]++
	defaultMetrics.mu.Unlock()
}

func IncOCIPull(outcome string) {
	defaultMetrics.mu.Lock()
	defaultMetrics.ociPulls[outcome]++
	defaultMetrics.mu.Unlock()
}

func ObserveRedfishRequest(op, vendor, outcome string, d time.Duration) {
	if vendor == "" {
		vendor = "unknown"
	}
	rk := redfishKey{op: op, vendor: vendor, outcome: outcome}
	dk := redfishDurKey{op: op, vendor: vendor}
	defaultMetrics.mu.Lock()
	defaultMetrics.redfishReqs[rk]++
	h := defaultMetrics.redfishDur[dk]
	if h == nil {
		h = newHistogram(redfishDurBounds)
		defaultMetrics.redfishDur[dk] = h
	}
	h.observe(d.Seconds())
	defaultMetrics.mu.Unlock()
}

func AddSOLSession(kind string, delta int64) {
	if kind == "" {
		kind = "sol"
	}
	defaultMetrics.mu.Lock()
	next := max(defaultMetrics.solSessions[kind]+delta, 0)
	defaultMetrics.solSessions[kind] = next
	defaultMetrics.mu.Unlock()
}

func IncSOLReconnect() {
	defaultMetrics.solReconnects.Add(1)
}

func IncSOLNackRetransmit() {
	defaultMetrics.solNackRetransmt.Add(1)
}

func IncPersistenceError(kind string) {
	if kind == "" {
		kind = "unknown"
	}
	defaultMetrics.mu.Lock()
	defaultMetrics.persistErrors[kind]++
	defaultMetrics.mu.Unlock()
}

func WritePrometheusMetrics(w io.Writer) {
	defaultMetrics.mu.Lock()
	httpKeys := make([]httpReqKey, 0, len(defaultMetrics.httpReqs))
	for k := range defaultMetrics.httpReqs {
		httpKeys = append(httpKeys, k)
	}
	sort.Slice(httpKeys, func(i, j int) bool {
		if httpKeys[i].method != httpKeys[j].method {
			return httpKeys[i].method < httpKeys[j].method
		}
		if httpKeys[i].route != httpKeys[j].route {
			return httpKeys[i].route < httpKeys[j].route
		}
		return httpKeys[i].statusClass < httpKeys[j].statusClass
	})
	httpVals := make([]uint64, len(httpKeys))
	for i, k := range httpKeys {
		httpVals[i] = defaultMetrics.httpReqs[k]
	}

	jobKeys := sortedKeys(defaultMetrics.agentJobs)
	jobVals := make([]uint64, len(jobKeys))
	for i, k := range jobKeys {
		jobVals[i] = defaultMetrics.agentJobs[k]
	}

	scriptKeys := make([]scriptKey, 0, len(defaultMetrics.scriptRuns))
	for k := range defaultMetrics.scriptRuns {
		scriptKeys = append(scriptKeys, k)
	}
	sort.Slice(scriptKeys, func(i, j int) bool {
		if scriptKeys[i].script != scriptKeys[j].script {
			return scriptKeys[i].script < scriptKeys[j].script
		}
		return scriptKeys[i].outcome < scriptKeys[j].outcome
	})
	scriptRunVals := make([]uint64, len(scriptKeys))
	scriptHistSnap := make([]histSnap, len(scriptKeys))
	for i, k := range scriptKeys {
		scriptRunVals[i] = defaultMetrics.scriptRuns[k]
		scriptHistSnap[i] = cloneHist(defaultMetrics.scriptDur[k])
	}

	isoByteKeys := sortedKeys(defaultMetrics.isoBytes)
	isoByteVals := make([]uint64, len(isoByteKeys))
	for i, k := range isoByteKeys {
		isoByteVals[i] = defaultMetrics.isoBytes[k]
	}

	isoReqKeys := make([]isoReqKey, 0, len(defaultMetrics.isoReqs))
	for k := range defaultMetrics.isoReqs {
		isoReqKeys = append(isoReqKeys, k)
	}
	sort.Slice(isoReqKeys, func(i, j int) bool {
		if isoReqKeys[i].kind != isoReqKeys[j].kind {
			return isoReqKeys[i].kind < isoReqKeys[j].kind
		}
		if isoReqKeys[i].method != isoReqKeys[j].method {
			return isoReqKeys[i].method < isoReqKeys[j].method
		}
		return isoReqKeys[i].statusClass < isoReqKeys[j].statusClass
	})
	isoReqVals := make([]uint64, len(isoReqKeys))
	for i, k := range isoReqKeys {
		isoReqVals[i] = defaultMetrics.isoReqs[k]
	}

	blobKeys := sortedKeys(defaultMetrics.blobPulls)
	blobVals := make([]uint64, len(blobKeys))
	for i, k := range blobKeys {
		blobVals[i] = defaultMetrics.blobPulls[k]
	}

	ociKeys := sortedKeys(defaultMetrics.ociPulls)
	ociVals := make([]uint64, len(ociKeys))
	for i, k := range ociKeys {
		ociVals[i] = defaultMetrics.ociPulls[k]
	}

	persistErrKeys := sortedKeys(defaultMetrics.persistErrors)
	persistErrVals := make([]uint64, len(persistErrKeys))
	for i, k := range persistErrKeys {
		persistErrVals[i] = defaultMetrics.persistErrors[k]
	}

	rfKeys := make([]redfishKey, 0, len(defaultMetrics.redfishReqs))
	for k := range defaultMetrics.redfishReqs {
		rfKeys = append(rfKeys, k)
	}
	sort.Slice(rfKeys, func(i, j int) bool {
		if rfKeys[i].op != rfKeys[j].op {
			return rfKeys[i].op < rfKeys[j].op
		}
		if rfKeys[i].vendor != rfKeys[j].vendor {
			return rfKeys[i].vendor < rfKeys[j].vendor
		}
		return rfKeys[i].outcome < rfKeys[j].outcome
	})
	rfVals := make([]uint64, len(rfKeys))
	for i, k := range rfKeys {
		rfVals[i] = defaultMetrics.redfishReqs[k]
	}

	rfDurKeys := make([]redfishDurKey, 0, len(defaultMetrics.redfishDur))
	for k := range defaultMetrics.redfishDur {
		rfDurKeys = append(rfDurKeys, k)
	}
	sort.Slice(rfDurKeys, func(i, j int) bool {
		if rfDurKeys[i].op != rfDurKeys[j].op {
			return rfDurKeys[i].op < rfDurKeys[j].op
		}
		return rfDurKeys[i].vendor < rfDurKeys[j].vendor
	})
	rfDurSnaps := make([]histSnap, len(rfDurKeys))
	for i, k := range rfDurKeys {
		rfDurSnaps[i] = cloneHist(defaultMetrics.redfishDur[k])
	}

	solKeys := make([]string, 0, len(defaultMetrics.solSessions))
	for k := range defaultMetrics.solSessions {
		solKeys = append(solKeys, k)
	}
	sort.Strings(solKeys)
	solVals := make([]int64, len(solKeys))
	for i, k := range solKeys {
		solVals[i] = defaultMetrics.solSessions[k]
	}
	defaultMetrics.mu.Unlock()

	_, _ = fmt.Fprintln(w, "# HELP shoal_http_requests_total Total HTTP requests handled by the API server.")
	_, _ = fmt.Fprintln(w, "# TYPE shoal_http_requests_total counter")
	for i, k := range httpKeys {
		_, _ = fmt.Fprintf(w, "shoal_http_requests_total{method=%q,route=%q,status_class=%q} %d\n", k.method, k.route, k.statusClass, httpVals[i])
	}

	_, _ = fmt.Fprintln(w, "# HELP shoal_agent_jobs_total Total agent jobs finished by outcome.")
	_, _ = fmt.Fprintln(w, "# TYPE shoal_agent_jobs_total counter")
	for i, k := range jobKeys {
		_, _ = fmt.Fprintf(w, "shoal_agent_jobs_total{outcome=%q} %d\n", k, jobVals[i])
	}

	_, _ = fmt.Fprintln(w, "# HELP shoal_script_runs_total Total operator script runs by script and outcome.")
	_, _ = fmt.Fprintln(w, "# TYPE shoal_script_runs_total counter")
	for i, k := range scriptKeys {
		_, _ = fmt.Fprintf(w, "shoal_script_runs_total{script=%q,outcome=%q} %d\n", k.script, k.outcome, scriptRunVals[i])
	}

	_, _ = fmt.Fprintln(w, "# HELP shoal_script_duration_seconds Operator script run durations in seconds.")
	_, _ = fmt.Fprintln(w, "# TYPE shoal_script_duration_seconds histogram")
	for i, k := range scriptKeys {
		writeHist(w, "shoal_script_duration_seconds", fmt.Sprintf("script=%q,outcome=%q", k.script, k.outcome), scriptHistSnap[i])
	}

	_, _ = fmt.Fprintln(w, "# HELP shoal_iso_bytes_served_total Total bytes served over /iso/* by asset kind.")
	_, _ = fmt.Fprintln(w, "# TYPE shoal_iso_bytes_served_total counter")
	for i, k := range isoByteKeys {
		_, _ = fmt.Fprintf(w, "shoal_iso_bytes_served_total{kind=%q} %d\n", k, isoByteVals[i])
	}

	_, _ = fmt.Fprintln(w, "# HELP shoal_iso_requests_total Total /iso/* requests by asset kind, method, and status class.")
	_, _ = fmt.Fprintln(w, "# TYPE shoal_iso_requests_total counter")
	for i, k := range isoReqKeys {
		_, _ = fmt.Fprintf(w, "shoal_iso_requests_total{kind=%q,method=%q,status_class=%q} %d\n", k.kind, k.method, k.statusClass, isoReqVals[i])
	}

	_, _ = fmt.Fprintln(w, "# HELP shoal_blob_pulls_total Total blob fetches by outcome.")
	_, _ = fmt.Fprintln(w, "# TYPE shoal_blob_pulls_total counter")
	for i, k := range blobKeys {
		_, _ = fmt.Fprintf(w, "shoal_blob_pulls_total{outcome=%q} %d\n", k, blobVals[i])
	}

	_, _ = fmt.Fprintln(w, "# HELP shoal_oci_pulls_total Total OCI image pulls by outcome.")
	_, _ = fmt.Fprintln(w, "# TYPE shoal_oci_pulls_total counter")
	for i, k := range ociKeys {
		_, _ = fmt.Fprintf(w, "shoal_oci_pulls_total{outcome=%q} %d\n", k, ociVals[i])
	}

	_, _ = fmt.Fprintln(w, "# HELP shoal_internal_persistence_errors_total Total best-effort persistence or event append errors.")
	_, _ = fmt.Fprintln(w, "# TYPE shoal_internal_persistence_errors_total counter")
	for i, k := range persistErrKeys {
		_, _ = fmt.Fprintf(w, "shoal_internal_persistence_errors_total{kind=%q} %d\n", k, persistErrVals[i])
	}

	_, _ = fmt.Fprintln(w, "# HELP shoal_redfish_requests_total Total Redfish kernel operations by op, vendor, and outcome.")
	_, _ = fmt.Fprintln(w, "# TYPE shoal_redfish_requests_total counter")
	for i, k := range rfKeys {
		_, _ = fmt.Fprintf(w, "shoal_redfish_requests_total{op=%q,vendor=%q,outcome=%q} %d\n", k.op, k.vendor, k.outcome, rfVals[i])
	}

	_, _ = fmt.Fprintln(w, "# HELP shoal_redfish_request_duration_seconds Redfish kernel operation durations in seconds.")
	_, _ = fmt.Fprintln(w, "# TYPE shoal_redfish_request_duration_seconds histogram")
	for i, k := range rfDurKeys {
		writeHist(w, "shoal_redfish_request_duration_seconds", fmt.Sprintf("op=%q,vendor=%q", k.op, k.vendor), rfDurSnaps[i])
	}

	_, _ = fmt.Fprintln(w, "# HELP shoal_sol_sessions_active Active SOL sessions by transport kind.")
	_, _ = fmt.Fprintln(w, "# TYPE shoal_sol_sessions_active gauge")
	for i, k := range solKeys {
		_, _ = fmt.Fprintf(w, "shoal_sol_sessions_active{kind=%q} %d\n", k, solVals[i])
	}

	_, _ = fmt.Fprintln(w, "# HELP shoal_sol_reconnects_total Total SOL session reconnects.")
	_, _ = fmt.Fprintln(w, "# TYPE shoal_sol_reconnects_total counter")
	_, _ = fmt.Fprintf(w, "shoal_sol_reconnects_total %d\n", defaultMetrics.solReconnects.Load())

	_, _ = fmt.Fprintln(w, "# HELP shoal_sol_nack_retransmits_total Total SHOAL_NACK retransmit requests emitted.")
	_, _ = fmt.Fprintln(w, "# TYPE shoal_sol_nack_retransmits_total counter")
	_, _ = fmt.Fprintf(w, "shoal_sol_nack_retransmits_total %d\n", defaultMetrics.solNackRetransmt.Load())
}

type histSnap struct {
	bounds  []float64
	buckets []uint64
	count   uint64
	sum     float64
}

func cloneHist(h *histogram) histSnap {
	if h == nil {
		return histSnap{}
	}
	b := make([]uint64, len(h.buckets))
	copy(b, h.buckets)
	return histSnap{bounds: h.bounds, buckets: b, count: h.count, sum: h.sum}
}

func writeHist(w io.Writer, name, labels string, h histSnap) {
	for i, bound := range h.bounds {
		le := strconv.FormatFloat(bound, 'f', -1, 64)
		_, _ = fmt.Fprintf(w, "%s_bucket{%s,le=%q} %d\n", name, labels, le, h.buckets[i])
	}
	_, _ = fmt.Fprintf(w, "%s_bucket{%s,le=\"+Inf\"} %d\n", name, labels, h.count)
	_, _ = fmt.Fprintf(w, "%s_sum{%s} %g\n", name, labels, h.sum)
	_, _ = fmt.Fprintf(w, "%s_count{%s} %d\n", name, labels, h.count)
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
