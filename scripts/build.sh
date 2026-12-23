#!/usr/bin/env bash
# Cross-compile release binaries into dist/.
#
# By default each binary carries ffmpeg and the driver installers its
# platform needs (see internal/bundle and scripts/deps.sh); the first build
# downloads them (a few hundred MB, cached in .cache/deps). BUNDLE=0 builds
# small binaries that use an ffmpeg from PATH instead. TARGETS limits the
# platforms, e.g. TARGETS="windows/amd64 darwin/arm64".
set -euo pipefail
cd "$(dirname "$0")/.."
VERSION="${VERSION:-$(git describe --tags --always --dirty 2>/dev/null || echo dev)}"
BUNDLE="${BUNDLE:-1}"
TARGETS="${TARGETS:-linux/amd64 linux/arm64 windows/amd64 windows/arm64 darwin/amd64 darwin/arm64}"
assets=internal/bundle/assets
trap 'rm -rf "$assets"' EXIT
mkdir -p dist
for target in $TARGETS; do
  os="${target%/*}"; arch="${target#*/}"
  out="dist/remote-${os}-${arch}"
  [ "$os" = windows ] && out="${out}.exe"
  tags=()
  if [ "$BUNDLE" != 0 ]; then
    echo "fetching bundled programs for $target"
    scripts/deps.sh "$os" "$arch" "$assets"
    {
      cat "$assets/NOTICE.txt"
      printf '\n\n===== Archivo (typeface) =====\n\n'
      cat internal/ui/files/archivo-OFL.txt
    } >"dist/THIRD_PARTY_NOTICES-${os}-${arch}.txt"
    tags=(-tags bundle)
  fi
  echo "building $out"
  CGO_ENABLED=0 GOOS="$os" GOARCH="$arch" go build ${tags[@]+"${tags[@]}"} -trimpath -ldflags "-s -w -X main.version=${VERSION}" -o "$out" ./cmd/remote
  ls -lh "$out" | awk '{print "  " $5}'
done
