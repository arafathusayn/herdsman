#!/usr/bin/env bash
# Looks at the built binaries in dist/ before they are published: each one is for its
# target, the Linux ones need no library, the macOS ones name macOS 13 or older as
# the oldest system, and the one for this Mac runs.
# Usage: release-binaries.sh
set -euo pipefail

# is <target> <pattern>: what file(1) says about the binary of that target.
is() {
  local said
  said=$(file dist/herdsman_"$1"*/herdsman)
  echo "$said"
  grep -qE "$2" <<<"$said" || { echo "release-binaries: $1 is not $2" >&2; exit 1; }
}
is darwin_arm64 'Mach-O 64-bit.*arm64'
is darwin_amd64 'Mach-O 64-bit.*x86_64'
is linux_amd64 'ELF 64-bit.*x86-64.*statically linked'
is linux_arm64 'ELF 64-bit.*aarch64.*statically linked'

for binary in dist/herdsman_darwin_arm64*/herdsman dist/herdsman_darwin_amd64*/herdsman; do
  # minos of the LC_BUILD_VERSION load command; a binary without one fails.
  oldest=$(otool -l "$binary" | awk '$1 == "cmd" { b = $2 == "LC_BUILD_VERSION" } b && $1 == "minos" && !v { v = $2 } END { print v }')
  echo "$binary: macOS ${oldest:-unknown} and later"
  if ! [[ $oldest =~ ^([0-9]|1[0-2])(\.[0-9]+)*$ || $oldest =~ ^13(\.0)*$ ]]; then
    echo "release-binaries: $binary names a newer system than macOS 13" >&2
    exit 1
  fi
done

case $(uname -m) in
arm64) dist/herdsman_darwin_arm64*/herdsman version ;;
*) dist/herdsman_darwin_amd64*/herdsman version ;;
esac
