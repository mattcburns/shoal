# Design: Service Self-Observability (Pure-Go OTLP Tracing, Prometheus Metrics & Correlated Logs)

**Status:** Implemented (`internal/common/observability` Pure-Go W3C Tracer + In-Memory Ring + OTLP/HTTP Exporter, `GET /v1/agent/jobs/{id}/trace`, and `internal/api/metrics.go` Prometheus `/metrics`)  
**Related:** [../primitives-kernel.md](../primitives-kernel.md), [primitives-foundation-and-playbooks.md](./primitives-foundation-and-playbooks.md), [resilience-and-failure-modes.md](./resilience-and-failure-modes.md)  
**Scope:** Defining Shoal's **service self-observability** (`internal/common/observability`) — W3C/OTLP distributed tracing across `Kernel` primitives and air-gapped `shoal-guestd` SOL RPCs, low-cardinality Prometheus metrics, trace-correlated `log/slog` logging, and local trace waterfalls — in **100% pure Go stdlib** with zero external `go.mod` dependencies.

---

## 1. Clear Boundary: `eventlog` vs. `telemetry` vs. `observability`

| Subsystem | Audience & Purpose | Storage / Export |
|---|---|---|
| **`internal/common/eventlog`** *(implemented)* | **AI Agents, Scripts & Device Audit History:** Causal domain events (`media.first_byte_read`, `guest.ready`, `verify.assertion_recorded`) consumed via `shoal events {since,wait,history}`. | SQLite `events` in `$SHOAL_DATA_DIR/shoal.db` + 8,192-event RAM ring |
| **`internal/common/telemetry`** *(implemented)* | **Target Hardware Time-Series:** Periodic numeric fan/temp/watt sensor samples and firmware inventory snapshots. | `telemetry.db` (or in-memory SQLite under `SHOAL_STORAGE_PROFILE=switch`) |
| **`internal/common/observability`** *(service health)* | **Platform SREs & Operators:** Timing waterfalls, error-rate alerting, BMC/SOL latency histograms, and Go runtime health. | Pure-Go OTLP/HTTP (`POST /v1/traces`), `GET /metrics`, `slog`, and 200-job RAM trace ring (`GET /v1/agent/jobs/{id}/trace`) |

### Why Pure-Go OTLP/HTTP JSON + Prometheus Text (Zero New `go.mod` Modules)
Importing `go.opentelemetry.io/otel` + `prometheus/client_golang` pulls ~50 transitive `grpc`/`protobuf` modules. Standard **OTLP/HTTP JSON** (`POST http(s)://<collector>:4318/v1/traces` + W3C `traceparent`) and **Prometheus `0.0.4` text exposition** are accepted natively by OpenTelemetry Collector, Grafana Tempo, Jaeger, Honeycomb, and Prometheus in ~400 LOC of Go stdlib.

---

## 2. End-to-End W3C Trace Waterfall Across `Kernel` & Air-Gapped `shoal-guestd`

Every `AgentJob` (whether driven interactively via `shoal` CLI calls or deterministically via `shoal script run`) mints or inherits a persistent 128-bit **`trace_id`** stored on `AgentJob` (`jobs` table in `shoal.db`), linking discrete CLI calls, BMC HTTP `Range` milestones, and in-guest `shoal-guestd` RPCs into **one unbroken trace**:

```text
Trace 4bf92f3577b34da6a3ce929d0e0e4736 (device=shoal-hw-1, job=agjob_3226ea4d1c1c3764)
└── [JOB] agent.job (Provision Ubuntu 24.04 on BOSS boot disk)          (2m 33s, OK)
    ├── [KERNEL] job.start (probeFingerprint -> sushy emulator)          (124ms)
    ├── [KERNEL] blob.fetch (ubuntu-24.04-cloudimg-amd64.raw.gz)         (3ms, local_iso)
    ├── [KERNEL] blob.pull_oci (127.0.0.1:5000/shoal/mock-hw-tool:1.0)   (41ms, cache=hit)
    ├── [KERNEL] guest.boot_live (mnt_0873f459990ada3b.iso)              (18.2s)
    │   ├── [CLIENT] redfish.insert_media + boot_once                    (520ms)
    │   ├── [CLIENT] redfish.power (On)                                  (190ms)
    │   ├── [EVENT]  media.first_byte_read (+195ms) -> 100% (+1.1s)
    │   └── [SOL]    wait_guest_ready                                    (17.4s)
    ├── [GUEST]  guest.exec (lsblk -J -b ...)                            (140ms wire / 7ms guest)
    ├── [GUEST]  guest.exec (container=hw_tool.tar)                      (890ms wire / 744ms guest)
    ├── [GUEST]  guest.stream_image (/dev/sda, 3.75 GiB)                 (12.8s wire / 12.6s guest)
    ├── [GUEST]  verify.inband (5/5 checks passed)                       (95ms)
    ├── [KERNEL] media.eject + redfish.reset (ForceRestart)              (310ms)
    ├── [SOL]    console.expect ("hw-node-01 login:")                    (37.1s)
    └── [VERIFY] verify.boot_evidence + verify.bmc_hygiene -> complete   (270ms)
```

### Dual Export: Optional OTLP/HTTP Collector + Built-In Local Ring Buffer
- **External OTLP/HTTP (`SHOAL_OTLP_ENDPOINT`):** Background non-blocking batcher flushing every `5s` / `256` spans to `<endpoint>/v1/traces` (never blocks bare-metal operations if the collector is down).
- **Always-On In-Memory Ring (`SHOAL_TRACE_RING_SIZE=200`, ~2 MB RAM):** Exposes `GET /v1/agent/jobs/{id}/trace` directly over HTTP/CLI even on standalone air-gapped `shoal serve` deployments with no external Grafana/Tempo stack.

---

## 3. Low-Cardinality Prometheus Metrics (`GET /metrics`)

Metric labels strictly avoid high-cardinality values (never `device_id`, `job_id`, `bmc_ip`, or URLs):

- **Fleet & Lease Kernel:** `shoal_devices_by_state{state}`, `shoal_devices_maintenance_mode`, `shoal_devices_cleanup_pending` *(alert if >0)*, `shoal_draining`, `shoal_agent_jobs_active`, `shoal_agent_jobs_total{outcome}`, `shoal_script_runs_total{script,outcome}`, `shoal_script_duration_seconds{script,outcome}`.
- **VirtualISO & Blob/OCI Cache:** `shoal_virtual_isos_active`, `shoal_iso_bytes_served_total{kind}`, `shoal_iso_requests_total{kind,method,status_class}`, `shoal_blob_cache_bytes`, `shoal_blob_pulls_total{outcome}`, `shoal_oci_pulls_total{outcome}`.
- **Redfish & Full-Duplex SOL (`shoal-guestd`):** `shoal_redfish_requests_total{op,vendor,outcome}`, `shoal_redfish_request_duration_seconds{op,vendor}`, `shoal_sol_sessions_active{kind}`, `shoal_sol_reconnects_total`, `shoal_sol_nack_retransmits_total` *(live UART line-quality gauge!)*.
- **HTTP API & Go Runtime:** `shoal_http_requests_total{method,route,status_class}` (`http.Request.Pattern`), `go_goroutines`, `go_memstats_heap_inuse_bytes`, `process_uptime_seconds`.

---

## 4. Correlated `slog`, Redaction & Opt-In `pprof`

- **`slog` Context Enrichment (`SHOAL_LOG_FORMAT=text|json`):** Automatically attaches `trace_id`, `span_id`, `job_id`, and `device_id` from `context.Context` so Loki/journald logs jump straight to traces.
- **Zero Secrets in Spans/Logs:** All span attributes, events, and logs pass through `internal/common/redact` (stripping credentials, `{{secret:...}}` expansions, and presigned URL query strings).
- **Opt-In Auth-Gated Profiling (`SHOAL_PPROF_ENABLED=true`, default `false`):** Mounts `/debug/pprof/*` behind `SHOAL_API_TOKEN` Bearer auth (or loopback-only) for live goroutine/heap inspection.
