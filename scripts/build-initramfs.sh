#!/usr/bin/env bash
set -euo pipefail

# Build minimal Alpine Linux initramfs (bootassets/initramfs.cpio.gz, ~80-120 MB)
# containing lan-deploy-agent and all required disk/boot/imaging tools:
#   - util-linux (sfdisk, blkid, lsblk, wipefs, hwclock)
#   - gptfdisk (sgdisk)
#   - dosfstools (mkfs.fat)
#   - ntfs-3g (mkfs.ntfs, ntfsresize, ntfsfix, mount.ntfs-3g)
#   - efibootmgr, cifs-utils, hivex, curl, ca-certificates
#   - partclone, wimlib, zstd, iproute2, ethtool, dmidecode, pciutils, e2fsprogs
#   - ms-sys (optional/fallback; see notes below)
#   - /usr/local/bin/lan-deploy-agent + /init bootstrapper
#
# Usage:
#   ./scripts/build-initramfs.sh [--method auto|docker|chroot] [--alpine-ver 3.20] [--modules-dir /lib/modules/<ver>]
#
# Environment variables:
#   ALPINE_VERSION      Alpine release branch (default: 3.20)
#   ALPINE_MINIROOT_VER Alpine minirootfs version (default: 3.20.3)
#   KERNEL_MODULES_DIR  Optional path to /lib/modules/<ver> matching bootassets/vmlinuz
#   EMBED_IMAGEL        Set to 1 to embed plugins/terabyte/imagel directly into initramfs (default: 0; fetched over HTTP at runtime)

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
ROOT_DIR="$(cd "${SCRIPT_DIR}/.." && pwd)"
DIST_AGENT="${ROOT_DIR}/dist/lan-deploy-agent-linux-amd64"
OUT_DIR="${ROOT_DIR}/bootassets"
OUT_FILE="${OUT_DIR}/initramfs.cpio.gz"

METHOD="auto"
ALPINE_VERSION="${ALPINE_VERSION:-3.20}"
ALPINE_MINIROOT_VER="${ALPINE_MINIROOT_VER:-3.20.3}"
KERNEL_MODULES_DIR="${KERNEL_MODULES_DIR:-}"
EMBED_IMAGEL="${EMBED_IMAGEL:-0}"

while [[ $# -gt 0 ]]; do
    case "$1" in
        --method)
            METHOD="$2"
            shift 2
            ;;
        --alpine-ver)
            ALPINE_VERSION="$2"
            shift 2
            ;;
        --modules-dir)
            KERNEL_MODULES_DIR="$2"
            shift 2
            ;;
        -h|--help)
            sed -n '3,22p' "$0" | sed 's/^# \{0,1\}//'
            exit 0
            ;;
        *)
            echo "Unknown option: $1" >&2
            exit 1
            ;;
    esac
done

mkdir -p "${OUT_DIR}"

# Ensure static Linux agent binary exists
if [[ ! -f "${DIST_AGENT}" ]]; then
    echo "==> Agent binary not found at ${DIST_AGENT}; building it now..."
    if ! command -v go >/dev/null 2>&1; then
        echo "ERROR: ${DIST_AGENT} not found and 'go' is not installed. Run ./scripts/build-all.sh first." >&2
        exit 1
    fi
    mkdir -p "${ROOT_DIR}/dist"
    (
        cd "${ROOT_DIR}"
        CGO_ENABLED=0 GOOS=linux GOARCH=amd64 \
            go build -trimpath -ldflags="-s -w" \
            -o "${DIST_AGENT}" ./cmd/agent
    )
fi

if [[ "${METHOD}" == "auto" ]]; then
    if command -v docker >/dev/null 2>&1 && docker info >/dev/null 2>&1; then
        METHOD="docker"
    else
        METHOD="chroot"
    fi
fi

echo "==> Building initramfs using method: ${METHOD} (Alpine ${ALPINE_VERSION})"

WORK_DIR="$(mktemp -d)"
cleanup() {
    if [[ -d "${WORK_DIR}/rootfs" ]]; then
        umount "${WORK_DIR}/rootfs/proc" 2>/dev/null || true
        umount "${WORK_DIR}/rootfs/sys" 2>/dev/null || true
        umount "${WORK_DIR}/rootfs/dev" 2>/dev/null || true
    fi
    rm -rf "${WORK_DIR}"
}
trap cleanup EXIT

# Generate /init script and udhcpc helper script in WORK_DIR
cat > "${WORK_DIR}/init" << 'EOF'
#!/bin/sh
export PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin

