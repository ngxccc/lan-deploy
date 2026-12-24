#!/usr/bin/env bash
set -euo pipefail

# Package the lan-deploy release bundle, extract split assets, compute
# SHA256SUMS.txt, diff against a previous checksum manifest to build release
# notes, and optionally publish to a GitHub Release via `gh`.
#
# Usage:
#   ./scripts/package-release.sh [options]
#
# Options:
#   --bundle-dir <dir>   Input bundle directory containing dist/ & bootassets/ (default: bundle)
#   --out-dir <dir>      Output directory for zip, split assets, SHA256SUMS.txt (default: .)
#   --sha <commit-sha>   Commit SHA for release title/notes (default: GITHUB_SHA or git rev-parse HEAD)
#   --prev-sums <file>   Optional previous SHA256SUMS.txt for local diffing
#   --notes-out <file>   Output path for generated Markdown release notes (default: /tmp/release-notes.md)
#   --publish            Publish assets and release notes to GitHub Release via `gh`
#   --repo <owner/repo>  Target GitHub repository (required with --publish unless GITHUB_REPOSITORY is set)
#   --tag <tag>          GitHub Release tag (default: latest)
#   -h, --help           Show this help message

BUNDLE_DIR="bundle"
OUT_DIR="."
COMMIT_SHA="${GITHUB_SHA:-}"
PREV_SUMS=""
NOTES_FILE="/tmp/release-notes.md"
PUBLISH=0
REPO="${GITHUB_REPOSITORY:-}"
TAG="latest"
UPLOAD_MAX_ATTEMPTS="${UPLOAD_MAX_ATTEMPTS:-5}"
UPLOAD_RETRY_DELAY="${UPLOAD_RETRY_DELAY:-3}"

retry_gh() {
    local desc="$1"
    shift
    local attempt=1
    local delay="${UPLOAD_RETRY_DELAY}"
    while true; do
        if "$@"; then
            return 0
        fi
        if [[ "${attempt}" -ge "${UPLOAD_MAX_ATTEMPTS}" ]]; then
            echo "ERROR: ${desc} failed after ${attempt} attempts." >&2
            return 1
        fi
        echo "WARN: ${desc} failed (attempt ${attempt}/${UPLOAD_MAX_ATTEMPTS}); retrying in ${delay}s..." >&2
        if [[ "${delay}" -gt 0 ]]; then
            sleep "${delay}"
            delay=$((delay * 2))
        fi
        attempt=$((attempt + 1))
    done
}

while [[ $# -gt 0 ]]; do
    case "$1" in
        --bundle-dir)
            BUNDLE_DIR="$2"
            shift 2
            ;;
        --out-dir)
            OUT_DIR="$2"
            shift 2
            ;;
        --sha)
            COMMIT_SHA="$2"
            shift 2
            ;;
        --prev-sums)
            PREV_SUMS="$2"
            shift 2
            ;;
        --notes-out)
            NOTES_FILE="$2"
            shift 2
            ;;
        --publish)
            PUBLISH=1
            shift
            ;;
        --repo)
            REPO="$2"
            shift 2
            ;;
        --tag)
            TAG="$2"
            shift 2
            ;;
        -h|--help)
            sed -n '3,21p' "$0" | sed 's/^# \{0,1\}//'
            exit 0
            ;;
        *)
            echo "ERROR: Unknown option: $1" >&2
            exit 1
            ;;
    esac
done

if [[ ! -d "${BUNDLE_DIR}" ]]; then
    echo "ERROR: Bundle directory not found: ${BUNDLE_DIR}" >&2
    exit 1
fi

for req in \
    "${BUNDLE_DIR}/lan-deploy.exe" \
    "${BUNDLE_DIR}/bin/lan-deploy-agent.exe" \
    "${BUNDLE_DIR}/dist/lan-deploy" \
    "${BUNDLE_DIR}/bootassets/linux/initramfs.cpio.zst" \
    "${BUNDLE_DIR}/bootassets/linux/vmlinuz" \
    "${BUNDLE_DIR}/bootassets/bcd/bcd_uefi.template" \
    "${BUNDLE_DIR}/bootassets/bcd/bcd_legacy.template" \
    "${BUNDLE_DIR}/bootassets/pxe/shimx64.efi" \
    "${BUNDLE_DIR}/bootassets/pxe/grubx64.efi" \
    "${BUNDLE_DIR}/bootassets/pxe/undionly.kpxe" \
    "${BUNDLE_DIR}/bootassets/pxe/ipxe.efi" \
    "${BUNDLE_DIR}/bootassets/pxe/wimboot"; do
    if [[ ! -s "${req}" ]]; then
        echo "ERROR: Required bundle asset missing or empty: ${req}" >&2
        exit 1
    fi
done

if [[ -z "${COMMIT_SHA}" ]]; then
    COMMIT_SHA="$(git rev-parse HEAD 2>/dev/null || echo "local00")"
fi
SHORT_SHA="${COMMIT_SHA:0:7}"

