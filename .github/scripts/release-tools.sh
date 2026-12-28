#!/usr/bin/env bash
# Installs what the release build needs beside Go and Bun: GoReleaser and zig, as their
# projects publish them for a Mac with Apple silicon, into .tools. Each file has to have
# the digest below, so it does not matter which server it came from.
# For a new version, take the digest from the project's own page: the signed
# checksums.txt of the GoReleaser release, and ziglang.org/download/index.json.
# Usage: release-tools.sh
set -euo pipefail

goreleaser_version=2.19.0 # the one of the Makefile
goreleaser_sha256=713192b46698ac10ed9275abf25c922a152ab8280c71ae58dc0ff46a33f60004
zig_version=0.17.0 # the one of .goreleaser.yaml
zig_sha256=b607e9b9234790a008116ae5bdb71c6243b84b9fb42a53a9e70fde41c06c536a

tools=${RELEASE_TOOLS:-$PWD/.tools}
mkdir -p "$tools/bin" "$tools/zig"

# fetch <file> <sha256> <address>...: from the first server that gives the right file.
# A server that is silent or slow is left for the next one.
fetch() {
  local file=$1 sum=$2 url
  shift 2
  for url in "$@"; do
    echo "release-tools: $url"
    if curl -fsSL --connect-timeout 10 --speed-limit 200000 --speed-time 15 --max-time 120 -o "$file" "$url" &&
      echo "$sum  $file" | shasum -a 256 -c -; then
      return 0
    fi
  done
  echo "release-tools: no server gave the right $(basename "$file")" >&2
  return 1
}

archive=$tools/goreleaser.tar.gz
address=https://github.com/goreleaser/goreleaser/releases/download/v$goreleaser_version/goreleaser_Darwin_arm64.tar.gz
fetch "$archive" "$goreleaser_sha256" "$address" "$address"
tar -xzf "$archive" -C "$tools/bin" goreleaser

# The zig project asks automated downloads to use its mirrors first.
name=zig-aarch64-macos-$zig_version.tar.xz
fetch "$tools/$name" "$zig_sha256" \
  "https://pkg.hexops.org/zig/$name?source=herdsman-release" \
  "https://zigmirror.hryx.net/zig/$name?source=herdsman-release" \
  "https://zig.linus.dev/zig/$name?source=herdsman-release" \
  "https://ziglang.org/download/$zig_version/$name"
tar -xJf "$tools/$name" -C "$tools/zig" --strip-components 1

"$tools/bin/goreleaser" --version
"$tools/zig/zig" version
