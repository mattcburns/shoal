#!/usr/bin/env bash
# SPDX-License-Identifier: AGPL-3.0-or-later
# e2e-switch-setup.sh — Provisions an isolated Linux VRF switch sandbox netns
# (vrf-ctrl, mgmt, vrf-art), constrained loopback ext4 flash, tmpfs scratch,
# RFC 9110 HTTP Range + ETag artifact server, and optional host TCP proxies
# for testing Shoal switch-as-a-service deployment locally and in CI.
set -euo pipefail

CMD="${1:-setup}"
ENV_OUT="${2:-/tmp/shoal-switch-e2e.env}"

NETNS="${SHOAL_SWITCH_NETNS:-shoal-switch}"
BASE_DIR="${SHOAL_SWITCH_BASE_DIR:-/var/lib/shoal-switch-lab}"
FLASH_MB="${SHOAL_SWITCH_FLASH_MB:-64}"
TMPFS_MB="${SHOAL_SWITCH_TMPFS_MB:-128}"

CTRL_VRF="${SHOAL_SWITCH_CTRL_VRF:-vrf-ctrl}"
MGMT_VRF="${SHOAL_SWITCH_MGMT_VRF:-mgmt}"
ART_VRF="${SHOAL_SWITCH_ART_VRF:-vrf-art}"

CTRL_TABLE=101
MGMT_TABLE=102
ART_TABLE=103

CTRL_HOST_IP="10.60.1.1"
CTRL_SW_IP="10.60.1.2"
MGMT_HOST_IP="10.60.2.1"
MGMT_SW_IP="10.60.2.2"
ART_HOST_IP="10.60.3.1"
ART_SW_IP="10.60.3.2"

CTRL_VETH_HOST="sw-ctrl-h"
CTRL_VETH_SW="eth-ctrl"
MGMT_VETH_HOST="sw-mgmt-h"
MGMT_VETH_SW="eth-mgmt"
ART_VETH_HOST="sw-art-h"
ART_VETH_SW="eth-art"

ART_PORT="${SHOAL_SWITCH_ART_PORT:-9080}"
ART_DIR="${SHOAL_SWITCH_ART_DIR:-${BASE_DIR}/upstream-artifacts}"
CTRL_PROBE_PORT="${SHOAL_SWITCH_CTRL_PROBE_PORT:-19081}"
MGMT_PROBE_PORT="${SHOAL_SWITCH_MGMT_PROBE_PORT:-19082}"

FLASH_IMG="${BASE_DIR}/flash.img"
FLASH_MNT="${BASE_DIR}/flash"
RUN_MNT="${BASE_DIR}/run"
LOG_DIR="${BASE_DIR}/logs"
PID_FILE="${BASE_DIR}/proxy.pid"
PROXY_SCRIPT="${BASE_DIR}/switch-lab-services.py"

BMC_UPSTREAM="${SHOAL_SWITCH_BMC_UPSTREAM:-}"
SOL_PORTS="${SHOAL_SWITCH_SOL_PORTS:-}"
S3_UPSTREAM="${SHOAL_SWITCH_S3_UPSTREAM:-}"
ISO_PROXY_BIND="${SHOAL_SWITCH_ISO_PROXY_BIND:-}"
ISO_PROBE_PROXY_BIND="${SHOAL_SWITCH_ISO_PROBE_PROXY_BIND:-}"

stop_proxy() {
  if [[ -f "$PID_FILE" ]]; then
    local pid
    pid="$(cat "$PID_FILE" 2>/dev/null || true)"
    if [[ -n "$pid" ]] && kill -0 "$pid" 2>/dev/null; then
      kill "$pid" 2>/dev/null || true
      for _ in $(seq 1 20); do
        if ! kill -0 "$pid" 2>/dev/null; then
          break
        fi
        sleep 0.1
      done
      kill -9 "$pid" 2>/dev/null || true
    fi
    rm -f "$PID_FILE"
  fi
}

cleanup_mounts_and_net() {
  if mountpoint -q "$RUN_MNT" 2>/dev/null; then
    umount "$RUN_MNT" 2>/dev/null || umount -l "$RUN_MNT" 2>/dev/null || true
  fi
  if mountpoint -q "$FLASH_MNT" 2>/dev/null; then
    umount "$FLASH_MNT" 2>/dev/null || umount -l "$FLASH_MNT" 2>/dev/null || true
  fi
  if [[ -f "$FLASH_IMG" ]] && command -v losetup >/dev/null 2>&1; then
    local dev
    while read -r dev; do
      if [[ -n "$dev" ]]; then
        losetup -d "$dev" 2>/dev/null || true
      fi
    done < <(losetup -j "$FLASH_IMG" 2>/dev/null | cut -d: -f1 || true)
  fi
  if ip netns list 2>/dev/null | awk '{print $1}' | grep -qx "$NETNS"; then
    ip netns delete "$NETNS" 2>/dev/null || true
  fi
  for veth in "$CTRL_VETH_HOST" "$MGMT_VETH_HOST" "$ART_VETH_HOST"; do
    ip link delete "$veth" 2>/dev/null || true
  done
}

