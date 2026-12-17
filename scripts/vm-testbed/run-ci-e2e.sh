#!/usr/bin/env bash
set -euo pipefail

# Run CI E2E suite:
#   1) Multi-client dry-run queue test (Legacy BIOS + UEFI, distinct MACs)
#   2) Full PXE Legacy BIOS boot in QEMU -> agent registration
#   3) Optional Full PXE UEFI boot in QEMU (opt-in via ENABLE_QEMU_UEFI=1)
#
# Expected environment:
#   - Isolated Linux bridge (default: br-landeploy) already configured at SERVER_IP/24
#   - Built binaries in dist/ and bootassets (including bootassets/bcd/*.template)
#
# Log files written (consumed by CI failure-dump step):
#   /tmp/server.log, /tmp/agent1.log, /tmp/agent2.log, /tmp/qemu-legacy.log
#   (and /tmp/qemu-uefi.log when ENABLE_QEMU_UEFI=1)

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
ROOT_DIR="$(cd "${SCRIPT_DIR}/../.." && pwd)"
cd "${ROOT_DIR}"

BRIDGE="${BRIDGE:-br-landeploy}"
SERVER_IP="${SERVER_IP:-192.168.55.1}"
HTTP_PORT="${HTTP_PORT:-8080}"
ENABLE_QEMU_UEFI="${ENABLE_QEMU_UEFI:-0}"
SERVER_URL="http://${SERVER_IP}:${HTTP_PORT}"

SERVER_PID=""
AGENT1_PID=""
AGENT2_PID=""
QEMU_LEG_PID=""
QEMU_UEFI_PID=""
CREATED_DUMMY_IMAGE=0
HAD_CONFIG_JSON=0
if [[ -f "${ROOT_DIR}/config.json" ]]; then
    HAD_CONFIG_JSON=1
fi

cleanup() {
    for pid in "${QEMU_UEFI_PID}" "${QEMU_LEG_PID}" "${AGENT2_PID}" "${AGENT1_PID}"; do
        if [[ -n "${pid}" ]]; then
            kill "${pid}" 2>/dev/null || true
        fi
    done
    if [[ -n "${SERVER_PID}" ]]; then
        sudo kill "${SERVER_PID}" 2>/dev/null || true
    fi
    if [[ "${CREATED_DUMMY_IMAGE}" -eq 1 ]]; then
        rm -f "${ROOT_DIR}/images/e2e-test.wim"
    fi
    if [[ "${HAD_CONFIG_JSON}" -eq 0 ]]; then
        sudo rm -f "${ROOT_DIR}/config.json" "${ROOT_DIR}"/.config-*.json.tmp 2>/dev/null || rm -f "${ROOT_DIR}/config.json" "${ROOT_DIR}"/.config-*.json.tmp
    fi
    rm -rf /tmp/e2e-1 /tmp/e2e-2
}
trap cleanup EXIT

mkdir -p "${ROOT_DIR}/images"
if [[ ! -f "${ROOT_DIR}/images/e2e-test.wim" ]]; then
    dd if=/dev/zero of="${ROOT_DIR}/images/e2e-test.wim" bs=1M count=1 status=none
    CREATED_DUMMY_IMAGE=1
fi

sudo ./dist/lan-deploy-server-linux-amd64 -mode standalone -ip "${SERVER_IP}" \
    -pool-start 192.168.55.50 -pool-end 192.168.55.150 -mask 255.255.255.0 \
    -http-port "${HTTP_PORT}" -dir . >/tmp/server.log 2>&1 &
SERVER_PID=$!

for _ in $(seq 1 30); do
    if curl -fsS "${SERVER_URL}/api/snapshot" >/dev/null 2>&1; then
        break
    fi
    sleep 1
done
curl -fsS "${SERVER_URL}/api/snapshot" >/dev/null

curl -fsS -X POST "${SERVER_URL}/api/config" \
    -H 'Content-Type: application/json' \
    -d '{"image_name":"e2e-test.wim","engine":"wimlib","layout_mode":"split_cd","c_size_gb":100,"allow_scale_down":true,"max_concurrency":2,"post_action":"idle"}' >/dev/null

./dist/lan-deploy-agent-linux-amd64 -server "${SERVER_URL}" -dry-run -mock-firmware legacy -mock-mac 02:00:00:00:00:01 -work-dir /tmp/e2e-1 >/tmp/agent1.log 2>&1 &
AGENT1_PID=$!
./dist/lan-deploy-agent-linux-amd64 -server "${SERVER_URL}" -dry-run -mock-firmware uefi -mock-mac 02:00:00:00:00:02 -work-dir /tmp/e2e-2 >/tmp/agent2.log 2>&1 &
AGENT2_PID=$!

