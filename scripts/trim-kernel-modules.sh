#!/usr/bin/env bash
set -euo pipefail

# Trim a Linux /lib/modules/<kver> tree to the NIC, USB, storage, filesystem,
# CIFS, and SMB3 crypto modules required for PXE bare-metal & QEMU imaging,
# copy targeted NIC firmware (rtl_nic, tigon), resolve full transitive
# modules.dep dependencies, regenerate depmod metadata, and verify mandatory modules.
#
# Usage:
#   ./scripts/trim-kernel-modules.sh [options]
#
# Options:
#   --src <dir>           Source /lib/modules/<kver> directory.
#                         Defaults to the newest /lib/modules/*-generic, falling
#                         back to /lib/modules/$(uname -r).
#   --firmware-dir <dir>  Optional source /lib/firmware directory for minimal NIC
#                         firmware (rtl_nic, tigon). Defaults to /lib/firmware if present.
#   --out <trim-root>     Destination staging root (default: /tmp/trimmed-mods).
#                         Populates <trim-root>/lib/modules/<kver> (and lib/firmware).
#   --require <csv>       Comma-separated required module names to verify against
#                         source/trimmed modules.dep or modules.builtin
#                         (default: virtio_net,cifs,nvme,r8169,e1000e). Pass "" to skip audit.
#   --print-path          Route status logs to stderr and print only the resulting
#                         <trim-root>/lib/modules/<kver> path to stdout.
#   -h, --help            Show this help message.

PATH="${PATH}:/usr/sbin:/sbin"

SRC_MOD=""
FIRMWARE_DIR=""
TRIM_ROOT="/tmp/trimmed-mods"
REQUIRED_MODS="virtio_net,cifs,nvme,r8169,e1000e"
PRINT_PATH=0

while [[ $# -gt 0 ]]; do
    case "$1" in
        --src)
            SRC_MOD="$2"
            shift 2
            ;;
        --firmware-dir)
            FIRMWARE_DIR="$2"
            shift 2
            ;;
        --out)
            TRIM_ROOT="$2"
            shift 2
            ;;
        --require)
            REQUIRED_MODS="$2"
            shift 2
            ;;
        --print-path)
            PRINT_PATH=1
            shift
            ;;
        -h|--help)
            sed -n '3,26p' "$0" | sed 's/^# \{0,1\}//'
            exit 0
            ;;
        *)
            echo "ERROR: Unknown option: $1" >&2
            exit 1
            ;;
    esac
done

log() {
    if [[ "${PRINT_PATH}" -eq 1 ]]; then
        echo "$@" >&2
    else
        echo "$@"
    fi
}

if [[ -z "${SRC_MOD}" ]]; then
    GENERIC_CANDIDATE="$(ls -1d /lib/modules/*-generic 2>/dev/null | sort -V | tail -n 1 || true)"
    if [[ -n "${GENERIC_CANDIDATE}" && -d "${GENERIC_CANDIDATE}" ]]; then
        SRC_MOD="${GENERIC_CANDIDATE}"
    elif [[ -d "/lib/modules/$(uname -r)" ]]; then
        SRC_MOD="/lib/modules/$(uname -r)"
    else
        echo "ERROR: Could not auto-detect kernel modules directory under /lib/modules; pass --src /lib/modules/<kver>." >&2
        exit 1
    fi
fi

SRC_MOD="${SRC_MOD%/}"
if [[ ! -d "${SRC_MOD}" ]]; then
    echo "ERROR: Source kernel modules directory not found: ${SRC_MOD}" >&2
    exit 1
fi
if [[ ! -f "${SRC_MOD}/modules.dep" ]]; then
    echo "ERROR: Missing modules.dep in source kernel modules directory: ${SRC_MOD}" >&2
    exit 1
fi

TRIM_ROOT="${TRIM_ROOT%/}"
if [[ -z "${TRIM_ROOT}" || "${TRIM_ROOT}" == "/" ]]; then
    echo "ERROR: Refusing to use empty or root --out directory: '${TRIM_ROOT}'" >&2
    exit 1
