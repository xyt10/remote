#!/usr/bin/env bash
# Fetch the third-party programs a release build carries inside the
# executable (see internal/bundle) for one target, and stage them in OUTDIR:
#
#   ffmpeg     every platform (GPL build, with x264)
#   ViGEmBus   Windows: driver installer for virtual Xbox 360 gamepads
#   BlackHole  macOS: loopback audio driver installer (system sound)
#
# Usage: scripts/deps.sh GOOS GOARCH OUTDIR
#
# Downloads are cached in .cache/deps; delete it to pick up newer ffmpeg
# builds. Sources can be overridden, e.g. FFMPEG_URL_windows_amd64=...,
# VIGEMBUS_URL / VIGEMBUS_SHA256, BLACKHOLE_URL.
set -euo pipefail

os=$1 arch=$2 out=$3
cd "$(dirname "$0")/.."
cache=.cache/deps
mkdir -p "$cache"
rm -rf "$out"
mkdir -p "$out/licenses"

sha256() {
  if command -v sha256sum >/dev/null 2>&1; then sha256sum "$1" | cut -d' ' -f1; else shasum -a 256 "$1" | cut -d' ' -f1; fi
}
fsize() { wc -c <"$1" | tr -d ' '; }

# fetch URL NAME: download once into the cache, print the cached path.
fetch() {
  local f="$cache/$2"
  if [ ! -s "$f" ]; then
    echo "  downloading $1" >&2
    # The ffmpeg builds are missing (404) for minutes while they are replaced.
    curl -fsSL --retry 10 --retry-delay 30 --retry-all-errors -o "$f.part" "$1" || { rm -f "$f.part"; return 1; }
    mv "$f.part" "$f" || return 1
  fi
  echo "$f"
}

entries=()
# add ID SRC NAME EXEC VERSION: compress SRC into the bundle as NAME.
add() {
  local id=$1 src=$2 name=$3 exe=$4 ver=$5
  gzip -c "$src" >"$out/$name.gz"
  entries+=("\"$id\": {\"path\": \"$name.gz\", \"name\": \"$name\", \"sha256\": \"$(sha256 "$src")\", \"size\": $(fsize "$src"), \"exec\": $exe, \"version\": \"$ver\"}")
}

untar() { # ARCHIVE PATTERN: print the matching member
  if tar --version 2>/dev/null | grep -q GNU; then
    tar -xJOf "$1" --wildcards "$2"
  else
    tar -xJOf "$1" "$2"
  fi
}

unzipped() { # ARCHIVE PATTERN: print the matching member
  if command -v unzip >/dev/null 2>&1; then
    unzip -p "$1" "$2"
  else
    # Git Bash has no unzip, but Windows' own tar reads zip files.
    "$(cygpath -u "$SYSTEMROOT")/System32/tar.exe" -xOf "$1" "$2"
  fi
}

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
notice="$out/NOTICE.txt"
cat >"$notice" <<EOF
Third-party programs included in this build of remote ($os/$arch)
=================================================================

They are separate programs: remote unpacks them into the user cache
directory and runs them as child processes (ffmpeg) or installers (drivers).
Their licenses follow below.
EOF

# ---- ffmpeg ----
btbn=https://github.com/BtbN/FFmpeg-Builds/releases/download/latest
macff=https://github.com/eugeneware/ffmpeg-static/releases/download/b6.0
case "$os/$arch" in
  windows/amd64) def=$btbn/ffmpeg-master-latest-win64-gpl.zip ;;
  windows/arm64) def=$btbn/ffmpeg-master-latest-winarm64-gpl.zip ;;
  linux/amd64) def=$btbn/ffmpeg-master-latest-linux64-gpl.tar.xz ;;
  linux/arm64) def=$btbn/ffmpeg-master-latest-linuxarm64-gpl.tar.xz ;;
  darwin/amd64) def=$macff/ffmpeg-darwin-x64.gz ;;
  darwin/arm64) def=$macff/ffmpeg-darwin-arm64.gz ;;
  *) echo "no bundled ffmpeg for $os/$arch" >&2; def= ;;