write_proxy_script() {
  cat > "$PROXY_SCRIPT" <<'PYEOF'
#!/usr/bin/env python3
import asyncio
import http.server
import json
import os
import re
import signal
import socket
import sys
import threading
import urllib.parse

RANGE_RE = re.compile(r"^bytes=(\d*)-(\d*)$")


def parse_range(header, size):
    if not header:
        return None
    m = RANGE_RE.match(header.strip())
    if not m:
        return "invalid"
    start_s, end_s = m.group(1), m.group(2)
    if start_s == "" and end_s == "":
        return "invalid"
    if start_s == "":
        suffix = int(end_s)
        if suffix <= 0 or size == 0:
            return "invalid"
        start = max(0, size - suffix)
        end = size - 1
    elif end_s == "":
        start = int(start_s)
        end = size - 1
    else:
        start = int(start_s)
        end = int(end_s)
    if start >= size or start > end:
        return "invalid"
    end = min(end, size - 1)
    return (start, end)


def make_artifact_handler(root_dir):
    real_root = os.path.realpath(root_dir)

    class ArtifactHandler(http.server.BaseHTTPRequestHandler):
        protocol_version = "HTTP/1.1"

        def log_message(self, fmt, *args):
            sys.stderr.write("[artifact] " + (fmt % args) + "\n")
            sys.stderr.flush()

        def _resolve(self):
            parsed = urllib.parse.urlsplit(self.path)
            rel = urllib.parse.unquote(parsed.path).lstrip("/")
            if not rel:
                return None, "dir"
            candidate = os.path.realpath(os.path.join(real_root, rel))
            if candidate != real_root and not candidate.startswith(real_root + os.sep):
                return None, "forbidden"
            if not os.path.isfile(candidate):
                return None, "not_found"
            return candidate, "ok"

        def _serve(self, send_body):
            path, status = self._resolve()
            if status == "forbidden":
                self.send_response(403)
                self.send_header("Content-Length", "0")
                self.end_headers()
                return
            if status != "ok":
                self.send_response(404)
                self.send_header("Content-Length", "0")
                self.end_headers()
                return

            st = os.stat(path)
            size = st.st_size
            etag = f'"{size}-{st.st_mtime_ns}"'
            range_hdr = self.headers.get("Range")
            rng = parse_range(range_hdr, size)

            if rng == "invalid":
                self.send_response(416)
                self.send_header("Content-Range", f"bytes */{size}")
                self.send_header("Accept-Ranges", "bytes")
                self.send_header("ETag", etag)
                self.send_header("Content-Length", "0")
                self.end_headers()
                return

            if rng is None:
                start, end = 0, max(0, size - 1)
                length = size
                self.send_response(200)
            else:
                start, end = rng
                length = end - start + 1
                self.send_response(206)
                self.send_header("Content-Range", f"bytes {start}-{end}/{size}")

            self.send_header("Content-Type", "application/octet-stream")
            self.send_header("Accept-Ranges", "bytes")
            self.send_header("ETag", etag)
            self.send_header("Content-Length", str(length))
            self.end_headers()

            if not send_body or length == 0:
                return

            with open(path, "rb") as f:
                f.seek(start)
                remaining = length
                while remaining > 0:
                    chunk = f.read(min(1024 * 1024, remaining))
                    if not chunk:
                        break
                    self.wfile.write(chunk)
                    remaining -= len(chunk)

        def do_HEAD(self):
            self._serve(False)

        def do_GET(self):
            self._serve(True)

    return ArtifactHandler


def make_probe_handler(vrf_name):
    payload = json.dumps({"ok": True, "vrf": vrf_name}).encode("utf-8")

    class ProbeHandler(http.server.BaseHTTPRequestHandler):
        protocol_version = "HTTP/1.1"

        def log_message(self, fmt, *args):
            return

        def do_HEAD(self):
            self.send_response(200)
            self.send_header("Content-Type", "application/json")
            self.send_header("Content-Length", str(len(payload)))
            self.end_headers()

        def do_GET(self):
            self.send_response(200)
            self.send_header("Content-Type", "application/json")
            self.send_header("Content-Length", str(len(payload)))
            self.end_headers()
            self.wfile.write(payload)

    return ProbeHandler


class ReusableHTTPServer(http.server.ThreadingHTTPServer):
    allow_reuse_address = True
    daemon_threads = True


def start_http(host, port, handler):
    srv = ReusableHTTPServer((host, port), handler)
    t = threading.Thread(target=srv.serve_forever, daemon=True)
    t.start()
    sys.stderr.write(f"[http] listening on {host}:{port}\n")
    sys.stderr.flush()
    return srv


def parse_host_port(spec):
    host, port_s = spec.rsplit(":", 1)
    return host, int(port_s)


async def pipe_stream(reader, writer):
    try:
        while True:
            data = await reader.read(65536)
            if not data:
                break
            writer.write(data)
            await writer.drain()
    except OSError:
        pass
    finally:
        try:
            writer.close()
            await writer.wait_closed()
        except OSError:
            pass


async def handle_tcp_proxy(client_r, client_w, dst_host, dst_port):
    try:
        up_r, up_w = await asyncio.open_connection(dst_host, dst_port)
    except OSError:
        client_w.close()
        try:
            await client_w.wait_closed()
        except OSError:
            pass
        return
    await asyncio.gather(
        pipe_stream(client_r, up_w),
        pipe_stream(up_r, client_w),
    )


async def run_proxies(proxies, stop_event):
    servers = []
    for listen_host, listen_port, dst_host, dst_port in proxies:
        async def cb(r, w, dh=dst_host, dp=dst_port):
            await handle_tcp_proxy(r, w, dh, dp)

        srv = await asyncio.start_server(cb, listen_host, listen_port, reuse_address=True)
        servers.append(srv)
        sys.stderr.write(f"[proxy] {listen_host}:{listen_port} -> {dst_host}:{dst_port}\n")
        sys.stderr.flush()

    await stop_event.wait()
    for srv in servers:
        srv.close()
        await srv.wait_closed()


def main():
    art_dir = os.environ["SHOAL_SWITCH_ART_DIR"]
    art_host = os.environ["SHOAL_SWITCH_ART_HOST_IP"]
    art_port = int(os.environ["SHOAL_SWITCH_ART_PORT"])
    ctrl_host = os.environ["SHOAL_SWITCH_CTRL_HOST_IP"]
    ctrl_port = int(os.environ["SHOAL_SWITCH_CTRL_PROBE_PORT"])
    mgmt_host = os.environ["SHOAL_SWITCH_MGMT_HOST_IP"]
    mgmt_port = int(os.environ["SHOAL_SWITCH_MGMT_PROBE_PORT"])
    ctrl_vrf = os.environ["SHOAL_SWITCH_CTRL_VRF"]
    mgmt_vrf = os.environ["SHOAL_SWITCH_MGMT_VRF"]

    servers = [
        start_http(art_host, art_port, make_artifact_handler(art_dir)),
        start_http(ctrl_host, ctrl_port, make_probe_handler(ctrl_vrf)),
        start_http(mgmt_host, mgmt_port, make_probe_handler(mgmt_vrf)),
    ]

    proxies = []
    bmc_up = os.environ.get("SHOAL_SWITCH_BMC_UPSTREAM", "").strip()
    if bmc_up:
        dh, dp = parse_host_port(bmc_up)
        proxies.append((mgmt_host, dp, dh, dp))

    sol_ports = os.environ.get("SHOAL_SWITCH_SOL_PORTS", "").strip()
    if sol_ports:
        for p_s in sol_ports.split(","):
            p_s = p_s.strip()
            if p_s:
                p = int(p_s)
                proxies.append((mgmt_host, p, "127.0.0.1", p))

    s3_up = os.environ.get("SHOAL_SWITCH_S3_UPSTREAM", "").strip()
    if s3_up:
        dh, dp = parse_host_port(s3_up)
        proxies.append((art_host, dp, dh, dp))

    iso_bind = os.environ.get("SHOAL_SWITCH_ISO_PROXY_BIND", "").strip()
    if iso_bind:
        lh, lp = parse_host_port(iso_bind)
        sw_mgmt = os.environ["SHOAL_SWITCH_MGMT_SW_IP"]
        proxies.append((lh, lp, sw_mgmt, lp))

    iso_probe_bind = os.environ.get("SHOAL_SWITCH_ISO_PROBE_PROXY_BIND", "").strip()
    if iso_probe_bind:
        lh, lp = parse_host_port(iso_probe_bind)
        sw_mgmt = os.environ["SHOAL_SWITCH_MGMT_SW_IP"]
        proxies.append((lh, lp, sw_mgmt, lp))

    loop = asyncio.new_event_loop()
    stop_event = asyncio.Event()

    def handle_sig(signum, frame):
        loop.call_soon_threadsafe(stop_event.set)

    signal.signal(signal.SIGTERM, handle_sig)
    signal.signal(signal.SIGINT, handle_sig)

    try:
        loop.run_until_complete(run_proxies(proxies, stop_event))
    finally:
        for srv in servers:
            srv.shutdown()
            srv.server_close()
        loop.close()


if __name__ == "__main__":
    main()
PYEOF
  chmod 0755 "$PROXY_SCRIPT"
}

