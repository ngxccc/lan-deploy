#!/usr/bin/env bash
set -euo pipefail

# Single source of truth for building unified lan-deploy binaries (Go 1.19+, zero external dependencies).
# Usage:
#   ./scripts/build-all.sh [all|win|linux]
#
# Outputs:
#   dist/lan-deploy.exe        (Windows amd64 Server & Imaging CLI: server, bcdgen, prep-image, capture-wim, doctor, version)
#   dist/lan-deploy-agent.exe  (Windows amd64 Client Agent: winagent, postinstall, version)
#   dist/lan-deploy       (Linux amd64 static unified CLI: server, agent, doctor, version)

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
ROOT_DIR="$(cd "${SCRIPT_DIR}/.." && pwd)"
DIST_DIR="${ROOT_DIR}/dist"
LDFLAGS="-s -w"
TARGET="${1:-all}"

if [[ "${TARGET}" == "-h" || "${TARGET}" == "--help" ]]; then
    echo "Usage: $0 [all|win|linux]"
    exit 0
fi

cd "${ROOT_DIR}"

if ! command -v go >/dev/null 2>&1; then
    echo "ERROR: 'go' compiler not found in PATH. Please install Go 1.19 or newer." >&2
    exit 1
fi

GO_VER_RAW="$(go version)"
echo "==> Using ${GO_VER_RAW}"

build_win() {
    mkdir -p "${DIST_DIR}"
    echo "==> Building Windows amd64 server -> dist/lan-deploy.exe"
    CGO_ENABLED=0 GOOS=windows GOARCH=amd64 \
        go build -trimpath -ldflags="${LDFLAGS}" \
        -o "${DIST_DIR}/lan-deploy.exe" ./cmd/lan-deploy
    echo "==> Building Windows amd64 agent  -> dist/lan-deploy-agent.exe"
    CGO_ENABLED=0 GOOS=windows GOARCH=amd64 \
        go build -trimpath -ldflags="${LDFLAGS}" \
        -o "${DIST_DIR}/lan-deploy-agent.exe" ./cmd/lan-deploy-agent
}

build_linux() {
    mkdir -p "${DIST_DIR}"
    echo "==> Building Linux amd64 binary   -> dist/lan-deploy"
    CGO_ENABLED=0 GOOS=linux GOARCH=amd64 \
        go build -trimpath -ldflags="${LDFLAGS}" \
        -o "${DIST_DIR}/lan-deploy" ./cmd/lan-deploy
}

write_checksums() {
    if command -v sha256sum >/dev/null 2>&1; then
        (
            cd "${DIST_DIR}"
            sha256sum lan-deploy.exe lan-deploy-agent.exe lan-deploy > SHA256SUMS.txt
        )
    elif command -v shasum >/dev/null 2>&1; then
        (
            cd "${DIST_DIR}"
            shasum -a 256 lan-deploy.exe lan-deploy-agent.exe lan-deploy > SHA256SUMS.txt
        )
    fi
}

case "${TARGET}" in
    all)
        build_win
        build_linux
        write_checksums
        ;;
    win)
        build_win
        ;;
    linux)
        build_linux
        ;;
    *)
        echo "ERROR: Unknown build target '${TARGET}'. Expected: all, win, linux" >&2
        exit 1
        ;;
esac

echo ""
echo "==> Build complete (${TARGET})! Artifacts in ${DIST_DIR}:"
ls -lh "${DIST_DIR}"
