#!/usr/bin/env bash
# Pack a macOS binary as Remote.app in a zip, so it can be started with a
# double click. Runs on macOS (needs codesign and ditto).
#
# Usage: scripts/mac-app.sh BINARY OUT.zip
set -euo pipefail
bin=$1 out=$2
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
app="$tmp/Remote.app"
mkdir -p "$app/Contents/MacOS"
cp "$(dirname "$0")/../cmd/remote/macapp/Info.plist" "$app/Contents/Info.plist"
if [ -n "${VERSION:-}" ]; then
  /usr/libexec/PlistBuddy -c "Set :CFBundleShortVersionString $VERSION" "$app/Contents/Info.plist"
fi
install -m 755 "$bin" "$app/Contents/MacOS/remote"
# The same identity for every version: see appIdentity in cmd/remote.
codesign --force --sign - --identifier io.github.xyt10.remote \
  -r='designated => identifier "io.github.xyt10.remote"' "$app"
codesign --verify --strict "$app"
rm -f "$out"
ditto -c -k --keepParent "$app" "$out"
echo "$out"
