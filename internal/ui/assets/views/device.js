// Device Diagnostics (#/devices/:id): Overview, Sensors, Firmware, Jobs, Events + safe controls.

import { el, clear, fmtTime, fmtDateTime, fmtElapsed } from "../dom.js";
import { apiFetch } from "../api.js";
import { eventStream } from "../events.js";
import { showConfirmModal, showToast } from "../components/modal.js";

const RESTING_STATES = ["enroll", "manageable", "available", "active", "rescue"];
const POWER_ACTIONS = [
  { value: "On", label: "Power On", danger: false },
  { value: "GracefulShutdown", label: "Graceful Shutdown", danger: true },
  { value: "GracefulRestart", label: "Graceful Restart", danger: true },
  { value: "ForceRestart", label: "Force Restart", danger: true },
  { value: "ForceOff", label: "Force Off", danger: true },
];

export function mountDeviceDetail(container, params, ctx) {
  const deviceId = params.id;
  let destroyed = false;
  let abortCtrl = null;
  let activeTab = "overview";
  let state = {
    device: null,
    status: null,
    sensors: [],
    firmware: [],
    jobs: [],
    events: [],
    activeJob: null,
  };

  const errorBox = el("div", { className: "error-banner hidden" });
  const headerMount = el("div");
  const tabsMount = el("div", { className: "tabs" });
  const bodyMount = el("div");

  clear(container);
  container.appendChild(headerMount);
  container.appendChild(errorBox);
  container.appendChild(tabsMount);
  container.appendChild(bodyMount);

  function renderHeader() {
    clear(headerMount);
    const d = state.device || { id: deviceId, name: deviceId };
    const st = state.status;
    const aj = state.activeJob;
    const flashLocked = Boolean(aj && aj.flash_lock);

    const badges = el(
      "div",
      { className: "badge-group", style: "margin-top:6px;" },
      el("span", { className: "badge badge-accent", text: `lifecycle: ${d.lifecycle_state || "unknown"}` }),
      st && st.power_state ? el("span", { className: st.power_state === "On" ? "badge badge-ok" : "badge badge-muted", text: `Power: ${st.power_state}` }) : null,
      flashLocked ? el("span", { className: "badge badge-err", text: "FLASH LOCK" }) : null,
      d.maintenance_mode ? el("span", { className: "badge badge-warn", title: d.maintenance_reason || "", text: "MAINTENANCE" }) : null,
      d.cleanup_pending ? el("span", { className: "badge badge-warn", title: d.cleanup_reason || "", text: "CLEANUP PENDING" }) : null,
      aj ? el("a", { href: `#/jobs/${encodeURIComponent(aj.job_id)}`, className: "badge badge-purple", text: `Active Job: ${aj.job_id.slice(0, 12)}` }) : null
    );

    const actions = el(
      "div",
      { className: "toolbar" },
      el("a", { href: "#/fleet", className: "btn btn-sm btn-ghost", text: "← Fleet" }),
      el("button", { className: "btn btn-sm", type: "button", text: "Refresh", onClick: () => loadAll() })
    );

    if (!ctx.config.readonly) {
      actions.appendChild(
        el("button", {
          className: "btn btn-sm",
          type: "button",
          text: "Poll Now",
          onClick: async () => {
            try {
              await apiFetch(`/v1/devices/${encodeURIComponent(deviceId)}/poll`, { method: "POST" });
              showToast("Polled BMC telemetry", "ok");
              loadAll();
            } catch (err) {
              showToast(`Poll failed: ${err.message}`, "err");
            }
          },
        })
      );

      actions.appendChild(
        el("button", {
          className: d.maintenance_mode ? "btn btn-sm btn-primary" : "btn btn-sm",
          type: "button",
          text: d.maintenance_mode ? "Exit Maintenance" : "Enter Maintenance",
          onClick: async () => {
            try {
              await apiFetch(`/v1/devices/${encodeURIComponent(deviceId)}/state`, {
                method: "PATCH",
                body: {
                  maintenance_mode: !d.maintenance_mode,
                  maintenance_reason: !d.maintenance_mode ? "toggled from web UI" : "",
                },
              });
              showToast(!d.maintenance_mode ? "Entered maintenance mode" : "Exited maintenance mode", "ok");
              loadAll();
            } catch (err) {
              showToast(`State update failed: ${err.message}`, "err");
            }
          },
        })
      );

      const powerSelect = el(
        "select",
        {
          className: "select",
          disabled: flashLocked,
          title: flashLocked ? "Power actions blocked while flash_lock is active" : "Select BMC power action",
        },
        el("option", { value: "", text: flashLocked ? "Power (Flash Locked)" : "Power Action…" }),
        ...POWER_ACTIONS.map((p) => el("option", { value: p.value, text: p.label }))
      );

      powerSelect.addEventListener("change", () => {
        const resetType = powerSelect.value;
        powerSelect.value = "";
        if (!resetType) return;
        const meta = POWER_ACTIONS.find((p) => p.value === resetType) || { label: resetType, danger: true };
        showConfirmModal({
          title: `${meta.label} on ${d.name || deviceId}?`,
          description: `Send Redfish ComputerSystem.Reset (${resetType}) to ${d.bmc_ip || deviceId}.`,
          confirmLabel: meta.label,
          danger: meta.danger,
          onConfirm: async () => {
            try {
              await apiFetch(`/v1/devices/${encodeURIComponent(deviceId)}/power`, {
                method: "POST",
                body: { reset_type: resetType },
              });
              showToast(`Power action ${resetType} accepted`, "ok");
              loadAll();
            } catch (err) {
              showToast(`Power action failed: ${err.message}`, "err");
            }
          },
        });
      });
      actions.appendChild(powerSelect);
    }

    headerMount.appendChild(
      el(
        "div",
        { className: "page-header" },
        el(
          "div",
          null,
          el("h1", { className: "page-title", text: d.name || d.id || deviceId }),
          el("p", {
            className: "page-subtitle mono",
            text: [d.vendor, d.model, d.bmc_ip ? `BMC ${d.bmc_ip}` : ""].filter(Boolean).join(" · ") || deviceId,
          }),
          badges
        ),
        actions
      )
    );
  }

  function renderTabs() {
    clear(tabsMount);
    const tabs = [
      { id: "overview", label: "Overview" },
      { id: "sensors", label: `Sensors (${state.sensors.length})` },
      { id: "firmware", label: `Firmware (${state.firmware.length})` },
      { id: "jobs", label: `Jobs (${state.jobs.length})` },
      { id: "events", label: `Events (${state.events.length})` },
    ];
    for (const t of tabs) {
      tabsMount.appendChild(
        el("button", {
          type: "button",
          className: activeTab === t.id ? "tab-btn active" : "tab-btn",
          text: t.label,
          onClick: () => {
            activeTab = t.id;
            renderTabs();
            renderBody();
          },
        })
      );
    }
  }

  function renderBody() {
    clear(bodyMount);
    if (activeTab === "overview") return renderOverview();
    if (activeTab === "sensors") return renderSensors();
    if (activeTab === "firmware") return renderFirmware();
    if (activeTab === "jobs") return renderJobs();
    if (activeTab === "events") return renderEvents();
  }

  function renderOverview() {
    const d = state.device || {};
    const st = state.status || {};
    const fields = [
      { label: "Device ID", value: d.id || deviceId, mono: true },
      { label: "Name", value: d.name || "—" },
      { label: "Serial", value: d.serial || "—", mono: true },
      { label: "Vendor / Model", value: [d.vendor, d.model].filter(Boolean).join(" ") || "—" },
      { label: "BMC IP / Endpoint", value: d.bmc_ip || "—", mono: true },
      { label: "Credential Ref", value: d.credential_ref || "—", mono: true },
      { label: "SMBIOS UUID", value: d.smbios_uuid || "—", mono: true },
      { label: "MAC Addresses", value: Array.isArray(d.macs) && d.macs.length ? d.macs.join(", ") : "—", mono: true },
      { label: "Power State", value: st.power_state || "—" },
      { label: "Last Telemetry", value: st.updated_at ? fmtDateTime(st.updated_at) : "—", mono: true },
    ];

    const grid = el(
      "div",
      { className: "kv-grid" },
      ...fields.map((f) =>
        el(
          "div",
          { className: "kv-item" },
          el("div", { className: "kv-label", text: f.label }),
          el("div", { className: f.mono ? "kv-value mono" : "kv-value", text: f.value })
        )
      )
    );

    const panel = el(
      "div",
      { className: "panel" },
      el("div", { className: "panel-header" }, el("h3", { className: "panel-title", text: "Identity & Hardware Metadata" })),
      el("div", { className: "panel-body" }, grid)
    );
    bodyMount.appendChild(panel);

    if (!ctx.config.readonly && state.device) {
      const stateSelect = el(
        "select",
        { className: "select" },
        ...RESTING_STATES.map((rs) =>
          el("option", { value: rs, selected: rs === d.lifecycle_state, text: rs })
        )
      );
      const saveBtn = el("button", {
        className: "btn btn-sm btn-primary",
        type: "button",
        text: "Update Resting State",
        onClick: async () => {
          try {
            await apiFetch(`/v1/devices/${encodeURIComponent(deviceId)}/state`, {
              method: "PATCH",
              body: { state: stateSelect.value },
            });
            showToast(`Updated resting state to ${stateSelect.value}`, "ok");
            loadAll();
          } catch (err) {
            showToast(`State update failed: ${err.message}`, "err");
          }
        },
      });
      bodyMount.appendChild(
        el(
          "div",
          { className: "panel" },
          el("div", { className: "panel-header" }, el("h3", { className: "panel-title", text: "Lifecycle Control" })),
          el("div", { className: "panel-body toolbar" }, stateSelect, saveBtn)
        )
      );
    }
  }

  function renderSensors() {
    if (state.sensors.length === 0) {
      bodyMount.appendChild(
        el("div", { className: "panel" }, el("div", { className: "empty-state", text: "No sensor readings recorded yet. Click 'Poll Now' to fetch BMC telemetry." }))
      );
      return;
    }
    const tbody = el("tbody");
    for (const s of state.sensors) {
      const valText = s.value !== null && s.value !== undefined ? `${s.value}${s.unit ? " " + s.unit : ""}` : "—";
      const note = String(s.note || "");
      const warn = /warn|crit|fail/i.test(note);
      tbody.appendChild(
        el(
          "tr",
          null,
          el("td", { style: "font-weight:500;", text: s.sensor || "—" }),
          el("td", { className: "mono", text: valText }),
          el("td", null, note ? el("span", { className: warn ? "badge badge-warn" : "badge badge-muted", text: note }) : el("span", { className: "muted", text: "—" })),
          el("td", { className: "muted mono", text: fmtTime(s.ts) })
        )
      );
    }
    bodyMount.appendChild(
      el(
        "div",
        { className: "panel" },
        el(
          "div",
          { className: "table-wrap" },
          el(
            "table",
            null,
            el("thead", null, el("tr", null, el("th", { text: "Sensor" }), el("th", { text: "Reading" }), el("th", { text: "Status / Note" }), el("th", { text: "Sampled" }))),
            tbody
          )
        )
      )
    );
  }

  function renderFirmware() {
    if (state.firmware.length === 0) {
      bodyMount.appendChild(
        el("div", { className: "panel" }, el("div", { className: "empty-state", text: "No firmware inventory recorded yet. Click 'Poll Now' to query Redfish UpdateService." }))
      );
      return;
    }
    const tbody = el("tbody");
    for (const f of state.firmware) {
      const healthCls = String(f.health || "").toLowerCase() === "ok" ? "badge-ok" : f.health ? "badge-warn" : "badge-muted";
      tbody.appendChild(
        el(
          "tr",
          null,
          el("td", { style: "font-weight:500;", text: f.name || f.id || "—" }),
          el("td", { className: "mono", text: f.version || "—" }),
          el("td", { text: f.manufacturer || "—" }),
          el("td", null, f.health ? el("span", { className: `badge ${healthCls}`, text: f.health }) : el("span", { className: "muted", text: "—" })),
          el("td", null, el("span", { className: f.updateable ? "badge badge-accent" : "badge badge-muted", text: f.updateable ? "Yes" : "No" })),
          el("td", { className: "muted mono", text: f.release_date || "—" })
        )
      );
    }
    bodyMount.appendChild(
      el(
        "div",
        { className: "panel" },
        el(
          "div",
          { className: "table-wrap" },
          el(
            "table",
            null,
            el("thead", null, el("tr", null, el("th", { text: "Component" }), el("th", { text: "Version" }), el("th", { text: "Manufacturer" }), el("th", { text: "Health" }), el("th", { text: "Updateable" }), el("th", { text: "Release" }))),
            tbody
          )
        )
      )
    );
  }

  function renderJobs() {
    if (state.jobs.length === 0) {
      bodyMount.appendChild(
        el("div", { className: "panel" }, el("div", { className: "empty-state", text: "No jobs recorded for this device." }))
      );
      return;
    }
    const tbody = el("tbody");
    for (const j of state.jobs) {
      tbody.appendChild(
        el(
          "tr",
          null,
          el("td", null, el("a", { href: `#/jobs/${encodeURIComponent(j.job_id)}`, className: "mono", style: "font-weight:600;", text: j.job_id })),
          el("td", null, el("span", { className: j.state === "completed" ? "badge badge-ok" : j.state === "failed" ? "badge badge-err" : "badge badge-accent", text: j.state })),
          el("td", { text: j.intent || "—" }),
          el("td", { className: "muted mono", text: fmtElapsed(j.created_at, j.completed_at) }),
          el("td", { className: "muted mono", text: fmtDateTime(j.created_at) })
        )
      );
    }
    bodyMount.appendChild(
      el(
        "div",
        { className: "panel" },
        el(
          "div",
          { className: "table-wrap" },
          el(
            "table",
            null,
            el("thead", null, el("tr", null, el("th", { text: "Job ID" }), el("th", { text: "State" }), el("th", { text: "Intent" }), el("th", { text: "Duration" }), el("th", { text: "Started" }))),
            tbody
          )
        )
      )
    );
  }

  function renderEvents() {
    if (state.events.length === 0) {
      bodyMount.appendChild(
        el("div", { className: "panel" }, el("div", { className: "empty-state", text: "No events recorded for this device." }))
      );
      return;
    }
    const tbody = el("tbody");
    for (const ev of state.events.slice(-80).reverse()) {
      const sev = String(ev.severity || "").toLowerCase();
      const sevCls = sev === "error" || sev === "critical" ? "badge-err" : sev === "warn" || sev === "warning" ? "badge-warn" : "badge-muted";
      tbody.appendChild(
        el(
          "tr",
          null,
          el("td", { className: "muted mono", text: fmtDateTime(ev.ts || ev.timestamp) }),
          el("td", null, el("span", { className: `badge ${sevCls} mono`, text: ev.type || ev.event_type || "event" })),
          el("td", { text: ev.summary || ev.message || "" })
        )
      );
    }
    bodyMount.appendChild(
      el(
        "div",
        { className: "panel" },
        el(
          "div",
          { className: "table-wrap" },
          el(
            "table",
            null,
            el("thead", null, el("tr", null, el("th", { text: "Time" }), el("th", { text: "Type" }), el("th", { text: "Summary" }))),
            tbody
          )
        )
      )
    );
  }

  async function loadAll() {
    if (destroyed) return;
    if (abortCtrl) abortCtrl.abort();
    abortCtrl = new AbortController();
    const { signal } = abortCtrl;
    errorBox.classList.add("hidden");

    try {
      const enc = encodeURIComponent(deviceId);
      const [devsRes, statusRes, sensorsRes, fwRes, jobsRes, evHistRes] = await Promise.all([
        apiFetch("/v1/devices", { signal }).catch(() => ({ devices: [] })),
        apiFetch(`/v1/devices/${enc}/status`, { signal, skipAuthPrompt: true }).catch(() => null),
        apiFetch(`/v1/devices/${enc}/sensors`, { signal, skipAuthPrompt: true }).catch(() => ({ sensors: [] })),
        apiFetch(`/v1/devices/${enc}/firmware`, { signal, skipAuthPrompt: true }).catch(() => ({ firmware: [] })),
        apiFetch(`/v1/devices/${enc}/jobs`, { signal, skipAuthPrompt: true }).catch(() => ({ jobs: [] })),
        apiFetch(`/v1/events/history?device_id=${enc}&limit=80`, { signal, skipAuthPrompt: true }).catch(() => ({ events: [] })),
      ]);
      if (destroyed) return;

      const devs = Array.isArray(devsRes && devsRes.devices) ? devsRes.devices : [];
      state.device = devs.find((d) => d.id === deviceId || d.name === deviceId) || null;
      state.status = statusRes;
      state.sensors = Array.isArray(sensorsRes && sensorsRes.sensors) ? sensorsRes.sensors : [];
      state.firmware = Array.isArray(fwRes && fwRes.firmware) ? fwRes.firmware : [];
      state.jobs = (Array.isArray(jobsRes && jobsRes.jobs) ? jobsRes.jobs : []).sort(
        (a, b) => new Date(b.created_at || 0) - new Date(a.created_at || 0)
      );
      state.activeJob = state.jobs.find((j) => j.state === "active" || j.state === "awaiting_approval") || null;
      state.events = Array.isArray(evHistRes && evHistRes.events) ? evHistRes.events : [];

      renderHeader();
      renderTabs();
      renderBody();
    } catch (err) {
      if (destroyed || (err && err.name === "AbortError")) return;
      errorBox.textContent = `Failed to load device diagnostics: ${err.message}`;
      errorBox.classList.remove("hidden");
    }
  }

  const unsub = eventStream.subscribe((ev) => {
    if (!ev) return;
    if (ev.device_id === deviceId || (state.device && (ev.device_id === state.device.id || ev.device_id === state.device.name))) {
      state.events.push(ev);
      if (activeTab === "events") renderBody();
    }
  });

  loadAll();

  return () => {
    destroyed = true;
    unsub();
    if (abortCtrl) abortCtrl.abort();
  };
}