fi

if [[ -z "${FIRMWARE_DIR}" && -d "/lib/firmware" ]]; then
    FIRMWARE_DIR="/lib/firmware"
fi

for tool in python3 depmod; do
    if ! command -v "${tool}" >/dev/null 2>&1; then
        echo "ERROR: Required tool '${tool}' not found in PATH." >&2
        exit 1
    fi
done

KVER="$(basename "${SRC_MOD}")"
TRIM_MOD="${TRIM_ROOT}/lib/modules/${KVER}"

log "==> Trimming kernel modules from ${SRC_MOD} -> ${TRIM_MOD}"

rm -rf "${TRIM_ROOT}"
mkdir -p \
    "${TRIM_MOD}/kernel/drivers/net" \
    "${TRIM_MOD}/kernel/drivers" \
    "${TRIM_MOD}/kernel/fs" \
    "${TRIM_MOD}/kernel/net"

# Targeted module subtrees: covers desktop, laptop, mini-PC, VM, and common server
# NICs, NVMe, Intel VMD, SATA/AHCI, USB NIC/storage/HID, and CIFS/FAT/FUSE without
# pulling hundreds of unused datacenter FC/tape/InfiniBand drivers.
MODULE_SUBDIRS=(
    kernel/drivers/net/ethernet/intel
    kernel/drivers/net/ethernet/realtek
    kernel/drivers/net/ethernet/broadcom
    kernel/drivers/net/ethernet/atheros
    kernel/drivers/net/ethernet/marvell
    kernel/drivers/net/ethernet/aquantia
    kernel/drivers/net/ethernet/nvidia
    kernel/drivers/net/ethernet/sis
    kernel/drivers/net/ethernet/via
    kernel/drivers/net/ethernet/amd
    kernel/drivers/net/ethernet/dec
    kernel/drivers/net/ethernet/dlink
    kernel/drivers/net/ethernet/3com
    kernel/drivers/net/ethernet/asix
    kernel/drivers/net/ethernet/micrel
    kernel/drivers/net/ethernet/microchip
    kernel/drivers/net/usb
    kernel/drivers/net/phy
    kernel/drivers/net/mdio
    kernel/drivers/ata
    kernel/drivers/nvme
    kernel/drivers/virtio
    kernel/drivers/pci/controller
    kernel/drivers/usb/host
    kernel/drivers/usb/storage
    kernel/drivers/hid
    kernel/fs/fat
    kernel/fs/fuse
    kernel/fs/smb
    kernel/fs/cifs
    kernel/fs/netfs
    kernel/fs/fscache
    kernel/net/dns_resolver
    kernel/net/ipv4
    kernel/net/packet
)

for sub in "${MODULE_SUBDIRS[@]}"; do
    if [[ -d "${SRC_MOD}/${sub}" ]]; then
        mkdir -p "${TRIM_MOD}/$(dirname "${sub}")"
        cp -a "${SRC_MOD}/${sub}" "${TRIM_MOD}/${sub}"
    fi
done

