#!/usr/bin/env bash
set -euo pipefail

# Verify real SMB and Multicast transports on Linux (used by CI and local dev):
#   - smb:       ephemeral authenticated Samba (smbd) + LiveHost.MountSMB E2E
#   - multicast: native Go internal/mcast multi-receiver transfer + SHA-256 check
#
# Usage:
#   ./scripts/vm-testbed/verify-transports.sh [all|smb|multicast]
#
# Prerequisites:
#   - smb:       sudo, smbd, smbpasswd, mount.cifs (cifs-utils), go
#   - multicast: go

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
ROOT_DIR="$(cd "${SCRIPT_DIR}/../.." && pwd)"
cd "${ROOT_DIR}"

MODE="${1:-all}"

SMB_WORK_DIR=""
SMBD_PID_FILE=""

cleanup() {
    if [[ -n "${SMBD_PID_FILE}" && -f "${SMBD_PID_FILE}" ]]; then
        local smbd_pid
        smbd_pid="$(cat "${SMBD_PID_FILE}" 2>/dev/null || true)"
        if [[ -n "${smbd_pid}" ]]; then
            sudo kill "${smbd_pid}" 2>/dev/null || true
        fi
    fi
    if [[ -n "${SMB_WORK_DIR}" && -d "${SMB_WORK_DIR}" ]]; then
        sudo rm -rf "${SMB_WORK_DIR}"
    fi
}
trap cleanup EXIT

require_cmd() {
    local cmd="$1"
    if ! PATH="${PATH}:/usr/sbin:/sbin" command -v "${cmd}" >/dev/null 2>&1; then
        echo "ERROR: Required command '${cmd}' not found in PATH." >&2
        exit 1
    fi
}

verify_smb() {
    require_cmd smbd
    require_cmd smbpasswd
    require_cmd go

    SMB_WORK_DIR="$(mktemp -d /tmp/ci-smb.XXXXXX)"
    chmod 755 "${SMB_WORK_DIR}"
    local smb_dir="${SMB_WORK_DIR}/images"
    local smb_run="${SMB_WORK_DIR}/run"
    local smb_log="${SMB_WORK_DIR}/log"
    local smb_conf="${SMB_WORK_DIR}/smb.conf"
    local smb_user="landeploy"
    local smb_pass="CiSmbTest@123"
    local smb_file="ci-probe.txt"
    local smb_content="lan-deploy-smb-ok"

    echo "==> [SMB E2E] Starting ephemeral Samba server on 127.0.0.1..."
    mkdir -p "${smb_dir}" "${smb_run}" "${smb_log}"
    local smb_denied="ci-denied.txt"
    printf '%s' "${smb_content}" > "${smb_dir}/${smb_file}"
    printf 'denied' > "${smb_dir}/${smb_denied}"
    chmod 0000 "${smb_dir}/${smb_denied}"

    if ! id "${smb_user}" >/dev/null 2>&1; then
        sudo useradd -M -s /sbin/nologin "${smb_user}"
    fi
    printf '%s\n%s\n' "${smb_pass}" "${smb_pass}" | sudo smbpasswd -a -s "${smb_user}"
    sudo smbpasswd -e "${smb_user}"
    sudo chown -R "${smb_user}:${smb_user}" "${smb_dir}"

    cat > "${smb_conf}" << EOF
[global]
  workgroup = WORKGROUP
  server role = standalone server
  security = user
  map to guest = never
  interfaces = 127.0.0.1
  bind interfaces only = yes
  pid directory = ${smb_run}
  lock directory = ${smb_run}
  state directory = ${smb_run}
  cache directory = ${smb_run}
  log file = ${smb_log}/%m.log
  max log size = 50
  load printers = no
  printing = bsd
[images]
  path = ${smb_dir}
  read only = yes
  guest ok = no
  valid users = ${smb_user}
EOF

    SMBD_PID_FILE="${smb_run}/smbd.pid"
    sudo smbd -s "${smb_conf}" -D
    sleep 1

    local go_bin smb_log
    go_bin="$(command -v go)"
    smb_log="${SMB_WORK_DIR}/smb-e2e.log"
    sudo -E env \
        "PATH=${PATH}" \
        "LAN_DEPLOY_SMB_TEST_URL=//127.0.0.1/images" \
        "LAN_DEPLOY_SMB_TEST_USER=${smb_user}" \
        "LAN_DEPLOY_SMB_TEST_PASS=${smb_pass}" \
        "LAN_DEPLOY_SMB_TEST_FILE=${smb_file}" \
        "LAN_DEPLOY_SMB_TEST_CONTENT=${smb_content}" \
        "LAN_DEPLOY_SMB_TEST_DENIED_FILE=${smb_denied}" \
        "${go_bin}" test -v -count=1 ./internal/agent -run '^(TestLiveMountSMBRealSamba|TestLiveMountSMBEdgeCases)$' | tee "${smb_log}"
    grep -q -- '--- PASS: TestLiveMountSMBRealSamba' "${smb_log}"
    grep -q -- '--- PASS: TestLiveMountSMBEdgeCases' "${smb_log}"

    if [[ -f "${SMBD_PID_FILE}" ]]; then
        sudo kill "$(cat "${SMBD_PID_FILE}")" 2>/dev/null || true
    fi
    SMBD_PID_FILE=""
    sudo rm -rf "${SMB_WORK_DIR}"
    SMB_WORK_DIR=""
    echo "==> [SMB E2E] Verified real Samba mount (LiveHost.MountSMB)"
}

verify_multicast() {
    require_cmd go

    local mcast_log
    mcast_log="$(mktemp /tmp/mcast-e2e.XXXXXX.log)"
    trap 'rm -f "${mcast_log}"' RETURN
    echo "==> [Multicast E2E] Verifying built-in native Go Multicast (internal/mcast)..."
    go test -v -race -count=1 ./internal/mcast -run '^(TestMulticastLoopbackE2E|TestMulticastPacketLossRecoveryAndOpenStream|TestMulticastEvictsDeadReceiverAndContinues)$' | tee "${mcast_log}"
    grep -q -- '--- PASS: TestMulticastLoopbackE2E' "${mcast_log}"
    grep -q -- '--- PASS: TestMulticastPacketLossRecoveryAndOpenStream' "${mcast_log}"
    echo "==> [Multicast E2E] Verified native Go Multicast transfer + packet-loss recovery + SHA-256"
}

case "${MODE}" in
    all)
        verify_smb
        verify_multicast
        ;;
    smb)
        verify_smb
        ;;
    multicast)
        verify_multicast
        ;;
    -h|--help)
        sed -n '3,13p' "$0" | sed 's/^# \{0,1\}//'
        ;;
    *)
        echo "ERROR: Unknown mode '${MODE}'. Use 'all', 'smb', or 'multicast'." >&2
        exit 1
        ;;
esac
