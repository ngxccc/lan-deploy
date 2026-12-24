#!/usr/bin/env bash
set -euo pipefail

# Launch QEMU client VMs (Legacy BIOS and/or UEFI OVMF) on an isolated virtual
# network to test PXE boot + dry-run/full image deployment against lan-deploy server.
#
# Usage:
#   ./scripts/vm-testbed/test-qemu-pxe.sh <legacy|uefi> [options]
#
# Options:
#   --direct-boot          Boot bootassets/vmlinuz + initramfs.cpio.zst directly (no root/bridge needed)
#   --server URL           Server URL for --direct-boot (default: http://10.0.2.2:8080)
#   --dry-run              Append dryrun=1 to kernel cmdline (in --direct-boot mode)
#   --bridge BR            Attach VM NIC to Linux bridge via qemu-bridge-helper (for full PXE test)
#   --tap TAP              Attach VM NIC to an existing TAP interface (for full PXE test)
#   --mcast ADDR           Attach VM NIC to QEMU multicast L2 switch (e.g. 230.0.0.1:1234)
#   --pxe-first            Boot from Network (PXE) before Disk (default: Disk first, fallback PXE)
#   --boot-disk            Explicitly boot from Disk before Network (default behavior, kept for compat)
#   --disk-bus BUS         Disk controller bus: virtio (default) or sata
#   --nic MODEL            NIC model: virtio, e1000, or e1000e (default: e1000 for legacy, virtio for uefi)
#   --secboot              Prefer OVMF Secure Boot firmware (UEFI mode)
#   --disk-size SIZE       Virtual qcow2 disk size (default: 120G)
#   --ram MB               RAM size in MB (default: 2048)
#   --cpus N               vCPU count (default: 2)
#   --id N                 Client instance ID (1..250) for running multiple VMs concurrently
#                          (isolates disk image, OVMF_VARS, VM name, and auto-generates unique MAC)
#   --mac ADDR             Explicit MAC address override (e.g. 52:54:00:12:34:01)
#   --reset-disk           Delete and recreate the VM's virtual disk before booting
#   --nographic            Use serial console instead of graphical window

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
ROOT_DIR="$(cd "${SCRIPT_DIR}/../.." && pwd)"
DISK_DIR="${SCRIPT_DIR}/disks"
BOOT_DIR="${ROOT_DIR}/bootassets"

MODE="${1:-}"
if [[ -z "${MODE}" || "${MODE}" == "-h" || "${MODE}" == "--help" ]]; then
    sed -n '3,30p' "$0" | sed 's/^# \{0,1\}//'
    exit 0
fi
shift

DIRECT_BOOT=0
SERVER_URL="http://10.0.2.2:8080"
DRY_RUN=0
BRIDGE_IF=""
TAP_IF=""
MCAST_ADDR=""
SECBOOT=0
DISK_SIZE="120G"
RAM_MB="2048"
CPUS="2"
RESET_DISK=0
NOGRAPHIC=0
PXE_FIRST=0
DISK_BUS="virtio"
NIC_OPT=""
CLIENT_ID=""
MAC_OVERRIDE=""

while [[ $# -gt 0 ]]; do
    case "$1" in
        --direct-boot) DIRECT_BOOT=1; shift ;;
        --server)      SERVER_URL="$2"; shift 2 ;;
        --dry-run)     DRY_RUN=1; shift ;;
        --bridge)      BRIDGE_IF="$2"; shift 2 ;;
        --tap)         TAP_IF="$2"; shift 2 ;;
        --mcast)       MCAST_ADDR="$2"; shift 2 ;;
        --secboot)     SECBOOT=1; shift ;;
        --disk-size)   DISK_SIZE="$2"; shift 2 ;;
        --ram)         RAM_MB="$2"; shift 2 ;;
        --cpus)        CPUS="$2"; shift 2 ;;
        --reset-disk)  RESET_DISK=1; shift ;;
        --nographic)   NOGRAPHIC=1; shift ;;
        --pxe-first)   PXE_FIRST=1; shift ;;
        --boot-disk)   PXE_FIRST=0; shift ;;
        --disk-bus)    DISK_BUS="$2"; shift 2 ;;
        --nic)         NIC_OPT="$2"; shift 2 ;;
        --id)          CLIENT_ID="$2"; shift 2 ;;
        --mac)         MAC_OVERRIDE="$2"; shift 2 ;;
        *)
            echo "Unknown option: $1" >&2
            exit 1
            ;;
    esac
done

