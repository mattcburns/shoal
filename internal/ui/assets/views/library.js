// "0 -> 1 -> 1,000" Library (#/library): Scripts (+ One-Click Runner), Bundles, Blobs, Guidance.

import { el, clear, fmtDateTime } from "../dom.js";
import { apiFetch } from "../api.js";
import { showConfirmModal, showToast } from "../components/modal.js";

function fmtBytes(n) {
  if (n === null || n === undefined || Number.isNaN(n)) return "—";
  if (n < 1024) return `${n} B`;
  if (n < 1024 * 1024) return `${(n / 1024).toFixed(1)} KiB`;
  if (n < 1024 * 1024 * 1024) return `${(n / (1024 * 1024)).toFixed(1)} MiB`;
  return `${(n / (1024 * 1024 * 1024)).toFixed(2)} GiB`;
}

function layerBadge(layer) {
  const l = String(layer || "local").toLowerCase();
  if (l === "builtin") return el("span", { className: "badge badge-accent", text: "Layer 0: builtin" });
  if (l === "bundle") return el("span", { className: "badge badge-purple", text: "Layer 1: bundle" });
  return el("span", { className: "badge badge-ok", text: "Layer 2: local" });
}

export function mountLibrary(container, _params, ctx) {
  let destroyed = false;
  let abortCtrl = null;
  let activeTab = "scripts";
  let selectedScriptId = null;
  let selectedGuidanceId = null;
  let guidanceQuery = "";

  const data = {
    scripts: [],
    scriptDetail: null,
    bundles: [],
    blobs: [],
    guidance: [],
    guidanceDetail: null,
    devices: [],
  };

  const errorBox = el("div", { className: "error-banner hidden" });
  const tabsMount = el("div", { className: "tabs" });
  const bodyMount = el("div");

  clear(container);
  container.appendChild(
    el(
      "div",
      { className: "page-header" },
      el(
        "div",
        null,
        el("h1", { className: "page-title", text: "Library" }),
        el("p", { className: "page-subtitle", text: "Portable Operator Scripts (Layer 0/1/2), Bundles, CAS Blobs, and Hardware Guidance." })
      ),
      el(
        "div",
        { className: "toolbar" },
        el("button", { className: "btn btn-sm", type: "button", text: "Refresh", onClick: () => loadAll() })
      )
    )
  );
  container.appendChild(errorBox);
  container.appendChild(tabsMount);
  container.appendChild(bodyMount);

  function renderTabs() {
    clear(tabsMount);
    const tabs = [
      { id: "scripts", label: `Scripts (${data.scripts.length})` },
      { id: "bundles", label: `Bundles (${data.bundles.length})` },
      { id: "blobs", label: `Blobs (${data.blobs.length})` },
      { id: "guidance", label: `Guidance (${data.guidance.length})` },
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
    if (activeTab === "scripts") return renderScripts();
    if (activeTab === "bundles") return renderBundles();
    if (activeTab === "blobs") return renderBlobs();
    if (activeTab === "guidance") return renderGuidance();
  }

  async function selectScript(id) {
    selectedScriptId = id;
    data.scriptDetail = null;
    renderBody();
    try {
      const pkg = await apiFetch(`/v1/agent/scripts/${encodeURIComponent(id)}`);
      if (!destroyed && selectedScriptId === id) {
        data.scriptDetail = pkg;
        renderBody();
      }
    } catch (err) {
      showToast(`Failed to load script ${id}: ${err.message}`, "err");
    }
  }

  function renderScripts() {
    if (data.scripts.length === 0) {
      bodyMount.appendChild(el("div", { className: "panel" }, el("div", { className: "empty-state", text: "No operator scripts available." })));
      return;
    }

    const tbody = el("tbody");
    for (const s of data.scripts) {
      const caps = el("div", { className: "badge-group" });
      if (s.capabilities && s.capabilities.allow_disruptive) caps.appendChild(el("span", { className: "badge badge-warn", text: "disruptive" }));
      if (s.capabilities && s.capabilities.allow_destructive) caps.appendChild(el("span", { className: "badge badge-err", text: "destructive" }));
      if (!caps.firstChild) caps.appendChild(el("span", { className: "badge badge-ok", text: "read-only" }));

      const tags = el(
        "div",
        { className: "badge-group" },
        ...(Array.isArray(s.tags) ? s.tags.slice(0, 4).map((t) => el("span", { className: "badge badge-muted mono", text: t })) : [])
      );

      tbody.appendChild(
        el(
          "tr",
          {
            style: `cursor:pointer;${selectedScriptId === s.id ? "background:rgba(56,189,248,0.08);" : ""}`,
            onClick: () => selectScript(s.id),
          },
          el("td", { className: "mono", style: "font-weight:600;", text: s.id }),
          el("td", { text: s.title || "—" }),
          el("td", null, layerBadge(s.layer)),
          el("td", null, caps),
          el("td", { className: "mono", text: String(s.step_count || 0) }),
          el("td", null, tags)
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
            el(
              "thead",
              null,
              el("tr", null, el("th", { text: "ID" }), el("th", { text: "Title" }), el("th", { text: "Layer" }), el("th", { text: "Capabilities" }), el("th", { text: "Steps" }), el("th", { text: "Tags" }))
            ),
            tbody
          )
        )
      )
    );

    if (selectedScriptId && data.scriptDetail && data.scriptDetail.script) {
      bodyMount.appendChild(renderScriptDetailPanel(data.scriptDetail));
    }
  }

  function renderScriptDetailPanel(pkg) {
    const sc = pkg.script;
    const stepsBody = el("tbody");
    for (const st of (sc.steps || [])) {
      stepsBody.appendChild(
        el(
          "tr",
          null,
          el("td", { className: "mono", text: st.id }),
          el("td", { className: "mono", style: "color:var(--accent);", text: st.primitive }),
          el("td", { text: st.title || "" })
        )
      );
    }

    const left = el(
      "div",
      null,
      el("p", { style: "margin-top:0;", text: sc.description || "No description provided." }),
      el(
        "div",
        { className: "table-wrap" },
        el(
          "table",
          null,
          el("thead", null, el("tr", null, el("th", { text: "Step" }), el("th", { text: "Primitive" }), el("th", { text: "Title" }))),
          stepsBody
        )
      )
    );

    const right = el("div");
    if (ctx.config.readonly) {
      right.appendChild(el("div", { className: "empty-state", text: "Script execution is disabled in Read-Only mode." }));
    } else {
      right.appendChild(buildScriptRunnerForm(sc));
    }

    return el(
      "div",
      { className: "panel" },
      el(
        "div",
        { className: "panel-header" },
        el("h3", { className: "panel-title" }, el("span", { className: "mono", text: sc.id }), layerBadge(pkg.layer), el("span", { className: "badge badge-muted mono", text: `v${sc.version}` })),
        el("button", {
          className: "btn btn-sm btn-ghost",
          type: "button",
          text: "Close",
          onClick: () => {
            selectedScriptId = null;
            data.scriptDetail = null;
            renderBody();
          },
        })
      ),
      el("div", { className: "panel-body job-grid" }, left, right)
    );
  }

  function buildScriptRunnerForm(sc) {
    const formGrid = el("div", { className: "form-grid" });
    const resultPre = el("pre", { className: "doc-pre hidden" });

    // Target device selector
    let deviceInput;
    if (data.devices.length > 0) {
      deviceInput = el(
        "select",
        { className: "select" },
        ...data.devices.map((d) => {
          const val = d.id || d.name;
          return el("option", { value: val, text: `${d.name || d.id} (${d.bmc_ip || d.lifecycle_state || "device"})` });
        })
      );
    } else {
      deviceInput = el("input", { className: "input mono", placeholder: "device_id (e.g. shoal-uefi-1)" });
    }

    formGrid.appendChild(
      el("div", { className: "form-field" }, el("label", { className: "form-label", text: "Target Device" }), deviceInput)
    );

    // Dynamic params
    const paramInputs = {};
    const paramSpecs = sc.params || {};
    for (const [key, spec] of Object.entries(paramSpecs)) {
      const pType = String(spec.type || "string").toLowerCase();
      let inp;
      if (pType === "boolean") {
        inp = el("input", { type: "checkbox", checked: Boolean(spec.default) });
      } else {
        inp = el("input", {
          className: "input mono",
          type: spec.secret ? "password" : pType === "integer" ? "number" : "text",
          value: spec.default !== undefined && spec.default !== null ? String(spec.default) : "",
          placeholder: spec.required ? "required" : "optional",
        });
      }
      paramInputs[key] = { spec, inp, pType };
      formGrid.appendChild(
        el(
          "div",
          { className: "form-field" },
          el("label", { className: "form-label mono", text: `${key}${spec.required ? " *" : ""}` }),
          inp,
          spec.description ? el("span", { className: "form-help", text: spec.description }) : null
        )
      );
    }

    const onErrorSelect = el(
      "select",
      { className: "select" },
      el("option", { value: "cleanup_and_fail", text: "cleanup_and_fail (default)" }),
      el("option", { value: "pause", text: "pause (hold for inspection)" })
    );
    const dryRunCheck = el("input", { type: "checkbox" });

    formGrid.appendChild(
      el("div", { className: "form-field" }, el("label", { className: "form-label", text: "On Error" }), onErrorSelect)
    );
    formGrid.appendChild(
      el(
        "label",
        { style: "display:inline-flex;align-items:center;gap:8px;font-size:13px;cursor:pointer;" },
        dryRunCheck,
        el("span", { text: "Dry Run (validate & render plan without mutating hardware)" })
      )
    );

    const runBtn = el("button", {
      className: sc.capabilities && sc.capabilities.allow_destructive ? "btn btn-danger" : "btn btn-primary",
      type: "button",
      text: "Run Script",
    });

    async function executeRun() {
      const devId = deviceInput.value.trim();
      if (!devId) {
        showToast("Please select or enter a target device", "err");
        return;
      }
      const paramsObj = {};
      for (const [k, entry] of Object.entries(paramInputs)) {
        if (entry.pType === "boolean") {
          paramsObj[k] = Boolean(entry.inp.checked);
        } else if (entry.pType === "integer") {
          if (entry.inp.value !== "") paramsObj[k] = Number(entry.inp.value);
        } else if (entry.inp.value !== "") {
          paramsObj[k] = entry.inp.value;
        }
      }

      runBtn.disabled = true;
      runBtn.textContent = "Running…";
      resultPre.classList.add("hidden");
      try {
        const res = await apiFetch(`/v1/agent/scripts/${encodeURIComponent(sc.id)}/run`, {
          method: "POST",
          body: {
            device_id: devId,
            params: paramsObj,
            on_error: onErrorSelect.value,
            dry_run: Boolean(dryRunCheck.checked),
          },
        });
        if (res && res.job_id && !dryRunCheck.checked) {
          showToast(`Script ${sc.id} completed/started (job ${res.job_id})`, "ok");
          window.location.hash = `#/jobs/${encodeURIComponent(res.job_id)}`;
          return;
        }
        resultPre.textContent = JSON.stringify(res, null, 2);
        resultPre.classList.remove("hidden");
        showToast(`Script ${sc.id}: ${res && res.status ? res.status : "done"}`, "ok");
      } catch (err) {
        if (err.body && err.body.job_id) {
          showToast(`Script failed on step ${err.body.failed_step || "?"} — opening job`, "err");
          window.location.hash = `#/jobs/${encodeURIComponent(err.body.job_id)}`;
          return;
        }
        showToast(`Script run failed: ${err.message}`, "err");
      } finally {
        runBtn.disabled = false;
        runBtn.textContent = "Run Script";
      }
    }

    runBtn.addEventListener("click", () => {
      const isDestructive = Boolean(sc.capabilities && sc.capabilities.allow_destructive) && !dryRunCheck.checked;
      if (isDestructive) {
        showConfirmModal({
          title: `Run destructive script "${sc.id}"?`,
          description: `Target device: ${deviceInput.value}. This script declares allow_destructive=true and may modify or wipe disk state.`,
          confirmLabel: "Run Script",
          danger: true,
          onConfirm: executeRun,
        });
      } else {
        executeRun();
      }
    });

    formGrid.appendChild(runBtn);
    formGrid.appendChild(resultPre);

    return el(
      "div",
      null,
      el("h4", { style: "margin:0 0 10px;font-size:13px;color:var(--text-muted);text-transform:uppercase;letter-spacing:0.04em;", text: "Run Script" }),
      formGrid
    );
  }

  function renderBundles() {
    if (data.bundles.length === 0) {
      bodyMount.appendChild(el("div", { className: "panel" }, el("div", { className: "empty-state", text: "No Layer 1 bundles loaded." })));
      return;
    }
    const tbody = el("tbody");
    for (const b of data.bundles) {
      tbody.appendChild(
        el(
          "tr",
          null,
          el("td", { className: "mono", style: "font-weight:600;", text: b.ref || `${b.id}@${b.version}` }),
          el("td", { text: b.description || "—" }),
          el("td", { className: "mono", text: String(b.entry_count || 0) }),
          el("td", { className: "muted mono", text: (b.archive_sha256 || "").slice(0, 16) || "—" }),
          el("td", { className: "muted mono", text: fmtDateTime(b.exported_at) })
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
            el("thead", null, el("tr", null, el("th", { text: "Bundle Ref" }), el("th", { text: "Description" }), el("th", { text: "Entries" }), el("th", { text: "SHA-256" }), el("th", { text: "Exported" }))),
            tbody
          )
        )
      )
    );
  }

  function renderBlobs() {
    if (data.blobs.length === 0) {
      bodyMount.appendChild(el("div", { className: "panel" }, el("div", { className: "empty-state", text: "No cached blobs in CAS or ISO directory." })));
      return;
    }
    const tbody = el("tbody");
    for (const b of data.blobs) {
      tbody.appendChild(
        el(
          "tr",
          null,
          el("td", { className: "mono", style: "font-weight:600;", text: b.filename || b.blob_id }),
          el("td", { className: "muted mono", text: b.blob_id || "—" }),
          el("td", null, el("span", { className: "badge badge-muted mono", text: b.source || "—" })),
          el("td", { className: "mono", text: fmtBytes(b.size_bytes) }),
          el("td", { className: "muted mono", text: (b.sha256 || "").slice(0, 16) || "—" }),
          el("td", { className: "muted mono", text: fmtDateTime(b.created_at) })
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
            el("thead", null, el("tr", null, el("th", { text: "Filename" }), el("th", { text: "Blob ID" }), el("th", { text: "Source" }), el("th", { text: "Size" }), el("th", { text: "SHA-256" }), el("th", { text: "Created" }))),
            tbody
          )
        )
      )
    );
  }

  async function selectGuidance(id) {
    selectedGuidanceId = id;
    data.guidanceDetail = null;
    renderBody();
    try {
      const entry = await apiFetch(`/v1/agent/guidance/${encodeURIComponent(id)}`);
      if (!destroyed && selectedGuidanceId === id) {
        data.guidanceDetail = entry;
        renderBody();
      }
    } catch (err) {
      showToast(`Failed to load guidance ${id}: ${err.message}`, "err");
    }
  }

  function renderGuidance() {
    const searchInput = el("input", {
      className: "input",
      placeholder: "Search quirks & runbooks…",
      value: guidanceQuery,
      onInput: (e) => {
        guidanceQuery = e.target.value;
      },
      onKeydown: (e) => {
        if (e.key === "Enter") loadGuidance();
      },
    });
    const searchBtn = el("button", { className: "btn btn-sm", type: "button", text: "Search", onClick: () => loadGuidance() });

    const tbody = el("tbody");
    for (const g of data.guidance) {
      const tags = el(
        "div",
        { className: "badge-group" },
        ...(Array.isArray(g.tags) ? g.tags.slice(0, 5).map((t) => el("span", { className: "badge badge-muted mono", text: t })) : [])
      );
      tbody.appendChild(
        el(
          "tr",
          {
            style: `cursor:pointer;${selectedGuidanceId === g.id ? "background:rgba(56,189,248,0.08);" : ""}`,
            onClick: () => selectGuidance(g.id),
          },
          el("td", { className: "mono", style: "font-weight:600;", text: g.id }),
          el("td", null, el("span", { className: g.kind === "quirk" ? "badge badge-warn" : "badge badge-accent", text: g.kind || "note" })),
          el("td", { text: g.title || "—" }),
          el("td", { className: "mono", text: String(g.verified_count || 0) }),
          el("td", null, tags)
        )
      );
    }

    bodyMount.appendChild(
      el(
        "div",
        { className: "panel" },
        el(
          "div",
          { className: "panel-header" },
          el("h3", { className: "panel-title", text: "Hardware Quirks & Runbooks" }),
          el("div", { className: "toolbar" }, searchInput, searchBtn)
        ),
        data.guidance.length === 0
          ? el("div", { className: "empty-state", text: "No guidance entries matched." })
          : el(
              "div",
              { className: "table-wrap" },
              el(
                "table",
                null,
                el("thead", null, el("tr", null, el("th", { text: "ID" }), el("th", { text: "Kind" }), el("th", { text: "Title" }), el("th", { text: "Verified" }), el("th", { text: "Tags" }))),
                tbody
              )
            )
      )
    );

    if (selectedGuidanceId && data.guidanceDetail) {
      const g = data.guidanceDetail;
      bodyMount.appendChild(
        el(
          "div",
          { className: "panel" },
          el(
            "div",
            { className: "panel-header" },
            el("h3", { className: "panel-title" }, el("span", { className: "mono", text: g.id }), g.outdated ? el("span", { className: "badge badge-err", text: "OUTDATED" }) : null),
            el("button", {
              className: "btn btn-sm btn-ghost",
              type: "button",
              text: "Close",
              onClick: () => {
                selectedGuidanceId = null;
                data.guidanceDetail = null;
                renderBody();
              },
            })
          ),
          el("div", { className: "panel-body" }, el("pre", { className: "doc-pre", text: g.body || "(empty)" }))
        )
      );
    }
  }

  async function loadGuidance() {
    try {
      const q = guidanceQuery.trim() ? `?q=${encodeURIComponent(guidanceQuery.trim())}` : "";
      const res = await apiFetch(`/v1/agent/guidance${q}`);
      if (!destroyed) {
        data.guidance = Array.isArray(res && res.guidance) ? res.guidance : [];
        renderTabs();
        renderBody();
      }
    } catch (err) {
      showToast(`Guidance search failed: ${err.message}`, "err");
    }
  }

  async function loadAll() {
    if (destroyed) return;
    if (abortCtrl) abortCtrl.abort();
    abortCtrl = new AbortController();
    const { signal } = abortCtrl;
    errorBox.classList.add("hidden");

    try {
      const [scRes, bunRes, blobRes, guidRes, devRes] = await Promise.all([
        apiFetch("/v1/agent/scripts", { signal }).catch(() => ({ scripts: [] })),
        apiFetch("/v1/agent/bundles", { signal, skipAuthPrompt: true }).catch(() => ({ bundles: [] })),
        apiFetch("/v1/agent/blobs", { signal, skipAuthPrompt: true }).catch(() => ({ blobs: [] })),
        apiFetch("/v1/agent/guidance", { signal, skipAuthPrompt: true }).catch(() => ({ guidance: [] })),
        apiFetch("/v1/devices", { signal, skipAuthPrompt: true }).catch(() => ({ devices: [] })),
      ]);
      if (destroyed) return;

      data.scripts = Array.isArray(scRes && scRes.scripts) ? scRes.scripts : [];
      data.bundles = Array.isArray(bunRes && bunRes.bundles) ? bunRes.bundles : [];
      data.blobs = Array.isArray(blobRes && blobRes.blobs) ? blobRes.blobs : [];
      data.guidance = Array.isArray(guidRes && guidRes.guidance) ? guidRes.guidance : [];
      data.devices = Array.isArray(devRes && devRes.devices) ? devRes.devices : [];

      renderTabs();
      renderBody();
    } catch (err) {
      if (destroyed || (err && err.name === "AbortError")) return;
      errorBox.textContent = `Failed to load library: ${err.message}`;
      errorBox.classList.remove("hidden");
    }
  }

  loadAll();

  return () => {
    destroyed = true;
    if (abortCtrl) abortCtrl.abort();
  };
}