SERVER_URL="${SERVER_URL}" python3 - << 'EOF'
import json, os, time, urllib.request
url = os.environ["SERVER_URL"] + "/api/snapshot"
for _ in range(30):
    snap = json.loads(urllib.request.urlopen(url).read())
    if len(snap.get("clients", [])) >= 2:
        print("Registered 2 dry-run clients")
        break
    time.sleep(1)
else:
    raise SystemExit("Timed out waiting for 2 dry-run clients")
EOF

curl -fsS -X POST "${SERVER_URL}/api/clients/approve-all" >/dev/null

SERVER_URL="${SERVER_URL}" python3 - << 'EOF'
import json, os, time, urllib.request
url = os.environ["SERVER_URL"] + "/api/snapshot"
states = {}
for _ in range(60):
    snap = json.loads(urllib.request.urlopen(url).read())
    states = {c["registration"]["mac"]: c["state"] for c in snap.get("clients", [])}
    if states.get("02:00:00:00:00:01") == "completed" and states.get("02:00:00:00:00:02") == "completed":
        print("Both dry-run clients completed:", states)
        break
    time.sleep(1)
else:
    raise SystemExit(f"Dry-run clients did not complete: {states}")
EOF

timeout 300s ./scripts/vm-testbed/test-qemu-pxe.sh legacy --bridge "${BRIDGE}" --nographic --ram 1536 --disk-size 10G >/tmp/qemu-legacy.log 2>&1 &
QEMU_LEG_PID=$!

if [[ "${ENABLE_QEMU_UEFI}" -eq 1 ]]; then
    timeout 360s ./scripts/vm-testbed/test-qemu-pxe.sh uefi --bridge "${BRIDGE}" --nographic --ram 2048 --disk-size 10G --reset-disk >/tmp/qemu-uefi.log 2>&1 &
    QEMU_UEFI_PID=$!
fi

SERVER_URL="${SERVER_URL}" ENABLE_QEMU_UEFI="${ENABLE_QEMU_UEFI}" QEMU_LEG_PID="${QEMU_LEG_PID}" QEMU_UEFI_PID="${QEMU_UEFI_PID}" python3 - << 'EOF'
import json, os, signal, time, urllib.request

url = os.environ["SERVER_URL"] + "/api/snapshot"
targets = {
    "52:54:00:12:34:56": ("legacy", "Legacy", int(os.environ["QEMU_LEG_PID"])),
}
if os.environ.get("ENABLE_QEMU_UEFI") == "1":
    targets["52:54:00:12:34:57"] = ("uefi", "UEFI", int(os.environ["QEMU_UEFI_PID"]))

verified = set()
max_wait = 300 if os.environ.get("ENABLE_QEMU_UEFI") == "1" else 210

for _ in range(max_wait):
    snap = json.loads(urllib.request.urlopen(url).read())
    by_mac = {c["registration"]["mac"].lower(): c["registration"] for c in snap.get("clients", [])}
    for mac, (want_fw, label, pid) in targets.items():
        if mac in verified:
            continue
        reg = by_mac.get(mac)
        if reg and reg.get("firmware") == want_fw:
            if not reg.get("cifs_supported"):
                raise SystemExit(f"Full PXE {label} agent missing cifs kernel support: {reg}")
            print(f"Full PXE {label} agent registered (cifs_supported=True): {reg.get('firmware')}", flush=True)
            verified.add(mac)
            try:
                os.kill(pid, signal.SIGTERM)
            except ProcessLookupError:
                pass
    if len(verified) == len(targets):
        break
    time.sleep(1)
else:
    missing = [f"{targets[m][1]} ({m})" for m in targets if m not in verified]
    raise SystemExit("Timed out waiting for Full PXE agent(s): " + ", ".join(missing))
EOF

kill "${QEMU_LEG_PID}" 2>/dev/null || true
wait "${QEMU_LEG_PID}" 2>/dev/null || true
QEMU_LEG_PID=""

if [[ -n "${QEMU_UEFI_PID}" ]]; then
    kill "${QEMU_UEFI_PID}" 2>/dev/null || true
    wait "${QEMU_UEFI_PID}" 2>/dev/null || true
    QEMU_UEFI_PID=""
fi