seed_fixtures() {
  mkdir -p "$ART_DIR"
  python3 - "$ART_DIR" <<'PYEOF'
import os
import sys

art_dir = sys.argv[1]

small_path = os.path.join(art_dir, "test-image-8m.bin")
if not os.path.exists(small_path) or os.path.getsize(small_path) != 8 * 1024 * 1024:
    pattern = bytes((i * 37 + 13) & 0xFF for i in range(4096))
    with open(small_path, "wb") as f:
        for page in range(2048):
            hdr = page.to_bytes(4, "big")
            f.write(hdr + pattern[4:])

large_path = os.path.join(art_dir, "oversize-flash-80m.raw")
large_size = 80 * 1024 * 1024
if not os.path.exists(large_path) or os.path.getsize(large_path) != large_size:
    with open(large_path, "wb") as f:
        f.truncate(large_size)
        f.seek(0)
        f.write(b"SHOAL-SWITCH-OVERSIZE-HEAD-0000\n" * 64)
        f.seek(40 * 1024 * 1024)
        f.write(b"SHOAL-SWITCH-OVERSIZE-MID--40MB\n" * 64)
        f.seek(large_size - 2048)
        f.write(b"SHOAL-SWITCH-OVERSIZE-TAIL-80MB\n" * 64)
PYEOF
}

