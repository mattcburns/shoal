#!/usr/bin/env python3
# SPDX-License-Identifier: AGPL-3.0-or-later
"""Shoal Lab Mission Control — Optional zero-dependency live demo UI for Shoal."""
import http.server
import json
import os
import subprocess
import threading
import urllib.error
import urllib.request
from socketserver import ThreadingMixIn

SHOAL_API = os.environ.get("SHOAL_API_URL", "http://192.168.124.1:8088").rstrip("/")
SHOAL_REPO_DIR = os.environ.get("SHOAL_REPO_DIR", "/root/shoal")
SHOAL_BMC_URL = os.environ.get("SHOAL_BMC_URL", "http://127.0.0.1:8001").rstrip("/")
SHOAL_SERIAL_BIND_IP = os.environ.get("SHOAL_SERIAL_BIND_IP", "127.0.0.1")
BIND_HOST = os.environ.get("DEMO_BIND_HOST", "127.0.0.1")
BIND_PORT = int(os.environ.get("DEMO_BIND_PORT", "8090"))

NODES = {
    "shoal-uefi-1": {"serial": f"{SHOAL_SERIAL_BIND_IP}:4401", "desc": "UEFI · 40G SATA · Air-Gapped"},
    "shoal-uefi-2": {"serial": f"{SHOAL_SERIAL_BIND_IP}:4402", "desc": "UEFI · 40G SATA · Air-Gapped"},
    "shoal-hw-1":   {"serial": f"{SHOAL_SERIAL_BIND_IP}:4404", "desc": "UEFI · Multi-Disk + NICs"},
}

demo_lock = threading.Lock()
demo_state = {"running": False, "node": None, "job_id": None, "step": "idle", "output": "", "error": ""}

