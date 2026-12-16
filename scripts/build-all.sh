#!/usr/bin/env bash
set -euo pipefail

# Build all lan-deploy binaries (Go 1.19+, zero external dependencies)
# Outputs:
#   dist/lan-deploy-server.exe         (Windows amd64)
#   dist/lan-deploy-server-linux-amd64 (Linux amd64)
#   dist/lan-deploy-agent-linux-amd64  (Linux amd64 static, for initramfs)

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
ROOT_DIR="$(cd "${SCRIPT_DIR}/.." && pwd)"
DIST_DIR="${ROOT_DIR}/dist"
LDFLAGS="-s -w"

cd "${ROOT_DIR}"

if ! command -v go >/dev/null 2>&1; then
    echo "ERROR: 'go' compiler not found in PATH. Please install Go 1.19 or newer." >&2
    exit 1
fi

GO_VER_RAW="$(go version)"
echo "==> Using ${GO_VER_RAW}"

mkdir -p "${DIST_DIR}"

echo "==> Building Windows amd64 server -> dist/lan-deploy-server.exe"
CGO_ENABLED=0 GOOS=windows GOARCH=amd64 \
    go build -trimpath -ldflags="${LDFLAGS}" \
    -o "${DIST_DIR}/lan-deploy-server.exe" ./cmd/server

echo "==> Building Linux amd64 server   -> dist/lan-deploy-server-linux-amd64"
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 \
    go build -trimpath -ldflags="${LDFLAGS}" \
    -o "${DIST_DIR}/lan-deploy-server-linux-amd64" ./cmd/server

echo "==> Building Linux amd64 agent    -> dist/lan-deploy-agent-linux-amd64"
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 \
    go build -trimpath -ldflags="${LDFLAGS}" \
    -o "${DIST_DIR}/lan-deploy-agent-linux-amd64" ./cmd/agent

if command -v sha256sum >/dev/null 2>&1; then
    (
        cd "${DIST_DIR}"
        sha256sum lan-deploy-server.exe lan-deploy-server-linux-amd64 lan-deploy-agent-linux-amd64 > SHA256SUMS.txt
    )
elif command -v shasum >/dev/null 2>&1; then
    (
        cd "${DIST_DIR}"
        shasum -a 256 lan-deploy-server.exe lan-deploy-server-linux-amd64 lan-deploy-agent-linux-amd64 > SHA256SUMS.txt
    )
fi

echo ""
echo "==> Build complete! Artifacts in ${DIST_DIR}:"
ls -lh "${DIST_DIR}"
