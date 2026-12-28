#!/usr/bin/env bash
# What release.yml does for a pushed tag, in three steps. It builds nothing that is
# published: release-stage.sh built the files on the maintainer's Mac, uploaded them as
# a draft release and wrote their digests into the message of the tag.
#
#   release-tag.sh fetch <tag>
#     Downloads the files into dist. It stops unless they are exactly the expected
#     ones, with the digests of the tag, and built from the commit of the tag.
#
#   release-tag.sh sign <tag>
#     Signs the fetched checksums, unless the release is public already.
#
#   release-tag.sh publish <tag>
#     Makes the draft public, then pushes the casks. A run that stopped in the middle
#     can be started again: a public release keeps its files and its signature, and only
#     Homebrew is finished.
#     A prerelease tag (v1.2.3-rc.1) reaches only the herdsman@preview cask. A
#     final one reaches herdsman too. Neither moves to an older version.
#     It stops when the tag or the files on GitHub are not the fetched ones any more.
#
# RELEASE_STATE (default RUNNER_TEMP) holds what passed: the tag, the
# release, the checksums and the cask.
set -euo pipefail

usage="usage: release-tag.sh fetch <tag> | sign <tag> | publish <tag>"
repo=arafathusayn/herdsman
state=${RELEASE_STATE:-${RUNNER_TEMP:-}}
passed="${state:?set RELEASE_STATE or RUNNER_TEMP}/passed"
cask=dist/homebrew/Casks/herdsman.rb
preview_cask=dist/homebrew/Casks/herdsman@preview.rb
tap=git@github.com:arafathusayn/homebrew-tap.git

stop() {
  echo "release-tag: $*" >&2
  exit 1
}

# said <name> <tag object> is the digest that the message of the tag gives, if it
# gives exactly one.
said() {
  git cat-file tag "$2" | awk -v name="$1:" '
    $1 == name { found++; digest = $2; words = NF }
    END { if (found == 1 && words == 2 && length(digest) == 64 && digest !~ /[^0-9a-f]/) print digest }'
}

