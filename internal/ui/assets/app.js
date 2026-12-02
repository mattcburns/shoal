// Shoal Web UI entry point: config bootstrap, Bearer auth flow, health bar, and hash router.

import { getUIConfig, getReadyz, getToken, setToken, clearToken, setUnauthorizedHandler } from "./api.js";
import { eventStream } from "./events.js";
import { showTokenModal, showShortcutsModal, closeModal, showToast } from "./components/modal.js";
import { mountFleet } from "./views/fleet.js";
import { mountJobsList, mountJobDetail } from "./views/job.js";
import { mountDeviceDetail } from "./views/device.js";
import { mountLibrary } from "./views/library.js";
import { mountEvents } from "./views/events.js";
import { mountDemo } from "./views/demo.js";

const state = {
  config: { version: "dev", auth_required: false, readonly: false, demo_enabled: false },
  cleanupView: null,
  authModalOpen: false,
};

function updateNav(activeKey) {
  for (const link of document.querySelectorAll(".nav-link")) {
    link.classList.toggle("active", link.dataset.nav === activeKey);
  }
}

function updateLockButton() {
  const btn = document.getElementById("lock-btn");
  if (!btn) return;
  const show = Boolean(state.config.auth_required && getToken());
  btn.classList.toggle("hidden", !show);
}

