#!/usr/bin/env bash
set -euo pipefail

# Fetch/extract signed PXE boot assets on Debian/Ubuntu (or WSL2 Ubuntu):
#   - bootassets/pxe/undionly.kpxe (Legacy BIOS iPXE)
#   - bootassets/pxe/ipxe.efi      (UEFI iPXE)
#   - bootassets/pxe/wimboot       (WinPE BIOS/UEFI loader)
#   - bootassets/pxe/shimx64.efi   (UEFI Secure Boot signed shim)
#   - bootassets/pxe/grubx64.efi   (UEFI Secure Boot signed GRUB netboot: grubnetx64.efi.signed)
#   - bootassets/linux/vmlinuz     (Signed Linux amd64 kernel)
#
# Usage:
#   ./scripts/fetch-bootassets.sh [--install] [--no-kernel]
#
# By default, the script first looks for already-installed system files, and
# downloads .deb packages into a temporary directory via `apt-get download` +
# `dpkg-deb -x` (no root required) for any missing asset. Pass `--install` to
# install the Debian/Ubuntu packages via `sudo apt-get install` instead.

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
ROOT_DIR="$(cd "${SCRIPT_DIR}/.." && pwd)"
OUT_DIR="${ROOT_DIR}/bootassets"
PXE_DIR="${OUT_DIR}/pxe"
LINUX_DIR="${OUT_DIR}/linux"
INSTALL_MODE=0
FETCH_KERNEL=1

for arg in "$@"; do
    case "${arg}" in
        --install)
            INSTALL_MODE=1
            ;;
        --no-kernel)
            FETCH_KERNEL=0
            ;;
        -h|--help)
            sed -n '3,16p' "$0" | sed 's/^# \{0,1\}//'
            exit 0
            ;;
        *)
            echo "Unknown option: ${arg}" >&2
            exit 1
            ;;
    esac
done

mkdir -p "${OUT_DIR}" "${PXE_DIR}" "${LINUX_DIR}" "${OUT_DIR}/bcd"

WORK_DIR="$(mktemp -d)"
cleanup() {
    rm -rf "${WORK_DIR}"
}
trap cleanup EXIT

require_debian_tools() {
    if ! command -v apt-get >/dev/null 2>&1 || ! command -v dpkg-deb >/dev/null 2>&1; then
        echo "ERROR: This script requires Debian/Ubuntu ('apt-get' and 'dpkg-deb')." >&2
        exit 1
    fi
}

download_and_extract_deb() {
    local pkg="$1"
    local dest="$2"
    mkdir -p "${dest}"
    echo "    -> Downloading package '${pkg}' via apt-get download..."
    (
        cd "${WORK_DIR}"
        apt-get download "${pkg}" >/dev/null
        local deb
        deb="$(ls -1t "${pkg}"_*.deb 2>/dev/null | head -n 1)"
        if [[ -z "${deb}" ]]; then
            echo "ERROR: Failed to download .deb for package '${pkg}'" >&2
            return 1
        fi
        dpkg-deb -x "${deb}" "${dest}"
    )
}

if [[ "${INSTALL_MODE}" -eq 1 ]]; then
    require_debian_tools
    echo "==> Installing ipxe, grub-ipxe, shim-signed, grub-efi-amd64-signed via sudo apt-get..."
    sudo apt-get update
    sudo apt-get install -y ipxe grub-ipxe shim-signed grub-efi-amd64-signed
fi

# 1. iPXE bootloaders: undionly.kpxe (Legacy BIOS) + ipxe.efi (UEFI x64 with native NIC drivers)
echo "==> [1/5] Fetching undionly.kpxe and ipxe.efi (iPXE BIOS + UEFI)..."
IPXE_EFI_SRC=""
for candidate in /boot/ipxe.efi /usr/lib/ipxe/ipxe.efi; do
    if [[ -f "${candidate}" ]]; then
        IPXE_EFI_SRC="${candidate}"
        break
    fi
done
if [[ -f /usr/lib/ipxe/undionly.kpxe ]]; then
    cp -f /usr/lib/ipxe/undionly.kpxe "${PXE_DIR}/undionly.kpxe"
