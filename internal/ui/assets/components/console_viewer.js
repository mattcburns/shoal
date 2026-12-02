// Incremental SOL Console Viewer with safe ANSI SGR color rendering,
// on-demand BMC screenshot capture, and interactive SOL send bar.

import { el, clear } from "../dom.js";
import { apiFetch, fetchBlobURL } from "../api.js";
import { showToast } from "./modal.js";

const QUICK_KEYS = [
  { key: "ENTER", label: "Enter" },
  { key: "CTRL_C", label: "Ctrl+C" },
  { key: "ESC", label: "Esc" },
  { key: "TAB", label: "Tab" },
  { key: "F2", label: "F2" },
  { key: "F12", label: "F12" },
];

const ANSI_FG = {
  30: "#64748b",
  31: "#f87171",
  32: "#4ade80",
  33: "#facc15",
  34: "#60a5fa",
  35: "#c084fc",
  36: "#22d3ee",
  37: "#e2e8f0",
  90: "#94a3b8",
  91: "#fca5a5",
  92: "#86efac",
  93: "#fde047",
  94: "#93c5fd",
  95: "#d8b4fe",
  96: "#67e8f9",
  97: "#ffffff",
};

// Strip non-SGR escape sequences (cursor movement, OSC titles, etc.) while keeping \x1b[...m.
const NON_SGR_RE = /\x1b(?:\[[0-9;?]*[ -/]*[@-ln-~]|\][^\x07\x1b]*(?:\x07|\x1b\\)|[@-Z\\-_])/g;
const SGR_TOKEN_RE = /\x1b\[([0-9;]*)m/g;

function renderAnsiInto(pre, rawText) {
  clear(pre);
  const cleaned = String(rawText || "").replace(NON_SGR_RE, "").replace(/\r\n/g, "\n");
  const frag = document.createDocumentFragment();

  let fg = null;
  let bold = false;
  let dim = false;
  let lastIdx = 0;

  SGR_TOKEN_RE.lastIndex = 0;
  let match;
  while ((match = SGR_TOKEN_RE.exec(cleaned)) !== null) {
    if (match.index > lastIdx) {
      appendStyledRun(frag, cleaned.slice(lastIdx, match.index), fg, bold, dim);
    }
    const codes = match[1] ? match[1].split(";").map((n) => parseInt(n, 10)) : [0];
    for (const c of codes) {
      if (Number.isNaN(c) || c === 0) {
        fg = null;
        bold = false;
        dim = false;
      } else if (c === 1) {
        bold = true;
      } else if (c === 2) {
        dim = true;
      } else if (c === 22) {
        bold = false;
        dim = false;
      } else if (c === 39) {
        fg = null;
      } else if (ANSI_FG[c]) {
        fg = ANSI_FG[c];
      }
    }
    lastIdx = SGR_TOKEN_RE.lastIndex;
  }

  if (lastIdx < cleaned.length) {
    appendStyledRun(frag, cleaned.slice(lastIdx), fg, bold, dim);
  }
  pre.appendChild(frag);
}

function appendStyledRun(frag, text, fg, bold, dim) {
  if (!fg && !bold && !dim) {
    frag.appendChild(document.createTextNode(text));
    return;
  }
  const span = document.createElement("span");
  if (fg) span.style.color = fg;
  if (bold) span.style.fontWeight = "600";
  if (dim) span.style.opacity = "0.68";
  span.textContent = text;
  frag.appendChild(span);
}

export function createConsoleViewer(container, { jobId, isActive, readOnly }) {
  clear(container);

  let offset = 0;
  let buffer = "";
  let pinned = true;
  let timer = null;
  let stopped = false;
  let abortCtrl = null;
  let currentShotURL = null;

  const connBadge = el("span", { className: "badge badge-muted", text: "SOL: idle" });
  const pre = el("pre", { className: "console-pre", text: "Waiting for console output…" });
  const shotWrap = el("div", { className: "screenshot-wrap hidden" });

  pre.addEventListener("scroll", () => {
    const nearBottom = pre.scrollHeight - pre.scrollTop - pre.clientHeight < 24;
    pinned = nearBottom;
  });

  const pinBtn = el("button", {
    className: "btn btn-sm btn-ghost",
    type: "button",
    text: "Jump to bottom",
    onClick: () => {
      pinned = true;
      pre.scrollTop = pre.scrollHeight;
    },
  });

  const shotBtn = el("button", {
    className: "btn btn-sm",
    type: "button",
    text: "Capture Screenshot",
    disabled: Boolean(readOnly),
    onClick: async () => {
      shotBtn.disabled = true;
      try {
        const res = await apiFetch(`/v1/agent/jobs/${encodeURIComponent(jobId)}/console/screenshot`, {
          method: "POST",
          body: {},
        });
        const blobId = res && res.blob && res.blob.blob_id;
        if (!blobId) {
          showToast("Screenshot returned no blob ID", "err");
          return;
        }
        const url = await fetchBlobURL(`/v1/agent/blobs/${encodeURIComponent(blobId)}`);
        if (currentShotURL) URL.revokeObjectURL(currentShotURL);
        currentShotURL = url;
        clear(shotWrap);
        shotWrap.appendChild(
          el("img", {
            className: "screenshot-img",
            src: url,
            alt: `BMC screenshot (${res.vendor || "KVM"})`,
          })
        );
        shotWrap.classList.remove("hidden");
        showToast("Captured BMC screenshot", "ok");
      } catch (err) {
        showToast(`Screenshot failed: ${err.message}`, "err");
      } finally {
        shotBtn.disabled = Boolean(readOnly);
      }
    },
  });

  // Interactive SOL send bar (active jobs only, hidden in read-only mode)
  const sendBar = el("div", { className: `console-send-bar${(!isActive || readOnly) ? " hidden" : ""}` });
  const sendInput = el("input", {
    className: "input mono",
    type: "text",
    placeholder: "Send line to SOL (Enter submits with newline)…",
    style: "flex:1;min-width:180px;",
  });

  async function sendPayload(body) {
    try {
      await apiFetch(`/v1/agent/jobs/${encodeURIComponent(jobId)}/console/send`, {
        method: "POST",
        body,
      });
      setTimeout(pollOnce, 250);
    } catch (err) {
      showToast(`SOL send failed: ${err.message}`, "err");
    }
  }

  const sendForm = el(
    "form",
    {
      className: "console-send-form",
      onSubmit: async (e) => {
        e.preventDefault();
        const text = sendInput.value;
        sendInput.value = "";
        await sendPayload(text ? { text: text + "\n" } : { key: "ENTER" });
      },
    },
    sendInput,
    el("button", { className: "btn btn-sm btn-primary", type: "submit", text: "Send" })
  );

  const keyRow = el(
    "div",
    { className: "toolbar" },
    ...QUICK_KEYS.map((k) =>
      el("button", {
        className: "btn btn-sm btn-ghost mono",
        type: "button",
        text: k.label,
        title: `Send ${k.key} over SOL`,
        onClick: () => sendPayload({ key: k.key }),
      })
    )
  );

  sendBar.appendChild(sendForm);
  sendBar.appendChild(keyRow);

  const header = el(
    "div",
    { className: "panel-header" },
    el("h3", { className: "panel-title" }, "Live Console (SOL)", connBadge),
    el("div", { className: "toolbar" }, pinBtn, !readOnly ? shotBtn : null)
  );

  container.appendChild(el("div", { className: "panel" }, header, pre, sendBar, shotWrap));

  async function pollOnce() {
    if (stopped) return;
    abortCtrl = new AbortController();
    try {
      const q = offset > 0 ? `since_offset=${offset}` : "tail=300";
      const res = await apiFetch(`/v1/agent/jobs/${encodeURIComponent(jobId)}/console/read?${q}`, {
        signal: abortCtrl.signal,
        skipAuthPrompt: true,
      });
      if (stopped) return;
      if (res) {
        connBadge.className = res.connected ? "badge badge-ok" : "badge badge-muted";
        connBadge.textContent = res.connected ? "SOL: connected" : "SOL: disconnected";
        if (typeof res.next_offset === "number" && res.next_offset >= offset) {
          offset = res.next_offset;
        }
        if (res.text) {
          buffer = buffer ? buffer + res.text : res.text;
          if (buffer.length > 200000) {
            buffer = buffer.slice(buffer.length - 160000);
          }
          renderAnsiInto(pre, buffer);
          if (pinned) {
            pre.scrollTop = pre.scrollHeight;
          }
        } else if (!buffer) {
          pre.textContent = res.connected ? "(Connected — no serial output yet)" : "(No SOL session output recorded)";
        }
      }
    } catch (err) {
      if (stopped || (err && err.name === "AbortError")) return;
      if (!buffer) {
        pre.textContent = `Console unavailable: ${err.message}`;
      }
      connBadge.className = "badge badge-muted";
      connBadge.textContent = "SOL: unavailable";
    }
  }

  pollOnce();
  if (isActive) {
    timer = setInterval(pollOnce, 1500);
  }

  return {
    refresh: pollOnce,
    setActive(active) {
      sendBar.classList.toggle("hidden", !active || Boolean(readOnly));
      if (!active && timer) {
        clearInterval(timer);
        timer = null;
      } else if (active && !timer && !stopped) {
        timer = setInterval(pollOnce, 1500);
      }
    },
    destroy() {
      stopped = true;
      if (timer) clearInterval(timer);
      if (abortCtrl) abortCtrl.abort();
      if (currentShotURL) URL.revokeObjectURL(currentShotURL);
    },
  };
}
