#!/usr/bin/env bash
# usage: library-licenses.sh OS ARCH [TAGS] - the licences of the Go
# libraries that are compiled into the program for that system.
set -euo pipefail
cd "$(dirname "$0")/.."
CGO_ENABLED=0 GOOS="$1" GOARCH="$2" go list -deps -tags "${3:-}" \
  -f '{{with .Module}}{{if not (or .Main .Replace)}}{{.Path}} {{.Version}} {{.Dir}}{{end}}{{end}}' ./cmd/remote | sort -u |
  while read -r path version dir; do
    found=
    for f in "$dir"/LICENSE* "$dir"/LICENCE* "$dir"/COPYING* "$dir"/License*; do
      [ -f "$f" ] || continue
      found=1
      printf '\n\n===== %s %s =====\n\n' "$path" "$version"
      cat "$f"
    done
    if [ -z "$found" ]; then
      echo "no licence found for $path" >&2
      exit 1
    fi
  done
