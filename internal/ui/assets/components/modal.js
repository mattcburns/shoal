// Modal & toast helpers (zero innerHTML).

import { el, clear } from "../dom.js";

const modalRoot = () => document.getElementById("modal-root");
const toastRoot = () => document.getElementById("toast-root");

export function showToast(message, kind = "info", durationMs = 3500) {
  const root = toastRoot();
  if (!root) return;
  const cls = kind === "err" ? "toast toast-err" : kind === "ok" ? "toast toast-ok" : "toast";
  const node = el("div", { className: cls, text: message });
  root.appendChild(node);
  setTimeout(() => {
    node.remove();
  }, durationMs);
}

export function closeModal() {
  const root = modalRoot();
  if (!root) return;
  clear(root);
  root.classList.add("hidden");
}

export function showTokenModal({ onSubmit, errorText = "" }) {
  const root = modalRoot();
  if (!root) return;
  clear(root);

  const input = el("input", {
    className: "input mono",
    type: "password",
    placeholder: "Paste SHOAL_API_TOKEN",
    autocomplete: "off",
    style: "width: 100%;",
  });

  const errEl = errorText ? el("div", { className: "error-banner", text: errorText }) : null;

  const form = el(
    "form",
    {
      onSubmit: (e) => {
        e.preventDefault();
        const val = input.value.trim();
        if (!val) return;
        closeModal();
        onSubmit(val);
      },
    },
    el("h2", { className: "modal-title", text: "API Token Required" }),
    el("p", {
      className: "modal-desc",
      text: "Enter the server's SHOAL_API_TOKEN. It is kept only in sessionStorage for this browser tab.",
    }),
    errEl,
    input,
    el(
      "div",
      { className: "modal-actions" },
      el("button", { className: "btn btn-primary", type: "submit", text: "Unlock" })
    )
  );

  root.appendChild(el("div", { className: "modal-card" }, form));
  root.classList.remove("hidden");
  setTimeout(() => input.focus(), 10);
}

export function showConfirmModal({ title, description, confirmLabel = "Confirm", danger = false, onConfirm }) {
  const root = modalRoot();
  if (!root) return;
  clear(root);

  const card = el(
    "div",
    { className: "modal-card" },
    el("h2", { className: "modal-title", text: title }),
    el("p", { className: "modal-desc", text: description }),
    el(
      "div",
      { className: "modal-actions" },
      el("button", { className: "btn", type: "button", text: "Cancel", onClick: closeModal }),
      el("button", {
        className: danger ? "btn btn-danger" : "btn btn-primary",
        type: "button",
        text: confirmLabel,
        onClick: () => {
          closeModal();
          onConfirm();
        },
      })
    )
  );

  root.appendChild(card);
  root.classList.remove("hidden");
}

export function showShortcutsModal({ demoEnabled = false }) {
  const root = modalRoot();
  if (!root) return;
  clear(root);

  const rows = [
    ["g f", "Go to Fleet Overview"],
    ["g j", "Go to Jobs"],
    ["g l", "Go to Library"],
    ["g e", "Go to Live Events"],
  ];
  if (demoEnabled) {
    rows.push(["g d", "Go to Demo & Fault Injection"]);
  }
  rows.push(["?", "Show keyboard shortcuts"], ["Esc", "Close modal"]);

  const tbody = el(
    "tbody",
    null,
    ...rows.map(([keys, desc]) =>
      el(
        "tr",
        null,
        el("td", null, ...keys.split(" ").map((k, i) => [i > 0 ? " " : null, el("span", { className: "kbd", text: k })])),
        el("td", { text: desc })
      )
    )
  );

  root.appendChild(
    el(
      "div",
      { className: "modal-card" },
      el("h2", { className: "modal-title", text: "Keyboard Shortcuts" }),
      el("table", null, tbody),
      el(
        "div",
        { className: "modal-actions" },
        el("button", { className: "btn btn-primary", type: "button", text: "Close", onClick: closeModal })
      )
    )
  );
  root.classList.remove("hidden");
}
