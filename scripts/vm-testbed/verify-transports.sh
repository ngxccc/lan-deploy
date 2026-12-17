#!/usr/bin/env bash
set -euo pipefail

# Verify real SMB and Multicast transports on Linux (used by CI and local dev):
#   - smb:       ephemeral authenticated Samba (smbd) + LiveHost.MountSMB E2E
#   - multicast: real udp-sender -> udp-receiver loopback transfer + SHA-256 check
#
# Usage:
#   ./scripts/vm-testbed/verify-transports.sh [all|smb|multicast]
#
# Prerequisites:
#   - smb:       sudo, smbd, smbpasswd, mount.cifs (cifs-utils), go
#   - multicast: udp-sender, udp-receiver (udpcast), sha256sum

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
ROOT_DIR="$(cd "${SCRIPT_DIR}/../.." && pwd)"
cd "${ROOT_DIR}"

MODE="${1:-all}"

SMB_CONF_ACTIVE=""
MCAST_SENDER_PID=""
MCAST_SRC=""
MCAST_DST=""

cleanup() {
    if [[ -n "${MCAST_SENDER_PID}" ]]; then
        kill "${MCAST_SENDER_PID}" 2>/dev/null || true
    fi
    if [[ -n "${SMB_CONF_ACTIVE}" ]]; then
        sudo pkill -f "smbd -s ${SMB_CONF_ACTIVE}" 2>/dev/null || true
    fi
    if [[ -n "${MCAST_SRC}" || -n "${MCAST_DST}" ]]; then
        rm -f "${MCAST_SRC}" "${MCAST_DST}"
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

    local smb_dir="/tmp/ci-smb-images"
    local smb_conf="/tmp/ci-smb.conf"
    local smb_user="landeploy"
    local smb_pass="CiSmbTest@123"
    local smb_file="ci-probe.txt"
    local smb_content="lan-deploy-smb-ok"

    echo "==> [SMB E2E] Starting ephemeral Samba server on 127.0.0.1..."
    sudo rm -rf "${smb_dir}" "${smb_conf}" /tmp/ci-smb-run /tmp/ci-smb-log
    mkdir -p "${smb_dir}" /tmp/ci-smb-run /tmp/ci-smb-log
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
  pid directory = /tmp/ci-smb-run
  lock directory = /tmp/ci-smb-run
  state directory = /tmp/ci-smb-run
  cache directory = /tmp/ci-smb-run
  log file = /tmp/ci-smb-log/%m.log
  max log size = 50
  load printers = no
  printing = bsd
[images]
  path = ${smb_dir}
  read only = yes
  guest ok = no
  valid users = ${smb_user}
EOF

    SMB_CONF_ACTIVE="${smb_conf}"
    sudo smbd -s "${smb_conf}" -D
    sleep 1

    local go_bin
    go_bin="$(command -v go)"
    sudo -E env \
        "PATH=${PATH}" \
        "LAN_DEPLOY_SMB_TEST_URL=//127.0.0.1/images" \
        "LAN_DEPLOY_SMB_TEST_USER=${smb_user}" \
        "LAN_DEPLOY_SMB_TEST_PASS=${smb_pass}" \
        "LAN_DEPLOY_SMB_TEST_FILE=${smb_file}" \
        "LAN_DEPLOY_SMB_TEST_CONTENT=${smb_content}" \
        "LAN_DEPLOY_SMB_TEST_DENIED_FILE=${smb_denied}"         "${go_bin}" test -v -count=1 ./internal/agent -run '^(TestLiveMountSMBRealSamba|TestLiveMountSMBEdgeCases)$' | tee /tmp/smb-e2e.log
    grep -q -- '--- PASS: TestLiveMountSMBRealSamba' /tmp/smb-e2e.log
    grep -q -- '--- PASS: TestLiveMountSMBEdgeCases' /tmp/smb-e2e.log

    sudo pkill -f "smbd -s ${smb_conf}" 2>/dev/null || true
    SMB_CONF_ACTIVE=""
    echo "==> [SMB E2E] Verified real Samba mount (LiveHost.MountSMB)"
}

verify_multicast() {
    require_cmd udp-sender
    require_cmd udp-receiver
    require_cmd sha256sum

    MCAST_SRC="/tmp/ci-mcast-src.bin"
    MCAST_DST="/tmp/ci-mcast-dst.bin"
    rm -f "${MCAST_SRC}" "${MCAST_DST}"

    echo "==> [Multicast E2E] Verifying udpcast loopback transfer on lo..."
    dd if=/dev/urandom of="${MCAST_SRC}" bs=1M count=2 status=none
    udp-sender --nopointopoint --nokbd --interface lo --portbase 9000 \
        --min-receivers 1 --min-wait 1 --max-wait 10 \
        --file "${MCAST_SRC}" >/tmp/mcast-sender.log 2>&1 &
    MCAST_SENDER_PID=$!
    sleep 1
    udp-receiver --nokbd --interface lo --portbase 9000 \
        --start-timeout 20 --receive-timeout 20 \
        --file "${MCAST_DST}" >/tmp/mcast-receiver.log 2>&1
    wait "${MCAST_SENDER_PID}"
    MCAST_SENDER_PID=""

    local src_hash dst_hash
    src_hash="$(sha256sum "${MCAST_SRC}" | awk '{print $1}')"
    dst_hash="$(sha256sum "${MCAST_DST}" | awk '{print $1}')"
    if [[ "${src_hash}" != "${dst_hash}" ]]; then
        echo "ERROR: udpcast loopback SHA-256 mismatch: src=${src_hash} dst=${dst_hash}" >&2
        exit 1
    fi
    echo "Verified udpcast loopback transfer SHA-256: ${src_hash}"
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