if [[ "${MODE}" != "legacy" && "${MODE}" != "uefi" ]]; then
    echo "ERROR: First argument must be 'legacy' or 'uefi' (got '${MODE}')." >&2
    exit 1
fi

for bin in qemu-system-x86_64 qemu-img; do
    if ! command -v "${bin}" >/dev/null 2>&1; then
        echo "ERROR: '${bin}' not found. Install QEMU (e.g. sudo apt install qemu-system-x86 qemu-utils ovmf)." >&2
        exit 1
    fi
done

mkdir -p "${DISK_DIR}"

ID_SUFFIX=""
if [[ -n "${CLIENT_ID}" ]]; then
    if [[ ! "${CLIENT_ID}" =~ ^[0-9]+$ ]] || (( CLIENT_ID < 1 || CLIENT_ID > 250 )); then
        echo "ERROR: '--id' must be an integer between 1 and 250 (got '${CLIENT_ID}')." >&2
        exit 1
    fi
    ID_SUFFIX="-${CLIENT_ID}"
fi

DISK_FILE="${DISK_DIR}/client-${MODE}${ID_SUFFIX}.qcow2"
if [[ "${RESET_DISK}" -eq 1 && -f "${DISK_FILE}" ]]; then
    echo "==> Resetting virtual disk: ${DISK_FILE}"
    rm -f "${DISK_FILE}"
fi

if [[ ! -f "${DISK_FILE}" ]]; then
    echo "==> Creating sparse ${DISK_SIZE} virtual disk: ${DISK_FILE}"
    qemu-img create -f qcow2 "${DISK_FILE}" "${DISK_SIZE}" >/dev/null
fi

QEMU_ARGS=(
    -name "lan-deploy-client-${MODE}${ID_SUFFIX}"
    -m "${RAM_MB}"
    -smp "${CPUS}"
)
if [[ "${PXE_FIRST}" -eq 1 ]]; then
    DISK_BOOTINDEX=2
    NIC_BOOTINDEX=1
else
    DISK_BOOTINDEX=1
    NIC_BOOTINDEX=2
fi

if [[ "${DISK_BUS}" == "sata" ]]; then
    QEMU_ARGS+=(
        -drive "file=${DISK_FILE},format=qcow2,if=none,id=disk0,cache=writeback"
        -device "ich9-ahci,id=ahci"
        -device "ide-hd,drive=disk0,bus=ahci.0,bootindex=${DISK_BOOTINDEX}"
    )
else
    QEMU_ARGS+=(
        -drive "file=${DISK_FILE},format=qcow2,if=none,id=disk0,cache=writeback"
        -device "virtio-blk-pci,drive=disk0,bootindex=${DISK_BOOTINDEX}"
    )
fi

# Enable KVM hardware acceleration if available
if [[ -r /dev/kvm && -w /dev/kvm ]]; then
    QEMU_ARGS+=(-enable-kvm -cpu host)
else
    echo "NOTE: /dev/kvm not accessible; running with software TCG emulation (slower)."
    QEMU_ARGS+=(-cpu qemu64)
fi

# Configure firmware (Legacy BIOS vs UEFI OVMF)
if [[ -n "${MAC_OVERRIDE}" ]]; then
    MAC_ADDR="${MAC_OVERRIDE}"
elif [[ -n "${CLIENT_ID}" ]]; then
    HEX_ID="$(printf '%02x' "${CLIENT_ID}")"
    if [[ "${MODE}" == "uefi" ]]; then
        MAC_ADDR="52:54:00:12:34:${HEX_ID}"
    else
        MAC_ADDR="52:54:00:12:33:${HEX_ID}"
    fi
elif [[ "${MODE}" == "uefi" ]]; then
    MAC_ADDR="52:54:00:12:34:57"
else
    MAC_ADDR="52:54:00:12:34:56"
