#!/usr/bin/env bash
set -euo pipefail

# Build minimal Alpine Linux initramfs (bootassets/initramfs.cpio.zst)
# containing lan-deploy (agent subcommand) and all required disk/boot/imaging tools:
#   - util-linux (sfdisk, blkid, lsblk, wipefs, hwclock)
#   - sgdisk, parted (partprobe), dosfstools (mkfs.fat)
#   - ntfs-3g + ntfs-3g-progs + ntfs-3g-system-compression (WOF/CompactOS)
#   - efibootmgr, cifs-utils, hivex + native C hivexregedit (zero Perl), ca-certificates
#   - partclone, wimlib, zstd, iproute2-minimal, dmidecode, kmod, ms-sys
#   - /usr/local/bin/lan-deploy + /init bootstrapper
#
# Usage:
#   ./scripts/build-initramfs.sh [--method auto|docker|chroot] [--alpine-ver 3.25] [--modules-dir /lib/modules/<ver>]
#
# Environment variables:
#   ALPINE_VERSION      Alpine release branch (default: 3.25)
#   ALPINE_MINIROOT_VER Alpine minirootfs version (default: 3.25.1)
#   KERNEL_MODULES_DIR  Optional path to /lib/modules/<ver> matching bootassets/vmlinuz
#   EMBED_IMAGEL        Set to 1 to embed custom/plugins/imagel64 directly into initramfs (default: 0; fetched over HTTP at runtime)

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
ROOT_DIR="$(cd "${SCRIPT_DIR}/.." && pwd)"
DIST_AGENT="${ROOT_DIR}/dist/lan-deploy"
INITRAMFS_SCRIPTS_DIR="${SCRIPT_DIR}/initramfs"
INIT_SCRIPT="${INITRAMFS_SCRIPTS_DIR}/init"
UDHCPC_SCRIPT="${INITRAMFS_SCRIPTS_DIR}/udhcpc.script"
HIVEXREGEDIT_SRC="${INITRAMFS_SCRIPTS_DIR}/hivexregedit.c"
HIVEXGET_SRC="${INITRAMFS_SCRIPTS_DIR}/hivexget.c"
OUT_DIR="${ROOT_DIR}/bootassets/linux"
OUT_FILE="${OUT_DIR}/initramfs.cpio.zst"

METHOD="auto"
ALPINE_VERSION="${ALPINE_VERSION:-3.25}"
ALPINE_MINIROOT_VER="${ALPINE_MINIROOT_VER:-3.25.1}"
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
        echo "ERROR: Required initramfs file missing: ${path}" >&2
        exit 1
    fi
    if LC_ALL=C grep -q $'\r' "${path}"; then
        echo "ERROR: ${path} contains CRLF line endings; convert to LF before building initramfs." >&2
        exit 1
    fi
}

validate_lf_script "${INIT_SCRIPT}"
validate_lf_script "${UDHCPC_SCRIPT}"
validate_lf_script "${HIVEXREGEDIT_SRC}"

if ! command -v zstd >/dev/null 2>&1; then
    echo "ERROR: 'zstd' is required on the build host to pack ${OUT_FILE}." >&2
    exit 1
fi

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

echo "==> Building initramfs using method: ${METHOD} (Alpine ${ALPINE_MINIROOT_VER})"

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

