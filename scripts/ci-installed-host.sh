#!/usr/bin/env bash
# Install the host on a CI runner the way a user would, then connect to it
# (internal/e2e TestInstalledHost). Leaves the screen locked.
set -uo pipefail
export REMOTE_CONTROL=http://127.0.0.1:7470 REMOTE_AUTHKEY=ci-key REMOTE_INSTALLED_HOST=1
exe=./remote-bin
[ "$RUNNER_OS" = Windows ] && exe=./remote-bin.exe
CGO_ENABLED=0 go build -o "$exe" ./cmd/remote || exit 1
"$exe" coord -listen 127.0.0.1:7470 -authkey "$REMOTE_AUTHKEY" -state "$RUNNER_TEMP/coord" &
sleep 2
echo "== install"
"$exe" install host -encoder libx264
echo "exit code $?"
sleep 5
go test -count=1 -v -timeout 8m -run TestInstalledHost ./internal/e2e
result=$?
echo "== logs"
if [ "$RUNNER_OS" = Windows ]; then
  sc.exe query RemoteHost
  for f in service.log remote.log remote.log.crash; do echo "-- $f"; cat "/c/Program Files/Remote/host/$f"; done
else
  cat ~/Library/Logs/remote-host.log
fi
echo "== uninstall"
"$exe" uninstall host || result=1
kill %1
exit $result
