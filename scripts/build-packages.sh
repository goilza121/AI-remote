#!/usr/bin/env bash
set -euo pipefail

VERSION="${VERSION:-0.1.0}"
ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
DIST_DIR="${ROOT_DIR}/dist"
COMMIT_SHA="${COMMIT_SHA:-$(git -C "${ROOT_DIR}" rev-parse --short=7 HEAD 2>/dev/null || echo "dev")}"

echo "==> Cleaning ${DIST_DIR} (version=${VERSION}, commit=${COMMIT_SHA})"
rm -rf "${DIST_DIR}"
mkdir -p "${DIST_DIR}"

LDFLAGS="-s -w -X main.Version=${VERSION} -X main.Commit=${COMMIT_SHA}"

echo "==> [1/4] Building Linux amd64 executables..."
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -ldflags="${LDFLAGS}" -o "${DIST_DIR}/ai-remote-linux-amd64" ./cmd/ai-remote
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -ldflags="${LDFLAGS}" -o "${DIST_DIR}/ai-remote-relay-linux-amd64" ./cmd/ai-remote-relay

echo "==> [2/4] Packaging Debian/Ubuntu Installer (.deb)..."
DEB_STAGE="${DIST_DIR}/deb_stage/ai-remote_${VERSION}_amd64"
mkdir -p "${DEB_STAGE}/DEBIAN"
mkdir -p "${DEB_STAGE}/usr/bin"
mkdir -p "${DEB_STAGE}/usr/share/applications"
mkdir -p "${DEB_STAGE}/usr/lib/systemd/user"

cp "${DIST_DIR}/ai-remote-linux-amd64" "${DEB_STAGE}/usr/bin/ai-remote"
cp "${DIST_DIR}/ai-remote-relay-linux-amd64" "${DEB_STAGE}/usr/bin/ai-remote-relay"
chmod 0755 "${DEB_STAGE}/usr/bin/ai-remote" "${DEB_STAGE}/usr/bin/ai-remote-relay"

cp "${ROOT_DIR}/installers/linux/ai-remote.desktop" "${DEB_STAGE}/usr/share/applications/ai-remote.desktop"
cp "${ROOT_DIR}/installers/linux/ai-remote.service" "${DEB_STAGE}/usr/lib/systemd/user/ai-remote.service"

cat > "${DEB_STAGE}/DEBIAN/control" <<EOF
Package: ai-remote
Version: ${VERSION}
Section: net
Priority: optional
Architecture: amd64
Recommends: xdotool, xclip
Maintainer: AI-Remote Team <noreply@github.com>
Description: AI-Remote Unified Host & Controller (LAN & WAN Remote Desktop)
 Single-package unified remote desktop, file transfer, and terminal solution
 working seamlessly across local networks (LAN) and external networks (WAN).
EOF

dpkg-deb --build --root-owner-group "${DEB_STAGE}" "${DIST_DIR}/ai-remote_${VERSION}_amd64.deb"
rm -rf "${DIST_DIR}/deb_stage"

echo "==> [3/4] Building Windows amd64 Ready-to-Install Bundle (.zip with .exe + Installer)..."
WIN_STAGE="${DIST_DIR}/win_stage/AI-Remote-Windows-x64"
mkdir -p "${WIN_STAGE}"
CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -ldflags="${LDFLAGS}" -o "${WIN_STAGE}/ai-remote.exe" ./cmd/ai-remote
CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -ldflags="${LDFLAGS}" -o "${WIN_STAGE}/ai-remote-relay.exe" ./cmd/ai-remote-relay
cp "${ROOT_DIR}/installers/windows/install-windows.bat" "${WIN_STAGE}/Install-AI-Remote.bat"
cp "${ROOT_DIR}/installers/windows/uninstall-windows.bat" "${WIN_STAGE}/Uninstall-AI-Remote.bat"
(cd "${DIST_DIR}/win_stage" && zip -rq "${DIST_DIR}/AI-Remote-Windows-Setup-${VERSION}-x64.zip" "AI-Remote-Windows-x64")
cp "${WIN_STAGE}/ai-remote.exe" "${DIST_DIR}/ai-remote-windows-amd64.exe"
rm -rf "${DIST_DIR}/win_stage"

echo "==> [4/4] Building macOS Universal Binaries (Apple Silicon arm64 & Intel amd64)..."
CGO_ENABLED=0 GOOS=darwin GOARCH=arm64 go build -ldflags="${LDFLAGS}" -o "${DIST_DIR}/ai-remote-macos-arm64" ./cmd/ai-remote
CGO_ENABLED=0 GOOS=darwin GOARCH=amd64 go build -ldflags="${LDFLAGS}" -o "${DIST_DIR}/ai-remote-macos-amd64" ./cmd/ai-remote
(cd "${DIST_DIR}" && tar -czf "AI-Remote-macOS-${VERSION}-arm64.tar.gz" "ai-remote-macos-arm64")

echo "==> Generating SHA256SUMS..."
(cd "${DIST_DIR}" && sha256sum ai-remote* AI-Remote* > SHA256SUMS.txt)

echo "==> Build completed! Artifacts in ${DIST_DIR}:"
ls -lh "${DIST_DIR}"
