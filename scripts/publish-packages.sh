#!/usr/bin/env bash
# Put the files of a release into GitHub Packages.
#
# Of the package kinds GitHub has, Maven is the one whose page lists plain
# files with download links, so the programs go there: one version of
# io.github.xyt10:remote with a file for each platform.
#
# Usage: scripts/publish-packages.sh VERSION DIR
#   URL           where to; default: the packages of $GITHUB_REPOSITORY
#   GITHUB_TOKEN  needs packages:write
set -euo pipefail
version=${1#v} dir=$2
url=${URL:-https://maven.pkg.github.com/${GITHUB_REPOSITORY:-}}
files= classifiers= types=
add() { # FILE CLASSIFIER TYPE
  [ -s "$dir/$1" ] || { echo "missing: $dir/$1" >&2; exit 1; }
  files+=",$dir/$1" classifiers+=",$2" types+=",$3"
}
add remote-windows-amd64.exe windows-amd64 exe
add remote-windows-arm64.exe windows-arm64 exe
add Remote-mac-apple-silicon.zip mac-apple-silicon zip
add Remote-mac-intel.zip mac-intel zip
add remote-linux-amd64 linux-amd64 bin
add remote-linux-arm64 linux-arm64 bin
add remote-linux-amd64-desktop linux-amd64-desktop bin
add remote-linux-arm64-desktop linux-arm64-desktop bin
add THIRD_PARTY_NOTICES.zip third-party-notices zip

settings=$(mktemp)
trap 'rm -f "$settings"' EXIT
cat >"$settings" <<'XML'
<settings><servers><server>
  <id>github</id><username>x-access-token</username><password>${env.GITHUB_TOKEN}</password>
</server></servers></settings>
XML
mvn -B -q -s "$settings" org.apache.maven.plugins:maven-deploy-plugin:3.1.4:deploy-file \
  -DrepositoryId=github -Durl="$url" \
  -DgroupId=io.github.xyt10 -DartifactId=remote -Dversion="$version" \
  -Dfile="$dir/SHA256SUMS.txt" -Dpackaging=txt \
  -Dfiles="${files#,}" -Dclassifiers="${classifiers#,}" -Dtypes="${types#,}"
echo "published $version to $url"
