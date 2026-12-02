// PlanLedger & VerificationReceipt renderer for the Job Inspector.

import { el, clear, fmtTime } from "../dom.js";

const STATUS_META = {
  done: { icon: "✓", cls: "badge-ok", color: "var(--ok)" },
  in_progress: { icon: "●", cls: "badge-accent", color: "var(--accent)" },
  failed: { icon: "✕", cls: "badge-err", color: "var(--err)" },
  skipped: { icon: "–", cls: "badge-muted", color: "var(--text-dim)" },
  pending: { icon: "○", cls: "badge-muted", color: "var(--text-muted)" },
};

export function renderPlanLedger(container, job) {
  clear(container);
  const plan = (job && job.plan) || {};
  const tasks = Array.isArray(plan.tasks) ? plan.tasks : [];

  if (plan.pending_approval) {
    const ap = plan.pending_approval;
    container.appendChild(
      el(
        "div",
        { className: "approval-banner" },
        el("strong", { text: "Awaiting Approval: " }),
        el("span", { text: ap.prompt || "Operator confirmation required" }),
        ap.detected_state ? el("div", { className: "muted mono", text: `Detected: ${ap.detected_state}` }) : null
      )
    );
  }

  if (tasks.length === 0) {
    container.appendChild(el("div", { className: "empty-state", text: "No plan tasks recorded yet." }));
  } else {
    const list = el("ul", { className: "plan-list" });
    for (const t of tasks) {
      const m = STATUS_META[t.status] || STATUS_META.pending;
      const icon = el("span", { className: "plan-icon", text: m.icon, style: `color: ${m.color};` });
      const titleRow = el(
        "div",
        { style: "display:flex;align-items:center;gap:6px;flex-wrap:wrap;" },
        el("span", { className: "plan-title", text: t.title || t.id }),
        el("span", { className: `badge ${m.cls}`, text: t.status || "pending" }),
        t.destructive ? el("span", { className: "badge badge-err", text: "destructive" }) : null
      );
      const body = el(
        "div",
        { style: "flex:1;min-width:0;" },
        titleRow,
        t.evidence ? el("div", { className: "plan-evidence", text: t.evidence }) : null
      );
      list.appendChild(el("li", { className: "plan-item" }, icon, body));
    }
    container.appendChild(list);
  }

  // Verification Assertions / Receipt
  const assertions = (job && job.receipt && Array.isArray(job.receipt.assertions) && job.receipt.assertions.length > 0)
    ? job.receipt.assertions
    : (Array.isArray(job && job.assertions) ? job.assertions : []);

  if (assertions.length > 0) {
    const section = el("div", { style: "margin-top: 14px; padding-top: 12px; border-top: 1px solid var(--border);" });
    section.appendChild(
      el(
        "div",
        { style: "font-size:12px;font-weight:600;color:var(--text-muted);text-transform:uppercase;letter-spacing:0.04em;margin-bottom:8px;" },
        job.receipt ? "Verification Receipt" : "Verification Assertions"
      )
    );
    const list = el("ul", { className: "plan-list" });
    for (const a of assertions) {
      const cls = a.passed ? "badge-ok" : "badge-err";
      const icon = a.passed ? "✓" : "✕";
      list.appendChild(
        el(
          "li",
          { className: "plan-item" },
          el("span", { className: "plan-icon", text: icon, style: `color: ${a.passed ? "var(--ok)" : "var(--err)"};` }),
          el(
            "div",
            { style: "flex:1;min-width:0;" },
            el(
              "div",
              { style: "display:flex;align-items:center;gap:6px;flex-wrap:wrap;" },
              el("span", { className: "mono", text: a.scheme || a.id }),
              el("span", { className: `badge ${cls}`, text: a.passed ? "PASS" : "FAIL" }),
              a.checked_at ? el("span", { className: "muted mono", text: fmtTime(a.checked_at) }) : null
            ),
            a.summary ? el("div", { className: "plan-evidence", text: a.summary }) : null
          )
        )
      );
    }
    section.appendChild(list);
    container.appendChild(section);
  }
}