write_env_file() {
  local out="$1"
  mkdir -p "$(dirname "$out")"
  cat > "$out" <<EOF
SHOAL_SWITCH_NETNS=${NETNS}
SHOAL_SWITCH_BASE_DIR=${BASE_DIR}
SHOAL_SWITCH_FLASH_DIR=${FLASH_MNT}/shoal
SHOAL_SWITCH_FLASH_MOUNT=${FLASH_MNT}
SHOAL_SWITCH_FLASH_MB=${FLASH_MB}
SHOAL_SWITCH_TMPFS_DIR=${RUN_MNT}/shoal
SHOAL_SWITCH_TMPFS_MOUNT=${RUN_MNT}
SHOAL_SWITCH_TMPFS_MB=${TMPFS_MB}
SHOAL_SWITCH_CTRL_VRF=${CTRL_VRF}
SHOAL_SWITCH_MGMT_VRF=${MGMT_VRF}
SHOAL_SWITCH_ART_VRF=${ART_VRF}
SHOAL_SWITCH_CTRL_HOST_IP=${CTRL_HOST_IP}
SHOAL_SWITCH_CTRL_SW_IP=${CTRL_SW_IP}
SHOAL_SWITCH_MGMT_HOST_IP=${MGMT_HOST_IP}
SHOAL_SWITCH_MGMT_SW_IP=${MGMT_SW_IP}
SHOAL_SWITCH_ART_HOST_IP=${ART_HOST_IP}
SHOAL_SWITCH_ART_SW_IP=${ART_SW_IP}
SHOAL_SWITCH_CTRL_PROBE_PORT=${CTRL_PROBE_PORT}
SHOAL_SWITCH_MGMT_PROBE_PORT=${MGMT_PROBE_PORT}
SHOAL_SWITCH_ART_PORT=${ART_PORT}
SHOAL_SWITCH_ART_DIR=${ART_DIR}
SHOAL_SWITCH_ART_URL=http://${ART_HOST_IP}:${ART_PORT}
SHOAL_SWITCH_CTRL_PROBE_URL=http://${CTRL_HOST_IP}:${CTRL_PROBE_PORT}
SHOAL_SWITCH_MGMT_PROBE_URL=http://${MGMT_HOST_IP}:${MGMT_PROBE_PORT}
SHOAL_SWITCH_BMC_UPSTREAM=${BMC_UPSTREAM}
SHOAL_SWITCH_SOL_PORTS=${SOL_PORTS}
SHOAL_SWITCH_S3_UPSTREAM=${S3_UPSTREAM}
SHOAL_SWITCH_ISO_PROXY_BIND=${ISO_PROXY_BIND}
SHOAL_SWITCH_ISO_PROBE_PROXY_BIND=${ISO_PROBE_PROXY_BIND}
EOF
}

