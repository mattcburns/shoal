// Incremental SOL Console Viewer + on-demand BMC screenshot capture.

import { el, clear } from "../dom.js";
import { apiFetch, fetchBlobURL } from "../api.js";
import { showToast } from "./modal.js";

// Strip ANSI CSI/OSC escape sequences for clean monospace display in Phase 1.
const ANSI_RE = /\x1b(?:\[[0-9;?]*[ -/]*[@-~]|\][^\x07\x1b]*(?:\x07|\x1b\\)|[@-Z\\-_])/g;
function stripAnsi(s) {
  return String(s || "").replace(ANSI_RE, "").replace(/\r\n/g, "\n");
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

  const header = el(
    "div",
    { className: "panel-header" },
    el("h3", { className: "panel-title" }, "Live Console (SOL)", connBadge),
    el("div", { className: "toolbar" }, pinBtn, !readOnly ? shotBtn : null)
  );

  container.appendChild(el("div", { className: "panel" }, header, pre, shotWrap));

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
          const clean = stripAnsi(res.text);
          buffer = buffer ? buffer + clean : clean;
          // Keep buffer bounded (~200 KB) so long boots stay snappy.
          if (buffer.length > 200000) {
            buffer = buffer.slice(buffer.length - 160000);
          }
          pre.textContent = buffer;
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
