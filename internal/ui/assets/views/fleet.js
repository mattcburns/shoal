// Fleet Overview (#/fleet): devices, power/lifecycle state, safety-rail badges, active jobs, Poll Now.

import { el, clear, fmtTime } from "../dom.js";
import { apiFetch } from "../api.js";
import { eventStream } from "../events.js";
import { showToast } from "../components/modal.js";

function lifecycleBadge(state) {
  const s = String(state || "unknown").toLowerCase();
  const map = {
    active: "badge-ok",
    available: "badge-accent",
    ready: "badge-accent",
    provisioned: "badge-ok",
    provisioning: "badge-purple",
    rescue: "badge-warn",
    failed: "badge-err",
    manageable: "badge-muted",
    enroll: "badge-muted",
    discovered: "badge-muted",
  };
  return el("span", { className: `badge ${map[s] || "badge-muted"}`, text: s });
}

function powerBadge(power) {
  const p = String(power || "").toLowerCase();
  if (p === "on") return el("span", { className: "badge badge-ok", text: "Power: On" });
  if (p === "off") return el("span", { className: "badge badge-muted", text: "Power: Off" });
  if (!p) return el("span", { className: "muted", text: "—" });
  return el("span", { className: "badge badge-warn", text: `Power: ${power}` });
}