esac
var="FFMPEG_URL_${os}_${arch}"
url=${!var:-$def}
if [ -n "$url" ]; then
  arc=$(fetch "$url" "$os-$arch-${url##*/}")
  exe=ffmpeg
  [ "$os" = windows ] && exe=ffmpeg.exe
  case "$url" in
    *.zip)
      unzipped "$arc" "*/bin/$exe" >"$tmp/$exe"
      unzipped "$arc" "*/LICENSE.txt" >"$out/licenses/ffmpeg.txt" || true
      recipe=https://github.com/BtbN/FFmpeg-Builds ;;
    *.tar.xz)
      untar "$arc" "*/bin/$exe" >"$tmp/$exe"
      untar "$arc" "*/LICENSE.txt" >"$out/licenses/ffmpeg.txt" || true
      recipe=https://github.com/BtbN/FFmpeg-Builds ;;
    *.gz)
      gunzip -c "$arc" >"$tmp/$exe"
      recipe=https://github.com/eugeneware/ffmpeg-static ;;
    *) echo "unknown ffmpeg archive: $url" >&2; exit 1 ;;
  esac
  [ -s "$tmp/$exe" ] || { echo "ffmpeg not found in $url" >&2; exit 1; }
  if [ ! -s "$out/licenses/ffmpeg.txt" ]; then
    cp "$(fetch https://raw.githubusercontent.com/FFmpeg/FFmpeg/master/COPYING.GPLv3 ffmpeg-COPYING.GPLv3)" "$out/licenses/ffmpeg.txt"
  fi
  add ffmpeg "$tmp/$exe" "$exe" true "${url##*/}"
  cat >>"$notice" <<EOF

FFmpeg — GNU General Public License v3 (GPL build, includes x264)
  Binary:        $url
  Build recipe:  $recipe
  Source code:   https://ffmpeg.org/download.html  (https://github.com/FFmpeg/FFmpeg)
  If you redistribute this build, keep the corresponding FFmpeg source
  available to the people you give it to, as the GPL requires.
EOF
fi

# ---- ViGEmBus (Windows gamepads) ----
if [ "$os" = windows ]; then
  vurl=${VIGEMBUS_URL:-https://github.com/nefarius/ViGEmBus/releases/download/v1.22.0/ViGEmBus_1.22.0_x64_x86_arm64.exe}
  vsum=${VIGEMBUS_SHA256:-89220a7865076b342892f98865f3499fb7c4cfd673159e89d352c360fd014c6a}
  inst=$(fetch "$vurl" "${vurl##*/}")
  got=$(sha256 "$inst")
  if [ "$got" != "$vsum" ]; then
    echo "ViGEmBus installer checksum mismatch: $got" >&2
    exit 1
  fi
  add vigembus "$inst" ViGEmBus_setup.exe true "${vurl##*/}"
  cp "$(fetch https://raw.githubusercontent.com/nefarius/ViGEmBus/master/LICENSE ViGEmBus-LICENSE)" "$out/licenses/ViGEmBus.txt"
  cat >>"$notice" <<EOF

ViGEmBus — BSD 3-Clause License
  Installer:     $vurl
  Source code:   https://github.com/nefarius/ViGEmBus
EOF
fi

# ---- BlackHole (macOS system audio) ----
if [ "$os" = darwin ]; then
  burl=${BLACKHOLE_URL:-https://existential.audio/downloads/BlackHole2ch-0.6.1.pkg}
  if pkg=$(fetch "$burl" "${burl##*/}"); then
    add blackhole "$pkg" BlackHole2ch.pkg false "${burl##*/}"
    cp "$(fetch https://raw.githubusercontent.com/ExistentialAudio/BlackHole/master/LICENSE BlackHole-LICENSE)" "$out/licenses/BlackHole.txt"
    cat >>"$notice" <<EOF

BlackHole — GNU General Public License v3
  Installer:     $burl
  Source code:   https://github.com/ExistentialAudio/BlackHole
EOF
  else
    echo "WARNING: could not download BlackHole ($burl); the macOS build will not include it" >&2
  fi
fi

{
  printf '{\n  "target": "%s/%s",\n  "files": {' "$os" "$arch"
  sep=
  for e in ${entries[@]+"${entries[@]}"}; do
    printf '%s\n    %s' "$sep" "$e"
    sep=,
  done
  printf '\n  }\n}\n'
} >"$out/manifest.json"
echo "  bundled for $os/$arch: $(du -sh "$out" | cut -f1)" >&2
