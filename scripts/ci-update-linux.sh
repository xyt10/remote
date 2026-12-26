#!/usr/bin/env bash
# A host and a program next to it update themselves (Linux).
set -euo pipefail
cd "$(dirname "$0")/.."
. scripts/ci-update.sh
dir=$(mktemp -d)
trap 'kill $(jobs -p) 2>/dev/null; rm -rf "$dir"' EXIT
export HOME=$dir/home XDG_CONFIG_HOME=$dir/config GOCACHE=$(go env GOCACHE) GOMODCACHE=$(go env GOMODCACHE)
mkdir -p "$HOME" "$dir/other"
build_old "$dir/remote"
cp "$dir/remote" "$dir/other/remote"
serve_new "$dir/site"
"$dir/remote" coord -listen 127.0.0.1:7471 -authkey k -state "$dir/coord" 2>"$dir/coord.log" &
sleep 1
"$dir/remote" host -control http://127.0.0.1:7471 -authkey k -capture test -audio off -no-input 2>"$dir/host.log" &
host=$!
wait_version $old
"$dir/other/remote" update -check | tee /dev/stderr | grep -q $new
echo "== a changed file is refused"
cp "$dir/site/SHA256SUMS.txt" "$dir/sums"
sed -i 's/^......../00000000/' "$dir/site/SHA256SUMS.txt"
if "$dir/other/remote" update; then echo "it was installed"; exit 1; fi
[ "$("$dir/other/remote" version | head -1)" = $old ]
cp "$dir/sums" "$dir/site/SHA256SUMS.txt"
echo "== update"
"$dir/other/remote" update
[ "$("$dir/other/remote" version | head -1)" = $new ]
wait_version $new
kill -0 $host # the same process
[ "$("$dir/remote" version | head -1)" = $new ]
cat "$dir/host.log"
grep -q "asked for an update" "$dir/host.log"
"$dir/other/remote" update | grep -q 已经是最新版
ls -A "$dir/other"
[ "$(ls -A "$dir/other")" = remote ]
echo "== fine"