setup_infra() {
  modprobe vrf
  stop_proxy
  cleanup_mounts_and_net

  mkdir -p "$FLASH_MNT" "$RUN_MNT" "$LOG_DIR" "$ART_DIR"

  rm -f "$FLASH_IMG"
  truncate -s "${FLASH_MB}M" "$FLASH_IMG"
  mkfs.ext4 -q -F -L shoal-flash "$FLASH_IMG"
  mount -o loop "$FLASH_IMG" "$FLASH_MNT"
  mkdir -p "${FLASH_MNT}/shoal"
  chmod 0777 "${FLASH_MNT}/shoal"

  mount -t tmpfs -o "size=${TMPFS_MB}m,mode=0755" tmpfs "$RUN_MNT"
  mkdir -p "${RUN_MNT}/shoal"
  chmod 0777 "${RUN_MNT}/shoal"

  seed_fixtures

  ip netns add "$NETNS"
  ip netns exec "$NETNS" ip link set lo up
  ip netns exec "$NETNS" sysctl -q -w \
    net.ipv4.tcp_l3mdev_accept=0 \
    net.ipv4.udp_l3mdev_accept=0 \
    net.ipv4.raw_l3mdev_accept=0

  create_vrf() {
    local vrf_name="$1"
    local table_id="$2"
    local host_veth="$3"
    local sw_veth="$4"
    local host_ip="$5"
    local sw_ip="$6"

    ip netns exec "$NETNS" ip link add "$vrf_name" type vrf table "$table_id"
    ip netns exec "$NETNS" ip link set "$vrf_name" up
    ip netns exec "$NETNS" ip route add table "$table_id" unreachable default metric 4278198272

    ip link add "$host_veth" type veth peer name "$sw_veth"
    ip link set "$sw_veth" netns "$NETNS"
    ip link set "$host_veth" up
    ip addr add "${host_ip}/24" dev "$host_veth"

    ip netns exec "$NETNS" ip link set "$sw_veth" master "$vrf_name"
    ip netns exec "$NETNS" ip addr add "${sw_ip}/24" dev "$sw_veth"
    ip netns exec "$NETNS" ip link set "$sw_veth" up
  }

  create_vrf "$CTRL_VRF" "$CTRL_TABLE" "$CTRL_VETH_HOST" "$CTRL_VETH_SW" "$CTRL_HOST_IP" "$CTRL_SW_IP"
  create_vrf "$MGMT_VRF" "$MGMT_TABLE" "$MGMT_VETH_HOST" "$MGMT_VETH_SW" "$MGMT_HOST_IP" "$MGMT_SW_IP"
  create_vrf "$ART_VRF" "$ART_TABLE" "$ART_VETH_HOST" "$ART_VETH_SW" "$ART_HOST_IP" "$ART_SW_IP"

  write_proxy_script
  write_env_file "$ENV_OUT"
  echo "switch lab infrastructure ready: netns=${NETNS}, flash=${FLASH_MNT} (${FLASH_MB}M), tmpfs=${RUN_MNT} (${TMPFS_MB}M), env=${ENV_OUT}"
}

run_proxy() {
  if [[ ! -f "$PROXY_SCRIPT" ]]; then
    echo "error: proxy script ${PROXY_SCRIPT} not found; run setup-infra first" >&2
    exit 1
  fi
  export SHOAL_SWITCH_ART_DIR="$ART_DIR"
  export SHOAL_SWITCH_ART_HOST_IP="$ART_HOST_IP"
  export SHOAL_SWITCH_ART_PORT="$ART_PORT"
  export SHOAL_SWITCH_CTRL_HOST_IP="$CTRL_HOST_IP"
  export SHOAL_SWITCH_CTRL_PROBE_PORT="$CTRL_PROBE_PORT"
  export SHOAL_SWITCH_MGMT_HOST_IP="$MGMT_HOST_IP"
  export SHOAL_SWITCH_MGMT_PROBE_PORT="$MGMT_PROBE_PORT"
  export SHOAL_SWITCH_CTRL_VRF="$CTRL_VRF"
  export SHOAL_SWITCH_MGMT_VRF="$MGMT_VRF"
  export SHOAL_SWITCH_MGMT_SW_IP="$MGMT_SW_IP"
  export SHOAL_SWITCH_BMC_UPSTREAM="$BMC_UPSTREAM"
  export SHOAL_SWITCH_SOL_PORTS="$SOL_PORTS"
  export SHOAL_SWITCH_S3_UPSTREAM="$S3_UPSTREAM"
  export SHOAL_SWITCH_ISO_PROXY_BIND="$ISO_PROXY_BIND"
  export SHOAL_SWITCH_ISO_PROBE_PROXY_BIND="$ISO_PROBE_PROXY_BIND"
  exec python3 "$PROXY_SCRIPT"
}

