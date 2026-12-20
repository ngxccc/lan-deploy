#!/usr/bin/env bash
set -euo pipefail

# Launch N (default 3) isolated QEMU client VMs concurrently against lan-deploy
# to test multi-client PXE queue, per-client partition layouts, HTTP/SMB, or UDP Multicast.
#
# Usage:
#   ./scripts/vm-testbed/test-qemu-multi.sh [options]
#
# Options:
#   --count N              Number of client VMs to launch (default: 3, max: 20)
#   --mode uefi|legacy     Firmware mode for all VMs (default: uefi)
#   --bridge BR            Attach all VMs to a shared Linux bridge (recommended for PXE + Multicast)
#   --mcast ADDR           Attach all VMs to a QEMU multicast L2 switch (e.g. 230.0.0.1:1234)
#   --direct-boot          Boot vmlinuz + initramfs directly (no root/bridge needed; HTTP/SMB only)
#   --server URL           Server URL for --direct-boot (default: http://10.0.2.2:8080)
#   --pxe-first            Boot from Network (PXE) before Disk
#   --disk-size SIZE       Disk size for all VMs, or comma-separated per-VM sizes
#                          (default: 120G; e.g. 120G,250G,500G)
#   --disk-bus BUS         Disk bus: virtio (default) or sata
#   --nic MODEL            NIC model: virtio, e1000, or e1000e
#   --ram MB               RAM per VM in MB (default: 1024)
#   --cpus N               vCPUs per VM (default: 1)
#   --stagger SEC          Delay in seconds between starting each VM (default: 1)
#   --reset-disk           Delete and recreate all client virtual disks before booting
#   --dry-run              Append dryrun=1 (only in --direct-boot mode)
#   --secboot              Prefer OVMF Secure Boot firmware (UEFI mode)
#   --gui                  Open graphical windows instead of headless serial logs
#   -h, --help             Show this help message
#
# Examples:
#   # 5 UEFI clients on shared bridge br0 (full PXE + Multicast test)
#   ./scripts/vm-testbed/test-qemu-multi.sh --count 5 --mode uefi --bridge br0 --pxe-first --reset-disk
#
#   # 3 UEFI clients with mixed disk sizes (<200G vs >=200G) via direct-boot (no root needed)
#   ./scripts/vm-testbed/test-qemu-multi.sh --count 3 --direct-boot --server http://10.0.2.2:8080 \
#     --disk-size 120G,250G,500G --reset-disk

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
SINGLE_SCRIPT="${SCRIPT_DIR}/test-qemu-pxe.sh"
LOG_DIR="${SCRIPT_DIR}/logs"

COUNT=3
MODE="uefi"
BRIDGE_IF=""
MCAST_ADDR=""
DIRECT_BOOT=0
SERVER_URL="http://10.0.2.2:8080"
PXE_FIRST=0
DISK_SIZES="120G"
DISK_BUS=""
NIC_OPT=""
RAM_MB="1024"
CPUS="1"
STAGGER="1"
RESET_DISK=0
DRY_RUN=0
SECBOOT=0
GUI=0

while [[ $# -gt 0 ]]; do
    case "$1" in
        -h|--help)
            sed -n '3,36p' "$0" | sed 's/^# \{0,1\}//'
            exit 0
            ;;
        --count)       COUNT="$2"; shift 2 ;;
        --mode)        MODE="$2"; shift 2 ;;
        --bridge)      BRIDGE_IF="$2"; shift 2 ;;
        --mcast)       MCAST_ADDR="$2"; shift 2 ;;
        --direct-boot) DIRECT_BOOT=1; shift ;;
        --server)      SERVER_URL="$2"; shift 2 ;;
        --pxe-first)   PXE_FIRST=1; shift ;;
        --disk-size)   DISK_SIZES="$2"; shift 2 ;;
        --disk-bus)    DISK_BUS="$2"; shift 2 ;;
        --nic)         NIC_OPT="$2"; shift 2 ;;
        --ram)         RAM_MB="$2"; shift 2 ;;
        --cpus)        CPUS="$2"; shift 2 ;;
        --stagger)     STAGGER="$2"; shift 2 ;;
        --reset-disk)  RESET_DISK=1; shift ;;
        --dry-run)     DRY_RUN=1; shift ;;
        --secboot)     SECBOOT=1; shift ;;
        --gui)         GUI=1; shift ;;
        *)
            echo "Unknown option: $1" >&2
            exit 1
            ;;
    esac