HTML = r"""<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="utf-8" />
<meta name="viewport" content="width=device-width,initial-scale=1" />
<title>Shoal — Live Bare-Metal Mission Control</title>
<style>
  :root {
    --bg: #0b0f17; --panel: #111827; --panel2: #161f31; --border: #243047;
    --text: #e5edf7; --muted: #8b9bb4; --accent: #38bdf8; --accent2: #818cf8;
    --ok: #34d399; --warn: #fbbf24; --err: #f87171; --mono: ui-monospace, SFMono-Regular, Menlo, Consolas, monospace;
  }
  * { box-sizing: border-box; }
  body { margin: 0; font-family: system-ui, -apple-system, Segoe UI, Roboto, sans-serif; background: var(--bg); color: var(--text); font-size: 13px; }
  header { display: flex; align-items: center; justify-content: space-between; padding: 12px 20px; border-bottom: 1px solid var(--border); background: var(--panel); gap: 12px; flex-wrap: wrap; }
  .brand { display: flex; align-items: center; gap: 10px; font-weight: 700; font-size: 15px; letter-spacing: 0.2px; }
  .dot { width: 9px; height: 9px; border-radius: 50%; background: var(--ok); box-shadow: 0 0 8px var(--ok); }
  .dot.busy { background: var(--warn); box-shadow: 0 0 8px var(--warn); animation: pulse 1s infinite; }
  @keyframes pulse { 50% { opacity: 0.35; } }
  .controls { display: flex; align-items: center; gap: 8px; flex-wrap: wrap; }
  select, button { background: var(--panel2); color: var(--text); border: 1px solid var(--border); border-radius: 6px; padding: 6px 10px; font-size: 12px; cursor: pointer; }
  button.primary { background: linear-gradient(135deg, #0284c7, #4f46e5); border: none; font-weight: 600; color: #fff; padding: 7px 14px; }
  button.danger { background: linear-gradient(135deg, #b91c1c, #ea580c); border: none; font-weight: 600; color: #fff; padding: 7px 12px; }
  button.primary:disabled, button.danger:disabled { opacity: 0.5; cursor: not-allowed; }
  .badge { font-family: var(--mono); font-size: 11px; padding: 2px 7px; border-radius: 999px; border: 1px solid var(--border); background: var(--panel2); color: var(--muted); }
  .badge.ok { color: var(--ok); border-color: rgba(52,211,153,0.35); background: rgba(52,211,153,0.08); }
  .badge.active { color: var(--warn); border-color: rgba(251,191,36,0.4); background: rgba(251,191,36,0.1); }
  .badge.err { color: var(--err); border-color: rgba(248,113,113,0.4); }
  main { display: grid; grid-template-columns: 300px 1fr; gap: 14px; padding: 14px 20px; max-width: 1500px; margin: 0 auto; }
  @media (max-width: 960px) { main { grid-template-columns: 1fr; } }
  .card { background: var(--panel); border: 1px solid var(--border); border-radius: 10px; overflow: hidden; }
  .card-h { padding: 10px 14px; border-bottom: 1px solid var(--border); display: flex; justify-content: space-between; align-items: center; font-weight: 600; font-size: 12px; color: var(--muted); text-transform: uppercase; letter-spacing: 0.6px; }
  .card-b { padding: 12px 14px; }
  .job-item { width: 100%; text-align: left; background: transparent; border: none; border-bottom: 1px solid var(--border); padding: 10px 14px; color: var(--text); display: block; border-radius: 0; }
  .job-item:hover { background: var(--panel2); }
  .job-item.sel { background: rgba(56,189,248,0.09); border-left: 3px solid var(--accent); padding-left: 11px; }
  .row { display: flex; justify-content: space-between; align-items: center; gap: 8px; }
  .mono { font-family: var(--mono); }
  .muted { color: var(--muted); }
  .kpi-grid { display: grid; grid-template-columns: repeat(4, 1fr); gap: 10px; margin-bottom: 14px; }
  @media (max-width: 720px) { .kpi-grid { grid-template-columns: repeat(2, 1fr); } }
  .kpi { background: var(--panel2); border: 1px solid var(--border); border-radius: 8px; padding: 10px 12px; }
  .kpi .lbl { font-size: 11px; color: var(--muted); }
  .kpi .val { font-family: var(--mono); font-size: 13px; font-weight: 600; margin-top: 4px; }
  .grid2 { display: grid; grid-template-columns: 1.1fr 0.9fr; gap: 14px; }
  @media (max-width: 1100px) { .grid2 { grid-template-columns: 1fr; } }
  .wf-row { display: flex; align-items: center; gap: 8px; padding: 4px 0; font-size: 12px; }
  .wf-name { width: 145px; font-family: var(--mono); color: var(--muted); white-space: nowrap; overflow: hidden; text-overflow: ellipsis; }
  .wf-track { flex: 1; height: 12px; background: var(--bg); border: 1px solid var(--border); border-radius: 4px; position: relative; overflow: hidden; }
  .wf-bar { position: absolute; top: 0; bottom: 0; border-radius: 3px; background: linear-gradient(90deg, var(--accent), var(--accent2)); min-width: 4px; }
  .wf-dur { width: 64px; text-align: right; font-family: var(--mono); color: var(--muted); }
  .ev-list { max-height: 290px; overflow-y: auto; font-family: var(--mono); font-size: 11.5px; }
  .ev { padding: 6px 0; border-bottom: 1px solid rgba(36,48,71,0.6); display: grid; grid-template-columns: 44px 150px 1fr; gap: 8px; }
  .tags { display: flex; flex-wrap: wrap; gap: 6px; margin-top: 8px; }
  pre { margin: 0; background: var(--bg); border: 1px solid var(--border); border-radius: 8px; padding: 10px; font-family: var(--mono); font-size: 11.5px; color: #cbd5e1; overflow-x: auto; max-height: 180px; white-space: pre-wrap; }
  .tabs { display: flex; gap: 6px; }
  .tab { font-size: 11px; padding: 4px 9px; border-radius: 5px; }
  .tab.on { background: var(--accent); color: #06101c; border-color: var(--accent); font-weight: 600; }
</style>
</head>
<body>
<header>
  <div class="brand">
    <span id="healthDot" class="dot"></span>
    <span>Shoal Mission Control</span>
    <span class="badge">AI-Native Bare-Metal Kernel</span>
  </div>
  <div class="controls">
    <select id="nodeSel">
      <option value="shoal-uefi-1">shoal-uefi-1 (UEFI · Air-Gapped)</option>
      <option value="shoal-uefi-2">shoal-uefi-2 (UEFI · Air-Gapped)</option>
      <option value="shoal-hw-1">shoal-hw-1 (UEFI · Multi-Disk)</option>
    </select>
    <button id="runBtn" class="primary">⚡ Run Live Hardware Inspect</button>
    <button id="faultBtn" class="danger">💥 Inject Broken fstab</button>
    <span id="runStatus" class="badge">Ready</span>
  </div>
</header>

<main>
  <div style="display:flex;flex-direction:column;gap:14px;">
    <div class="card">
      <div class="card-h"><span>Recent Jobs</span><span id="jobCount" class="mono">0</span></div>
      <div id="jobList" style="max-height:360px;overflow-y:auto;"></div>
    </div>
    <div class="card">
      <div class="card-h">
        <div class="tabs">
          <button class="tab on" id="tabScripts">Seed Scripts</button>
          <button class="tab" id="tabGuidance">Guidance Store</button>
        </div>
      </div>
      <div id="sidePanel" class="card-b" style="max-height:240px;overflow-y:auto;font-size:12px;"></div>
    </div>
  </div>

  <div style="display:flex;flex-direction:column;gap:14px;">
    <div class="card">
      <div class="card-h">
        <span id="selTitle" class="mono">Select a job</span>
        <div class="row">
          <span id="selState" class="badge">—</span>
          <span id="selSeq" class="badge">seq —</span>
        </div>
      </div>
      <div class="card-b">
        <div class="kpi-grid">
          <div class="kpi"><div class="lbl">Target Device</div><div id="kDev" class="val">—</div></div>
          <div class="kpi"><div class="lbl">Safety Gate</div><div id="kSafe" class="val">—</div></div>
          <div class="kpi"><div class="lbl">VirtualISO</div><div id="kIso" class="val">—</div></div>
          <div class="kpi"><div class="lbl">OOB Receipt</div><div id="kReceipt" class="val">—</div></div>
        </div>
        <div class="muted" style="font-size:11px;">DISCOVERED HARDWARE &amp; BMC FINGERPRINT TAGS</div>
        <div id="kTags" class="tags"></div>
      </div>
    </div>

    <div class="grid2">
      <div class="card">
        <div class="card-h"><span>W3C Trace Waterfall</span><span id="traceId" class="mono">—</span></div>
        <div id="wfBox" class="card-b"><span class="muted">No trace loaded</span></div>
      </div>
      <div class="card">
        <div class="card-h"><span>Live Demo Output / Receipt</span><span id="demoStep" class="mono">idle</span></div>
        <div class="card-b"><pre id="liveOut">Click "⚡ Run Live Hardware Inspect" to boot shoal-live over Redfish Virtual Media + air-gapped SOL, or "💥 Inject Broken fstab" to set up an AI rescue scenario.</pre></div>
      </div>
    </div>

    <div class="card">
      <div class="card-h"><span>Causal Event Stream (<span class="mono">/v1/events/since</span>)</span><span id="evCount" class="mono">0 events</span></div>
      <div id="evList" class="card-b ev-list"></div>
    </div>
  </div>
</main>

<script>
let selectedJobId = null;
let sideTab = "scripts";
let scriptsCache = [];
let guidanceCache = [];

async function getJSON(url) {
  const r = await fetch(url);
  if (!r.ok) throw new Error(r.status + " " + url);
  return r.json();
}

function fmtDur(ms) {
  return ms >= 1000 ? (ms / 1000).toFixed(2) + " s" : ms + " ms";
}

function renderSide() {
  const box = document.getElementById("sidePanel");
  if (sideTab === "scripts") {
    box.innerHTML = scriptsCache.map(s =>
      `<div style="padding:6px 0;border-bottom:1px solid var(--border);">
        <div class="mono" style="color:var(--accent);">${s.id}</div>
        <div class="muted" style="font-size:11px;margin-top:2px;">${s.description || s.title || "Built-in Layer 0 seed pack"}</div>
      </div>`
    ).join("") || '<span class="muted">None</span>';
  } else {
    box.innerHTML = guidanceCache.map(g =>
      `<div style="padding:6px 0;border-bottom:1px solid var(--border);">
        <div class="row"><span class="mono" style="color:var(--ok);">${g.id}</span><span class="badge">${g.kind}</span></div>
        <div class="muted" style="font-size:11px;margin-top:2px;">${g.title}</div>
      </div>`
    ).join("") || '<span class="muted">None</span>';
  }
}

document.getElementById("tabScripts").onclick = () => {
  sideTab = "scripts";
  document.getElementById("tabScripts").classList.add("on");
  document.getElementById("tabGuidance").classList.remove("on");
  renderSide();
};
document.getElementById("tabGuidance").onclick = () => {
  sideTab = "guidance";
  document.getElementById("tabGuidance").classList.add("on");
  document.getElementById("tabScripts").classList.remove("on");
  renderSide();
};

async function refreshJobs() {
  const data = await getJSON("/api/v1/agent/jobs");
  const jobs = (data.jobs || []).slice().sort((a, b) => (b.created_at || "").localeCompare(a.created_at || ""));
  document.getElementById("jobCount").textContent = jobs.length;
  if (!selectedJobId && jobs.length) selectedJobId = jobs[0].job_id;
  const list = document.getElementById("jobList");
  list.innerHTML = jobs.map(j => {
    const cls = j.state === "completed" ? "ok" : j.state === "active" ? "active" : "err";
    return `<button class="job-item ${j.job_id === selectedJobId ? "sel" : ""}" data-id="${j.job_id}">
      <div class="row"><span class="mono" style="font-weight:600;">${j.device_id}</span><span class="badge ${cls}">${j.state}</span></div>
      <div class="mono muted" style="font-size:11px;margin-top:2px;">${j.job_id}</div>
      <div class="muted" style="font-size:11px;margin-top:2px;white-space:nowrap;overflow:hidden;text-overflow:ellipsis;">${j.intent || ""}</div>
    </button>`;
  }).join("");
  list.querySelectorAll(".job-item").forEach(btn => {
    btn.onclick = () => { selectedJobId = btn.dataset.id; refreshSelected(); refreshJobs(); };
  });
  const sel = jobs.find(j => j.job_id === selectedJobId);
  if (sel) renderJobCard(sel);
}

function renderJobCard(j) {
  document.getElementById("selTitle").textContent = j.job_id + " — " + (j.intent || "");
  const st = document.getElementById("selState");
  st.textContent = j.state;
  st.className = "badge " + (j.state === "completed" ? "ok" : j.state === "active" ? "active" : "err");
  document.getElementById("selSeq").textContent = "seq " + (j.start_seq || 0) + " → " + (j.latest_seq || 0);
  document.getElementById("kDev").textContent = j.device_id;
  document.getElementById("kSafe").textContent = j.allow_destructive ? "Destructive Enabled" : "RO Disks (Safe)";
  const m = (j.mounts || [])[0];
  document.getElementById("kIso").textContent = m ? `${(m.size_bytes/1048576).toFixed(1)} MiB (${m.last_milestone_pct}%)` : "None";
  const ok = j.receipt && j.receipt.hygiene_assertion_id;
  document.getElementById("kReceipt").textContent = ok ? "✓ " + j.receipt.hygiene_assertion_id : (j.state === "active" ? "In Progress…" : "—");
  const tags = j.fingerprint_tags || [];
  document.getElementById("kTags").innerHTML = tags.map(t => `<span class="badge">${t}</span>`).join("") || '<span class="muted">Pending discovery…</span>';
}

async function refreshSelected() {
  if (!selectedJobId) return;
  try {
    const tr = await getJSON("/api/v1/agent/jobs/" + selectedJobId + "/trace");
    document.getElementById("traceId").textContent = tr.trace_id ? tr.trace_id.slice(0, 16) + "…" : "—";
    const spans = tr.spans || [];
    if (spans.length) {
      const t0 = Math.min(...spans.map(s => Date.parse(s.start_time || 0)));
      const t1 = Math.max(...spans.map(s => Date.parse(s.start_time || 0) + (s.duration_ms || 0)));
      const total = Math.max(t1 - t0, 1);
      document.getElementById("wfBox").innerHTML = spans.map(s => {
        const left = ((Date.parse(s.start_time || 0) - t0) / total) * 100;
        const width = Math.max(((s.duration_ms || 1) / total) * 100, 2);
        return `<div class="wf-row">
          <span class="wf-name" title="${s.name}">${s.name}</span>
          <div class="wf-track"><div class="wf-bar" style="left:${left.toFixed(1)}%;width:${width.toFixed(1)}%;"></div></div>
          <span class="wf-dur">${fmtDur(s.duration_ms || 0)}</span>
        </div>`;
      }).join("");
    }
  } catch {
    document.getElementById("wfBox").innerHTML = '<span class="muted">Trace available once spans record…</span>';
  }
  try {
    const ev = await getJSON("/api/v1/events/since?job_id=" + encodeURIComponent(selectedJobId) + "&limit=100");
    const list = (ev.events || []).slice().reverse();
    document.getElementById("evCount").textContent = list.length + " events";
    document.getElementById("evList").innerHTML = list.map(e =>
      `<div class="ev">
        <span class="muted">#${e.seq}</span>
        <span style="color:var(--accent);">${e.type}</span>
        <span>${e.summary || ""}</span>
      </div>`
    ).join("") || '<span class="muted">No events yet</span>';
  } catch {}
}

async function refreshDemoStatus() {
  const st = await getJSON("/demo/status");
  const btn = document.getElementById("runBtn");
  const fbtn = document.getElementById("faultBtn");
  const dot = document.getElementById("healthDot");
  const badge = document.getElementById("runStatus");
  btn.disabled = st.running;
  fbtn.disabled = st.running;
  dot.className = st.running ? "dot busy" : "dot";
  badge.textContent = st.running ? `Running on ${st.node}: ${st.step}` : (st.error ? "Error" : "Ready");
  badge.className = "badge " + (st.running ? "active" : st.error ? "err" : "ok");
  document.getElementById("demoStep").textContent = st.step;
  if (st.output || st.error) {
    document.getElementById("liveOut").textContent = (st.output + (st.error ? "\nERROR: " + st.error : "")).trim();
  }
  if (st.running && st.job_id && st.job_id !== selectedJobId) {
    selectedJobId = st.job_id;
  }
}

document.getElementById("runBtn").onclick = async () => {
  const node = document.getElementById("nodeSel").value;
  await fetch("/demo/run-inspect", {
    method: "POST",
    headers: {"Content-Type": "application/json"},
    body: JSON.stringify({node})
  });
  await refreshDemoStatus();
};

document.getElementById("faultBtn").onclick = async () => {
  const node = document.getElementById("nodeSel").value;
  await fetch("/demo/inject-fault", {
    method: "POST",
    headers: {"Content-Type": "application/json"},
    body: JSON.stringify({node})
  });
  await refreshDemoStatus();
};

async function init() {
  try {
    const [sc, gd] = await Promise.all([getJSON("/api/v1/agent/scripts"), getJSON("/api/v1/agent/guidance")]);
    scriptsCache = sc.scripts || [];
    guidanceCache = gd.guidance || [];
    renderSide();
  } catch {}
  await refreshJobs();
  await refreshSelected();
  await refreshDemoStatus();
  setInterval(async () => {
    await refreshDemoStatus();
    await refreshJobs();
    await refreshSelected();
  }, 2000);
}
init();
</script>
</body>
</html>
"""