# 1. Mount core virtual filesystems
mkdir -p /proc /sys /dev /tmp /run /mnt /var/log
mount -t proc proc /proc
mount -t sysfs sysfs /sys
mount -t devtmpfs devtmpfs /dev 2>/dev/null || mount -t tmpfs tmpfs /dev
mkdir -p /dev/pts /dev/shm
mount -t devpts devpts /dev/pts 2>/dev/null || true
mount -t tmpfs tmpfs /tmp
mount -t tmpfs tmpfs /run

# Mount efivarfs on UEFI systems so efibootmgr can manage NVRAM boot entries
if [ -d /sys/firmware/efi/efivars ]; then
    mount -t efivarfs efivarfs /sys/firmware/efi/efivars 2>/dev/null || true
fi

# Populate device nodes & coldplug kernel modules (if bundled)
if command -v mdev >/dev/null 2>&1; then
    echo /sbin/mdev > /proc/sys/kernel/hotplug 2>/dev/null || true
    mdev -s
fi

if [ -d /lib/modules ]; then
    echo "[init] Loading hardware kernel modules..."
    find /sys -name modalias -type f -exec cat {} + 2>/dev/null \
        | sort -u \
        | xargs -r modprobe -a -b -q 2>/dev/null || true
    # Ensure essential storage/fs modules are loaded
    for mod in ahci sd_mod nvme virtio_pci virtio_blk virtio_net e1000 e1000e r8169 tg3 igb fat vfat nls_cp437 nls_iso8859-1 fuse cifs; do
        modprobe -q "${mod}" 2>/dev/null || true
    done
    mdev -s 2>/dev/null || true
fi

# 2. Parse kernel command line parameters
SERVER_URL=""
EXTRA_ARGS=""
DEBUG_SHELL=0

for param in $(cat /proc/cmdline); do
    case "${param}" in
        server=*)
            SERVER_URL="${param#server=}"
            ;;
        dryrun=1|dry-run|dry-run=true)
            EXTRA_ARGS="${EXTRA_ARGS} -dry-run"
            ;;
        mock_firmware=*)
            EXTRA_ARGS="${EXTRA_ARGS} -mock-firmware ${param#mock_firmware=}"
            ;;
        debug=1|shell=1)
            DEBUG_SHELL=1
            ;;
    esac
done

# 3. Bring up loopback and Ethernet interface via udhcpc
ip link set lo up 2>/dev/null || ifconfig lo up 2>/dev/null || true

