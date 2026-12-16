#!/bin/sh
# Builds DeskBridge from source. Needs only Go (https://go.dev/dl/); no C
# compiler, no system libraries. Output goes to dist/.
#
#   dist/deskbridge-linux-amd64   the Linux program (Windows installer embedded)
#   dist/deskbridge-linux-arm64
#   dist/deskbridge-windows.exe   the generic (unpaired) Windows program
set -eu
cd "$(dirname "$0")/.."

VERSION=${VERSION:-$(git describe --tags --always --dirty 2>/dev/null || echo dev)}
LDFLAGS="-s -w -X main.version=$VERSION"
export CGO_ENABLED=0
mkdir -p dist

echo "building DeskBridge $VERSION"
GOOS=windows GOARCH=amd64 go build -trimpath -ldflags "$LDFLAGS -H windowsgui" -o assets/deskbridge-windows.exe .

# deskbridge setup writes the pairing into a reserved slot in this exe, which
# only works if the slot marker occurs exactly once.
count=$(LC_ALL=C grep -aoc 'DESKBRIDGE-PAIR-SLOT-V1:' assets/deskbridge-windows.exe || true)
if [ "$count" != 1 ]; then
	echo "error: pairing slot marker found $count times in the Windows exe (want 1)" >&2
	exit 1
fi
cp assets/deskbridge-windows.exe dist/deskbridge-windows.exe

for arch in amd64 arm64; do
	GOOS=linux GOARCH=$arch go build -trimpath -ldflags "$LDFLAGS" -o "dist/deskbridge-linux-$arch" .
done
(cd dist && sha256sum deskbridge-* > SHA256SUMS)
ls -l dist