export function mountFleet(container, _params, ctx) {
  let destroyed = false;
  let abortCtrl = null;
  let refreshTimer = null;
  let debounceTimer = null;

  const errorBox = el("div", { className: "error-banner hidden" });
  const statsBox = el("div", { className: "stats-grid" });
  const tableWrap = el("div", { className: "table-wrap" });

  const refreshBtn = el("button", {
    className: "btn btn-sm",
    type: "button",
    text: "Refresh",
    onClick: () => loadData(),
  });

  const header = el(
    "div",
    { className: "page-header" },
    el(
      "div",
      null,
      el("h1", { className: "page-title", text: "Fleet Overview" }),
      el("p", { className: "page-subtitle", text: "Managed bare-metal nodes, safety rails, and active kernel leases." })
    ),
    el("div", { className: "toolbar" }, refreshBtn)
  );

  const panel = el(
    "div",
    { className: "panel" },
    el("div", { className: "panel-header" }, el("h2", { className: "panel-title", text: "Devices" })),
    tableWrap
  );

  clear(container);
  container.appendChild(header);
  container.appendChild(errorBox);
  container.appendChild(statsBox);
  container.appendChild(panel);

  async function loadData() {
    if (destroyed) return;
    if (abortCtrl) abortCtrl.abort();
    abortCtrl = new AbortController();
    const { signal } = abortCtrl;

    errorBox.classList.add("hidden");
    try {
      const [devRes, jobsRes] = await Promise.all([
        apiFetch("/v1/devices", { signal }).catch((err) => {
          if (err.status === 503) return { devices: [], _unavailable: err.message };
          throw err;
        }),
        apiFetch("/v1/agent/jobs", { signal }).catch(() => ({ jobs: [] })),
      ]);
      if (destroyed) return;

      const devices = Array.isArray(devRes && devRes.devices) ? devRes.devices : [];
      const jobs = Array.isArray(jobsRes && jobsRes.jobs) ? jobsRes.jobs : [];

      if (devRes && devRes._unavailable) {
        errorBox.textContent = `Device directory: ${devRes._unavailable}`;
        errorBox.classList.remove("hidden");
      }

      // Map active job per device (match by device_id or name)
      const activeJobByDev = new Map();
      let activeJobCount = 0;
      for (const j of jobs) {
        if (j.state === "active" || j.state === "awaiting_approval") {
          activeJobCount++;
          if (j.device_id) activeJobByDev.set(j.device_id, j);
        }
      }

      // Best-effort status fetch for power state (capped to first 40 devices)
      const statusMap = new Map();
      await Promise.all(
        devices.slice(0, 40).map(async (d) => {
          const key = d.id || d.name;
          if (!key) return;
          try {
            const st = await apiFetch(`/v1/devices/${encodeURIComponent(key)}/status`, {
              signal,
              skipAuthPrompt: true,
            });
            if (st) statusMap.set(key, st);
          } catch {
            // Observe may not have polled this device yet; ignore.
          }
        })
      );
      if (destroyed) return;

      renderStats(devices, activeJobCount, activeJobByDev);
      renderTable(devices, statusMap, activeJobByDev);
    } catch (err) {
      if (destroyed || (err && err.name === "AbortError")) return;
      errorBox.textContent = `Failed to load fleet: ${err.message}`;
      errorBox.classList.remove("hidden");
    }
  }

  function renderStats(devices, activeJobCount, activeJobByDev) {
    clear(statsBox);
    let maintCount = 0;
    let rescueCount = 0;
    let flashLockCount = 0;
    for (const d of devices) {
      if (d.maintenance_mode) maintCount++;
      if (d.lifecycle_state === "rescue") rescueCount++;
      const aj = activeJobByDev.get(d.id) || activeJobByDev.get(d.name);
      if (aj && aj.flash_lock) flashLockCount++;
    }
    const cards = [
      { label: "Total Devices", value: devices.length },
      { label: "Active Jobs", value: activeJobCount },
      { label: "Maintenance Mode", value: maintCount },
      { label: "Rescue / Flash Lock", value: `${rescueCount} / ${flashLockCount}` },
    ];
    for (const c of cards) {
      statsBox.appendChild(
        el(
          "div",
          { className: "stat-card" },
          el("div", { className: "stat-label", text: c.label }),
          el("div", { className: "stat-value", text: String(c.value) })
        )
      );
    }
  }

  function renderTable(devices, statusMap, activeJobByDev) {
    clear(tableWrap);
    if (devices.length === 0) {
      tableWrap.appendChild(
        el("div", { className: "empty-state", text: "No devices registered in the directory yet." })
      );
      return;
    }

    const tbody = el("tbody");
    for (const d of devices) {
      const idKey = d.id || d.name || d.serial;
      const st = statusMap.get(idKey);
      const job = activeJobByDev.get(d.id) || activeJobByDev.get(d.name);

      const rails = el("div", { className: "badge-group" });
      if (job && job.flash_lock) {
        rails.appendChild(
          el("span", {
            className: "badge badge-err",
            title: "Firmware flash in progress — power-cycle and media ejection are blocked",
            text: "FLASH LOCK",
          })
        );
      }
      if (d.maintenance_mode) {
        rails.appendChild(
          el("span", {
            className: "badge badge-warn",
            title: d.maintenance_reason || "Maintenance mode active",
            text: "MAINTENANCE",
          })
        );
      }
      if (d.cleanup_pending) {
        rails.appendChild(
          el("span", {
            className: "badge badge-warn",
            title: d.cleanup_reason || "Pending orphan cleanup",
            text: "CLEANUP PENDING",
          })
        );
      }
      if (!rails.firstChild) {
        rails.appendChild(el("span", { className: "muted", text: "—" }));
      }

      const jobCell = job
        ? el(
            "a",
            {
              href: `#/jobs/${encodeURIComponent(job.job_id)}`,
              className: "badge badge-purple",
              title: job.intent || job.job_id,
              text: `${job.state}: ${job.job_id.slice(0, 12)}`,
            }
          )
        : el("span", { className: "muted", text: "Idle" });

      const actions = el("div", { className: "toolbar" });
      if (!ctx.config.readonly) {
        const pollBtn = el("button", {
          className: "btn btn-sm",
          type: "button",
          text: "Poll",
          onClick: async () => {
            pollBtn.disabled = true;
            try {
              await apiFetch(`/v1/devices/${encodeURIComponent(idKey)}/poll`, { method: "POST" });
              showToast(`Polled ${d.name || idKey}`, "ok");
              loadData();
            } catch (err) {
              showToast(`Poll failed: ${err.message}`, "err");
            } finally {
              pollBtn.disabled = false;
            }
          },
        });
        actions.appendChild(pollBtn);
      }
      if (job) {
        actions.appendChild(
          el("a", {
            href: `#/jobs/${encodeURIComponent(job.job_id)}`,
            className: "btn btn-sm btn-primary",
            text: "Watch",
          })
        );
      }

      tbody.appendChild(
        el(
          "tr",
          null,
          el(
            "td",
            null,
            el("a", {
              href: `#/devices/${encodeURIComponent(idKey)}`,
              style: "font-weight:600;",
              text: d.name || d.id || "—",
            }),
            el("div", { className: "muted mono", text: d.serial || d.id || "" })
          ),
          el(
            "td",
            null,
            el("div", { text: [d.vendor, d.model].filter(Boolean).join(" ") || "—" }),
            el("div", { className: "muted mono", text: d.bmc_ip || "" })
          ),
          el("td", null, lifecycleBadge(d.lifecycle_state)),
          el("td", null, powerBadge(st && st.power_state)),
          el("td", null, rails),
          el("td", null, jobCell),
          el("td", { className: "muted mono", text: st && st.updated_at ? fmtTime(st.updated_at) : "—" }),
          el("td", null, actions)
        )
      );
    }

    const table = el(
      "table",
      null,
      el(
        "thead",
        null,
        el(
          "tr",
          null,
          el("th", { text: "Device" }),
          el("th", { text: "Hardware / BMC" }),
          el("th", { text: "Lifecycle" }),
          el("th", { text: "Power" }),
          el("th", { text: "Safety Rails" }),
          el("th", { text: "Active Job" }),
          el("th", { text: "Updated" }),
          el("th", { text: "Actions" })
        )
      ),
      tbody
    );
    tableWrap.appendChild(table);
  }

  const unsub = eventStream.subscribe((ev) => {
    if (!ev || !ev.type) return;
    if (ev.type.startsWith("job.") || ev.type.startsWith("device.") || ev.type.startsWith("bmc.")) {
      clearTimeout(debounceTimer);
      debounceTimer = setTimeout(loadData, 600);
    }
  });

  loadData();
  refreshTimer = setInterval(loadData, 15000);

  return () => {
    destroyed = true;
    unsub();
    clearInterval(refreshTimer);
    clearTimeout(debounceTimer);
    if (abortCtrl) abortCtrl.abort();
  };
}