# Lean runtime package list for Alpine Linux (zero Perl; drops unused curl/pciutils/ethtool/e2fsprogs/gzip/xz/gptfdisk)
ALPINE_PKGS=(
    busybox
    util-linux
    sgdisk
    parted
    dosfstools
    ntfs-3g
    ntfs-3g-progs
    efibootmgr
    cifs-utils
    hivex
    ca-certificates
    partclone
    wimlib
    zstd
    iproute2-minimal
    dmidecode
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
# Compiles native C hivexregedit (eliminating ~39 MiB Perl), pinned ms-sys, and
# ntfs-3g-system-compression in one build-deps pass for faster, reproducible builds.
ALPINE_PROVISION_SH="
set -eu
apk update
apk add --no-cache ${ALPINE_PKGS[*]}

# Install build toolchain once for native C hivexregedit, pinned ms-sys, and optional WOF plugin.
apk add --no-cache --virtual .initramfs-build build-base linux-headers hivex-dev ntfs-3g-dev pkgconf curl tar

# 1. Build minimal native C hivexregedit & hivexget against libhivex (zero Perl dependency).
gcc -O2 -Wall -Wextra -Werror /tmp/hivexregedit.c -lhivex -o /usr/bin/hivexregedit
gcc -O2 -Wall -Wextra -Werror /tmp/hivexget.c -lhivex -o /usr/bin/hivexget
strip /usr/bin/hivexregedit /usr/bin/hivexget 2>/dev/null || true
rm -f /tmp/hivexregedit.c /tmp/hivexget.c

# 2. Build pinned ms-sys commit directly (avoids mutable edge/testing repo drift).
mkdir -p /tmp/ms-sys-src
curl -fsSL https://github.com/pbatard/ms-sys/archive/318df77ec01fbdc4084263fa9a828f662ce3c685.tar.gz -o /tmp/ms-sys.tar.gz
echo 'c336541eaf768e06b4d1b8b28d5b219997d2c087ea34d7a9fbd301ffc54e5819  /tmp/ms-sys.tar.gz' | sha256sum -c - >/dev/null
tar -xzf /tmp/ms-sys.tar.gz -C /tmp/ms-sys-src --strip-components=1
make -C /tmp/ms-sys-src bin/ms-sys
install -m 755 /tmp/ms-sys-src/bin/ms-sys /usr/bin/ms-sys
strip /usr/bin/ms-sys 2>/dev/null || true
rm -rf /tmp/ms-sys-src /tmp/ms-sys.tar.gz

# 3. Install ntfs-3g-system-compression (ntfs-plugin-80000017.so) for Windows CompactOS / WOF files.
if ! apk add --no-cache ntfs-3g-system-compression 2>/dev/null; then
    echo 'NOTE: ntfs-3g-system-compression not found in Alpine repo; building v1.1 from source...'
    mkdir -p /tmp/wof-src
    curl -fsSL https://github.com/ebiggers/ntfs-3g-system-compression/releases/download/v1.1/ntfs-3g-system-compression-1.1.tar.gz -o /tmp/wof.tar.gz
    echo '8e5cfd24981ade0e1c8e39bb90b7423a01c3c80368f0fc770fbfcb9745d5fe6d  /tmp/wof.tar.gz' | sha256sum -c - >/dev/null
    tar -xzf /tmp/wof.tar.gz -C /tmp/wof-src --strip-components=1
    (cd /tmp/wof-src && ./configure --prefix=/usr && make -j\$(nproc) && make install)
    rm -rf /tmp/wof-src /tmp/wof.tar.gz
fi

apk del .initramfs-build

test -x /usr/bin/ms-sys && /usr/bin/ms-sys --version
ls -la /usr/lib/ntfs-3g/ntfs-plugin-80000017.so /lib/ntfs-3g/ntfs-plugin-80000017.so 2>/dev/null | grep -q ntfs-plugin-80000017.so
${VERIFY_ROOTFS_BINARIES_SH}
"

assert_baseline_x86_64_elf() {
    local target="$1"
    if ! command -v readelf >/dev/null 2>&1; then
        return 0
    fi
    if readelf -n "${target}" 2>/dev/null | grep -Eqi 'x86-64-v[34]'; then
        echo "ERROR: ${target} requires x86-64-v3/v4 (AVX2) ISA, which crashes legacy non-AVX CPUs:" >&2
        readelf -n "${target}" >&2 || true
        exit 1
    fi
}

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
    assert_baseline_x86_64_elf "${rootfs}/usr/local/bin/lan-deploy"

    cp -f "${INIT_SCRIPT}" "${rootfs}/init"
    chmod 755 "${rootfs}/init"

    cp -f "${UDHCPC_SCRIPT}" "${rootfs}/usr/share/udhcpc/default.script"
    chmod 755 "${rootfs}/usr/share/udhcpc/default.script"

    # Optional TeraByte imagel64 embedding (disabled by default; normally fetched from server over HTTP)
    if [[ "${EMBED_IMAGEL}" -eq 1 && -f "${ROOT_DIR}/custom/plugins/imagel64" ]]; then
        echo "==> Embedding custom/plugins/imagel64 into /usr/local/bin/imagel (EMBED_IMAGEL=1)"
        cp -f "${ROOT_DIR}/custom/plugins/imagel64" "${rootfs}/usr/local/bin/imagel"
        chmod 755 "${rootfs}/usr/local/bin/imagel"
    fi

    # Optional kernel modules (+ sibling minimal NIC firmware) matching bootassets/vmlinuz
    if [[ -n "${KERNEL_MODULES_DIR}" && -d "${KERNEL_MODULES_DIR}" ]]; then
        local kver fw_src
        kver="$(basename "${KERNEL_MODULES_DIR}")"
        echo "==> Copying kernel modules from ${KERNEL_MODULES_DIR} -> /lib/modules/${kver}"
        mkdir -p "${rootfs}/lib/modules"
        cp -a "${KERNEL_MODULES_DIR}" "${rootfs}/lib/modules/${kver}"
        fw_src="$(dirname "$(dirname "${KERNEL_MODULES_DIR}")")/firmware"
        if [[ -d "${fw_src}" ]]; then
            echo "==> Copying targeted NIC firmware from ${fw_src} -> /lib/firmware"
            mkdir -p "${rootfs}/lib/firmware"
            cp -a "${fw_src}/." "${rootfs}/lib/firmware/"
        fi
    else
        echo "NOTE: KERNEL_MODULES_DIR not set. For real NIC/NVMe hardware, pass --modules-dir /lib/modules/<ver> matching bootassets/vmlinuz."
    fi

    inject_glibc_compat "${rootfs}"
    inject_glibc_compat_32 "${rootfs}"

    # Strip caches, docs, and locales to keep initramfs compact
    rm -rf "${rootfs}/var/cache/apk/"* \
           "${rootfs}/usr/share/man" \
           "${rootfs}/usr/share/doc" \
           "${rootfs}/usr/share/info" \
           "${rootfs}/usr/share/locale" \
           "${rootfs}/tmp/"*
}

