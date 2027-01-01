#!/bin/sh
# Run after ARM64=1 sh scripts/build.sh <version> on Linux.
set -eu
cd "$(dirname "$0")/.."
version=${1:?Usage: sh scripts/package.sh 0.0.1}
printf '%s\n' "$version" | grep -Eq '^[0-9]+\.[0-9]+\.[0-9]+$' || exit 1
prefix="LPanel-$version"
out=build/packages
mkdir -p "$out"

# Only include named files. A local build directory can contain runtime data.
set -- README.md README.zh-CN.md LICENSE THIRD_PARTY_NOTICES.md \
  docs/smooth-update-spec.md docs/lpanel-integration.md docs/AI-INTEGRATION.md
git archive --format=zip --output="$out/$prefix-windows-amd64.zip" --add-file=build/LPanel.exe HEAD "$@"
tar -czf "$out/$prefix-linux-amd64.tar.gz" "$@" -C build LPanel
tar -czf "$out/$prefix-linux-arm64.tar.gz" "$@" -C build LPanel-arm64
cd "$out"
sha256sum "$prefix-windows-amd64.zip" "$prefix-linux-amd64.tar.gz" "$prefix-linux-arm64.tar.gz" > SHA256SUMS.txt