# has_digest <file> <digest>
has_digest() {
  [[ -n $2 ]] || stop "the tag does not give exactly one digest of $1; make release writes it"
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
  local tag=$1 version=${1#v} object found names files os arch
  rm -f "$passed" "$state/complete" "$state/unsent"
  # A checkout can leave a tag without its message.
  git fetch -q --force origin "refs/tags/$tag:refs/tags/$tag"
  object=$(git rev-parse "refs/tags/$tag")
  [[ $(git cat-file -t "$object") == tag ]] || stop "$tag is not an annotated tag; make release makes one"
  if [[ $(git rev-parse "$object^{commit}") != "${GITHUB_SHA:?GITHUB_SHA is not set}" ]]; then
    stop "$tag does not name $GITHUB_SHA"
  fi
  echo "$object" >"$state/tag"

  found=$(gh api --paginate "repos/$repo/releases" --jq ".[] | select(.tag_name == \"$tag\") | \"\(.id) \(.draft)\"")
  [[ $found =~ ^[0-9]+\ (true|false)$ ]] || stop "there has to be one release or draft of $tag, not: ${found:-none}"
  echo "$found" >"$state/release"

  mkdir dist
  gh release download "$tag" --repo "$repo" --dir dist
  names=("herdsman_$version.spdx.json" "herdsman_${version}_"{darwin,linux}_{amd64,arm64}.tar.gz)
  files=("${names[@]}" checksums.txt)
  if is_draft; then
    files+=(herdsman.rb)
    # A run that stopped after it signed leaves a signature.
    [[ ! -f dist/checksums.txt.sig ]] || files+=(checksums.txt.sig)
  else
    # An earlier run made it public. Its cask goes last, so without one all should be
    # done, and publish only looks whether Homebrew has it.
    files+=(checksums.txt.sig)
    if [[ -f dist/herdsman.rb ]]; then files+=(herdsman.rb); else touch "$state/complete"; fi
  fi
  if [[ $(awk '{ print $2 }' dist/checksums.txt | LC_ALL=C sort) != "$(sorted "${names[@]}")" ]]; then
    stop "checksums.txt does not list exactly the files of $version"
  fi
  if [[ $(find dist -mindepth 1 | sed 's|^dist/||' | LC_ALL=C sort) != "$(sorted "${files[@]}")" ]]; then
    stop "the release does not have exactly the files of $version"
  fi
  has_digest dist/checksums.txt "$(said checksums-sha256 "$object")"
  (cd dist && shasum -a 256 -c checksums.txt)
  for os in darwin linux; do
    for arch in amd64 arm64; do
      is_built_from "dist/herdsman_${version}_${os}_$arch.tar.gz" "$os" "$arch"
    done
  done
  if [[ -f dist/checksums.txt.sig ]]; then
    releasetool verify --in dist/checksums.txt --sig dist/checksums.txt.sig --keys internal/update/release_keys.txt ||
      stop "the signature on the release of $tag is wrong"
  fi
  if is_complete; then return; fi

  has_digest dist/herdsman.rb "$(said cask-sha256 "$object")"
  mkdir -p "$(dirname "$cask")"
  mv dist/herdsman.rb "$cask"
  cat dist/checksums.txt "$cask" >"$passed"
  echo "release-tag: the files are the ones that the tag names"
}

is_draft() {
  [[ $(cut -d ' ' -f 2 "$state/release") == true ]]
}

is_complete() {
  [[ -f $state/complete ]]
}

releasetool() {
  GOFLAGS=-mod=vendor GOPROXY=off go run ./internal/update/releasetool "$@"
}

# has_fetched_tag stops when the remote has another tag than the one that was read, even
# if both name the same commit.
has_fetched_tag() {
  local now
  now=$(git ls-remote origin "refs/tags/$1" | awk -v ref="refs/tags/$1" '$2 == ref { print $1 }')
  [[ $now == "$(<"$state/tag")" ]] || stop "$1 is not the tag that was read; it is ${now:-gone} now"
}

# has_checked_files <tag> <draft> stops unless the release on GitHub, by its number, has
# exactly the files of dist, as GitHub's own digests say.
has_checked_files() {
  local id have want name file
  id=$(cut -d ' ' -f 1 "$state/release")
  have=$(gh api "repos/$repo/releases/$id" --jq '"\(.tag_name) draft=\(.draft)", (.assets[] | "\(.name) \(.state) \(.digest)")')
  want="$1 draft=$2"
  for name in $(awk '{ print $2 }' dist/checksums.txt) checksums.txt checksums.txt.sig herdsman.rb; do
    file=dist/$name
    [[ $name != herdsman.rb ]] || file=$cask
    want+=$'\n'"$name uploaded sha256:$(shasum -a 256 "$file" | cut -d ' ' -f 1)"
  done
  if [[ $(sorted "$have") != "$(sorted "$want")" ]]; then
    diff <(sorted "$want") <(sorted "$have") >&2 || true
    stop "the release on GitHub changed after its files were checked"
  fi
}

# is_passed stops unless dist still has the checksums and the cask that passed.
is_passed() {
  [[ -f $passed ]] || stop "no files have passed"
  cat dist/checksums.txt "$cask" | cmp "$passed" -
}

# The tool stops when the key is absent, or when the binaries do not trust it, so an
# unsigned release cannot be published.
sign() {
  if is_complete; then return; fi
  is_passed
  has_fetched_tag "$1"
  if [[ -f dist/checksums.txt.sig ]]; then
    echo "release-tag: the release has a right signature, which stays"
    return
  fi
  releasetool sign --in dist/checksums.txt --out dist/checksums.txt.sig
  touch "$state/unsent"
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

# is_ahead <cask> <version> says whether the published cask is of a
# later version, as when an old line gets a fix or a candidate finishes late. A
# final release comes after its candidates, so it sorts as if it ended in "-zz".
is_ahead() {
  local now
  [[ -f $1 ]] || return 1
  now=$(cask_version "$1")
  [[ -n $now && $now != "$2" ]] || return 1
  [[ $now == *-* ]] || now+=-zz
  [[ $2 == *-* ]] || set -- "$1" "$2-zz"
  [[ $(printf '%s\n%s\n' "$now" "$2" | sort -V | tail -n 1) == "$now" ]]
}

clone=$state/tap
clone_tap() {
  key="$state/tap-key"
  (umask 077 && printf '%s\n' "${HOMEBREW_TAP_SSH_KEY:?HOMEBREW_TAP_SSH_KEY is not set}" >"$key")
  trap 'rm -f "$key"' EXIT
  export GIT_SSH_COMMAND="ssh -i $key -o IdentitiesOnly=yes -o StrictHostKeyChecking=accept-new -F /dev/null"
  git clone --depth 1 --branch main "$tap" "$clone"
}

# has_cask <name> <version> says whether the tap has this version, or a later one.
has_cask() {
  [[ -f $clone/Casks/$1.rb ]] || return 1
  [[ $(cask_version "$clone/Casks/$1.rb") == "$2" ]] || is_ahead "$clone/Casks/$1.rb" "$2"
}

publish() {
  local tag=$1
  if is_complete; then
    clone_tap
    if ! has_cask herdsman@preview "${tag#v}" || { [[ $tag != *-* ]] && ! has_cask herdsman "${tag#v}"; }; then
      stop "Homebrew does not have $tag, and herdsman.rb is gone from the release. Attach the one of the build again, or make a new release"
    fi
    echo "release-tag: $tag is public and complete"
    return
  fi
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

  if is_draft; then
    local pre=false
    [[ $tag == *-* ]] && pre=true
    # Never over another one: the release could be public by now, and an upload that
    # fails would leave it without a signature. GitHub refuses a second file of a name.
    if [[ -f $state/unsent ]]; then
      gh api -X POST "https://uploads.github.com/repos/$repo/releases/$(cut -d ' ' -f 1 "$state/release")/assets?name=checksums.txt.sig" \
        -H "Content-Type: text/plain" --input dist/checksums.txt.sig --silent ||
        stop "the signature was not uploaded; perhaps the release has a signature now. Start the run again"
    fi
    has_fetched_tag "$tag"
    has_checked_files "$tag" true
    gh api -X PATCH "repos/$repo/releases/$(cut -d ' ' -f 1 "$state/release")" --silent \
      -f tag_name="$tag" -F draft=false -F prerelease="$pre"
  else
    has_fetched_tag "$tag"
    has_checked_files "$tag" false
  fi

  clone_tap
  mkdir -p "$clone/Casks"
  if is_ahead "$clone/Casks/herdsman@preview.rb" "${tag#v}"; then
    echo "release-tag: herdsman@preview already carries a later version"
  else
    cp "$preview_cask" "$clone/Casks/"
  fi
  if [[ $tag != *-* ]]; then
    if is_ahead "$clone/Casks/herdsman.rb" "${tag#v}"; then
      echo "release-tag: herdsman already carries a later version"
    else
      cp "$cask" "$clone/Casks/"
    fi
  fi
  git -C "$clone" add Casks
  # Nothing changed when a later version is out, or when this run was started again.
  if ! git -C "$clone" diff --cached --quiet; then
    git -C "$clone" -c user.name=herdsman-release -c user.email=release@users.noreply.github.com \
      commit -m "herdsman $tag"
    git -C "$clone" push origin main
  fi
  # Last, because a run that is started again needs it.
  gh release delete-asset "$tag" herdsman.rb --repo "$repo" --yes
}

case ${1:-}:$# in
fetch:2) fetch "$2" ;;
sign:2) sign "$2" ;;
publish:2) publish "$2" ;;
*)
  echo "$usage" >&2
  exit 2
  ;;
esac