fi
if [[ "${MODE}" == "uefi" ]]; then
    if [[ "${SECBOOT}" -eq 1 ]]; then
        QEMU_ARGS+=(-machine "q35,smm=on")
    else
        QEMU_ARGS+=(-machine q35)
    fi
    # Modern EDK2 OVMF NetworkPkg requires RngProtocol to initialize its UEFI PXE stack,
    # which is unavailable under software TCG (-cpu qemu64, no RDRAND) without virtio-rng-pci.
    QEMU_ARGS+=(-device virtio-rng-pci)

    OVMF_CODE=""
    OVMF_VARS_SRC=""
    if [[ "${SECBOOT}" -eq 1 ]]; then
        for pair in \
            "/usr/share/OVMF/OVMF_CODE_4M.secboot.fd:/usr/share/OVMF/OVMF_VARS_4M.ms.fd" \
            "/usr/share/OVMF/OVMF_CODE_4M.ms.fd:/usr/share/OVMF/OVMF_VARS_4M.ms.fd" \
            "/usr/share/OVMF/x64/OVMF_CODE.secboot.4m.fd:/usr/share/OVMF/x64/OVMF_VARS.4m.fd" \
            "/usr/share/edk2/ovmf/OVMF_CODE.secboot.fd:/usr/share/edk2/ovmf/OVMF_VARS.secboot.fd"; do
            code="${pair%%:*}"
            vars="${pair#*:}"
            if [[ -f "${code}" && -f "${vars}" ]]; then
                OVMF_CODE="${code}"
                OVMF_VARS_SRC="${vars}"
                break
            fi
        done
    fi

    if [[ -z "${OVMF_CODE}" ]]; then
        for pair in \
            "/usr/share/OVMF/OVMF_CODE_4M.fd:/usr/share/OVMF/OVMF_VARS_4M.fd" \
            "/usr/share/OVMF/OVMF_CODE.fd:/usr/share/OVMF/OVMF_VARS.fd" \
            "/usr/share/OVMF/x64/OVMF_CODE.4m.fd:/usr/share/OVMF/x64/OVMF_VARS.4m.fd" \
            "/usr/share/edk2/ovmf/OVMF_CODE.fd:/usr/share/edk2/ovmf/OVMF_VARS.fd" \
            "/usr/share/qemu/OVMF.fd:"; do
            code="${pair%%:*}"
            vars="${pair#*:}"
            if [[ -f "${code}" ]]; then
                OVMF_CODE="${code}"
                OVMF_VARS_SRC="${vars}"
                break
            fi
        done
    fi

    if [[ -z "${OVMF_CODE}" ]]; then
        echo "ERROR: OVMF UEFI firmware not found. Install 'ovmf' package (sudo apt install ovmf)." >&2
        exit 1
    fi

    echo "==> Using UEFI firmware: ${OVMF_CODE}"
    if [[ -n "${OVMF_VARS_SRC}" && -f "${OVMF_VARS_SRC}" ]]; then
        OVMF_VARS_COPY="${DISK_DIR}/OVMF_VARS_${MODE}${ID_SUFFIX}.fd"
        if [[ ! -f "${OVMF_VARS_COPY}" || "${RESET_DISK}" -eq 1 ]]; then
            cp -f "${OVMF_VARS_SRC}" "${OVMF_VARS_COPY}"
        fi
        QEMU_ARGS+=(
            -drive "if=pflash,format=raw,readonly=on,file=${OVMF_CODE}"
            -drive "if=pflash,format=raw,file=${OVMF_VARS_COPY}"
        )
    else
        QEMU_ARGS+=(-bios "${OVMF_CODE}")
    fi
else
    QEMU_ARGS+=(-machine pc)
fi

# Configure networking (TAP, Bridge, or User-mode NAT)
# Default: e1000 for Legacy SeaBIOS PXE, virtio-net-pci for UEFI OVMF (VirtioNetDxe is built into OVMF).
if [[ -z "${NIC_OPT}" ]]; then
    if [[ "${MODE}" == "uefi" ]]; then
        NIC_OPT="virtio"
    else
        NIC_OPT="e1000"
    fi
fi

NIC_EXTRA=""
case "${NIC_OPT}" in
    virtio)
        NIC_MODEL="virtio-net-pci"
        if [[ "${MODE}" == "uefi" ]]; then
            # Disable QEMU's external iPXE option ROM (efi-virtio.rom) so OVMF uses its native
            # VirtioNetDxe + UEFI PXEv4 stack (Arch=00007 -> shimx64.efi -> grubx64.efi -> grub.cfg).
            NIC_EXTRA=",romfile="
        fi
        ;;
    e1000)
        NIC_MODEL="e1000"
        ;;
    e1000e)
        if [[ "${MODE}" == "legacy" && "${DIRECT_BOOT}" -eq 0 ]]; then
            echo "ERROR: '--nic e1000e' has no Legacy BIOS PXE ROM (pxe-e1000e.rom). Use '--nic e1000' for legacy mode." >&2
            exit 1
        fi
        NIC_MODEL="e1000e"
        ;;
    *)
        echo "ERROR: Invalid '--nic' value '${NIC_OPT}'. Expected 'virtio', 'e1000', or 'e1000e'." >&2
        exit 1
        ;;
esac

NIC_BOOT=",bootindex=${NIC_BOOTINDEX}"

