#!/usr/bin/env bash
set -euo pipefail

# Build minimal Alpine Linux initramfs (bootassets/initramfs.cpio.gz, ~80-120 MB)
# containing lan-deploy (agent subcommand) and all required disk/boot/imaging tools:
#   - util-linux (sfdisk, blkid, lsblk, wipefs, hwclock)
#   - gptfdisk + sgdisk (sgdisk), parted (partprobe)
#   - dosfstools (mkfs.fat)
#   - ntfs-3g (mkfs.ntfs, ntfsresize, ntfsfix, mount.ntfs-3g)
#   - efibootmgr, cifs-utils, hivex, hivex-perl (hivexregedit), curl, ca-certificates
#   - partclone, wimlib, zstd, iproute2, ethtool, dmidecode, pciutils, e2fsprogs
#   - ms-sys (optional/fallback; see notes below)
#   - /usr/local/bin/lan-deploy + /init bootstrapper
#
# Usage:
#   ./scripts/build-initramfs.sh [--method auto|docker|chroot] [--alpine-ver 3.24] [--modules-dir /lib/modules/<ver>]
#
# Environment variables:
#   ALPINE_VERSION      Alpine release branch (default: 3.24)
#   ALPINE_MINIROOT_VER Alpine minirootfs version (default: 3.24.4)
#   KERNEL_MODULES_DIR  Optional path to /lib/modules/<ver> matching bootassets/vmlinuz
#   EMBED_IMAGEL        Set to 1 to embed custom/plugins/imagel64 directly into initramfs (default: 0; fetched over HTTP at runtime)

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
ROOT_DIR="$(cd "${SCRIPT_DIR}/.." && pwd)"
DIST_AGENT="${ROOT_DIR}/dist/lan-deploy"
INITRAMFS_SCRIPTS_DIR="${SCRIPT_DIR}/initramfs"
INIT_SCRIPT="${INITRAMFS_SCRIPTS_DIR}/init"
UDHCPC_SCRIPT="${INITRAMFS_SCRIPTS_DIR}/udhcpc.script"
OUT_DIR="${ROOT_DIR}/bootassets"
OUT_FILE="${OUT_DIR}/initramfs.cpio.gz"

METHOD="auto"
ALPINE_VERSION="${ALPINE_VERSION:-3.24}"
ALPINE_MINIROOT_VER="${ALPINE_MINIROOT_VER:-3.24.4}"
ALPINE_MINIROOT_SHA256="${ALPINE_MINIROOT_SHA256:-}"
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

validate_lf_script() {
    local path="$1"
    if [[ ! -f "${path}" ]]; then
        echo "ERROR: Required initramfs script missing: ${path}" >&2
        exit 1
    fi
    if LC_ALL=C grep -q $'\r' "${path}"; then
        echo "ERROR: ${path} contains CRLF line endings; convert to LF before building initramfs." >&2
        exit 1
    fi
}

validate_lf_script "${INIT_SCRIPT}"
validate_lf_script "${UDHCPC_SCRIPT}"

mkdir -p "${OUT_DIR}"

if [[ ! -f "${DIST_AGENT}" ]]; then
    echo "==> Linux binary not found at ${DIST_AGENT}; building via build-all.sh..."
    "${SCRIPT_DIR}/build-all.sh" linux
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
DOCKER_CID=""
cleanup() {
    if [[ -n "${DOCKER_CID}" ]]; then
        docker rm -f "${DOCKER_CID}" >/dev/null 2>&1 || true
    fi
    if [[ -d "${WORK_DIR}/rootfs" ]]; then
        umount "${WORK_DIR}/rootfs/proc" 2>/dev/null || true
        umount "${WORK_DIR}/rootfs/sys" 2>/dev/null || true
        umount "${WORK_DIR}/rootfs/dev" 2>/dev/null || true
    fi
    rm -rf "${WORK_DIR}"
}
trap cleanup EXIT

# Shared package list for Alpine Linux
ALPINE_PKGS=(
    busybox
    util-linux
    gptfdisk
    sgdisk
    parted
    dosfstools
    ntfs-3g
    ntfs-3g-progs
    efibootmgr
    cifs-utils
    hivex
    hivex-perl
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
    ncurses-terminfo-base
)

