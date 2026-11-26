# Design: Application Self-Observability (Tracing, Metrics, Correlated Logs & Diagnostics)

**Status:** Approved — Aligned with Architecture Suite  
**Related:** [virtual-iso-overlay.md](./virtual-iso-overlay.md), [lifecycle-workflows.md](./lifecycle-workflows.md), [firmware-and-config.md](./firmware-and-config.md), [artifact-delivery.md](./artifact-delivery.md), [resilience-and-failure-modes.md](./resilience-and-failure-modes.md)  
**Scope:** Defining Shoal's **own service observability** — distributed/workflow tracing (including reconstructing in-guest `shoal-agent` spans over SOL!), Prometheus metrics, trace-correlated `log/slog` logging, and built-in local trace/pprof diagnostics — implemented in **100% pure Go standard library** with zero new external `go.mod` dependencies.

---

## 1. Naming & Scope Boundary (`observability` vs. `telemetry`)

Shoal already has `internal/common/telemetry`, which stores **target bare-metal hardware telemetry** (BMC SEL events, thermal/power sensors, firmware inventory, and `SHOAL|1|...` job logs).

To avoid conflating hardware telemetry with Shoal's own process health, all service self-observability lives in a separate **`internal/common/observability`** package:

| Package | What It Observes | Consumers |
|---|---|---|
| `internal/common/telemetry` *(exists)* | **Managed bare-metal servers** (SEL, fans/temps/watts, firmware, SOL markers) | `/v1/devices/{id}/*`, `/ui/*` |
| `internal/common/observability` *(new)* | **The `shoal` service itself** (traces, Prometheus metrics, `slog` correlation, runtime health) | OpenTelemetry Collector / Tempo / Jaeger, Prometheus, Grafana, Loki/ELK, `/v1/jobs/{id}/trace` |

### Why Pure-Go OTLP/HTTP + Prometheus Text Instead of Full OTel SDK?
Importing `go.opentelemetry.io/otel` + `prometheus/client_golang` pulls in ~50 transitive modules (`grpc`, `protobuf`, etc.), violating Shoal's strict `golang.org/x/crypto`-only dependency rule.
- **OTLP/HTTP JSON (`POST http(s)://<collector>:4318/v1/traces`)** and **W3C `traceparent`** are first-class OpenTelemetry standards accepted natively by OpenTelemetry Collector, Grafana Tempo, Jaeger, Honeycomb, Datadog, and Arize — and take **~250 LOC of Go stdlib** (`net/http`, `encoding/json`, `crypto/rand`).
- **Prometheus text exposition (`0.0.4` on `GET /metrics`)** for counters, gauges, histograms, and Go `runtime/metrics` takes **~200 LOC of Go stdlib** (extending existing [`internal/api/metrics.go`](../../internal/api/metrics.go)).

---

## 2. Distributed & Cross-Boundary Bare-Metal Tracing

### 2.1 End-to-End Trace Model (Including Air-Gapped `shoal-agent`!)
A bare-metal workflow starts as an HTTP call, runs asynchronously for 5–30 minutes across background goroutines and reboots, and executes steps inside an air-gapped Linux live image (`shoal-agent`) with **zero guest network**.

Shoal produces **one unbroken W3C trace** across the entire lifecycle — including in-guest `shoal-agent` steps reconstructed from SOL markers:

```text
Trace 4bf92f3577b34da6a3ce929d0e0e4736 (device=PROLIANT-01, job=8f3a..., workflow=deploy-windows-cloudbase)
├── [HTTP] POST /v1/devices/{id}/actions/deploy                         (12ms, 201 Created)
└── [INTERNAL] workflow.run (deploy-windows-cloudbase)                  (6m 14s, OK)
    ├── [CLIENT] artifact.ensure (windows-2022-cloudbase.raw.gz)        (42s, cache=miss, bytes=5.1GB)
    ├── [CLIENT] oci.pull (registry.local/shoal/ssacli:1.0)             (1.8s, cache=hit)
    ├── [INTERNAL] virtualiso.build (engine=live_agent)                 (4ms, extents=9)
    ├── [INTERNAL] workflow.stage (0: deploy-windows, engine=live_agent)(5m 28s)
    │   ├── [CLIENT] redfish.insert_media (vendor=hpe)                  (640ms, 200)
    │   ├── [CLIENT] redfish.set_boot_override (vendor=hpe)             (310ms, 200)
    │   ├── [CLIENT] redfish.power (ForceRestart, vendor=hpe)           (490ms, 200)
    │   ├── [CLIENT] sol.attach (kind=ssh, vendor=hpe)                  (1.2s)
    │   ├── [AGENT] agent.boot (WAITING_SOL -> BOOT)                    (48s)     <-- from SOL!
    │   ├── [AGENT] agent.step (configure-raid, image=ssacli:1.0)       (19s)     <-- from SOL!
    │   ├── [AGENT] agent.step (pick-boot-disk, builtin=select_disk)    (80ms)    <-- from SOL!
    │   ├── [AGENT] agent.step (wipe-disk, builtin=wipe)                (2.1s)    <-- from SOL!
    │   ├── [AGENT] agent.step (write-windows, builtin=image_write)     (4m 05s)  <-- from SOL!
    │   └── [AGENT] agent.step (write-config-2, builtin=config_drive)   (3.4s)    <-- from SOL!
    └── [CLIENT] redfish.cleanup_media_and_boot (vendor=hpe)            (820ms, OK)
```

### 2.2 How Air-Gapped Span Reconstruction Works
1. **Context propagation on the server:**
   - Inbound HTTP requests parse incoming `traceparent` (if an external orchestrator started the trace) or mint a new 128-bit `trace_id`.
   - When `Orchestrator.StartAsync` detaches from the HTTP request context (`context.WithoutCancel`), it **preserves the SpanContext** so the async `workflow.run` span links cleanly as a child of the `trace_id`.
   - Persist `trace_id` on `models.Job` (`jobs.json`) so startup orphan recovery (`ReconcileOrphans`) and `POST /v1/jobs/{id}/cancel` also emit spans under the **same `trace_id`**!
2. **Reconstructing `shoal-agent` spans over SOL:**
   - As `sol.WatchService` parses timestamped `SHOAL|1|<seq>|<ts>|<phase>|<pct>|<state>|<detail>` lines, `Orchestrator` tracks phase/step transitions (`BOOT` → `RAID_CONFIG` → `DISK_SELECT` → `IMAGE_WRITE` → `CONFIG_DRIVE` → `DONE`) and emits synthetic child spans under the active `workflow.stage` span using the marker timestamps and `<detail>` attributes.
   - Zero changes required to the 7-field SOL wire format!
3. **Correlating `/iso/jobs/<job-id>.iso` HTTP `Range` Reads:**
   - Because `/iso/jobs/<job-id>.iso` encodes `<job-id>`, `iso_server.go` looks up the active job's `trace_id` (without creating 100,000 noisy spans — instead aggregating byte counts/request counts as span events/attributes on the stage span, and only recording individual spans on `4xx`/`5xx` or slow I/O errors!).

### 2.3 Dual Export: OTLP/HTTP Push + Built-In Local Ring Buffer
1. **External OTLP/HTTP Exporter (Optional, Env-Configured):**
   - When `SHOAL_OTLP_ENDPOINT` is set (e.g. `http://otel-collector:4318`), a background batcher flushes completed spans every `5s` (or `256` spans) via `POST /v1/traces` (`Content-Type: application/json`), with bounded queue drop on collector outage (observability never blocks or fails provisioning!).
   - Supports `SHOAL_OTLP_HEADERS` (e.g. `Authorization=Bearer ...` for Grafana Cloud / Honeycomb) and `SHOAL_OTLP_INSECURE` / `SHOAL_OTLP_CA_FILE`.
2. **Built-In In-Memory Trace Ring Buffer (Always On, ~2 MB RAM):**
   - Retains the last `N` (default `200`) job traces in memory so operators running a standalone single binary with **no external OTel collector** can still inspect a full waterfall timing breakdown via:
     - **`GET /v1/jobs/{id}/trace`** (JSON span tree for that job)
     - **`GET /v1/debug/traces?limit=50`** (recent slow or failed traces)
     - **Web UI (`/ui/` Job Detail view):** Lightweight server-rendered horizontal timing bar showing exactly where time was spent (artifact pull vs. BIOS boot vs. RAID vs. `image_write` vs. cleanup).

