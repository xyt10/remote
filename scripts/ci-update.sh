# Functions to try an update without GitHub. To be sourced.
#
#   build_old FILE [go build flags]   version 1.0.0, which looks for releases here
#   serve_new DIR [go build flags]    version 1.1.0, as a release on this computer
#   host_version                      of the host that runs here
site=127.0.0.1:7480
old=1.0.0 new=1.1.0
python=python3
[ "${RUNNER_OS:-}" = Windows ] && python=python

build_version() { # VERSION FILE [flags]
  local v=$1 out=$2
  shift 2
  CGO_ENABLED=0 go build "$@" -ldflags "-X main.version=$v -X github.com/xyt10/remote/internal/update.Site=http://$site" -o "$out" ./cmd/remote
}
build_old() { build_version $old "$@"; }

serve_new() {
  local dir=$1 os arch name
  shift
  os=$(go env GOOS) arch=$(go env GOARCH)
  mkdir -p "$dir"
  case $os in
    windows) name=remote-windows-$arch.exe ;;
    darwin) name=Remote-mac-intel.zip; [ "$arch" = arm64 ] && name=Remote-mac-apple-silicon.zip ;;
    *) name=remote-$os-$arch ;;
  esac
  if [ "$os" = darwin ]; then
    build_version $new "$dir/remote" "$@" && VERSION=$new scripts/mac-app.sh "$dir/remote" "$dir/$name" && rm "$dir/remote" || return 1
  else
    build_version $new "$dir/$name" "$@" || return 1
  fi
  (cd "$dir" && { sha256sum "$name" 2>/dev/null || shasum -a 256 "$name"; } | sed 's/\*//' >SHA256SUMS.txt && cat SHA256SUMS.txt)
  $python scripts/ci-release-site.py "$dir" $new "${site#*:}" 2>"$dir/site.log" &
  site_pid=$!
  for _ in $(seq 60); do
    curl -s --noproxy '*' -o /dev/null "http://$site/latest" && return 0
    sleep 0.5
  done
  echo "the release site does not start"
  return 1
}

host_version() { curl -s --noproxy '*' http://127.0.0.1:47990/api/state | sed -n 's/.*"version":"\([^"]*\)".*/\1/p'; }

# wait_version VERSION: until the host says so.
wait_version() {
  for _ in $(seq 60); do
    [ "$(host_version)" = "$1" ] && return 0
    sleep 1
  done
  echo "the host is version '$(host_version)', not $1"
  return 1
}