else
    require_debian_tools
    download_and_extract_deb "ipxe" "${WORK_DIR}/ipxe"
    cp -f "${WORK_DIR}/ipxe/usr/lib/ipxe/undionly.kpxe" "${PXE_DIR}/undionly.kpxe"
fi

if [[ -z "${IPXE_EFI_SRC}" ]]; then
    require_debian_tools
    download_and_extract_deb "grub-ipxe" "${WORK_DIR}/grub-ipxe"
    for candidate in "${WORK_DIR}/grub-ipxe/boot/ipxe.efi" "${WORK_DIR}/grub-ipxe/usr/lib/ipxe/ipxe.efi"; do
        if [[ -f "${candidate}" ]]; then
            IPXE_EFI_SRC="${candidate}"
            break
        fi
    done
fi
if [[ -z "${IPXE_EFI_SRC}" ]]; then
    echo "ERROR: Could not locate ipxe.efi in system or grub-ipxe package." >&2
    exit 1
fi
cp -fL "${IPXE_EFI_SRC}" "${PXE_DIR}/ipxe.efi"

# 1b. iPXE wimboot (dual BIOS + 64-bit UEFI WinPE loader)
WIMBOOT_VER="v2.9.0"
WIMBOOT_URL="https://github.com/ipxe/wimboot/releases/download/${WIMBOOT_VER}/wimboot"
WIMBOOT_SHA256="5f067ccdc4d084d5bf77b6c853bd0f8402dfc2b4cd1b103d358993ae97fae8e3"
echo "==> [2/5] Fetching wimboot ${WIMBOOT_VER} (WinPE BIOS/UEFI loader)..."
if [[ -s "${PXE_DIR}/wimboot" ]] && echo "${WIMBOOT_SHA256}  ${PXE_DIR}/wimboot" | sha256sum -c - >/dev/null 2>&1; then
    echo "    -> Existing bootassets/pxe/wimboot matches ${WIMBOOT_VER} SHA256."
else
    curl -fsSL -o "${WORK_DIR}/wimboot" "${WIMBOOT_URL}"
    echo "${WIMBOOT_SHA256}  ${WORK_DIR}/wimboot" | sha256sum -c - >/dev/null
    cp -f "${WORK_DIR}/wimboot" "${PXE_DIR}/wimboot"
    chmod 644 "${PXE_DIR}/wimboot"
fi

# 2. UEFI Secure Boot Shim: shimx64.efi
echo "==> [3/5] Fetching shimx64.efi (UEFI Secure Boot signed shim)..."
SHIM_SRC=""
for candidate in \
    /usr/lib/shim/shimx64.efi.signed \
    /usr/lib/shim/shimx64.efi.signed.latest \
    /usr/lib/shim/shimx64.efi; do
    if [[ -f "${candidate}" ]]; then
        SHIM_SRC="${candidate}"
        break
    fi
done

if [[ -z "${SHIM_SRC}" ]]; then
    require_debian_tools
    download_and_extract_deb "shim-signed" "${WORK_DIR}/shim"
    for candidate in \
        "${WORK_DIR}/shim/usr/lib/shim/shimx64.efi.signed" \
        "${WORK_DIR}/shim/usr/lib/shim/shimx64.efi.signed.latest" \
        "${WORK_DIR}/shim/usr/lib/shim/shimx64.efi"; do
        if [[ -f "${candidate}" ]]; then
            SHIM_SRC="${candidate}"
            break
        fi
    done
fi

if [[ -z "${SHIM_SRC}" ]]; then
    echo "ERROR: Could not locate shimx64.efi.signed in system or shim-signed package." >&2
    exit 1
fi
cp -f "${SHIM_SRC}" "${PXE_DIR}/shimx64.efi"

# 3. UEFI Secure Boot GRUB Netboot: grubnetx64.efi.signed -> grubx64.efi
echo "==> [4/5] Fetching grubx64.efi (signed GRUB netboot binary)..."
GRUB_SRC=""
for candidate in \
    /usr/lib/grub/x86_64-efi-signed/grubnetx64.efi.signed \
    /usr/lib/grub/x86_64-efi-signed/grubx64.efi.signed; do
    if [[ -f "${candidate}" ]]; then
        GRUB_SRC="${candidate}"
        break
    fi