def run_cli(args, env):
    p = subprocess.run(["shoal"] + args, capture_output=True, text=True, env=env, timeout=210)
    if p.returncode != 0:
        raise RuntimeError(f"shoal {' '.join(args)} failed ({p.returncode}): {p.stderr.strip() or p.stdout.strip()}")
    return json.loads(p.stdout) if p.stdout.strip().startswith("{") else {"raw": p.stdout}

def load_lab_env():
    env = os.environ.copy()
    env_file = "/etc/shoal/lab.env"
    if os.path.exists(env_file):
        with open(env_file) as f:
            for line in f:
                line = line.strip()
                if not line or line.startswith("#") or "=" not in line:
                    continue
                k, v = line.split("=", 1)
                env[k.strip()] = v.strip().strip('"').strip("'")
    env["SHOAL_API_URL"] = SHOAL_API
    return env

def run_demo_worker(node):
    env = load_lab_env()
    serial = NODES[node]["serial"]
    job_id = None
    def log(msg):
        demo_state["output"] += msg + "\n"
    try:
        demo_state.update(step="job.start", output="", error="", job_id=None)
        log(f"▶ Leasing {node} (non-destructive, RO disks)...")
        res = run_cli([
            "job", "start", "-device", node, "-system-id", node,
            "-bmc-url", SHOAL_BMC_URL, "-serial-target", serial,
            "-intent", f"Live Mission Control demo on {node}", "-allow-disruptive"
        ], env)
        job_id = res["job"]["job_id"]
        demo_state["job_id"] = job_id
        log(f"✓ Leased {job_id} (matched {len(res.get('matched_guidance') or [])} guidance docs)")

        demo_state["step"] = "guest.boot-live"
        log("▶ Booting zero-copy shoal-live VirtualISO over Redfish + SOL...")
        boot = run_cli(["guest", "boot-live", "-job", job_id, "-timeout", "3m"], env)
        tags = (boot.get("hello") or {}).get("hardware_tags") or []
        log(f"✓ shoal-guestd ready | read_only_disks={(boot.get('hello') or {}).get('read_only_disks')} | tags={', '.join(tags)}")

        demo_state["step"] = "guest.exec"
        log("▶ Running live hardware inspection over air-gapped SOL...")
        ex = run_cli(["guest", "exec", "-job", job_id, "--", "sh", "-c",
                      "uname -sr; lsblk -o NAME,SIZE,RO,TYPE,MODEL,TRAN; ip -br link"], env)
        log((ex.get("response") or {}).get("stdout", "").strip())

        demo_state["step"] = "media.eject + verify"
        run_cli(["media", "eject", "-job", job_id], env)
        ver = run_cli(["verify", "bmc-hygiene", "-job", job_id], env)
        log(f"✓ {(ver.get('assertion') or {}).get('summary', 'BMC hygiene verified')}")

        demo_state["step"] = "job.complete"
        run_cli(["job", "complete", "-job", job_id, "-summary", f"Live Mission Control demo on {node} completed"], env)
        log("✓ Job completed & lease released.")
        demo_state["step"] = "completed"
    except Exception as e:
        demo_state["error"] = str(e)
        demo_state["step"] = "failed"
        if job_id:
            try:
                subprocess.run(["shoal", "job", "cancel", "-job", job_id, "-reason", "demo cleanup"], env=env, timeout=20)
            except Exception:
                pass
    finally:
        with demo_lock:
            demo_state["running"] = False