mkdir -p "${OUT_DIR}"
BUNDLE_ABS="$(cd "${BUNDLE_DIR}" && pwd)"
OUT_ABS="$(cd "${OUT_DIR}" && pwd)"

mkdir -p \
    "${BUNDLE_ABS}/bin" \
    "${BUNDLE_ABS}/state" \
    "${BUNDLE_ABS}/data/images" \
    "${BUNDLE_ABS}/data/captures" \
    "${BUNDLE_ABS}/data/uploads" \
    "${BUNDLE_ABS}/data/custom/plugins" \
    "${BUNDLE_ABS}/data/custom/winpe" \
    "${BUNDLE_ABS}/data/custom/postinstall/drivers" \
    "${BUNDLE_ABS}/data/custom/postinstall/tools" \
    "${BUNDLE_ABS}/data/custom/postinstall/scripts"

rm -f "${OUT_ABS}/lan-deploy-bundle.zip"
(
    cd "${BUNDLE_ABS}"
    zip -qr "${OUT_ABS}/lan-deploy-bundle.zip" .
)
cp -f "${BUNDLE_ABS}/lan-deploy.exe" "${OUT_ABS}/lan-deploy.exe"
cp -f "${BUNDLE_ABS}/bin/lan-deploy-agent.exe" "${OUT_ABS}/lan-deploy-agent.exe"
cp -f "${BUNDLE_ABS}/dist/lan-deploy" "${OUT_ABS}/lan-deploy"
cp -f "${BUNDLE_ABS}/bootassets/linux/initramfs.cpio.zst" "${OUT_ABS}/initramfs.cpio.zst"
cp -f "${BUNDLE_ABS}/bootassets/linux/vmlinuz" "${OUT_ABS}/vmlinuz"
cp -f "${BUNDLE_ABS}/bootassets/bcd/bcd_uefi.template" "${OUT_ABS}/bcd_uefi.template"
cp -f "${BUNDLE_ABS}/bootassets/bcd/bcd_legacy.template" "${OUT_ABS}/bcd_legacy.template"
cp -f "${BUNDLE_ABS}/bootassets/pxe/shimx64.efi" "${OUT_ABS}/shimx64.efi"
cp -f "${BUNDLE_ABS}/bootassets/pxe/grubx64.efi" "${OUT_ABS}/grubx64.efi"
cp -f "${BUNDLE_ABS}/bootassets/pxe/undionly.kpxe" "${OUT_ABS}/undionly.kpxe"
cp -f "${BUNDLE_ABS}/bootassets/pxe/ipxe.efi" "${OUT_ABS}/ipxe.efi"
cp -f "${BUNDLE_ABS}/bootassets/pxe/wimboot" "${OUT_ABS}/wimboot"

ASSETS=(
    lan-deploy.exe
    lan-deploy-agent.exe
    lan-deploy
    initramfs.cpio.zst
    vmlinuz
    bcd_uefi.template
    bcd_legacy.template
    shimx64.efi
    grubx64.efi
    undionly.kpxe
    ipxe.efi
    wimboot
    lan-deploy-bundle.zip
)

manifest_entry() {
    local name="$1"
    local rel="$2"
    local role="$3"
    local sum size
    sum="$(sha256sum "${OUT_ABS}/${name}" | awk '{print $1}')"
    size="$(wc -c < "${OUT_ABS}/${name}" | tr -d '[:space:]')"
    printf '    {"name":"%s","target_rel_path":"%s","sha256":"%s","size_bytes":%s,"role":"%s"}' \
        "${name}" "${rel}" "${sum}" "${size}" "${role}"
}

{
    printf '{\n'
    printf '  "version": "%s",\n' "${SHORT_SHA}"
    printf '  "commit_sha": "%s",\n' "${COMMIT_SHA}"
    printf '  "published_at": "%s",\n' "$(date -u +"%Y-%m-%dT%H:%M:%SZ")"
    printf '  "assets": [\n'
    manifest_entry "lan-deploy.exe"       "lan-deploy.exe"                    "server_windows"; printf ',\n'
    manifest_entry "lan-deploy"           "lan-deploy"                        "server_linux";   printf ',\n'
    manifest_entry "lan-deploy-agent.exe" "bin/lan-deploy-agent.exe"          "agent_windows";  printf ',\n'
    manifest_entry "initramfs.cpio.zst"   "bootassets/linux/initramfs.cpio.zst" "linux";        printf ',\n'
    manifest_entry "vmlinuz"              "bootassets/linux/vmlinuz"          "linux";          printf ',\n'
    manifest_entry "bcd_uefi.template"    "bootassets/bcd/bcd_uefi.template"  "bcd";            printf ',\n'
    manifest_entry "bcd_legacy.template"  "bootassets/bcd/bcd_legacy.template" "bcd";           printf ',\n'
    manifest_entry "shimx64.efi"          "bootassets/pxe/shimx64.efi"        "pxe";            printf ',\n'
    manifest_entry "grubx64.efi"          "bootassets/pxe/grubx64.efi"        "pxe";            printf ',\n'
    manifest_entry "undionly.kpxe"        "bootassets/pxe/undionly.kpxe"      "pxe";            printf ',\n'
    manifest_entry "ipxe.efi"             "bootassets/pxe/ipxe.efi"           "pxe";            printf ',\n'
    manifest_entry "wimboot"              "bootassets/pxe/wimboot"            "pxe";            printf '\n'
    printf '  ]\n'
    printf '}\n'
} > "${OUT_ABS}/release-manifest.json"