# Mandatory binaries audited against cmd/lan-deploy, internal/agent, internal/deploy, and scripts/initramfs/init.
REQUIRED_ROOTFS_BINS=(
    sgdisk
    sfdisk
    wipefs
    partprobe
    mkfs.fat
    mkfs.vfat
    mkfs.ntfs
    ntfs-3g
    blkid
    lsblk
    wimlib-imagex
    partclone.ntfs
    zstd
    efibootmgr
    hivexregedit
    hivexget
    mount
    umount
    mount.cifs
    ip
    udhcpc
    modprobe
    hwclock
    date
    sync
    reboot
    poweroff
    dmidecode
)

# Shell snippet executed natively inside the Alpine rootfs (container or chroot) so PATH + musl ldd are verified.
VERIFY_ROOTFS_BINARIES_SH='
export PATH=/usr/sbin:/sbin:/usr/bin:/bin
missing=""
for bin in '"${REQUIRED_ROOTFS_BINS[*]}"'; do
    bin_path="$(command -v "${bin}" 2>/dev/null || true)"
    if [ -z "${bin_path}" ] || [ ! -x "${bin_path}" ]; then
        echo "ERROR: required runtime binary missing in initramfs PATH: ${bin}" >&2
        missing="${missing} ${bin}"
        continue
    fi
    # For ELF binaries, verify all shared libraries resolve cleanly via musl ldd.
    if [ "$(dd if="${bin_path}" bs=1 count=4 2>/dev/null | od -An -tx1 | tr -d " \r\n")" = "7f454c46" ]; then
        if ldd "${bin_path}" 2>&1 | grep -Eq "Error loading shared library|not found"; then
            echo "ERROR: unresolved shared library for ${bin_path}:" >&2
            ldd "${bin_path}" >&2 || true
            missing="${missing} ${bin}(ldd)"
        fi
    fi
done
if [ -n "${missing}" ]; then
    echo "FATAL: initramfs binary audit failed:${missing}" >&2
    exit 1