def run_fault_worker(node):
    env = os.environ.copy()
    env["ANSIBLE_CONFIG"] = os.path.join(SHOAL_REPO_DIR, "lab/ansible/ansible.cfg")
    try:
        demo_state.update(
            step="injecting broken /etc/fstab",
            output=f"💥 Running inject-fault.yml on {node}...\n(Provisions Ubuntu 24.04 if blank, appends bad UUID to /etc/fstab, and reboots into emergency mode)\n",
            error="",
            job_id=None,
        )
        p = subprocess.run(
            [
                "ansible-playbook",
                "-i", os.path.join(SHOAL_REPO_DIR, "lab/ansible/inventory/local.yml"),
                os.path.join(SHOAL_REPO_DIR, "lab/ansible/playbooks/inject-fault.yml"),
                "-e", f"target_node={node}",
            ],
            capture_output=True, text=True, env=env, cwd=SHOAL_REPO_DIR, timeout=300,
        )
        if p.returncode != 0:
            raise RuntimeError((p.stderr or p.stdout)[-800:])
        demo_state["output"] += f"\n✓ Fault injected on {node}!\nServer is rebooting into systemd emergency mode on SOL.\nHand it to an AI agent to diagnose & repair!"
        demo_state["step"] = "fault active (emergency mode)"
    except Exception as e:
        demo_state["error"] = str(e)
        demo_state["step"] = "failed"
    finally:
        with demo_lock:
            demo_state["running"] = False

