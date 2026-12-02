// Jobs List (#/jobs) and Live Job Inspector / Agent Watch Mode (#/jobs/:id).

import { el, clear, fmtTime, fmtDateTime, fmtElapsed } from "../dom.js";
import { apiFetch } from "../api.js";
import { eventStream } from "../events.js";
import { renderPlanLedger } from "../components/plan_ledger.js";
import { createConsoleViewer } from "../components/console_viewer.js";
import { renderTraceWaterfall } from "../components/trace_waterfall.js";
import { showConfirmModal, showToast } from "../components/modal.js";

function jobStateBadge(state) {
  const s = String(state || "").toLowerCase();
  const map = {
    active: "badge-accent",
    awaiting_approval: "badge-warn",
    completed: "badge-ok",
    failed: "badge-err",
    canceled: "badge-muted",
  };
  return el("span", { className: `badge ${map[s] || "badge-muted"}`, text: s || "unknown" });
}

export function mountJobsList(container) {
  let destroyed = false;
  let abortCtrl = null;
  let debounceTimer = null;

  const errorBox = el("div", { className: "error-banner hidden" });
  const tableWrap = el("div", { className: "table-wrap" });

  clear(container);
  container.appendChild(
    el(
      "div",
      { className: "page-header" },
      el(
        "div",
        null,
        el("h1", { className: "page-title", text: "Jobs" }),
        el("p", { className: "page-subtitle", text: "Active and historical Primitives Kernel sessions. Click any job for live SOL, plan checkpoints, and trace waterfall." })
      ),
      el(
        "div",
        { className: "toolbar" },
        el("button", { className: "btn btn-sm", type: "button", text: "Refresh", onClick: () => load() })
      )
    )
  );
  container.appendChild(errorBox);
  container.appendChild(
    el(
      "div",
      { className: "panel" },
      el("div", { className: "panel-header" }, el("h2", { className: "panel-title", text: "Kernel Jobs" })),
      tableWrap
    )
  );

  async function load() {
    if (destroyed) return;
    if (abortCtrl) abortCtrl.abort();
    abortCtrl = new AbortController();
    errorBox.classList.add("hidden");
    try {
      const res = await apiFetch("/v1/agent/jobs", { signal: abortCtrl.signal });
      if (destroyed) return;
      const jobs = Array.isArray(res && res.jobs) ? res.jobs : [];
      jobs.sort((a, b) => new Date(b.created_at || 0) - new Date(a.created_at || 0));
      render(jobs);
    } catch (err) {
      if (destroyed || (err && err.name === "AbortError")) return;
      errorBox.textContent = `Failed to load jobs: ${err.message}`;
      errorBox.classList.remove("hidden");
    }
  }

  function render(jobs) {
    clear(tableWrap);
    if (jobs.length === 0) {
      tableWrap.appendChild(el("div", { className: "empty-state", text: "No jobs recorded yet." }));
      return;
    }
    const tbody = el("tbody");
    for (const j of jobs) {
      const flags = el("div", { className: "badge-group" });
      if (j.flash_lock) flags.appendChild(el("span", { className: "badge badge-err", text: "FLASH LOCK" }));
      if (j.hold_state) flags.appendChild(el("span", { className: "badge badge-warn", text: `hold:${j.hold_state}` }));
      if (j.guest_transport) flags.appendChild(el("span", { className: "badge badge-muted", text: j.guest_transport }));

      tbody.appendChild(
        el(
          "tr",
          null,
          el(
            "td",
            null,
            el("a", {
              href: `#/jobs/${encodeURIComponent(j.job_id)}`,
              className: "mono",
              style: "font-weight:600;",
              text: j.job_id,
            })
          ),
          el("td", { className: "mono", text: j.device_id || "—" }),
          el("td", null, jobStateBadge(j.state)),
          el("td", { text: j.intent || "—" }),
          el("td", null, flags),
          el("td", { className: "muted mono", text: fmtElapsed(j.created_at, j.completed_at) }),
          el("td", { className: "muted mono", text: fmtDateTime(j.created_at) })
        )
      );
    }
    tableWrap.appendChild(
      el(
        "table",
        null,
        el(
          "thead",
          null,
          el(
            "tr",
            null,
            el("th", { text: "Job ID" }),
            el("th", { text: "Device" }),
            el("th", { text: "State" }),
            el("th", { text: "Intent" }),
            el("th", { text: "Flags" }),
            el("th", { text: "Duration" }),
            el("th", { text: "Started" })
          )
        ),
        tbody
      )
    );
  }

  const unsub = eventStream.subscribe((ev) => {
    if (ev && ev.type && ev.type.startsWith("job.")) {
      clearTimeout(debounceTimer);
      debounceTimer = setTimeout(load, 500);
    }
  });

  load();
  return () => {
    destroyed = true;
    unsub();
    clearTimeout(debounceTimer);
    if (abortCtrl) abortCtrl.abort();
  };
}