MODULE_GLOBS=(
    "kernel/drivers/net/virtio_net*"
    "kernel/drivers/net/net_failover*"
    "kernel/net/core/failover*"
    "kernel/drivers/net/ethernet/jme*"
    "kernel/drivers/net/ethernet/fealnx*"
    # Targeted SCSI & block drivers (desktop/VM/common RAID; excludes tape/FC/DRBD/RBD bloat)
    "kernel/drivers/scsi/sd_mod*"
    "kernel/drivers/scsi/sr_mod*"
    "kernel/drivers/scsi/sg*"
    "kernel/drivers/scsi/scsi_mod*"
    "kernel/drivers/scsi/scsi_common*"
    "kernel/drivers/scsi/virtio_scsi*"
    "kernel/drivers/scsi/vmw_pvscsi*"
    "kernel/drivers/scsi/hv_storvsc*"
    "kernel/drivers/scsi/mpt3sas/*"
    "kernel/drivers/scsi/megaraid/*"
    "kernel/drivers/scsi/hpsa*"
    "kernel/drivers/scsi/smartpqi/*"
    "kernel/drivers/scsi/aacraid/*"
    "kernel/drivers/block/virtio_blk*"
    "kernel/drivers/block/loop*"
    "kernel/drivers/block/xen-blkfront*"
    "kernel/drivers/block/zram/*"
    # Minimal NLS codepages for FAT32/SMB/NTFS
    "kernel/fs/nls/nls_utf8*"
    "kernel/fs/nls/nls_cp437*"
    "kernel/fs/nls/nls_iso8859-1*"
    "kernel/fs/nls/nls_ascii*"
    "kernel/fs/nls/nls_base*"
    # SMB3 signing/encryption & AES-NI acceleration (remaining deps resolved via modules.dep)
    "kernel/crypto/gcm*"
    "kernel/crypto/ccm*"
    "kernel/crypto/cmac*"
    "kernel/crypto/hmac*"
    "kernel/crypto/sha256*"
    "kernel/crypto/sha512*"
    "kernel/crypto/md4*"
    "kernel/crypto/md5*"
    "kernel/crypto/aes*"
    "kernel/crypto/ecb*"
    "kernel/crypto/cbc*"
    "kernel/crypto/arc4*"
    "kernel/crypto/des*"
    "kernel/crypto/aead*"
    "kernel/arch/x86/crypto/aesni-intel*"
    "kernel/arch/x86/crypto/sha256-ssse3*"
    "kernel/arch/x86/crypto/ghash-clmulni-intel*"
    # Lightweight framebuffer & VM video drivers so client VGA/UEFI console
    # never freezes after GRUB ("Loading initial ramdisk..."). Heavy GPU
    # drivers (i915/amdgpu/nouveau) are intentionally excluded.
    "kernel/drivers/gpu/drm/tiny/simpledrm*"
    "kernel/drivers/gpu/drm/tiny/bochs*"
    "kernel/drivers/gpu/drm/bochs/*"
    "kernel/drivers/gpu/drm/virtio/*"
    "kernel/drivers/gpu/drm/qxl/*"
    "kernel/drivers/gpu/drm/vboxvideo/*"
    "kernel/drivers/video/fbdev/efifb*"
    "kernel/drivers/video/fbdev/simplefb*"
    "kernel/drivers/video/fbdev/vesafb*"
    "kernel/drivers/video/console/*"
)

for rel in "${MODULE_GLOBS[@]}"; do
    rel_dir="$(dirname "${rel}")"
    # shellcheck disable=SC2231
    for f in "${SRC_MOD}"/${rel}; do
        if [[ -e "$f" ]]; then
            mkdir -p "${TRIM_MOD}/${rel_dir}"
            cp -a "$f" "${TRIM_MOD}/${rel_dir}/"
        fi
    done
done

for f in "${SRC_MOD}"/modules.order "${SRC_MOD}"/modules.builtin*; do
    if [[ -e "$f" ]]; then
        cp -a "$f" "${TRIM_MOD}/"
    fi
done

# Copy minimal NIC firmware blobs (Realtek 2.5GbE/5GbE/GbE + Broadcom Tigon3) if available.
if [[ -n "${FIRMWARE_DIR}" && -d "${FIRMWARE_DIR}" ]]; then
    FW_GLOBS=(
        "rtl_nic/rtl8125*"
        "rtl_nic/rtl8126*"
        "rtl_nic/rtl8168*"
        "rtl_nic/rtl8107*"
        "tigon/tg3*"
    )
    fw_copied=0
    for rel in "${FW_GLOBS[@]}"; do
        rel_dir="$(dirname "${rel}")"
        # shellcheck disable=SC2231
        for f in "${FIRMWARE_DIR}"/${rel}; do
            if [[ -f "$f" || -L "$f" ]]; then
                mkdir -p "${TRIM_ROOT}/lib/firmware/${rel_dir}"
                cp -a "$f" "${TRIM_ROOT}/lib/firmware/${rel_dir}/"
                fw_copied=$((fw_copied + 1))
            fi
        done
    done
    if [[ "${fw_copied}" -gt 0 ]]; then
        log "==> Copied ${fw_copied} targeted NIC firmware files -> ${TRIM_ROOT}/lib/firmware"
    fi