# Embed an isolated real glibc runtime for closed-source glibc plugins (e.g. TeraByte imagel64).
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
    local lib found d src dst
    for lib in "${required_libs[@]}"; do
        found=""
        for d in "${search_dirs[@]}"; do
            if [[ -e "${d}/${lib}" ]]; then
                found="${d}/${lib}"
                break
            fi
        done
        if [[ -z "${found}" ]]; then
            echo "ERROR: glibc runtime library '${lib}' not found on build host (needed for TeraByte imagel64)" >&2
            exit 1
        fi
        src="$(readlink -f "${found}")"
        if [[ "${lib}" == "ld-linux-x86-64.so.2" ]]; then
            dst="${rootfs}/lib64/${lib}"
            rm -f "${dst}"
        else
            dst="${libdir}/${lib}"
        fi
        cp -f "${src}" "${dst}"
        chmod 755 "${dst}"
        assert_baseline_x86_64_elf "${dst}"
    done
    echo "==> Embedded isolated baseline x86-64 glibc runtime (${#required_libs[@]} libs) -> /lib/x86_64-linux-gnu"
}

# Embed an isolated 32-bit (i386) glibc runtime for legacy non-AVX TeraByte imagel32 fallback.
# Keeping libs under /lib/i386-linux-gnu and the loader at /lib/ld-linux.so.2 avoids colliding
# with Alpine musl (/lib/ld-musl-x86_64.so.1) and 64-bit glibc (/lib64/ld-linux-x86-64.so.2).
inject_glibc_compat_32() {
    local rootfs="$1"
    local libdir="${rootfs}/lib/i386-linux-gnu"
    local search_dirs=(
        /lib/i386-linux-gnu
        /usr/lib/i386-linux-gnu
        /lib32
        /usr/lib32
    )
    local required_libs=(
        ld-linux.so.2
        libc.so.6
        libm.so.6
        libpthread.so.0
        libgcc_s.so.1
        libstdc++.so.6
        libncursesw.so.6
        libtinfo.so.6
        libzstd.so.1
    )
    local optional_libs=(
        libdl.so.2
        librt.so.1
    )

    local has_loader=""
    local d
    for d in "${search_dirs[@]}"; do
        if [[ -e "${d}/ld-linux.so.2" ]]; then
            has_loader="${d}/ld-linux.so.2"
            break
        fi
    done
    if [[ -z "${has_loader}" ]]; then
        if [[ "${REQUIRE_GLIBC_32:-0}" == "1" ]]; then
            echo "ERROR: 32-bit glibc loader ld-linux.so.2 not found on build host (install libc6:i386)" >&2
            exit 1
        fi
        echo "NOTE: 32-bit glibc runtime (libc6:i386) not installed on build host; skipping embedded /lib/i386-linux-gnu"
        return 0
    fi

    mkdir -p "${rootfs}/lib" "${libdir}"
    local lib found src dst count=0
    for lib in "${required_libs[@]}"; do
        found=""
        for d in "${search_dirs[@]}"; do
            if [[ -e "${d}/${lib}" ]]; then
                found="${d}/${lib}"
                break
            fi
        done
        if [[ -z "${found}" ]]; then
            echo "ERROR: 32-bit glibc runtime library '${lib}' not found on build host (needed for TeraByte imagel32)" >&2
            exit 1
        fi
        src="$(readlink -f "${found}")"
        if [[ "${lib}" == "ld-linux.so.2" ]]; then
            dst="${rootfs}/lib/${lib}"
            rm -f "${dst}"
        else
            dst="${libdir}/${lib}"
        fi
        cp -f "${src}" "${dst}"
        chmod 755 "${dst}"
        count=$((count + 1))
    done
    for lib in "${optional_libs[@]}"; do
        found=""
        for d in "${search_dirs[@]}"; do
            if [[ -e "${d}/${lib}" ]]; then
                found="${d}/${lib}"
                break
            fi
        done
        if [[ -n "${found}" ]]; then
            src="$(readlink -f "${found}")"
            dst="${libdir}/${lib}"
            cp -f "${src}" "${dst}"
            chmod 755 "${dst}"
            count=$((count + 1))
        fi
    done
    echo "==> Embedded isolated 32-bit i386 glibc runtime (${count} libs) -> /lib/i386-linux-gnu"
}