done

if [[ -z "${GRUB_SRC}" ]]; then
    require_debian_tools
    download_and_extract_deb "grub-efi-amd64-signed" "${WORK_DIR}/grub"
    for candidate in \
        "${WORK_DIR}/grub/usr/lib/grub/x86_64-efi-signed/grubnetx64.efi.signed" \
        "${WORK_DIR}/grub/usr/lib/grub/x86_64-efi-signed/grubx64.efi.signed"; do
        if [[ -f "${candidate}" ]]; then
            GRUB_SRC="${candidate}"
            break
        fi
    done
fi

if [[ -z "${GRUB_SRC}" ]]; then
    echo "ERROR: Could not locate grubnetx64.efi.signed in system or grub-efi-amd64-signed package." >&2
    exit 1
fi
cp -f "${GRUB_SRC}" "${PXE_DIR}/grubx64.efi"

# 4. Signed Linux Kernel: vmlinuz
if [[ "${FETCH_KERNEL}" -eq 1 ]]; then
    echo "==> [5/5] Fetching signed Linux kernel -> bootassets/linux/vmlinuz..."
    VMLINUZ_SRC=""
    # Prefer readable kernel from /boot first
    for candidate in $(ls -1t /boot/vmlinuz-* 2>/dev/null || true); do
        if [[ -r "${candidate}" ]]; then
            VMLINUZ_SRC="${candidate}"
            break
        fi
    done

    if [[ -z "${VMLINUZ_SRC}" ]]; then
        require_debian_tools
        # Resolve concrete signed kernel package name via apt-cache
        KERNEL_PKG=""
        for meta in linux-image-amd64 linux-image-generic; do
            if apt-cache show "${meta}" >/dev/null 2>&1; then
                KERNEL_PKG="$(apt-cache depends "${meta}" | awk '/Depends: linux-image-[0-9]/ {print $2; exit}')"
                if [[ -n "${KERNEL_PKG}" ]]; then
                    break
                fi
            fi
        done

        if [[ -n "${KERNEL_PKG}" ]]; then
            download_and_extract_deb "${KERNEL_PKG}" "${WORK_DIR}/kernel"
            VMLINUZ_SRC="$(ls -1t "${WORK_DIR}"/kernel/boot/vmlinuz-* 2>/dev/null | head -n 1 || true)"
        fi
    fi

    if [[ -n "${VMLINUZ_SRC}" && -r "${VMLINUZ_SRC}" ]]; then
        cp -f "${VMLINUZ_SRC}" "${LINUX_DIR}/vmlinuz"
        chmod 644 "${LINUX_DIR}/vmlinuz"
        echo "    -> Extracted kernel from: ${VMLINUZ_SRC}"
    else
        echo "WARN: Could not read /boot/vmlinuz-* (on Ubuntu, /boot/vmlinuz-* may be mode 0600)." >&2
        echo "      Run: sudo cp /boot/vmlinuz-\$(uname -r) ${LINUX_DIR}/vmlinuz && sudo chmod 644 ${LINUX_DIR}/vmlinuz" >&2
        echo "      Or download a signed Debian/Ubuntu kernel package and copy boot/vmlinuz-* to ${LINUX_DIR}/vmlinuz." >&2
    fi
else
    echo "==> [5/5] Skipping kernel extraction (--no-kernel)."
fi

echo ""
echo "==> Boot assets ready in ${OUT_DIR}:"
ls -lh "${OUT_DIR}"

if [[ ! -f "${OUT_DIR}/bcd/bcd_uefi.template" || ! -f "${OUT_DIR}/bcd/bcd_legacy.template" ]]; then
    echo ""
    echo "NOTE: BCD templates not found in bootassets/bcd/."
    echo "      Run 'go run ./cmd/lan-deploy bcdgen' as Administrator on Windows (one-time setup)."
fi