fi

SRC_MOD="${SRC_MOD}" TRIM_MOD="${TRIM_MOD}" PRINT_PATH="${PRINT_PATH}" python3 - << 'PYDEP'
import os
import shutil
import sys

src_mod = os.environ["SRC_MOD"]
trim_mod = os.environ["TRIM_MOD"]
log_stream = sys.stderr if os.environ.get("PRINT_PATH") == "1" else sys.stdout

dep_map = {}
with open(os.path.join(src_mod, "modules.dep"), "r", encoding="utf-8") as f:
    for line in f:
        line = line.strip()
        if not line or ":" not in line:
            continue
        mod, deps = line.split(":", 1)
        dep_map[mod.strip()] = [d for d in deps.strip().split() if d]

present = set()
for root, _, files in os.walk(trim_mod):
    for fn in files:
        if ".ko" in fn:
            rel = os.path.relpath(os.path.join(root, fn), trim_mod)
            present.add(rel)

queue = list(present)
copied = 0
while queue:
    cur = queue.pop()
    for dep in dep_map.get(cur, []):
        if dep in present:
            continue
        src_file = os.path.join(src_mod, dep)
        dst_file = os.path.join(trim_mod, dep)
        if not os.path.exists(src_file):
            raise SystemExit(f"Missing kernel module dependency {dep} required by {cur}")
        os.makedirs(os.path.dirname(dst_file), exist_ok=True)
        shutil.copy2(src_file, dst_file)
        present.add(dep)
        queue.append(dep)
        copied += 1

print(f"Resolved transitive kernel module dependencies: +{copied} modules ({len(present)} total)", file=log_stream)
PYDEP

depmod -a -b "${TRIM_ROOT}" "${KVER}"

if [[ -n "${REQUIRED_MODS}" ]]; then
    IFS=',' read -r -a REQ_LIST <<< "${REQUIRED_MODS}"
    for req_mod in "${REQ_LIST[@]}"; do
        [[ -z "${req_mod}" ]] && continue
        if grep -Eq "(^|/)${req_mod}\.ko(\.[^:]+)?:" "${SRC_MOD}/modules.dep"; then
            SRC_MOD_LINE="$(grep -E "(^|/)${req_mod}\.ko(\.[^:]+)?:" "${SRC_MOD}/modules.dep" | head -n 1)"
            for mod in ${SRC_MOD_LINE//:/ }; do
                if [[ ! -f "${TRIM_MOD}/${mod}" ]]; then
                    echo "ERROR: Missing ${req_mod} dep from source modules.dep: ${mod}" >&2
                    exit 1
                fi
            done
            if ! grep -Eq "(^|/)${req_mod}\.ko(\.[^:]+)?:" "${TRIM_MOD}/modules.dep"; then
                echo "ERROR: ${req_mod} missing from trimmed modules.dep" >&2
                exit 1
            fi
        elif [[ -f "${SRC_MOD}/modules.builtin" ]] && grep -Eq "(^|/)${req_mod}\.ko" "${SRC_MOD}/modules.builtin"; then
            log "==> Required module '${req_mod}' is built into the kernel (modules.builtin)"
        else
            echo "ERROR: ${req_mod} not found in source modules.dep or modules.builtin" >&2
            exit 1
        fi
    done
fi

if [[ "${PRINT_PATH}" -eq 1 ]]; then
    printf '%s\n' "${TRIM_MOD}"
else
    log "==> Trimmed kernel modules ready at ${TRIM_MOD}"
fi
