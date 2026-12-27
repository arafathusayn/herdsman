#!/usr/bin/env bash
# The release, in two steps, so that what is published is what was compared.
#
#   release-tag.sh build [goreleaser arguments]
#     Builds twice, each from an empty cache, without publishing. The second
#     build signs and writes the Homebrew cask. Fails when the checksums differ.
#
#   release-tag.sh publish <tag>
#     Uploads the files of that second build, unchanged, then pushes the casks.
#     It never builds; GoReleaser's own publishing would build a third time.
#     A prerelease tag (v1.2.3-rc.1) reaches only the herdsman@preview cask. A
#     final one reaches herdsman too. The preview never moves to an older version.
#     It stops when the tag no longer names GITHUB_SHA, the commit that was built.
#
# RELEASE_STATE (default RUNNER_TEMP) holds the caches and the first checksums.
set -euo pipefail

usage="usage: release-tag.sh build [goreleaser arguments] | publish <tag>"
goreleaser=${GORELEASER:-goreleaser}
state=${RELEASE_STATE:-${RUNNER_TEMP:-}}
first_sums="${state:?set RELEASE_STATE or RUNNER_TEMP}/checksums-first.txt"
cask=dist/homebrew/Casks/herdsman.rb
preview_cask=dist/homebrew/Casks/herdsman@preview.rb
tap=git@github.com:arafathusayn/homebrew-tap.git

build() {
  rm -f "$first_sums"
  GOCACHE="$state/cache-first" "$goreleaser" release --clean --skip=publish,sign,homebrew "$@"
  cp dist/checksums.txt "$state/checksums-candidate.txt"
  GOCACHE="$state/cache-second" "$goreleaser" release --clean --skip=publish "$@"
  if ! cmp "$state/checksums-candidate.txt" dist/checksums.txt; then
    echo "release-tag: the two builds differ" >&2
    exit 1
  fi
  mv "$state/checksums-candidate.txt" "$first_sums"
  echo "release-tag: the two builds are identical"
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
  if [[ ! -f $first_sums ]]; then
    echo "release-tag: no compared build to publish" >&2
    exit 1
  fi
  cmp "$first_sums" dist/checksums.txt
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
publish)
  [[ $# -eq 2 ]] || { echo "$usage" >&2; exit 2; }
  publish "$2"
  ;;
*)
  echo "$usage" >&2
  exit 2
  ;;
esac