---

## 3. Prometheus Metrics Suite (`GET /metrics`)

Extends [`internal/api/metrics.go`](../../internal/api/metrics.go) with strict **low-cardinality labels** (never `device_id`, `job_id`, `bmc_ip`, or raw URLs in metric labels!).

### 3.1 Fleet, Workflow & Lifecycle Metrics
| Metric | Type | Labels | Why It Matters |
|---|---|---|---|
| `shoal_devices_by_state` | Gauge | `state` (`enroll`..`failed`) | Live fleet inventory breakdown & alerting on stuck transitional states |
| `shoal_devices_maintenance_mode` | Gauge | — | Nodes currently held out of automation |
| `shoal_devices_cleanup_pending` | Gauge | — | **Critical alert:** BMCs with zombie Virtual Media awaiting retry ([resilience](./resilience-and-failure-modes.md) §5) |
| `shoal_draining` | Gauge | — | `1` when service is in Graceful Drain mode, `0` otherwise |
| `shoal_jobs_active` | Gauge | `action`, `engine` | In-flight concurrency & drain readiness |
| `shoal_workflow_runs_total` | Counter | `action`, `workflow`, `outcome` | Success/failure/stall/cancel rates per workflow |
| `shoal_workflow_duration_seconds` | Histogram | `action`, `workflow`, `outcome` | End-to-end bare-metal duration *(buckets: `5s, 15s, 30s, 60s, 180s, 300s, 600s, 1200s, 1800s, 3600s`)* |
| `shoal_stage_duration_seconds` | Histogram | `engine`, `outcome` | Isolates `redfish` vs. `live_agent` vs. `iso_overlay` vs. `static_iso` time |

### 3.2 VirtualISO & Media Streaming Metrics
| Metric | Type | Labels | Why It Matters |
|---|---|---|---|
| `shoal_virtual_isos_active` | Gauge | `engine` | Active RAM-backed VirtualISOs |
| `shoal_iso_bytes_served_total` | Counter | `kind` (`virtual\|static\|cache`) | Real-time MB/s Virtual Media throughput to BMCs |
| `shoal_iso_requests_total` | Counter | `kind`, `method`, `status_class` | Spots BMCs doing excessive tiny Range reads or hitting `404`s |

### 3.3 Redfish BMC & SOL Transport Metrics
| Metric | Type | Labels | Why It Matters |
|---|---|---|---|
| `shoal_redfish_requests_total` | Counter | `op`, `vendor`, `outcome` | Per-vendor (`dell`, `hpe`, `supermicro`, `generic`) Redfish error rates |
| `shoal_redfish_request_duration_seconds` | Histogram | `op`, `vendor` | Spots slow BMCs (`poll`, `insert_media`, `power`, `bios_set`, `firmware_update`) |
| `shoal_sol_sessions_active` | Gauge | `kind`, `vendor` | Active `ssh`, `websocket`, `ipmi`, `tcp` SOL sessions |
| `shoal_sol_reconnects_total` | Counter | `vendor` | Measures transient BMC SOL drops across reboots |
| `shoal_sol_stalls_total` | Counter | `vendor` | Count of jobs killed by the SOL stall watcher |
| `shoal_sol_data_retransmits_total` | Counter | — | Count of `SHOAL_NACK` chunk resends (direct SOL line-quality gauge!) |

### 3.4 Caches, Local Stores, HTTP API & Go Runtime
- **Artifact & OCI Caches:**
  - `shoal_artifact_cache_bytes`, `shoal_artifact_cache_pinned_files`, `shoal_oci_cache_bytes` (gauges)
  - `shoal_artifact_pulls_total{outcome="hit|downloaded|checksum_error|error"}`, `shoal_artifact_pull_bytes_total`
  - `shoal_oci_pulls_total{outcome="hit|downloaded|error"}`
