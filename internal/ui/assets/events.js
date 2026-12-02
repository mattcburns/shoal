// Background long-poll client for GET /v1/events/wait with pub/sub dispatch.

import { apiFetch, APIError } from "./api.js";

class EventStream {
  constructor() {
    this.running = false;
    this.afterSeq = 0;
    this.abortCtrl = null;
    this.listeners = new Set();
    this.statusListeners = new Set();
    this.status = "idle";
  }

  subscribe(fn) {
    this.listeners.add(fn);
    return () => this.listeners.delete(fn);
  }

  onStatus(fn) {
    this.statusListeners.add(fn);
    fn(this.status);
    return () => this.statusListeners.delete(fn);
  }

  setStatus(s) {
    if (this.status === s) return;
    this.status = s;
    for (const fn of this.statusListeners) {
      try { fn(s); } catch { /* ignore */ }
    }
  }

  start(initialSeq = 0) {
    if (initialSeq > this.afterSeq) this.afterSeq = initialSeq;
    if (this.running) return;
    this.running = true;
    this._loop();
  }

  stop() {
    this.running = false;
    if (this.abortCtrl) {
      this.abortCtrl.abort();
      this.abortCtrl = null;
    }
    this.setStatus("idle");
  }

  async _loop() {
    let backoffMs = 1000;
    // Seed afterSeq from history if starting fresh so we only stream new events.
    if (this.afterSeq === 0) {
      try {
        const hist = await apiFetch("/v1/events/history?limit=1", { skipAuthPrompt: true });
        if (hist && typeof hist.latest_seq === "number") {
          this.afterSeq = hist.latest_seq;
        }
      } catch (err) {
        if (err instanceof APIError && err.status === 401) {
          this.setStatus("unauthorized");
          this.running = false;
          return;
        }
      }
    }

    while (this.running) {
      this.abortCtrl = new AbortController();
      try {
        this.setStatus("connected");
        const url = `/v1/events/wait?after_seq=${this.afterSeq}&timeout=25s&limit=100`;
        const res = await apiFetch(url, { signal: this.abortCtrl.signal, skipAuthPrompt: true });
        backoffMs = 1000;
        if (res && typeof res.latest_seq === "number" && res.latest_seq > this.afterSeq) {
          this.afterSeq = res.latest_seq;
        }
        const evs = (res && Array.isArray(res.events)) ? res.events : [];
        if (evs.length > 0) {
          for (const ev of evs) {
            if (ev.seq > this.afterSeq) this.afterSeq = ev.seq;
            for (const fn of this.listeners) {
              try { fn(ev); } catch { /* ignore */ }
            }
          }
        }
      } catch (err) {
        if (!this.running || (err && err.name === "AbortError")) {
          break;
        }
        if (err instanceof APIError && err.status === 401) {
          this.setStatus("unauthorized");
          this.running = false;
          break;
        }
        this.setStatus("reconnecting");
        await new Promise((r) => setTimeout(r, backoffMs));
        backoffMs = Math.min(backoffMs * 2, 10000);
      }
    }
  }
}

export const eventStream = new EventStream();
