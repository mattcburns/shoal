// Thin fetch() client for Shoal's /v1/* REST API with sessionStorage Bearer auth.

const TOKEN_KEY = "shoal_api_token";

let onUnauthorizedCb = null;

export function setUnauthorizedHandler(fn) {
  onUnauthorizedCb = fn;
}

export function getToken() {
  try {
    return sessionStorage.getItem(TOKEN_KEY) || "";
  } catch {
    return "";
  }
}

export function setToken(tok) {
  try {
    const clean = (tok || "").trim();
    if (clean) {
      sessionStorage.setItem(TOKEN_KEY, clean);
    } else {
      sessionStorage.removeItem(TOKEN_KEY);
    }
  } catch {
    // Ignore storage errors in restricted contexts.
  }
}

export function clearToken() {
  setToken("");
}

export class APIError extends Error {
  constructor(status, message, code, body) {
    super(message || `HTTP ${status}`);
    this.status = status;
    this.code = code || "";
    this.body = body;
  }
}

export async function apiFetch(path, opts = {}) {
  const headers = new Headers(opts.headers || {});
  const tok = getToken();
  if (tok && !headers.has("Authorization")) {
    headers.set("Authorization", `Bearer ${tok}`);
  }
  if (opts.body && typeof opts.body === "object" && !(opts.body instanceof FormData)) {
    headers.set("Content-Type", "application/json");
    opts = { ...opts, body: JSON.stringify(opts.body) };
  }

  const res = await fetch(path, { ...opts, headers });
  if (res.status === 401) {
    if (onUnauthorizedCb && !opts.skipAuthPrompt) {
      onUnauthorizedCb();
    }
    throw new APIError(401, "Unauthorized — API token required", "unauthorized");
  }

  const ct = res.headers.get("Content-Type") || "";
  let data = null;
  if (ct.includes("application/json")) {
    try {
      data = await res.json();
    } catch {
      data = null;
    }
  } else {
    data = await res.text();
  }

  if (!res.ok) {
    const msg = (data && typeof data === "object" && (data.error || data.message)) || res.statusText || `HTTP ${res.status}`;
    const code = (data && typeof data === "object" && data.code) || "";
    throw new APIError(res.status, msg, code, data);
  }
  return data;
}

export async function fetchBlobURL(path, signal) {
  const headers = new Headers();
  const tok = getToken();
  if (tok) headers.set("Authorization", `Bearer ${tok}`);
  const res = await fetch(path, { headers, signal });
  if (res.status === 401 && onUnauthorizedCb) {
    onUnauthorizedCb();
    throw new APIError(401, "Unauthorized", "unauthorized");
  }
  if (!res.ok) {
    throw new APIError(res.status, `Blob fetch failed (${res.status})`);
  }
  const blob = await res.blob();
  return URL.createObjectURL(blob);
}

export async function getUIConfig() {
  const res = await fetch("/ui/config.json", { cache: "no-store" });
  if (!res.ok) {
    return { version: "dev", auth_required: false, readonly: false, demo_enabled: false };
  }
  return res.json();
}

export async function getReadyz() {
  const res = await fetch("/readyz", { cache: "no-store" });
  let data = {};
  try {
    data = await res.json();
  } catch {
    data = {};
  }
  return { ok: res.ok, status: res.status, data };
}
