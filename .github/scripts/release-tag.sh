#!/usr/bin/env bash
# The release, in four steps, so that what is published is what was compared.
#
#   release-tag.sh build [goreleaser arguments]
#     Builds once, from empty caches, without a key. Two machines do it.
#
#   release-tag.sh compare <folder>
#     Fails when the build in <folder> and the one in dist have other checksums or
#     another cask, or when a file in dist is not the one of its checksum.
#
#   release-tag.sh sign
#     Signs the compared checksums.
#
#   release-tag.sh publish <tag>
#     Uploads the files in dist, unchanged, then pushes the casks.
#     It never builds; GoReleaser's own publishing would build a third time.
#     A prerelease tag (v1.2.3-rc.1) reaches only the herdsman@preview cask. A
#     final one reaches herdsman too. The preview never moves to an older version.
#     It stops when the tag no longer names GITHUB_SHA, the commit that was built.
#
# RELEASE_STATE (default RUNNER_TEMP) holds the caches and the compared checksums.
set -euo pipefail

usage="usage: release-tag.sh build [goreleaser arguments] | compare <folder> | sign | publish <tag>"
goreleaser=${GORELEASER:-goreleaser}
state=${RELEASE_STATE:-${RUNNER_TEMP:-}}
compared="${state:?set RELEASE_STATE or RUNNER_TEMP}/compared"
cask=dist/homebrew/Casks/herdsman.rb
preview_cask=dist/homebrew/Casks/herdsman@preview.rb
tap=git@github.com:arafathusayn/homebrew-tap.git

build() {
  # zig keeps what it compiled, such as its C library, in caches of its own.
  GOCACHE="$state/cache-go" ZIG_GLOBAL_CACHE_DIR="$state/cache-zig" ZIG_LOCAL_CACHE_DIR="$state/cache-zig" \
    "$goreleaser" release --clean --skip=publish "$@"
}

compare() {
  rm -f "$compared"
  # The cask is no part of the checksums, so it is compared by itself.
  if ! cmp "$1/checksums.txt" dist/checksums.txt || ! cmp "$1/${cask#dist/}" "$cask"; then
    echo "release-tag: the two builds differ" >&2
    exit 1
  fi
  (cd dist && shasum -a 256 -c checksums.txt)
  cat dist/checksums.txt "$cask" >"$compared"
  echo "release-tag: the two builds are identical"
}

# is_compared stops unless dist still has the checksums and the cask that were compared.
is_compared() {
  if [[ ! -f $compared ]]; then
    echo "release-tag: no compared build" >&2
    exit 1
  fi
  cat dist/checksums.txt "$cask" | cmp "$compared" -
}

# The tool stops when the key is absent, or when the binaries do not trust it, so an
# unsigned release cannot be published.
sign() {
  is_compared
  GOFLAGS=-mod=vendor GOPROXY=off go run ./internal/update/releasetool sign \
    --in dist/checksums.txt --out dist/checksums.txt.sig
}

# write_preview_cask turns the built cask into the preview channel's: the same
# files under another name. It fails when the built cask is not the expected shape.
write_preview_cask() {
  if ! awk '
    $0 == "cask \"herdsman\" do" { print "cask \"herdsman@preview\" do"; named = 1; next }
    $0 == "  binary \"herdsman\"" { print "  conflicts_with cask: \"herdsman\"\n"; placed = 1 }
    { print }
    END { exit !(named && placed) }
  ' "$cask" >"$preview_cask"; then
    echo "release-tag: $cask is not the expected shape" >&2
    exit 1
  fi
}

cask_version() {
  sed -n 's/^  version "\(.*\)"$/\1/p' "$1"
}

# preview_is_ahead <cask> <version> says whether the published preview is of a
# later version, as when an old line gets a fix or a candidate finishes late. A
# final release comes after its candidates, so it sorts as if it ended in "-zz".
preview_is_ahead() {
  local now
  [[ -f $1 ]] || return 1
  now=$(cask_version "$1")
  [[ -n $now && $now != "$2" ]] || return 1
  [[ $now == *-* ]] || now+=-zz
  [[ $2 == *-* ]] || set -- "$1" "$2-zz"
  [[ $(printf '%s\n%s\n' "$now" "$2" | sort -V | tail -n 1) == "$now" ]]
}

publish() {
  local tag=$1
  is_compared
  (cd dist && shasum -a 256 -c checksums.txt)
  for needed in dist/checksums.txt.sig "$cask"; do
    if [[ ! -f $needed ]]; then
      echo "release-tag: $needed is missing" >&2
      exit 1
    fi
  done
  # Two tags on one commit could make the build take the other tag's version.
  if [[ $(cask_version "$cask") != "${tag#v}" ]]; then
    echo "release-tag: the build is of version $(cask_version "$cask"), not $tag" >&2
    exit 1
  fi
  write_preview_cask

  # The checks and both builds are of one commit. A tag that moved since then
  # would put their files beside other source.
  local now
  now=$(git ls-remote origin "refs/tags/$tag" "refs/tags/$tag^{}" | tail -n 1 | cut -f 1)
  if [[ $now != "${GITHUB_SHA:?GITHUB_SHA is not set}" ]]; then
    echo "release-tag: $tag names ${now:-nothing} now, not $GITHUB_SHA, which was built" >&2
    exit 1
  fi

  local assets=() name notes=(--generate-notes) pre=()
  while read -r _ name; do
    assets+=("dist/$name")
  done <dist/checksums.txt
  assets+=(dist/checksums.txt dist/checksums.txt.sig)
  [[ -f dist/CHANGELOG.md ]] && notes=(--notes-file dist/CHANGELOG.md)
  [[ $tag == *-* ]] && pre=(--prerelease)
  gh release create "$tag" "${assets[@]}" --verify-tag --title "$tag" "${notes[@]}" ${pre[@]+"${pre[@]}"}

  key="$state/tap-key"
  local clone="$state/tap"
  (umask 077 && printf '%s\n' "${HOMEBREW_TAP_SSH_KEY:?HOMEBREW_TAP_SSH_KEY is not set}" >"$key")
  trap 'rm -f "$key"' EXIT
  export GIT_SSH_COMMAND="ssh -i $key -o IdentitiesOnly=yes -o StrictHostKeyChecking=accept-new -F /dev/null"
  git clone --depth 1 --branch main "$tap" "$clone"
  mkdir -p "$clone/Casks"
  local ahead=
  if preview_is_ahead "$clone/Casks/herdsman@preview.rb" "${tag#v}"; then
    ahead=1
    echo "release-tag: herdsman@preview already carries a later version"
  else
    cp "$preview_cask" "$clone/Casks/"
  fi
  if [[ $tag != *-* ]]; then
    cp "$cask" "$clone/Casks/"
  elif [[ -n $ahead ]]; then
    return 0
  fi
  git -C "$clone" add Casks
  git -C "$clone" -c user.name=herdsman-release -c user.email=release@users.noreply.github.com \
    commit -m "herdsman $tag"
  git -C "$clone" push origin main
}

case ${1:-} in
build)
  shift
  build "$@"
  ;;
compare)
  [[ $# -eq 2 ]] || { echo "$usage" >&2; exit 2; }
  compare "$2"
  ;;
sign)
  [[ $# -eq 1 ]] || { echo "$usage" >&2; exit 2; }
  sign
  ;;
publish)
  [[ $# -eq 2 ]] || { echo "$usage" >&2; exit 2; }
  publish "$2"
  ;;
*)
  echo "$usage" >&2
  exit 2
  ;;
esac