wait_ready() {
  for _ in $(seq 1 30); do
    if ip netns exec "$NETNS" curl --interface "$CTRL_VRF" -fsS --max-time 2 "http://${CTRL_HOST_IP}:${CTRL_PROBE_PORT}/healthz" >/dev/null 2>&1 \
       && ip netns exec "$NETNS" curl --interface "$MGMT_VRF" -fsS --max-time 2 "http://${MGMT_HOST_IP}:${MGMT_PROBE_PORT}/healthz" >/dev/null 2>&1 \
       && ip netns exec "$NETNS" curl --interface "$ART_VRF" -fsSI --max-time 2 "http://${ART_HOST_IP}:${ART_PORT}/test-image-8m.bin" >/dev/null 2>&1; then
      return 0
    fi
    sleep 0.2
  done
  echo "error: switch lab proxy/artifact services failed to become ready" >&2
  cat "${LOG_DIR}/proxy.log" >&2 || true
  return 1
}

setup() {
  setup_infra
  SHOAL_SWITCH_ART_DIR="$ART_DIR" \
  SHOAL_SWITCH_ART_HOST_IP="$ART_HOST_IP" \
  SHOAL_SWITCH_ART_PORT="$ART_PORT" \
  SHOAL_SWITCH_CTRL_HOST_IP="$CTRL_HOST_IP" \
  SHOAL_SWITCH_CTRL_PROBE_PORT="$CTRL_PROBE_PORT" \
  SHOAL_SWITCH_MGMT_HOST_IP="$MGMT_HOST_IP" \
  SHOAL_SWITCH_MGMT_PROBE_PORT="$MGMT_PROBE_PORT" \
  SHOAL_SWITCH_CTRL_VRF="$CTRL_VRF" \
  SHOAL_SWITCH_MGMT_VRF="$MGMT_VRF" \
  SHOAL_SWITCH_MGMT_SW_IP="$MGMT_SW_IP" \
  SHOAL_SWITCH_BMC_UPSTREAM="$BMC_UPSTREAM" \
  SHOAL_SWITCH_SOL_PORTS="$SOL_PORTS" \
  SHOAL_SWITCH_S3_UPSTREAM="$S3_UPSTREAM" \
  SHOAL_SWITCH_ISO_PROXY_BIND="$ISO_PROXY_BIND" \
  SHOAL_SWITCH_ISO_PROBE_PROXY_BIND="$ISO_PROBE_PROXY_BIND" \
  nohup python3 "$PROXY_SCRIPT" > "${LOG_DIR}/proxy.log" 2>&1 &
  echo $! > "$PID_FILE"
  wait_ready
  echo "switch lab ready: netns=${NETNS}, env=${ENV_OUT}"
}

expect_fail_curl() {
  local label="$1"
  shift
  if ip netns exec "$NETNS" curl -fsS --max-time 2 "$@" >/dev/null 2>&1; then
    echo "error: expected failure for ${label}, but request succeeded" >&2
    exit 1
  fi
}