class Handler(http.server.BaseHTTPRequestHandler):
    def log_message(self, fmt, *args):
        pass

    def _send(self, code, body, ctype="application/json"):
        data = body.encode("utf-8") if isinstance(body, str) else body
        self.send_response(code)
        self.send_header("Content-Type", ctype)
        self.send_header("Content-Length", str(len(data)))
        self.end_headers()
        self.wfile.write(data)

    def do_GET(self):
        if self.path == "/" or self.path.startswith("/?"):
            return self._send(200, HTML, "text/html; charset=utf-8")
        if self.path == "/demo/status":
            return self._send(200, json.dumps(demo_state))
        if self.path.startswith("/api/"):
            target = SHOAL_API + self.path[4:]
            try:
                with urllib.request.urlopen(target, timeout=10) as resp:
                    return self._send(resp.status, resp.read(), resp.headers.get("Content-Type", "application/json"))
            except urllib.error.HTTPError as e:
                return self._send(e.code, e.read(), "application/json")
            except Exception as e:
                return self._send(502, json.dumps({"error": str(e)}))
        self._send(404, json.dumps({"error": "not found"}))

    def do_POST(self):
        if self.path == "/demo/run-inspect":
            length = int(self.headers.get("Content-Length", "0"))
            body = json.loads(self.rfile.read(length) or b"{}")
            node = body.get("node", "shoal-uefi-1")
            if node not in NODES:
                return self._send(400, json.dumps({"error": "unknown node"}))
            with demo_lock:
                if demo_state["running"]:
                    return self._send(409, json.dumps({"error": "demo already running"}))
                demo_state["running"] = True
                demo_state["node"] = node
            threading.Thread(target=run_demo_worker, args=(node,), daemon=True).start()
            return self._send(202, json.dumps({"started": True, "node": node}))
        if self.path == "/demo/inject-fault":
            length = int(self.headers.get("Content-Length", "0"))
            body = json.loads(self.rfile.read(length) or b"{}")
            node = body.get("node", "shoal-uefi-2")
            if node not in NODES:
                return self._send(400, json.dumps({"error": "unknown node"}))
            with demo_lock:
                if demo_state["running"]:
                    return self._send(409, json.dumps({"error": "demo already running"}))
                demo_state["running"] = True
                demo_state["node"] = node
            threading.Thread(target=run_fault_worker, args=(node,), daemon=True).start()
            return self._send(202, json.dumps({"started": True, "node": node, "fault": "broken-fstab"}))
        self._send(404, json.dumps({"error": "not found"}))

class ThreadedHTTPServer(ThreadingMixIn, http.server.HTTPServer):
    daemon_threads = True

if __name__ == "__main__":
    print(f"Shoal Mission Control listening on http://{BIND_HOST}:{BIND_PORT} -> {SHOAL_API}", flush=True)
    ThreadedHTTPServer((BIND_HOST, BIND_PORT), Handler).serve_forever()