- **Local File Stores (`jobs`, `devices`, `telemetry`, `secrets`):**
  - `shoal_store_writes_total{store, outcome}`, `shoal_store_write_duration_seconds{store}` (catches slow disk/`fsync` stalls)
- **HTTP API:**
  - `shoal_http_requests_total{method, route, status_class}` *(uses Go `http.Request.Pattern` like `"POST /v1/devices/{id}/actions/deploy"`, never raw path!)*
  - `shoal_http_request_duration_seconds{method, route}`
- **AI (when enabled):**
  - `shoal_ai_requests_total{provider, task, outcome}`, `shoal_ai_request_duration_seconds{provider, task}`
- **Go Process / Runtime (via stdlib `runtime/metrics`):**
  - `shoal_build_info{version, commit, go_version}` (constant `1`)
  - `go_goroutines`, `go_memstats_heap_inuse_bytes`, `go_gc_pauses_seconds`, `process_uptime_seconds`

---

## 4. Trace-Correlated Structured Logging (`log/slog`)

Wrap Shoal's root `slog.Handler` with a lightweight `ContextHandler` (~30 LOC):
1. Whenever `slog.InfoContext(ctx, ...)` / `WarnContext` / `ErrorContext` is called, automatically append:
   - `trace_id` and `span_id` (when an active span exists in `ctx`)
   - `job_id` and `device_id` (when bound in `ctx`)
2. Support `SHOAL_LOG_FORMAT=text|json` (default `text` for interactive CLI/dev, `json` recommended for systemd/containers/Loki/ELK so log lines link directly to traces by `trace_id`).
3. **Exemplar-ready:** Include `trace_id` in structured error logs and terminal job logs so operators can jump straight from a failed job counter spike → error log → `GET /v1/jobs/{id}/trace` (or Grafana Tempo).

---

## 5. Runtime Profiling (`pprof`) & Security Guardrails

1. **Strict Secret Redaction Across All Signals:**
   - Span attributes, span events, metric labels, and `slog` fields **never** record BMC passwords, API tokens, `kickstart` contents, `config_drive` payloads, `ignition` configs, or presigned URL query strings (`?X-Amz-Signature=...` is stripped via `url.URL` redaction before recording `http.url`).
2. **`/metrics` Access Control:**
   - Open by default (matching current behavior for Prometheus scraping), with optional `SHOAL_METRICS_AUTH_REQUIRED=true` to require `Authorization: Bearer <SHOAL_API_TOKEN>` in locked-down networks.
3. **Opt-In `pprof` (`SHOAL_PPROF_ENABLED=true`, default `false`):**
   - When enabled, mounts `/debug/pprof/*` **behind `SHOAL_API_TOKEN` auth** (or loopback-only) so operators can capture live CPU, heap, or goroutine profiles if a BMC driver or stream ever leaks goroutines, without exposing `pprof` by default.

---

## 6. Configuration Summary (`SHOAL_*`)

| Env Var | Default | Purpose |
|---|---|---|
| `SHOAL_LOG_FORMAT` | `text` | `text` or `json` (`log/slog` output format, auto-enriched with `trace_id`/`job_id`/`device_id`) |
| `SHOAL_OTLP_ENDPOINT` | *(empty — disabled)* | OTLP/HTTP collector base URL (e.g. `http://otel-collector:4318`; posts to `/v1/traces`) |
| `SHOAL_OTLP_HEADERS` | *(empty)* | Optional comma-separated `k=v` headers (e.g. `Authorization=Bearer ...`) |
| `SHOAL_OTLP_CA_FILE` / `SHOAL_OTLP_INSECURE` | *(empty)* / `false` | Custom CA or lab TLS toggle for OTLP exporter |
| `SHOAL_TRACE_RING_SIZE` | `200` | Number of recent job traces retained in memory for `/v1/jobs/{id}/trace` & `/ui/` |
| `SHOAL_METRICS_AUTH_REQUIRED` | `false` | Require `SHOAL_API_TOKEN` Bearer auth on `GET /metrics` |
| `SHOAL_PPROF_ENABLED` | `false` | Enable authenticated `/debug/pprof/*` endpoints |
