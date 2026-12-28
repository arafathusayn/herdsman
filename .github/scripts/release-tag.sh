#!/usr/bin/env bash
# What release.yml does for a pushed tag, in three steps. It builds nothing that is
# published: release-stage.sh built the files on the maintainer's Mac, uploaded them as
# a draft release and wrote their digests into the message of the tag.
#
#   release-tag.sh fetch <tag>
#     Downloads the files into dist. It stops unless they are exactly the expected
#     ones, with the digests of the tag, and built from the commit of the tag.
#
#   release-tag.sh sign
#     Signs the fetched checksums.
#
#   release-tag.sh publish <tag>
#     Makes the draft public, then pushes the casks. A run that stopped in the middle
#     can be started again.
#     A prerelease tag (v1.2.3-rc.1) reaches only the herdsman@preview cask. A
#     final one reaches herdsman too. The preview never moves to an older version.
#     It stops when the tag no longer names GITHUB_SHA.
#
# RELEASE_STATE (default RUNNER_TEMP) holds the checksums and the cask that passed.
set -euo pipefail

usage="usage: release-tag.sh fetch <tag> | sign | publish <tag>"
state=${RELEASE_STATE:-${RUNNER_TEMP:-}}
passed="${state:?set RELEASE_STATE or RUNNER_TEMP}/passed"
cask=dist/homebrew/Casks/herdsman.rb
preview_cask=dist/homebrew/Casks/herdsman@preview.rb
tap=git@github.com:arafathusayn/homebrew-tap.git

stop() {
  echo "release-tag: $*" >&2
  exit 1
}

# said <name> <tag> is the digest that the message of the tag gives.
said() {
  git tag -l --format='%(contents)' "$2" | sed -nE "s/^$1: ([0-9a-f]{64})\$/\\1/p"
}

# has_digest <file> <digest>
has_digest() {
  [[ -n $2 ]] || stop "the tag does not give the digest of $1; make release writes it"
  echo "$2  $1" | shasum -a 256 -c - || stop "$1 is not the file that the tag names"
}

# is_built_from <archive> <os> <arch> reads what Go wrote into the binary.
is_built_from() {
  local info want go
  go=$(awk '$1 == "toolchain" { print $2 }' go.mod)
  tar -xzOf "$1" herdsman >"$state/binary"
  info=$(go version -m "$state/binary" | awk '{ print $NF }')
  for want in "$go" "vcs.revision=$GITHUB_SHA" vcs.modified=false "GOOS=$2" "GOARCH=$3"; do
    grep -qxF -- "$want" <<<"$info" || stop "the binary in $1 lacks $want"
  done
}

sorted() {
  printf '%s\n' "$@" | LC_ALL=C sort
}

fetch() {
  local tag=$1 version=${1#v} names os arch
  rm -f "$passed"
  # A checkout can leave a tag without its message.
  git fetch -q --force origin "refs/tags/$tag:refs/tags/$tag"
  if [[ $(git rev-parse "$tag^{commit}") != "${GITHUB_SHA:?GITHUB_SHA is not set}" ]]; then
    stop "$tag does not name $GITHUB_SHA"
  fi

  mkdir dist
  gh release download "$tag" --dir dist
  # A run that stopped after it signed left this one.
  rm -f dist/checksums.txt.sig
  names=("herdsman_$version.spdx.json" "herdsman_${version}_"{darwin,linux}_{amd64,arm64}.tar.gz)
  if [[ $(awk '{ print $2 }' dist/checksums.txt | LC_ALL=C sort) != "$(sorted "${names[@]}")" ]]; then
    stop "checksums.txt does not list exactly the files of $version"
  fi
  if [[ $(find dist -mindepth 1 | sed 's|^dist/||' | LC_ALL=C sort) != "$(sorted "${names[@]}" checksums.txt herdsman.rb)" ]]; then
    stop "the draft does not have exactly the files of $version"
  fi
  has_digest dist/checksums.txt "$(said checksums-sha256 "$tag")"
  has_digest dist/herdsman.rb "$(said cask-sha256 "$tag")"
  (cd dist && shasum -a 256 -c checksums.txt)
  for os in darwin linux; do
    for arch in amd64 arm64; do
      is_built_from "dist/herdsman_${version}_${os}_$arch.tar.gz" "$os" "$arch"
    done
  done

  mkdir -p "$(dirname "$cask")"
  mv dist/herdsman.rb "$cask"
  cat dist/checksums.txt "$cask" >"$passed"
  echo "release-tag: the files are the ones that the tag names"
}

# is_passed stops unless dist still has the checksums and the cask that passed.
is_passed() {
  [[ -f $passed ]] || stop "no files have passed"
  cat dist/checksums.txt "$cask" | cmp "$passed" -
}

# The tool stops when the key is absent, or when the binaries do not trust it, so an
# unsigned release cannot be published.
sign() {
  is_passed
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
  is_passed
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

  # A tag that moved since the build would put its files beside other source.
  local now
  now=$(git ls-remote origin "refs/tags/$tag" "refs/tags/$tag^{}" | tail -n 1 | cut -f 1)
  if [[ $now != "${GITHUB_SHA:?GITHUB_SHA is not set}" ]]; then
    echo "release-tag: $tag names ${now:-nothing} now, not $GITHUB_SHA, which was built" >&2
    exit 1
  fi

  local pre=false
  [[ $tag == *-* ]] && pre=true
  gh release upload "$tag" dist/checksums.txt.sig --clobber
  gh release edit "$tag" --draft=false --prerelease="$pre" --verify-tag

  key="$state/tap-key"
  local clone="$state/tap"
  (umask 077 && printf '%s\n' "${HOMEBREW_TAP_SSH_KEY:?HOMEBREW_TAP_SSH_KEY is not set}" >"$key")
  trap 'rm -f "$key"' EXIT
  export GIT_SSH_COMMAND="ssh -i $key -o IdentitiesOnly=yes -o StrictHostKeyChecking=accept-new -F /dev/null"
  git clone --depth 1 --branch main "$tap" "$clone"
  mkdir -p "$clone/Casks"
  if preview_is_ahead "$clone/Casks/herdsman@preview.rb" "${tag#v}"; then
    echo "release-tag: herdsman@preview already carries a later version"
  else
    cp "$preview_cask" "$clone/Casks/"
  fi
  if [[ $tag != *-* ]]; then
    cp "$cask" "$clone/Casks/"
  fi
  git -C "$clone" add Casks
  # Nothing changed when a later preview is out, or when this run was started again.
  if ! git -C "$clone" diff --cached --quiet; then
    git -C "$clone" -c user.name=herdsman-release -c user.email=release@users.noreply.github.com \
      commit -m "herdsman $tag"
    git -C "$clone" push origin main
  fi
  # Last, because a run that is started again needs it.
  gh release delete-asset "$tag" herdsman.rb --yes
}

case ${1:-}:$# in
fetch:2) fetch "$2" ;;
sign:1) sign ;;
publish:2) publish "$2" ;;
*)
  echo "$usage" >&2
  exit 2
  ;;
esac