pack_initramfs() {
    local rootfs="$1"
    inject_common_files "${rootfs}"

    echo "==> Packing deterministic zstd initramfs -> ${OUT_FILE}"
    (
        cd "${rootfs}"
        find . -print0 | LC_ALL=C sort -z | cpio --null -ov --format=newc 2>/dev/null | zstd -T0 -15 --check -q -o "${OUT_FILE}"
    )
}

prepare_rootfs_docker() {
    local rootfs="$1"
    mkdir -p "${rootfs}"

    DOCKER_CID="$(docker create "alpine:${ALPINE_MINIROOT_VER}" /bin/sh -c "${ALPINE_PROVISION_SH}")"
    docker cp "${HIVEXREGEDIT_SRC}" "${DOCKER_CID}:/tmp/hivexregedit.c"
    docker cp "${HIVEXGET_SRC}" "${DOCKER_CID}:/tmp/hivexget.c"

    echo "==> Installing Alpine packages & building minimal native tools inside temporary container..."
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

    if [[ -z "${expected_sha256}" && "${ALPINE_VERSION}" == "3.25" && "${ALPINE_MINIROOT_VER}" == "3.25.1" ]]; then
        expected_sha256="b1382140c8e6c1b83d2aa7a1e2f1ea96d049110e9e75f79ea64af63ec0fa5a53"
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

    cp -f "${HIVEXREGEDIT_SRC}" "${rootfs}/tmp/hivexregedit.c"
    cp -f "${HIVEXGET_SRC}" "${rootfs}/tmp/hivexget.c"
    cp -f /etc/resolv.conf "${rootfs}/etc/resolv.conf"
    mount --bind /proc "${rootfs}/proc"
    mount --bind /sys "${rootfs}/sys"
    mount --bind /dev "${rootfs}/dev"

    echo "==> Installing Alpine packages & building minimal native tools inside chroot..."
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