verify() {
  if [[ -f "$ENV_OUT" ]]; then
    # shellcheck disable=SC1090
    source "$ENV_OUT"
    NETNS="${SHOAL_SWITCH_NETNS:-$NETNS}"
    BASE_DIR="${SHOAL_SWITCH_BASE_DIR:-$BASE_DIR}"
    FLASH_MNT="${SHOAL_SWITCH_FLASH_MOUNT:-${BASE_DIR}/flash}"
    RUN_MNT="${SHOAL_SWITCH_TMPFS_MOUNT:-${BASE_DIR}/run}"
    FLASH_MB="${SHOAL_SWITCH_FLASH_MB:-$FLASH_MB}"
    TMPFS_MB="${SHOAL_SWITCH_TMPFS_MB:-$TMPFS_MB}"
    CTRL_VRF="${SHOAL_SWITCH_CTRL_VRF:-$CTRL_VRF}"
    MGMT_VRF="${SHOAL_SWITCH_MGMT_VRF:-$MGMT_VRF}"
    ART_VRF="${SHOAL_SWITCH_ART_VRF:-$ART_VRF}"
    CTRL_HOST_IP="${SHOAL_SWITCH_CTRL_HOST_IP:-$CTRL_HOST_IP}"
    CTRL_SW_IP="${SHOAL_SWITCH_CTRL_SW_IP:-$CTRL_SW_IP}"
    MGMT_HOST_IP="${SHOAL_SWITCH_MGMT_HOST_IP:-$MGMT_HOST_IP}"
    MGMT_SW_IP="${SHOAL_SWITCH_MGMT_SW_IP:-$MGMT_SW_IP}"
    ART_HOST_IP="${SHOAL_SWITCH_ART_HOST_IP:-$ART_HOST_IP}"
    ART_SW_IP="${SHOAL_SWITCH_ART_SW_IP:-$ART_SW_IP}"
    CTRL_PROBE_PORT="${SHOAL_SWITCH_CTRL_PROBE_PORT:-$CTRL_PROBE_PORT}"
    MGMT_PROBE_PORT="${SHOAL_SWITCH_MGMT_PROBE_PORT:-$MGMT_PROBE_PORT}"
    ART_PORT="${SHOAL_SWITCH_ART_PORT:-$ART_PORT}"
  fi

  local accept_tcp
  accept_tcp="$(ip netns exec "$NETNS" sysctl -n net.ipv4.tcp_l3mdev_accept)"
  if [[ "$accept_tcp" != "0" ]]; then
    echo "error: expected tcp_l3mdev_accept=0, got ${accept_tcp}" >&2
    exit 1
  fi

  for vrf in "$CTRL_VRF" "$MGMT_VRF" "$ART_VRF"; do
    ip netns exec "$NETNS" ip link show dev "$vrf" | grep -q "UP" || {
      echo "error: VRF ${vrf} is not UP" >&2
      exit 1
    }
  done

  expect_fail_curl "unbound->vrf-ctrl" "http://${CTRL_HOST_IP}:${CTRL_PROBE_PORT}/healthz"
  expect_fail_curl "unbound->mgmt" "http://${MGMT_HOST_IP}:${MGMT_PROBE_PORT}/healthz"
  expect_fail_curl "unbound->vrf-art" "http://${ART_HOST_IP}:${ART_PORT}/test-image-8m.bin"

  ip netns exec "$NETNS" curl --interface "$CTRL_VRF" -fsS --max-time 2 "http://${CTRL_HOST_IP}:${CTRL_PROBE_PORT}/healthz" | grep -q "$CTRL_VRF"
  ip netns exec "$NETNS" curl --interface "$MGMT_VRF" -fsS --max-time 2 "http://${MGMT_HOST_IP}:${MGMT_PROBE_PORT}/healthz" | grep -q "$MGMT_VRF"

  expect_fail_curl "mgmt->vrf-ctrl" --interface "$MGMT_VRF" "http://${CTRL_HOST_IP}:${CTRL_PROBE_PORT}/healthz"
  expect_fail_curl "mgmt->vrf-art" --interface "$MGMT_VRF" "http://${ART_HOST_IP}:${ART_PORT}/test-image-8m.bin"
  expect_fail_curl "vrf-ctrl->mgmt" --interface "$CTRL_VRF" "http://${MGMT_HOST_IP}:${MGMT_PROBE_PORT}/healthz"
  expect_fail_curl "vrf-art->mgmt" --interface "$ART_VRF" "http://${MGMT_HOST_IP}:${MGMT_PROBE_PORT}/healthz"

  local head_headers tail_headers
  head_headers="$(ip netns exec "$NETNS" curl --interface "$ART_VRF" -sS --max-time 3 -D - -o /dev/null -r 0-1023 "http://${ART_HOST_IP}:${ART_PORT}/oversize-flash-80m.raw")"
  tail_headers="$(ip netns exec "$NETNS" curl --interface "$ART_VRF" -sS --max-time 3 -D - -o /dev/null -r 83885056-83886079 "http://${ART_HOST_IP}:${ART_PORT}/oversize-flash-80m.raw")"
  printf '%s\n' "$head_headers" | grep -q "206 Partial Content"
  printf '%s\n' "$head_headers" | grep -qi "^ETag:"
  printf '%s\n' "$tail_headers" | grep -q "206 Partial Content"

  local listener_pid
  ip netns exec "$NETNS" python3 - "$CTRL_VRF" "$MGMT_VRF" <<'PYEOF' &
import http.server
import socket
import sys
import threading

ctrl_vrf, mgmt_vrf = sys.argv[1], sys.argv[2]

class VRFHTTPServer(http.server.ThreadingHTTPServer):
    allow_reuse_address = True
    daemon_threads = True

    def __init__(self, addr, handler, vrf):
        self.vrf = vrf
        super().__init__(addr, handler)

    def server_bind(self):
        self.socket.setsockopt(socket.SOL_SOCKET, socket.SO_BINDTODEVICE, (self.vrf + "\0").encode())
        super().server_bind()

def make_h(name):
    body = name.encode()
    class H(http.server.BaseHTTPRequestHandler):
        def log_message(self, fmt, *args):
            return
        def do_GET(self):
            self.send_response(200)
            self.send_header("Content-Length", str(len(body)))
            self.end_headers()
            self.wfile.write(body)
    return H

s1 = VRFHTTPServer(("0.0.0.0", 18088), make_h(ctrl_vrf), ctrl_vrf)
s2 = VRFHTTPServer(("0.0.0.0", 18089), make_h(mgmt_vrf), mgmt_vrf)
t = threading.Thread(target=s1.serve_forever, daemon=True)
t.start()
s2.serve_forever()
PYEOF
  listener_pid=$!
  sleep 0.3
  local verify_rc=0
  if ! curl -fsS --max-time 2 "http://${CTRL_SW_IP}:18088/" | grep -q "$CTRL_VRF"; then
    echo "error: host could not reach ${CTRL_VRF} listener on ${CTRL_SW_IP}:18088" >&2
    verify_rc=1
  fi
  if ! curl -fsS --max-time 2 "http://${MGMT_SW_IP}:18089/" | grep -q "$MGMT_VRF"; then
    echo "error: host could not reach ${MGMT_VRF} listener on ${MGMT_SW_IP}:18089" >&2
    verify_rc=1
  fi
  if curl -fsS --max-time 2 "http://${MGMT_SW_IP}:18088/" >/dev/null 2>&1; then
    echo "error: ${CTRL_VRF} listener leaked onto ${MGMT_SW_IP}:18088" >&2
    verify_rc=1
  fi
  if curl -fsS --max-time 2 "http://${CTRL_SW_IP}:18089/" >/dev/null 2>&1; then
    echo "error: ${MGMT_VRF} listener leaked onto ${CTRL_SW_IP}:18089" >&2
    verify_rc=1
  fi
  kill "$listener_pid" 2>/dev/null || true
  wait "$listener_pid" 2>/dev/null || true
  if [[ "$verify_rc" -ne 0 ]]; then
    exit 1
  fi

  local flash_fstype flash_bytes
  flash_fstype="$(findmnt -n -o FSTYPE "$FLASH_MNT")"
  if [[ "$flash_fstype" != "ext4" ]]; then
    echo "error: expected ext4 on ${FLASH_MNT}, got ${flash_fstype}" >&2
    exit 1
  fi
  flash_bytes="$(df -B1 --output=size "$FLASH_MNT" | tail -n 1 | tr -d '[:space:]')"
  if (( flash_bytes > FLASH_MB * 1024 * 1024 )); then
    echo "error: flash mount ${FLASH_MNT} exceeds ${FLASH_MB} MiB (${flash_bytes} bytes)" >&2
    exit 1
  fi
  if dd if=/dev/zero of="${FLASH_MNT}/.enospc-test" bs=1M count="$((FLASH_MB + 6))" conv=fsync >/dev/null 2>&1; then
    rm -f "${FLASH_MNT}/.enospc-test"
    echo "error: expected ENOSPC when writing $((FLASH_MB + 6)) MiB to ${FLASH_MNT}" >&2
    exit 1
  fi
  rm -f "${FLASH_MNT}/.enospc-test"

  local run_fstype
  run_fstype="$(findmnt -n -o FSTYPE "$RUN_MNT")"
  if [[ "$run_fstype" != "tmpfs" ]]; then
    echo "error: expected tmpfs on ${RUN_MNT}, got ${run_fstype}" >&2
    exit 1
  fi

  echo "switch lab verify PASSED (netns=${NETNS}, VRFs=${CTRL_VRF}/${MGMT_VRF}/${ART_VRF}, flash=${FLASH_MB}M ext4 ENOSPC ok, tmpfs=${TMPFS_MB}M ok, Range 206+ETag ok)"
}

teardown() {
  stop_proxy
  cleanup_mounts_and_net
  echo "switch lab torn down: netns=${NETNS}"
}

case "$CMD" in
  setup)
    setup
    ;;
  setup-infra)
    setup_infra
    ;;
  run-proxy)
    run_proxy
    ;;
  verify)
    verify
    ;;
  teardown)
    teardown
    ;;
  *)
    echo "usage: $0 <setup|setup-infra|run-proxy|verify|teardown> [env_out_path]" >&2
    exit 2
    ;;
esac