export function mountJobDetail(container, params, ctx) {
  const jobId = params.id;
  let destroyed = false;
  let abortCtrl = null;
  let consoleWidget = null;
  let currentJob = null;
  let debounceTimer = null;
  const jobEvents = [];

  const errorBox = el("div", { className: "error-banner hidden" });
  const headerMount = el("div");
  const planBody = el("div", { className: "panel-body" });
  const consoleMount = el("div");
  const traceBody = el("div", { className: "panel-body" });
  const eventsBody = el("div", { className: "table-wrap" });

  const refreshTraceBtn = el("button", {
    className: "btn btn-sm btn-ghost",
    type: "button",
    text: "Refresh Trace",
    onClick: () => loadTrace(),
  });

  clear(container);
  container.appendChild(headerMount);
  container.appendChild(errorBox);

  const leftCol = el(
    "div",
    null,
    el(
      "div",
      { className: "panel" },
      el("div", { className: "panel-header" }, el("h3", { className: "panel-title", text: "Plan & Verification" })),
      planBody
    ),
    el(
      "div",
      { className: "panel" },
      el("div", { className: "panel-header" }, el("h3", { className: "panel-title", text: "Job Events" })),
      eventsBody
    )
  );

  const rightCol = el(
    "div",
    null,
    consoleMount,
    el(
      "div",
      { className: "panel" },
      el(
        "div",
        { className: "panel-header" },
        el("h3", { className: "panel-title", text: "Trace Waterfall (W3C)" }),
        refreshTraceBtn
      ),
      traceBody
    )
  );

  container.appendChild(el("div", { className: "job-grid" }, leftCol, rightCol));

  function renderHeader(job) {
    clear(headerMount);
    const isActive = job.state === "active" || job.state === "awaiting_approval";
    const badges = el(
      "div",
      { className: "badge-group", style: "margin-top:6px;" },
      jobStateBadge(job.state),
      el("span", { className: "badge badge-muted mono", text: `device: ${job.device_id || "—"}` }),
      job.guest_transport ? el("span", { className: "badge badge-muted", text: `guest: ${job.guest_transport}` }) : null,
      job.flash_lock ? el("span", { className: "badge badge-err", text: "FLASH LOCK" }) : null,
      job.hold_state ? el("span", { className: "badge badge-warn", text: `hold: ${job.hold_state}` }) : null,
      el("span", { className: "badge badge-muted mono", text: `elapsed: ${fmtElapsed(job.created_at, job.completed_at)}` })
    );

    const actions = el(
      "div",
      { className: "toolbar" },
      el("a", { href: "#/jobs", className: "btn btn-sm btn-ghost", text: "← All Jobs" }),
      el("button", { className: "btn btn-sm", type: "button", text: "Refresh", onClick: () => loadAll() })
    );

    if (isActive && !ctx.config.readonly) {
      const cancelBtn = el("button", {
        className: "btn btn-sm btn-danger",
        type: "button",
        text: "Cancel Job",
        disabled: Boolean(job.flash_lock),
        title: job.flash_lock ? "Cannot cancel while flash_lock is active" : "Abort job and release lease",
        onClick: () => {
          showConfirmModal({
            title: `Cancel job ${job.job_id}?`,
            description: "This will abort the active job, run best-effort BMC cleanup, and release the device lease.",
            confirmLabel: "Cancel Job",
            danger: true,
            onConfirm: async () => {
              try {
                await apiFetch(`/v1/agent/jobs/${encodeURIComponent(job.job_id)}/cancel`, {
                  method: "POST",
                  body: { reason: "canceled from web UI" },
                });
                showToast("Job canceled", "ok");
                loadAll();
              } catch (err) {
                showToast(`Cancel failed: ${err.message}`, "err");
              }
            },
          });
        },
      });
      actions.appendChild(cancelBtn);
    }

    headerMount.appendChild(
      el(
        "div",
        { className: "page-header" },
        el(
          "div",
          null,
          el("h1", { className: "page-title mono", text: job.job_id }),
          el("p", { className: "page-subtitle", text: job.intent || "Agentic bare-metal job" }),
          badges
        ),
        actions
      )
    );
  }

  function renderJobEvents() {
    clear(eventsBody);
    if (jobEvents.length === 0) {
      eventsBody.appendChild(el("div", { className: "empty-state", text: "No events recorded for this job yet." }));
      return;
    }
    const tbody = el("tbody");
    // Show most recent 40 events (newest first)
    const slice = jobEvents.slice(-40).reverse();
    for (const ev of slice) {
      const sevCls = ev.severity === "error" || ev.severity === "critical"
        ? "badge-err"
        : ev.severity === "warn"
          ? "badge-warn"
          : "badge-muted";
      tbody.appendChild(
        el(
          "tr",
          null,
          el("td", { className: "muted mono", text: fmtTime(ev.ts) }),
          el("td", null, el("span", { className: `badge ${sevCls} mono`, text: ev.type || "event" })),
          el("td", { text: ev.summary || "" })
        )
      );
    }
    eventsBody.appendChild(
      el(
        "table",
        null,
        el(
          "thead",
          null,
          el("tr", null, el("th", { text: "Time" }), el("th", { text: "Type" }), el("th", { text: "Summary" }))
        ),
        tbody
      )
    );
  }

  async function loadTrace() {
    if (destroyed) return;
    try {
      const tr = await apiFetch(`/v1/agent/jobs/${encodeURIComponent(jobId)}/trace`, { skipAuthPrompt: true });
      if (!destroyed) renderTraceWaterfall(traceBody, tr);
    } catch (err) {
      if (!destroyed) {
        clear(traceBody);
        traceBody.appendChild(el("div", { className: "empty-state", text: `Trace unavailable: ${err.message}` }));
      }
    }
  }

  async function loadJob() {
    if (destroyed) return;
    if (abortCtrl) abortCtrl.abort();
    abortCtrl = new AbortController();
    errorBox.classList.add("hidden");
    try {
      const job = await apiFetch(`/v1/agent/jobs/${encodeURIComponent(jobId)}`, { signal: abortCtrl.signal });
      if (destroyed) return;
      currentJob = job;
      const isActive = job.state === "active" || job.state === "awaiting_approval";
      renderHeader(job);
      renderPlanLedger(planBody, job);
      if (!consoleWidget) {
        consoleWidget = createConsoleViewer(consoleMount, {
          jobId,
          isActive,
          readOnly: ctx.config.readonly,
        });
      } else {
        consoleWidget.setActive(isActive);
      }
    } catch (err) {
      if (destroyed || (err && err.name === "AbortError")) return;
      errorBox.textContent = `Failed to load job ${jobId}: ${err.message}`;
      errorBox.classList.remove("hidden");
    }
  }

  async function loadEventsHistory() {
    if (destroyed) return;
    try {
      const res = await apiFetch(`/v1/events/history?job_id=${encodeURIComponent(jobId)}&limit=100`, {
        skipAuthPrompt: true,
      });
      if (destroyed) return;
      jobEvents.length = 0;
      if (res && Array.isArray(res.events)) {
        jobEvents.push(...res.events);
      }
      renderJobEvents();
    } catch {
      // Ignore if event history is unavailable.
    }
  }

  async function loadAll() {
    await Promise.all([loadJob(), loadTrace(), loadEventsHistory()]);
  }

  const unsub = eventStream.subscribe((ev) => {
    if (!ev || ev.job_id !== jobId) return;
    if (!jobEvents.some((e) => e.seq === ev.seq)) {
      jobEvents.push(ev);
      if (jobEvents.length > 200) jobEvents.shift();
      renderJobEvents();
    }
    clearTimeout(debounceTimer);
    debounceTimer = setTimeout(() => {
      loadJob();
      loadTrace();
    }, 500);
  });

  loadAll();

  return () => {
    destroyed = true;
    unsub();
    clearTimeout(debounceTimer);
    if (abortCtrl) abortCtrl.abort();
    if (consoleWidget) consoleWidget.destroy();
  };
}