if [[ -n "${TAP_IF}" ]]; then
    echo "==> Attaching VM to TAP interface: ${TAP_IF} (Full PXE mode)"
    QEMU_ARGS+=(
        -netdev "tap,id=net0,ifname=${TAP_IF},script=no,downscript=no"
        -device "${NIC_MODEL},netdev=net0,mac=${MAC_ADDR}${NIC_BOOT}${NIC_EXTRA}"
    )
elif [[ -n "${BRIDGE_IF}" ]]; then
    echo "==> Attaching VM to Linux bridge: ${BRIDGE_IF} (Full PXE mode)"
    QEMU_ARGS+=(
        -netdev "bridge,id=net0,br=${BRIDGE_IF}"
        -device "${NIC_MODEL},netdev=net0,mac=${MAC_ADDR}${NIC_BOOT}${NIC_EXTRA}"
    )
elif [[ -n "${MCAST_ADDR}" ]]; then
    echo "==> Attaching VM to QEMU multicast L2 switch: ${MCAST_ADDR} (Full PXE mode)"
    QEMU_ARGS+=(
        -netdev "socket,id=net0,mcast=${MCAST_ADDR},localaddr=127.0.0.1"
        -device "${NIC_MODEL},netdev=net0,mac=${MAC_ADDR}${NIC_BOOT}${NIC_EXTRA}"
    )
else
    if [[ "${DIRECT_BOOT}" -eq 1 ]]; then
        echo "==> Using QEMU user-mode network (host reachable at 10.0.2.2)"
        QEMU_ARGS+=(
            -netdev "user,id=net0"
            -device "${NIC_MODEL},netdev=net0,mac=${MAC_ADDR}${NIC_EXTRA}"
        )
    else
        echo "==> Using QEMU built-in TFTP user-mode PXE sandbox (bootassets/pxe/)"
        BOOTFILE="undionly.kpxe"
        if [[ "${MODE}" == "uefi" ]]; then
            BOOTFILE="shimx64.efi"
        fi
        if [[ ! -f "${BOOT_DIR}/pxe/${BOOTFILE}" ]]; then
            echo "WARN: ${BOOT_DIR}/pxe/${BOOTFILE} not found. Run ./scripts/fetch-bootassets.sh first." >&2
        fi
        QEMU_ARGS+=(
            -netdev "user,id=net0,tftp=${BOOT_DIR},bootfile=${BOOTFILE}"
            -device "${NIC_MODEL},netdev=net0,mac=${MAC_ADDR}${NIC_BOOT}${NIC_EXTRA}"
        )
    fi
fi

# Direct kernel+initramfs boot option for quick agent testing without DHCP/TFTP
if [[ "${DIRECT_BOOT}" -eq 1 ]]; then
    if [[ ! -f "${BOOT_DIR}/linux/vmlinuz" || ! -f "${BOOT_DIR}/linux/initramfs.cpio.zst" ]]; then
        echo "ERROR: Direct boot requires bootassets/linux/vmlinuz and bootassets/linux/initramfs.cpio.zst." >&2
        exit 1
    fi
    CMDLINE="console=tty0 server=${SERVER_URL}"
    if [[ "${DRY_RUN}" -eq 1 ]]; then
        CMDLINE="${CMDLINE} dryrun=1"
    fi
    if [[ "${NOGRAPHIC}" -eq 1 ]]; then
        CMDLINE="console=ttyS0 server=${SERVER_URL}"
        [[ "${DRY_RUN}" -eq 1 ]] && CMDLINE="${CMDLINE} dryrun=1"
    fi
    QEMU_ARGS+=(
        -kernel "${BOOT_DIR}/linux/vmlinuz"
        -initrd "${BOOT_DIR}/linux/initramfs.cpio.zst"
        -append "${CMDLINE}"
    )
else
    QEMU_ARGS+=(-boot "menu=on,splash-time=3000")
fi

if [[ "${NOGRAPHIC}" -eq 1 ]]; then
    QEMU_ARGS+=(-nographic)
else
    # Attach a USB tablet (absolute pointer) in graphical mode so host/guest cursors
    # stay synchronized without pointer grab on Linux GTK/SDL/Wayland and Windows guests.
    QEMU_ARGS+=(-usb -device usb-tablet)
fi

echo "==> Starting QEMU (${MODE}) | Disk: ${DISK_FILE} (${DISK_SIZE}) | NIC: ${NIC_MODEL} | MAC: ${MAC_ADDR}"
exec qemu-system-x86_64 "${QEMU_ARGS[@]}"