NET_IFACE=""
for attempt in 1 2 3 4 5; do
    if [ -d /sys/class/net/eth0 ]; then
        NET_IFACE="eth0"
        break
    fi
    for iface_path in /sys/class/net/*; do
        iface="$(basename "${iface_path}")"
        if [ "${iface}" != "lo" ]; then
            NET_IFACE="${iface}"
            break
        fi
    done
    [ -n "${NET_IFACE}" ] && break
    echo "[init] Waiting for network interface (${attempt}/5)..."
    sleep 1
done

if [ -n "${NET_IFACE}" ]; then
    echo "[init] Bringing up ${NET_IFACE} and requesting DHCP lease..."
    ip link set "${NET_IFACE}" up 2>/dev/null || ifconfig "${NET_IFACE}" up 2>/dev/null || true
    # Wait briefly for carrier link-up
    sleep 2
    udhcpc -i "${NET_IFACE}" -t 10 -T 3 -q -s /usr/share/udhcpc/default.script || true
else
    echo "[init] WARNING: No Ethernet interface detected! Check NIC kernel modules."
fi

echo "============================================================"
echo " lan-deploy Minimal Linux Client Environment"
echo " Interface : ${NET_IFACE:-none}"
echo " IP Address: $(ip -4 -o addr show dev "${NET_IFACE:-eth0}" 2>/dev/null | awk '{print $4}' | tr '\n' ' ')"
echo " Server URL: ${SERVER_URL:-<auto/unset>}"
echo " Firmware  : $([ -d /sys/firmware/efi ] && echo 'UEFI' || echo 'Legacy BIOS')"
echo "============================================================"

if [ "${DEBUG_SHELL}" -eq 1 ]; then
    echo "[init] debug=1 specified; dropping to interactive shell (exit to start agent)."
    /bin/sh
fi

# 4. Launch lan-deploy-agent
AGENT_BIN="/usr/local/bin/lan-deploy-agent"
if [ -x "${AGENT_BIN}" ]; then
    while true; do
        echo "[init] Starting ${AGENT_BIN}..."
        if [ -n "${SERVER_URL}" ]; then
            # shellcheck disable=SC2086
            "${AGENT_BIN}" -server "${SERVER_URL}" ${EXTRA_ARGS}
        else
            # shellcheck disable=SC2086
            "${AGENT_BIN}" ${EXTRA_ARGS}
        fi
        RC=$?
        echo "[init] lan-deploy-agent exited with status ${RC}."
        echo "[init] Press Enter within 5s for rescue shell, or restarting agent..."
        if read -r -t 5 _; then
            /bin/sh
        fi
    done
else
    echo "[init] ERROR: ${AGENT_BIN} not found or not executable!"
    exec /bin/sh
fi
EOF
chmod 755 "${WORK_DIR}/init"

cat > "${WORK_DIR}/udhcpc.script" << 'EOF'
#!/bin/sh
[ -z "$1" ] && echo "Error: should be called from udhcpc" && exit 1

RESOLV_CONF="/etc/resolv.conf"

case "$1" in
    deconfig)
        ip addr flush dev "$interface" 2>/dev/null || true
        ip link set "$interface" up 2>/dev/null || true
        ;;
    renew|bound)
        ip addr flush dev "$interface" 2>/dev/null || true
        ip addr add "$ip/$mask" dev "$interface"
        if [ -n "$router" ]; then
            ip route del default 2>/dev/null || true
            for r in $router; do
                ip route add default via "$r" dev "$interface" 2>/dev/null || true
            done
        fi
        : > "$RESOLV_CONF"
        [ -n "$domain" ] && echo "search $domain" >> "$RESOLV_CONF"
        for d in $dns; do
            echo "nameserver $d" >> "$RESOLV_CONF"
        done
        ;;
esac
exit 0
EOF
chmod 755 "${WORK_DIR}/udhcpc.script"

# Shared package list for Alpine Linux
ALPINE_PKGS=(
    busybox
    util-linux
    gptfdisk
    dosfstools
    ntfs-3g
    ntfs-3g-progs
    efibootmgr
    cifs-utils
    hivex
    curl
    ca-certificates
    partclone
    wimlib
    zstd
    iproute2
    ethtool
    dmidecode
    pciutils
    e2fsprogs
    xz
    gzip
    kmod
)

inject_common_files() {
    local rootfs="$1"

    mkdir -p "${rootfs}/usr/local/bin" "${rootfs}/usr/share/udhcpc"
    cp -f "${DIST_AGENT}" "${rootfs}/usr/local/bin/lan-deploy-agent"
    chmod 755 "${rootfs}/usr/local/bin/lan-deploy-agent"

    cp -f "${WORK_DIR}/init" "${rootfs}/init"
    chmod 755 "${rootfs}/init"

    cp -f "${WORK_DIR}/udhcpc.script" "${rootfs}/usr/share/udhcpc/default.script"
    chmod 755 "${rootfs}/usr/share/udhcpc/default.script"

    # Optional pre-built ms-sys binary if user placed one in plugins/ms-sys/ms-sys
    if [[ -f "${ROOT_DIR}/plugins/ms-sys/ms-sys" ]]; then
        echo "==> Bundling custom plugins/ms-sys/ms-sys into /usr/local/bin/ms-sys"
        cp -f "${ROOT_DIR}/plugins/ms-sys/ms-sys" "${rootfs}/usr/local/bin/ms-sys"
        chmod 755 "${rootfs}/usr/local/bin/ms-sys"
    fi

    # Optional TeraByte imagel embedding (disabled by default; normally fetched from server over HTTP)
    if [[ "${EMBED_IMAGEL}" -eq 1 && -f "${ROOT_DIR}/plugins/terabyte/imagel" ]]; then
        echo "==> Embedding plugins/terabyte/imagel into /usr/local/bin/imagel (EMBED_IMAGEL=1)"
        cp -f "${ROOT_DIR}/plugins/terabyte/imagel" "${rootfs}/usr/local/bin/imagel"
        chmod 755 "${rootfs}/usr/local/bin/imagel"
    fi

    # Optional kernel modules matching bootassets/vmlinuz
    if [[ -n "${KERNEL_MODULES_DIR}" && -d "${KERNEL_MODULES_DIR}" ]]; then
        local kver
        kver="$(basename "${KERNEL_MODULES_DIR}")"
        echo "==> Copying kernel modules from ${KERNEL_MODULES_DIR} -> /lib/modules/${kver}"
        mkdir -p "${rootfs}/lib/modules"
        cp -a "${KERNEL_MODULES_DIR}" "${rootfs}/lib/modules/${kver}"
    else
        echo "NOTE: KERNEL_MODULES_DIR not set. For real NIC/NVMe hardware, pass --modules-dir /lib/modules/<ver> matching bootassets/vmlinuz."
    fi

    # Strip caches & docs to keep initramfs compact (~80-120 MB)
    rm -rf "${rootfs}/var/cache/apk/"* \
           "${rootfs}/usr/share/man" \
           "${rootfs}/usr/share/doc" \
           "${rootfs}/usr/share/info" \
           "${rootfs}/tmp/"*
}

build_via_docker() {
    local rootfs="${WORK_DIR}/rootfs"
    mkdir -p "${rootfs}"

    local cid
    cid="$(docker create "alpine:${ALPINE_VERSION}" /bin/sh -c "
        set -eu
        apk update
        apk add --no-cache ${ALPINE_PKGS[*]}
        # Attempt ms-sys from edge/testing; fall back cleanly if unavailable
        if ! apk add --no-cache --repository=https://dl-cdn.alpinelinux.org/alpine/edge/testing ms-sys 2>/dev/null; then
            echo 'NOTE: ms-sys package not found in Alpine edge/testing; falling back to built-in MBR/TeraByte bootcode handling.'
        fi
    ")"

    trap 'docker rm -f "'"${cid}"'" >/dev/null 2>&1 || true; cleanup' EXIT

    echo "==> Installing Alpine packages inside temporary container..."
    docker start -a "${cid}"

    echo "==> Exporting container rootfs..."
    docker export "${cid}" | tar -C "${rootfs}" -xf -
    docker rm -f "${cid}" >/dev/null 2>&1 || true

    inject_common_files "${rootfs}"

    echo "==> Packing initramfs -> ${OUT_FILE}"
    (
        cd "${rootfs}"
        find . -print0 | cpio --null -ov --format=newc 2>/dev/null | gzip -9 > "${OUT_FILE}"
    )
}

build_via_chroot() {
    if [[ "${EUID}" -ne 0 ]]; then
        echo "ERROR: '--method chroot' requires root privileges (run with sudo), or install Docker for rootless build." >&2
        exit 1
    fi

    local rootfs="${WORK_DIR}/rootfs"
    mkdir -p "${rootfs}"

    local tarball="alpine-minirootfs-${ALPINE_MINIROOT_VER}-x86_64.tar.gz"
    local url="https://dl-cdn.alpinelinux.org/alpine/v${ALPINE_VERSION}/releases/x86_64/${tarball}"

    echo "==> Downloading ${url}..."
    curl -fsSL -o "${WORK_DIR}/${tarball}" "${url}"
    tar -C "${rootfs}" -xzf "${WORK_DIR}/${tarball}"

    cp -f /etc/resolv.conf "${rootfs}/etc/resolv.conf"
    mount --bind /proc "${rootfs}/proc"
    mount --bind /sys "${rootfs}/sys"
    mount --bind /dev "${rootfs}/dev"

    echo "==> Installing Alpine packages inside chroot..."
    chroot "${rootfs}" /bin/sh -c "
        set -eu
        apk update
        apk add --no-cache ${ALPINE_PKGS[*]}
        if ! apk add --no-cache --repository=https://dl-cdn.alpinelinux.org/alpine/edge/testing ms-sys 2>/dev/null; then
            echo 'NOTE: ms-sys package not found in Alpine edge/testing; falling back to built-in MBR/TeraByte bootcode handling.'
        fi
    "

    umount "${rootfs}/dev"
    umount "${rootfs}/sys"
    umount "${rootfs}/proc"

    inject_common_files "${rootfs}"

    echo "==> Packing initramfs -> ${OUT_FILE}"
    (
        cd "${rootfs}"
        find . -print0 | cpio --null -ov --format=newc 2>/dev/null | gzip -9 > "${OUT_FILE}"
    )
}

case "${METHOD}" in
    docker)
        build_via_docker
        ;;
    chroot)
        build_via_chroot
        ;;
    *)
        echo "ERROR: Invalid --method '${METHOD}'. Use 'auto', 'docker', or 'chroot'." >&2
        exit 1
        ;;
esac

echo ""
echo "==> Initramfs built successfully:"
ls -lh "${OUT_FILE}"
