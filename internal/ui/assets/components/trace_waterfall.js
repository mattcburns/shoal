// Pure HTML/CSS W3C Trace Waterfall renderer for GET /v1/agent/jobs/{id}/trace.

import { el, clear, fmtDuration } from "../dom.js";

export function renderTraceWaterfall(container, traceData) {
  clear(container);
  const spans = (traceData && Array.isArray(traceData.spans)) ? traceData.spans : [];

  if (spans.length === 0) {
    container.appendChild(
      el("div", { className: "empty-state", text: "No trace spans recorded in memory for this job." })
    );
    return;
  }

  const parsed = spans
    .map((s) => ({
      ...s,
      startMs: new Date(s.start_time).getTime(),
      endMs: new Date(s.end_time).getTime(),
    }))
    .filter((s) => !Number.isNaN(s.startMs))
    .sort((a, b) => a.startMs - b.startMs);

  if (parsed.length === 0) {
    container.appendChild(el("div", { className: "empty-state", text: "Trace spans have no valid timestamps." }));
    return;
  }

  const minStart = parsed[0].startMs;
  let maxEnd = minStart + 1;
  for (const s of parsed) {
    const end = !Number.isNaN(s.endMs) && s.endMs >= s.startMs ? s.endMs : s.startMs + (s.duration_ms || 0);
    if (end > maxEnd) maxEnd = end;
  }
  const totalSpanMs = Math.max(1, maxEnd - minStart);

  const summary = el(
    "div",
    { className: "muted mono", style: "margin-bottom: 10px; display:flex; justify-content:space-between; flex-wrap:wrap; gap:8px;" },
    el("span", { text: `trace_id: ${traceData.trace_id || "—"}` }),
    el("span", { text: `${parsed.length} spans · total ${fmtDuration(totalSpanMs)}` })
  );

  const list = el("div", { className: "waterfall" });
  let openDetail = null;

  for (const s of parsed) {
    const dur = typeof s.duration_ms === "number" ? s.duration_ms : Math.max(0, (s.endMs || s.startMs) - s.startMs);
    const leftPct = Math.min(100, Math.max(0, ((s.startMs - minStart) / totalSpanMs) * 100));
    const widthPct = Math.min(100 - leftPct, Math.max(0.6, (dur / totalSpanMs) * 100));
    const isErr = String(s.status || "").toUpperCase() === "ERROR";

    const bar = el("div", {
      className: isErr ? "wf-bar wf-bar-err" : "wf-bar",
      style: `left: ${leftPct.toFixed(2)}%; width: ${widthPct.toFixed(2)}%;`,
    });

    const detailNode = el("div", { className: "wf-detail hidden" });
    const row = el(
      "div",
      {
        className: "wf-row",
        title: `${s.name} (${fmtDuration(dur)}) — click for attributes`,
        onClick: () => {
          const isHidden = detailNode.classList.contains("hidden");
          if (openDetail && openDetail !== detailNode) {
            openDetail.classList.add("hidden");
          }
          if (isHidden) {
            const payload = {
              span_id: s.span_id,
              parent_span_id: s.parent_span_id || undefined,
              kind: s.kind,
              status: s.status,
              duration_ms: dur,
              error: s.error || undefined,
              attrs: s.attrs || undefined,
            };
            detailNode.textContent = JSON.stringify(payload, null, 2);
            detailNode.classList.remove("hidden");
            openDetail = detailNode;
          } else {
            detailNode.classList.add("hidden");
            openDetail = null;
          }
        },
      },
      el("div", { className: "wf-name", text: s.name || "(span)" }),
      el("div", { className: "wf-track" }, bar),
      el("div", { className: "wf-dur", text: fmtDuration(dur) })
    );

    list.appendChild(row);
    list.appendChild(detailNode);
  }

  container.appendChild(summary);
  container.appendChild(list);
}