done

if [[ ! "${COUNT}" =~ ^[0-9]+$ ]] || (( COUNT < 1 || COUNT > 20 )); then
    echo "ERROR: '--count' must be between 1 and 20 (got '${COUNT}')." >&2
    exit 1
fi

if [[ "${MODE}" != "uefi" && "${MODE}" != "legacy" ]]; then
    echo "ERROR: '--mode' must be 'uefi' or 'legacy' (got '${MODE}')." >&2
    exit 1
fi

if [[ "${DIRECT_BOOT}" -eq 0 && -z "${BRIDGE_IF}" && -z "${MCAST_ADDR}" ]]; then
    echo "NOTE: Neither --bridge, --mcast, nor --direct-boot was specified."
    echo "      Each VM will use isolated QEMU user-mode TFTP sandbox (no shared DHCP/Multicast)."
    echo "      For full multi-client PXE + Multicast, pass '--bridge <br0>'."
fi

IFS=',' read -r -a SIZE_ARR <<< "${DISK_SIZES}"

mkdir -p "${LOG_DIR}"

PIDS=()
cleanup() {
    echo ""
    echo "==> Stopping ${#PIDS[@]} QEMU client VM(s)..."
    for pid in "${PIDS[@]}"; do
        if kill -0 "${pid}" 2>/dev/null; then
            kill "${pid}" 2>/dev/null || true
        fi
    done
    wait 2>/dev/null || true
    echo "==> All client VMs stopped."
}
trap cleanup INT TERM EXIT

echo "==> Launching ${COUNT} QEMU ${MODE} client(s) | RAM=${RAM_MB}MB x ${CPUS} vCPU each"
for (( i=1; i<=COUNT; i++ )); do
    idx=$(( i - 1 ))
    if (( idx < ${#SIZE_ARR[@]} )); then
        vm_disk_size="${SIZE_ARR[$idx]}"
    else
        vm_disk_size="${SIZE_ARR[${#SIZE_ARR[@]}-1]}"
    fi

    ARGS=(
        "${MODE}"
        --id "${i}"
        --ram "${RAM_MB}"
        --cpus "${CPUS}"
        --disk-size "${vm_disk_size}"
    )
    [[ -n "${BRIDGE_IF}" ]] && ARGS+=(--bridge "${BRIDGE_IF}")
    [[ -n "${MCAST_ADDR}" ]] && ARGS+=(--mcast "${MCAST_ADDR}")
    [[ "${DIRECT_BOOT}" -eq 1 ]] && ARGS+=(--direct-boot --server "${SERVER_URL}")
    [[ "${PXE_FIRST}" -eq 1 ]] && ARGS+=(--pxe-first)
    [[ -n "${DISK_BUS}" ]] && ARGS+=(--disk-bus "${DISK_BUS}")
    [[ -n "${NIC_OPT}" ]] && ARGS+=(--nic "${NIC_OPT}")
    [[ "${RESET_DISK}" -eq 1 ]] && ARGS+=(--reset-disk)
    [[ "${DRY_RUN}" -eq 1 ]] && ARGS+=(--dry-run)
    [[ "${SECBOOT}" -eq 1 ]] && ARGS+=(--secboot)

    if [[ "${GUI}" -eq 1 ]]; then
        "${SINGLE_SCRIPT}" "${ARGS[@]}" &
        PIDS+=($!)
        echo "  [VM #${i}] PID=${PIDS[-1]} | Disk=${vm_disk_size} | GUI window"
    else
        LOG_FILE="${LOG_DIR}/client-${MODE}-${i}.log"
        "${SINGLE_SCRIPT}" "${ARGS[@]}" --nographic > "${LOG_FILE}" 2>&1 &
        PIDS+=($!)
        echo "  [VM #${i}] PID=${PIDS[-1]} | Disk=${vm_disk_size} | Log: ${LOG_FILE}"
    fi

    if (( i < COUNT )) && [[ "${STAGGER}" != "0" ]]; then
        sleep "${STAGGER}"
    fi
done

echo "==> All ${COUNT} VMs running. Press Ctrl+C to stop all VMs."
if [[ "${GUI}" -eq 0 ]]; then
    echo "    Watch logs with: tail -f ${LOG_DIR}/client-${MODE}-*.log"
fi

wait