function parseRoute() {
  const raw = (window.location.hash || "#/fleet").replace(/^#\/?/, "");
  const parts = raw.split("/").filter(Boolean);
  if (parts.length === 0 || parts[0] === "fleet") {
    return { nav: "fleet", mount: mountFleet, params: {} };
  }
  if (parts[0] === "devices" && parts[1]) {
    return { nav: "fleet", mount: mountDeviceDetail, params: { id: decodeURIComponent(parts[1]) } };
  }
  if (parts[0] === "jobs" && parts[1]) {
    return { nav: "jobs", mount: mountJobDetail, params: { id: decodeURIComponent(parts[1]) } };
  }
  if (parts[0] === "jobs") {
    return { nav: "jobs", mount: mountJobsList, params: {} };
  }
  if (parts[0] === "library") {
    return { nav: "library", mount: mountLibrary, params: {} };
  }
  if (parts[0] === "events") {
    return { nav: "events", mount: mountEvents, params: {} };
  }
  if (parts[0] === "demo") {
    return { nav: "demo", mount: mountDemo, params: {} };
  }
  return { nav: "fleet", mount: mountFleet, params: {} };
}

function renderRoute() {
  if (state.cleanupView) {
    try { state.cleanupView(); } catch { /* ignore */ }
    state.cleanupView = null;
  }
  const main = document.getElementById("main-view");
  if (!main) return;
  const route = parseRoute();
  updateNav(route.nav);
  const cleanup = route.mount(main, route.params, { config: state.config });
  if (typeof cleanup === "function") {
    state.cleanupView = cleanup;
  }
}

function promptForToken(errorText = "") {
  if (state.authModalOpen) return;
  state.authModalOpen = true;
  eventStream.stop();
  showTokenModal({
    errorText,
    onSubmit: (tok) => {
      state.authModalOpen = false;
      setToken(tok);
      updateLockButton();
      eventStream.start();
      renderRoute();
    },
  });
}

async function pollReadyz() {
  const pill = document.getElementById("kernel-status");
  if (!pill) return;
  const dot = pill.querySelector(".dot");
  const txt = pill.querySelector(".status-text");
  try {
    const res = await getReadyz();
    if (res.ok) {
      dot.className = "dot dot-ok";
      txt.textContent = "Kernel OK";
    } else if (res.data && res.data.status === "draining") {
      dot.className = "dot dot-warn";
      txt.textContent = `Draining (${res.data.active_jobs || 0})`;
    } else {
      dot.className = "dot dot-err";
      txt.textContent = `HTTP ${res.status}`;
    }
  } catch {
    dot.className = "dot dot-err";
    txt.textContent = "Unreachable";
  }
}

async function init() {
  state.config = await getUIConfig();

  const verEl = document.getElementById("version-badge");
  if (verEl) verEl.textContent = state.config.version || "dev";

  const roEl = document.getElementById("readonly-badge");
  if (roEl) roEl.classList.toggle("hidden", !state.config.readonly);

  const demoNav = document.getElementById("demo-nav-link");
  if (demoNav) demoNav.classList.toggle("hidden", !(state.config.demo_enabled && !state.config.readonly));

  const lockBtn = document.getElementById("lock-btn");
  if (lockBtn) {
    lockBtn.addEventListener("click", () => {
      clearToken();
      updateLockButton();
      eventStream.stop();
      showToast("Session token cleared", "info");
      promptForToken();
    });
  }
  updateLockButton();

  setUnauthorizedHandler(() => {
    clearToken();
    updateLockButton();
    promptForToken("Token rejected or missing (401 Unauthorized).");
  });

  // Stream status indicator
  eventStream.onStatus((st) => {
    const pill = document.getElementById("stream-status");
    if (!pill) return;
    const dot = pill.querySelector(".dot");
    const txt = pill.querySelector(".status-text");
    if (st === "connected") {
      dot.className = "dot dot-ok";
      txt.textContent = "Live";
    } else if (st === "reconnecting") {
      dot.className = "dot dot-warn";
      txt.textContent = "Reconnecting";
    } else if (st === "unauthorized") {
      dot.className = "dot dot-err";
      txt.textContent = "Locked";
    } else {
      dot.className = "dot dot-muted";
      txt.textContent = "Idle";
    }
  });

  pollReadyz();
  setInterval(pollReadyz, 10000);

  // Light / Dark theme toggle (defaults to dark NOC theme)
  const themeBtn = document.getElementById("theme-btn");
  const applyTheme = (mode) => {
    const t = mode === "light" ? "light" : "dark";
    document.documentElement.dataset.theme = t;
    if (themeBtn) themeBtn.textContent = t === "light" ? "Dark" : "Light";
    try { localStorage.setItem("shoal_theme", t); } catch { /* ignore */ }
  };
  let savedTheme = "dark";
  try { savedTheme = localStorage.getItem("shoal_theme") || "dark"; } catch { /* ignore */ }
  applyTheme(savedTheme);
  if (themeBtn) {
    themeBtn.addEventListener("click", () => {
      applyTheme(document.documentElement.dataset.theme === "light" ? "dark" : "light");
    });
  }

  // Keyboard shortcuts: g f/j/l/e/d, ?, Esc
  let pendingG = false;
  let pendingGTimer = null;
  window.addEventListener("keydown", (e) => {
    if (e.metaKey || e.ctrlKey || e.altKey) return;
    const tag = (e.target && e.target.tagName) ? e.target.tagName.toLowerCase() : "";
    if (tag === "input" || tag === "textarea" || tag === "select" || (e.target && e.target.isContentEditable)) {
      return;
    }
    if (e.key === "Escape") {
      if (!state.authModalOpen) closeModal();
      pendingG = false;
      return;
    }
    if (e.key === "?") {
      showShortcutsModal({ demoEnabled: Boolean(state.config.demo_enabled && !state.config.readonly) });
      pendingG = false;
      return;
    }
    if (pendingG) {
      pendingG = false;
      clearTimeout(pendingGTimer);
      const k = e.key.toLowerCase();
      if (k === "f") window.location.hash = "#/fleet";
      else if (k === "j") window.location.hash = "#/jobs";
      else if (k === "l") window.location.hash = "#/library";
      else if (k === "e") window.location.hash = "#/events";
      else if (k === "d" && state.config.demo_enabled && !state.config.readonly) window.location.hash = "#/demo";
      return;
    }
    if (e.key.toLowerCase() === "g") {
      pendingG = true;
      clearTimeout(pendingGTimer);
      pendingGTimer = setTimeout(() => { pendingG = false; }, 1000);
    }
  });

  window.addEventListener("hashchange", renderRoute);

  if (state.config.auth_required && !getToken()) {
    promptForToken();
  } else {
    eventStream.start();
    renderRoute();
  }
}

init();