fi
echo "==> Verified all required runtime binaries & shared libs in Alpine rootfs ('"${#REQUIRED_ROOTFS_BINS[@]}"' tools OK)"
'

# Single provisioning script shared by both Docker and chroot rootfs builders.
ALPINE_PROVISION_SH="
set -eu
apk update
apk add --no-cache ${ALPINE_PKGS[*]}
perl -MWin::Hivex -MWin::Hivex::Regedit -e 1
perl -c /usr/bin/hivexregedit
${VERIFY_ROOTFS_BINARIES_SH}
# Attempt ms-sys from edge/testing; compile pinned commit from source if unavailable
if ! apk add --no-cache --repository=https://dl-cdn.alpinelinux.org/alpine/edge/testing ms-sys 2>/dev/null; then
    echo 'NOTE: ms-sys package not found in Alpine edge/testing; building ms-sys from source...'
    apk add --no-cache --virtual .ms-sys-build build-base linux-headers curl tar
    mkdir -p /tmp/ms-sys-src
    if curl -fsSL https://github.com/pbatard/ms-sys/archive/318df77ec01fbdc4084263fa9a828f662ce3c685.tar.gz -o /tmp/ms-sys.tar.gz; then
        echo 'c336541eaf768e06b4d1b8b28d5b219997d2c087ea34d7a9fbd301ffc54e5819  /tmp/ms-sys.tar.gz' | sha256sum -c - >/dev/null
        tar -xzf /tmp/ms-sys.tar.gz -C /tmp/ms-sys-src --strip-components=1
        make -C /tmp/ms-sys-src bin/ms-sys
        install -m 755 /tmp/ms-sys-src/bin/ms-sys /usr/bin/ms-sys
        strip /usr/bin/ms-sys 2>/dev/null || true
    else
        echo 'ERROR: failed to download/build ms-sys' >&2
        exit 1
    fi
    rm -rf /tmp/ms-sys-src /tmp/ms-sys.tar.gz
    apk del .ms-sys-build
fi
test -x /usr/bin/ms-sys && /usr/bin/ms-sys --version
# Install ntfs-3g-system-compression (ntfs-plugin-80000017.so) so ntfs-3g reads Windows CompactOS / WOF files.
if ! apk add --no-cache ntfs-3g-system-compression 2>/dev/null; then
    echo 'NOTE: ntfs-3g-system-compression not found in Alpine repo; building v1.1 from source...'
    apk add --no-cache --virtual .wof-build build-base ntfs-3g-dev pkgconf curl tar
    mkdir -p /tmp/wof-src
    if curl -fsSL https://github.com/ebiggers/ntfs-3g-system-compression/releases/download/v1.1/ntfs-3g-system-compression-1.1.tar.gz -o /tmp/wof.tar.gz; then
        echo '8e5cfd24981ade0e1c8e39bb90b7423a01c3c80368f0fc770fbfcb9745d5fe6d  /tmp/wof.tar.gz' | sha256sum -c - >/dev/null
        tar -xzf /tmp/wof.tar.gz -C /tmp/wof-src --strip-components=1
        (cd /tmp/wof-src && ./configure --prefix=/usr && make -j\$(nproc) && make install)
    else
        echo 'ERROR: failed to download/build ntfs-3g-system-compression' >&2
        exit 1
    fi
    rm -rf /tmp/wof-src /tmp/wof.tar.gz
    apk del .wof-build
fi
ls -la /usr/lib/ntfs-3g/ntfs-plugin-80000017.so /lib/ntfs-3g/ntfs-plugin-80000017.so 2>/dev/null | grep -q ntfs-plugin-80000017.so
"

inject_common_files() {
    local rootfs="$1"

    for bin in "${REQUIRED_ROOTFS_BINS[@]}"; do
        local found=0
        for dir in usr/sbin sbin usr/bin bin; do
            if [[ -x "${rootfs}/${dir}/${bin}" || -L "${rootfs}/${dir}/${bin}" ]]; then
                found=1
                break
            fi
        done
        if [[ "${found}" -ne 1 ]]; then
            echo "ERROR: required binary '${bin}' not found in assembled rootfs (/usr/sbin:/sbin:/usr/bin:/bin)." >&2
            exit 1
        fi
    done

    mkdir -p "${rootfs}/usr/local/bin" "${rootfs}/usr/share/udhcpc"
    cp -f "${DIST_AGENT}" "${rootfs}/usr/local/bin/lan-deploy"
    chmod 755 "${rootfs}/usr/local/bin/lan-deploy"

    cp -f "${INIT_SCRIPT}" "${rootfs}/init"
    chmod 755 "${rootfs}/init"

    cp -f "${UDHCPC_SCRIPT}" "${rootfs}/usr/share/udhcpc/default.script"
    chmod 755 "${rootfs}/usr/share/udhcpc/default.script"

    # Optional TeraByte imagel embedding (disabled by default; normally fetched from server over HTTP)
    if [[ "${EMBED_IMAGEL}" -eq 1 && -f "${ROOT_DIR}/custom/plugins/imagel64" ]]; then
        echo "==> Embedding custom/plugins/imagel64 into /usr/local/bin/imagel (EMBED_IMAGEL=1)"
        cp -f "${ROOT_DIR}/custom/plugins/imagel64" "${rootfs}/usr/local/bin/imagel"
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

    inject_glibc_compat "${rootfs}"

    # Strip caches & docs to keep initramfs compact (~80-120 MB)
    rm -rf "${rootfs}/var/cache/apk/"* \
           "${rootfs}/usr/share/man" \
           "${rootfs}/usr/share/doc" \
           "${rootfs}/usr/share/info" \
           "${rootfs}/tmp/"*
}

# Embed an isolated real glibc runtime for closed-source glibc plugins (e.g. TeraByte imagel).
# Keeping libs under /lib/x86_64-linux-gnu and the loader at /lib64/ld-linux-x86-64.so.2
# avoids colliding with Alpine musl (/lib/ld-musl-x86_64.so.1, /usr/lib/*.so).
inject_glibc_compat() {
    local rootfs="$1"
    local libdir="${rootfs}/lib/x86_64-linux-gnu"
    local search_dirs=(
        /lib/x86_64-linux-gnu
        /usr/lib/x86_64-linux-gnu
        /lib64
        /usr/lib64
        /usr/lib
    )
    local required_libs=(
        ld-linux-x86-64.so.2
        libc.so.6
        libm.so.6
        libpthread.so.0
        libgcc_s.so.1
        libstdc++.so.6
        libncursesw.so.6
        libtinfo.so.6
        libzstd.so.1
    )

    mkdir -p "${rootfs}/lib64" "${libdir}"
    local lib found d src
    for lib in "${required_libs[@]}"; do
        found=""
        for d in "${search_dirs[@]}"; do
            if [[ -e "${d}/${lib}" ]]; then
                found="${d}/${lib}"
                break
            fi
        done
        if [[ -z "${found}" ]]; then
            echo "ERROR: glibc runtime library '${lib}' not found on build host (needed for TeraByte imagel)" >&2
            exit 1
        fi
        src="$(readlink -f "${found}")"
        if [[ "${lib}" == "ld-linux-x86-64.so.2" ]]; then
            rm -f "${rootfs}/lib64/${lib}"
            cp -f "${src}" "${rootfs}/lib64/${lib}"
            chmod 755 "${rootfs}/lib64/${lib}"
        else
            cp -f "${src}" "${libdir}/${lib}"
            chmod 755 "${libdir}/${lib}"
        fi
    done
    echo "==> Embedded isolated glibc runtime (${#required_libs[@]} libs) -> /lib/x86_64-linux-gnu"
}

pack_initramfs() {
    local rootfs="$1"
    inject_common_files "${rootfs}"

    echo "==> Packing initramfs -> ${OUT_FILE}"
    (
        cd "${rootfs}"
        find . -print0 | cpio --null -ov --format=newc 2>/dev/null | gzip -9 > "${OUT_FILE}"
    )
}

prepare_rootfs_docker() {
    local rootfs="$1"
    mkdir -p "${rootfs}"

    DOCKER_CID="$(docker create "alpine:${ALPINE_VERSION}" /bin/sh -c "${ALPINE_PROVISION_SH}")"

    echo "==> Installing Alpine packages inside temporary container..."
    docker start -a "${DOCKER_CID}"

    echo "==> Exporting container rootfs..."
    docker export "${DOCKER_CID}" | tar -C "${rootfs}" -xf -
    docker rm -f "${DOCKER_CID}" >/dev/null 2>&1 || true
    DOCKER_CID=""
}

prepare_rootfs_chroot() {
    local rootfs="$1"
    if [[ "${EUID}" -ne 0 ]]; then
        echo "ERROR: '--method chroot' requires root privileges (run with sudo), or install Docker for rootless build." >&2
        exit 1
    fi

    mkdir -p "${rootfs}"

    local tarball="alpine-minirootfs-${ALPINE_MINIROOT_VER}-x86_64.tar.gz"
    local url="https://dl-cdn.alpinelinux.org/alpine/v${ALPINE_VERSION}/releases/x86_64/${tarball}"
    local expected_sha256="${ALPINE_MINIROOT_SHA256}"

    if [[ -z "${expected_sha256}" && "${ALPINE_VERSION}" == "3.24" && "${ALPINE_MINIROOT_VER}" == "3.24.4" ]]; then
        expected_sha256="cdaa38cb8de3537967ee5b6c9b6cd00cc962da2b018e6eea48696bb274923012"
    fi

    echo "==> Downloading ${url}..."
    curl -fsSL -o "${WORK_DIR}/${tarball}" "${url}"
    if [[ -n "${expected_sha256}" ]]; then
        echo "${expected_sha256}  ${WORK_DIR}/${tarball}" | sha256sum -c - >/dev/null
    else
        curl -fsSL -o "${WORK_DIR}/${tarball}.sha256" "${url}.sha256"
        (cd "${WORK_DIR}" && sha256sum -c "${tarball}.sha256" >/dev/null)
    fi
    tar -C "${rootfs}" -xzf "${WORK_DIR}/${tarball}"

    cp -f /etc/resolv.conf "${rootfs}/etc/resolv.conf"
    mount --bind /proc "${rootfs}/proc"
    mount --bind /sys "${rootfs}/sys"
    mount --bind /dev "${rootfs}/dev"

    echo "==> Installing Alpine packages inside chroot..."
    chroot "${rootfs}" /bin/sh -c "${ALPINE_PROVISION_SH}"

    umount "${rootfs}/dev"
    umount "${rootfs}/sys"
    umount "${rootfs}/proc"
}

ROOTFS="${WORK_DIR}/rootfs"
case "${METHOD}" in
    docker)
        prepare_rootfs_docker "${ROOTFS}"
        ;;
    chroot)
        prepare_rootfs_chroot "${ROOTFS}"
        ;;
    *)
        echo "ERROR: Invalid --method '${METHOD}'. Use 'auto', 'docker', or 'chroot'." >&2
        exit 1
        ;;
esac

pack_initramfs "${ROOTFS}"

echo ""
echo "==> Initramfs built successfully:"
ls -lh "${OUT_FILE}"