(
    cd "${OUT_ABS}"
    sha256sum "${ASSETS[@]}" release-manifest.json > SHA256SUMS.txt
)

TMP_PREV_SUMS=""
cleanup() {
    if [[ -n "${TMP_PREV_SUMS}" ]]; then
        rm -f "${TMP_PREV_SUMS}"
    fi
}
trap cleanup EXIT

RELEASE_EXISTS=0
if [[ "${PUBLISH}" -eq 1 ]]; then
    if [[ -z "${REPO}" ]]; then
        echo "ERROR: --publish requires --repo <owner/repo> (or GITHUB_REPOSITORY)." >&2
        exit 1
    fi
    if ! command -v gh >/dev/null 2>&1; then
        echo "ERROR: --publish requires the GitHub CLI ('gh')." >&2
        exit 1
    fi
    if gh release view "${TAG}" --repo "${REPO}" >/dev/null 2>&1; then
        RELEASE_EXISTS=1
        if [[ -z "${PREV_SUMS}" ]]; then
            TMP_PREV_SUMS="$(mktemp)"
            rm -f "${TMP_PREV_SUMS}"
            gh release download "${TAG}" --repo "${REPO}" -p SHA256SUMS.txt -O "${TMP_PREV_SUMS}" 2>/dev/null || true
            if [[ -f "${TMP_PREV_SUMS}" ]]; then
                PREV_SUMS="${TMP_PREV_SUMS}"
            fi
        fi
    fi
fi

mkdir -p "$(dirname "${NOTES_FILE}")"
{
    echo "Build & full E2E verified for commit \`${SHORT_SHA}\`."
    echo ""
    echo "| File | Dung lượng | Trạng thái | SHA-256 |"
    echo "| :--- | :---: | :---: | :--- |"
    for f in "${ASSETS[@]}"; do
        size="$(du -h "${OUT_ABS}/$f" | awk '{print $1}')"
        cur_hash="$(sha256sum "${OUT_ABS}/$f" | awk '{print $1}')"
        prev_hash=""
        if [[ -n "${PREV_SUMS}" && -f "${PREV_SUMS}" ]]; then
            prev_hash="$(awk -v fn="$f" '$2 == fn {print $1; exit}' "${PREV_SUMS}")"
        fi
        if [[ -n "${prev_hash}" && "${cur_hash}" == "${prev_hash}" ]]; then
            status="Không đổi"
        else
            status="**MỚI**"
        fi
        echo "| \`$f\` | ${size} | ${status} | \`${cur_hash:0:12}\` |"
    done
} > "${NOTES_FILE}"

echo "==> Packaged release assets in ${OUT_ABS}:"
cat "${OUT_ABS}/SHA256SUMS.txt"

if [[ "${PUBLISH}" -eq 1 ]]; then
    RELEASE_TITLE="${SHORT_SHA}"
    (
        cd "${OUT_ABS}"
        if [[ "${RELEASE_EXISTS}" -eq 0 ]]; then
            retry_gh "create release '${TAG}'" \
                gh release create "${TAG}" \
                    --repo "${REPO}" \
                    --title "${RELEASE_TITLE}" \
                    --notes-file "${NOTES_FILE}"
        fi

        for asset in "${ASSETS[@]}" release-manifest.json SHA256SUMS.txt; do
            retry_gh "upload asset '${asset}'" \
                gh release upload "${TAG}" "${asset}" \
                    --repo "${REPO}" --clobber
        done

        REMOTE_ASSETS="$(retry_gh "verify release '${TAG}' assets" \
            gh release view "${TAG}" --repo "${REPO}" --json assets --jq '.assets[].name')"
        MISSING_ASSETS=()
        for asset in "${ASSETS[@]}" release-manifest.json SHA256SUMS.txt; do
            if ! printf '%s\n' "${REMOTE_ASSETS}" | grep -Fxq "${asset}"; then
                MISSING_ASSETS+=("${asset}")
            fi
        done
        if [[ "${#MISSING_ASSETS[@]}" -gt 0 ]]; then
            echo "ERROR: Release '${TAG}' is missing expected asset(s) after upload: ${MISSING_ASSETS[*]}" >&2
            exit 1
        fi

        if [[ "${RELEASE_EXISTS}" -eq 1 ]]; then
            retry_gh "update release '${TAG}' metadata" \
                gh release edit "${TAG}" \
                    --repo "${REPO}" \
                    --title "${RELEASE_TITLE}" \
                    --notes-file "${NOTES_FILE}"
        fi
    )
    echo "==> Published release '${TAG}' to ${REPO}"
fi
