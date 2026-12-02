// Global Live Event Firehose (#/events): history + real-time long-poll stream with filters.

import { el, clear, fmtTime } from "../dom.js";
import { apiFetch } from "../api.js";
import { eventStream } from "../events.js";

const MAX_EVENTS = 300;

export function mountEvents(container) {
  let destroyed = false;
  let paused = false;
  let filterDevice = "";
  let filterJob = "";
  let filterType = "";
  let events = [];

  const errorBox = el("div", { className: "error-banner hidden" });
  const countBadge = el("span", { className: "badge badge-muted", text: "0 events" });
  const tableWrap = el("div", { className: "table-wrap" });

  const devInput = el("input", {
    className: "input mono",
    placeholder: "Filter device_id…",
    onInput: (e) => {
      filterDevice = e.target.value.trim().toLowerCase();
      render();
    },
  });

  const jobInput = el("input", {
    className: "input mono",
    placeholder: "Filter job_id…",
    onInput: (e) => {
      filterJob = e.target.value.trim().toLowerCase();
      render();
    },
  });

  const typeInput = el("input", {
    className: "input mono",
    placeholder: "Filter type (e.g. guest.)…",
    onInput: (e) => {
      filterType = e.target.value.trim().toLowerCase();
      render();
    },
  });

  const pauseBtn = el("button", {
    className: "btn btn-sm",
    type: "button",
    text: "Pause",
    onClick: () => {
      paused = !paused;
      pauseBtn.textContent = paused ? "Resume" : "Pause";
    },
  });

  clear(container);
  container.appendChild(
    el(
      "div",
      { className: "page-header" },
      el(
        "div",
        null,
        el("h1", { className: "page-title", text: "Live Event Stream" }),
        el("p", { className: "page-subtitle", text: "Causal sequence-ordered kernel events across all devices and jobs." })
      ),
      el("div", { className: "toolbar" }, devInput, jobInput, typeInput, pauseBtn)
    )
  );
  container.appendChild(errorBox);
  container.appendChild(
    el(
      "div",
      { className: "panel" },
      el("div", { className: "panel-header" }, el("h2", { className: "panel-title" }, "Events", countBadge)),
      tableWrap
    )
  );

  function matches(ev) {
    if (filterDevice && !String(ev.device_id || "").toLowerCase().includes(filterDevice)) return false;
    if (filterJob && !String(ev.job_id || "").toLowerCase().includes(filterJob)) return false;
    if (filterType && !String(ev.type || "").toLowerCase().includes(filterType)) return false;
    return true;
  }

  function render() {
    clear(tableWrap);
    const visible = events.filter(matches).reverse();
    countBadge.textContent = `${visible.length} events`;

    if (visible.length === 0) {
      tableWrap.appendChild(el("div", { className: "empty-state", text: "No matching events." }));
      return;
    }

    const tbody = el("tbody");
    for (const ev of visible) {
      const sevCls = ev.severity === "error" || ev.severity === "critical"
        ? "badge-err"
        : ev.severity === "warn"
          ? "badge-warn"
          : "badge-muted";

      const detailTr = el(
        "tr",
        { className: "hidden" },
        el("td", { colSpan: "6", className: "event-row-detail", text: JSON.stringify(ev, null, 2) })
      );

      const jobLink = ev.job_id
        ? el("a", {
            href: `#/jobs/${encodeURIComponent(ev.job_id)}`,
            className: "mono",
            text: ev.job_id.slice(0, 14),
            onClick: (e) => e.stopPropagation(),
          })
        : el("span", { className: "muted", text: "—" });

      const row = el(
        "tr",
        {
          style: "cursor:pointer;",
          title: "Click to inspect event JSON",
          onClick: () => detailTr.classList.toggle("hidden"),
        },
        el("td", { className: "muted mono", text: `#${ev.seq}` }),
        el("td", { className: "muted mono", text: fmtTime(ev.ts) }),
        el("td", null, el("span", { className: `badge ${sevCls} mono`, text: ev.type || "event" })),
        el("td", { className: "mono", text: ev.device_id || "—" }),
        el("td", null, jobLink),
        el("td", { text: ev.summary || "" })
      );

      tbody.appendChild(row);
      tbody.appendChild(detailTr);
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
            el("th", { text: "Seq" }),
            el("th", { text: "Time" }),
            el("th", { text: "Type" }),
            el("th", { text: "Device" }),
            el("th", { text: "Job" }),
            el("th", { text: "Summary" })
          )
        ),
        tbody
      )
    );
  }

  async function loadHistory() {
    errorBox.classList.add("hidden");
    try {
      const res = await apiFetch("/v1/events/history?limit=100");
      if (destroyed) return;
      events = Array.isArray(res && res.events) ? res.events.slice(-MAX_EVENTS) : [];
      if (res && typeof res.latest_seq === "number") {
        eventStream.start(res.latest_seq);
      }
      render();
    } catch (err) {
      if (destroyed) return;
      errorBox.textContent = `Failed to load event history: ${err.message}`;
      errorBox.classList.remove("hidden");
    }
  }

  const unsub = eventStream.subscribe((ev) => {
    if (paused || destroyed) return;
    if (events.some((e) => e.seq === ev.seq)) return;
    events.push(ev);
    if (events.length > MAX_EVENTS) events.shift();
    render();
  });

  loadHistory();

  return () => {
    destroyed = true;
    unsub();
  };
}
