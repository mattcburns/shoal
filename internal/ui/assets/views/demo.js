// Opt-in Demo & Fault Injection Pane (#/demo), enabled when SHOAL_UI_DEMO_ENABLED=true.
// Discovers Layer 1/2 Operator Scripts tagged "fault-injection" or "demo" and launches them
// through the standard POST /v1/agent/scripts/{id}/run endpoint.

import { el, clear } from "../dom.js";
import { apiFetch } from "../api.js";
import { showConfirmModal, showToast } from "../components/modal.js";

export function mountDemo(container, _params, ctx) {
  let destroyed = false;
  let abortCtrl = null;
  let selectedDevice = "";
  let devices = [];
  let scenarios = [];

  const errorBox = el("div", { className: "error-banner hidden" });
  const deviceBar = el("div", { className: "toolbar" });
  const cardsMount = el("div");

  clear(container);
  container.appendChild(
    el(
      "div",
      { className: "page-header" },
      el(
        "div",
        null,
        el("h1", { className: "page-title", text: "Demo & Fault Injection" }),
        el("p", {
          className: "page-subtitle",
          text: "Opt-in lab scenarios backed by standard Operator Scripts (tagged fault-injection or demo). Every run acquires a kernel lease and streams live SOL + traces.",
        })
      ),
      deviceBar
    )
  );
  container.appendChild(errorBox);
  container.appendChild(cardsMount);

  if (!ctx.config.demo_enabled) {
    cardsMount.appendChild(
      el(
        "div",
        { className: "panel" },
        el("div", {
          className: "empty-state",
          text: "Demo & Fault Injection is disabled on this server. Set SHOAL_UI_DEMO_ENABLED=true to enable it.",
        })
      )
    );
    return () => { destroyed = true; };
  }

  function renderDeviceBar() {
    clear(deviceBar);
    if (devices.length > 0) {
      if (!selectedDevice) {
        selectedDevice = devices[0].id || devices[0].name || "";
      }
      const sel = el(
        "select",
        {
          className: "select",
          onChange: (e) => { selectedDevice = e.target.value; },
        },
        ...devices.map((d) => {
          const val = d.id || d.name;
          return el("option", {
            value: val,
            selected: val === selectedDevice,
            text: `Target: ${d.name || d.id} (${d.lifecycle_state || "device"})`,
          });
        })
      );
      deviceBar.appendChild(sel);
    } else {
      const inp = el("input", {
        className: "input mono",
        placeholder: "Target device_id (e.g. shoal-uefi-2)",
        value: selectedDevice,
        onInput: (e) => { selectedDevice = e.target.value.trim(); },
      });
      deviceBar.appendChild(inp);
    }
    deviceBar.appendChild(
      el("button", { className: "btn btn-sm", type: "button", text: "Refresh", onClick: () => load() })
    );
  }

  async function runScenario(sc, btn) {
    const devId = selectedDevice.trim();
    if (!devId) {
      showToast("Select or enter a target device first", "err");
      return;
    }

    const doRun = async () => {
      btn.disabled = true;
      const orig = btn.textContent;
      btn.textContent = "Launching…";
      try {
        const res = await apiFetch(`/v1/agent/scripts/${encodeURIComponent(sc.id)}/run`, {
          method: "POST",
          body: {
            device_id: devId,
            params: {},
            on_error: "cleanup_and_fail",
          },
        });
        if (res && res.job_id) {
          showToast(`Scenario ${sc.id} ran on ${devId}`, "ok");
          window.location.hash = `#/jobs/${encodeURIComponent(res.job_id)}`;
          return;
        }
        showToast(`Scenario ${sc.id} finished (${res && res.status ? res.status : "ok"})`, "ok");
      } catch (err) {
        if (err.body && err.body.job_id) {
          showToast(`Scenario failed on step ${err.body.failed_step || "?"} — opening job`, "err");
          window.location.hash = `#/jobs/${encodeURIComponent(err.body.job_id)}`;
          return;
        }
        showToast(`Scenario failed: ${err.message}`, "err");
      } finally {
        btn.disabled = false;
        btn.textContent = orig;
      }
    };

    const isFault = Array.isArray(sc.tags) && sc.tags.includes("fault-injection");
    const isDestructive = Boolean(sc.capabilities && sc.capabilities.allow_destructive);
    if (isFault || isDestructive) {
      showConfirmModal({
        title: `Run "${sc.title || sc.id}" on ${devId}?`,
        description: sc.description || "This scenario modifies target disk/boot state via the Primitives Kernel.",
        confirmLabel: isFault ? "Inject Fault" : "Run Scenario",
        danger: true,
        onConfirm: doRun,
      });
    } else {
      doRun();
    }
  }

  function renderCards() {
    clear(cardsMount);
    if (scenarios.length === 0) {
      cardsMount.appendChild(
        el(
          "div",
          { className: "panel" },
          el("div", {
            className: "empty-state",
            text: "No scripts tagged 'fault-injection' or 'demo' found. Seed a Layer 1/2 script (e.g., fault-broken-fstab) to populate this pane.",
          })
        )
      );
      return;
    }

    const grid = el("div", { className: "card-grid" });
    for (const sc of scenarios) {
      const isFault = Array.isArray(sc.tags) && sc.tags.includes("fault-injection");
      const badges = el(
        "div",
        { className: "badge-group" },
        el("span", { className: isFault ? "badge badge-err" : "badge badge-accent", text: isFault ? "FAULT INJECTION" : "DEMO" }),
        el("span", { className: "badge badge-muted mono", text: `${sc.step_count || 0} steps` }),
        sc.capabilities && sc.capabilities.allow_destructive ? el("span", { className: "badge badge-warn", text: "destructive" }) : null
      );

      const runBtn = el("button", {
        className: isFault ? "btn btn-danger" : "btn btn-primary",
        type: "button",
        disabled: Boolean(ctx.config.readonly),
        text: ctx.config.readonly ? "Read-Only Mode" : isFault ? "Inject Fault" : "Run Scenario",
      });
      if (!ctx.config.readonly) {
        runBtn.addEventListener("click", () => runScenario(sc, runBtn));
      }

      grid.appendChild(
        el(
          "div",
          { className: "card" },
          badges,
          el("h3", { className: "card-title", text: sc.title || sc.id }),
          el("div", { className: "muted mono", text: sc.id }),
          el("p", { className: "card-desc", text: sc.description || "Operator script scenario." }),
          el("div", { className: "toolbar" }, runBtn)
        )
      );
    }
    cardsMount.appendChild(grid);
  }

  async function load() {
    if (destroyed) return;
    if (abortCtrl) abortCtrl.abort();
    abortCtrl = new AbortController();
    const { signal } = abortCtrl;
    errorBox.classList.add("hidden");

    try {
      const [faultRes, demoRes, devRes] = await Promise.all([
        apiFetch("/v1/agent/scripts?tag=fault-injection", { signal }).catch(() => ({ scripts: [] })),
        apiFetch("/v1/agent/scripts?tag=demo", { signal }).catch(() => ({ scripts: [] })),
        apiFetch("/v1/devices", { signal, skipAuthPrompt: true }).catch(() => ({ devices: [] })),
      ]);
      if (destroyed) return;

      const byId = new Map();
      for (const s of [...(faultRes.scripts || []), ...(demoRes.scripts || [])]) {
        if (s && s.id) byId.set(s.id, s);
      }
      scenarios = Array.from(byId.values());
      devices = Array.isArray(devRes && devRes.devices) ? devRes.devices : [];

      renderDeviceBar();
      renderCards();
    } catch (err) {
      if (destroyed || (err && err.name === "AbortError")) return;
      errorBox.textContent = `Failed to load demo scenarios: ${err.message}`;
      errorBox.classList.remove("hidden");
    }
  }

  load();

  return () => {
    destroyed = true;
    if (abortCtrl) abortCtrl.abort();
  };
}
