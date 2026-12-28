#!/usr/bin/env bash
# Makes a release on this Mac (make release TAG=v1.2.3), because GitHub needs many
# minutes for the same builds. It builds the commit of this folder twice, each time in
# a new clone with empty caches, and stops unless both builds are identical. It uploads
# the files as a draft, which only maintainers see. Then it pushes the tag, whose
# message holds the digests of the files. The tag starts release.yml, which has the
# keys: it takes only files with those digests, signs them and publishes them.
#
# Usage: release-stage.sh [--dry-run] <tag>
#   --dry-run  only build and compare: no upload, no tag and no push. It still fetches
#              the tags and the submodule from GitHub.
set -euo pipefail

stop() {
  echo "release-stage: $*" >&2
  exit 1
}

dry=
if [[ ${1:-} == --dry-run ]]; then
  dry=1
  shift
fi
tag=${1:-}
if [[ $# -ne 1 || ! $tag =~ ^v[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?$ ]]; then
  echo "usage: release-stage.sh [--dry-run] <tag>, such as v1.2.3 or v1.2.3-rc.1" >&2
  exit 2
fi
repo=arafathusayn/herdsman
remote=${RELEASE_REMOTE:-git@github.com:$repo.git}
goreleaser=${GORELEASER:-$PWD/.tools/bin/goreleaser}
cask=homebrew/Casks/herdsman.rb
commit=$(git rev-parse HEAD)

# The tools, in the versions that the repository names.
[[ $(uname -s) == Darwin ]] || stop "only a Mac can link the macOS binaries"
want=$(awk '$1 == "toolchain" { print $2 }' go.mod)
[[ $(GOTOOLCHAIN=local go env GOVERSION) == "$want" ]] || stop "the installed Go is not $want, the toolchain line of go.mod"
want=$(awk 'found && $1 == "-" { print $2; exit } /--zig-version/ { found = 1 }' .goreleaser.yaml)
[[ $(zig version) == "$want" ]] || stop "the installed zig is not $want, the one of .goreleaser.yaml"
want=$(sed -n 's/.*goreleaser\/v2@v//p' Makefile)
have=$("$goreleaser" --version) || stop "$goreleaser does not run; run make tools"
grep -qE "^GitVersion: +v?${want//./\\.}\$" <<<"$have" || stop "$goreleaser is not version $want; run make tools"
bun=$(bun --version)

[[ -z $(git status --porcelain --untracked-files=all --ignore-submodules=none) ]] || stop "this folder has changes that are not in a commit"

if [[ -z $dry ]]; then
  # A tag cannot be moved or removed, and it shows who made it.
  tagger=$(git var GIT_COMMITTER_IDENT)
  [[ $tagger == *@users.noreply.github.com\>* ]] || stop "the tag would show your private address for good; set GIT_COMMITTER_NAME, and GIT_COMMITTER_EMAIL to your address of users.noreply.github.com"
  git fetch -q "$remote" main
  git merge-base --is-ancestor "$commit" FETCH_HEAD || stop "${commit:0:12} is not on main"
  taken=$(git ls-remote "$remote" "refs/tags/$tag")
  [[ -z $taken ]] || stop "$tag exists already"
  taken=$(gh api --paginate "repos/$repo/releases" --jq ".[] | select(.tag_name == \"$tag\") | .html_url")
  [[ -z $taken ]] || stop "there is a release or a draft of $tag; look at it, and delete it if it is left over: $taken"
  # The hook tests the files of the commit, unless they have passed already.
  echo "refs/tags/$tag $commit refs/tags/$tag 0000000000000000000000000000000000000000" | .githooks/pre-push
  # Advisories appear without a commit, so an earlier pass is not enough.
  make vuln
fi

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# build <name> builds the commit in a new clone. GoReleaser gets only the
# variables below, because another one of this shell, such as a build tag or a key, could
# change the files or end up in them.
build() {
  local dir=$work/$1/src
  git clone -q --no-checkout . "$dir"
  cd "$dir"
  git remote set-url origin "https://github.com/$repo.git"
  # The change log starts at the tag before this one.
  git fetch -q --force "$remote" 'refs/tags/*:refs/tags/*'
  git checkout -q --detach "$commit"
  git submodule --quiet update --init
  git tag -f "$tag" "$commit" >/dev/null
  env -i PATH="$PATH" HOME="$HOME" TMPDIR="${TMPDIR:-/tmp}" GOENV=off GOTOOLCHAIN=local \
    GOMAXPROCS="${GOMAXPROCS:-6}" GORELEASER_CURRENT_TAG="$tag" \
    GOCACHE="$work/$1/go" ZIG_GLOBAL_CACHE_DIR="$work/$1/zig" ZIG_LOCAL_CACHE_DIR="$work/$1/zig-local" \
    "$goreleaser" release --clean --skip=publish
  .github/scripts/release-binaries.sh
}

echo "release-stage: building ${commit:0:12} twice as $tag, with bun $bun"
(build first) >"$work/first.log" 2>&1 &
first=$!
(build second) >"$work/second.log" 2>&1 &
second=$!
failed=()
wait "$first" || failed+=(first)
wait "$second" || failed+=(second)
if [[ ${#failed[@]} -gt 0 ]]; then
  for name in "${failed[@]}"; do tail -n 60 "$work/$name.log" >&2; done
  stop "a build failed: ${failed[*]}"
fi
tail -n 8 "$work/second.log"

one=$work/first/src/dist
dist=$work/second/src/dist
# The cask is no part of the checksums, so it is compared by itself.
if ! cmp "$one/checksums.txt" "$dist/checksums.txt" || ! cmp "$one/$cask" "$dist/$cask"; then
  diff "$one/checksums.txt" "$dist/checksums.txt" >&2 || true
  stop "the two builds differ"
fi
(cd "$dist" && shasum -a 256 -c checksums.txt)
echo "release-stage: the two builds are identical"
[[ -z $dry ]] || exit 0

digest() { shasum -a 256 "$1" | cut -d ' ' -f 1; }
message="herdsman $tag

checksums-sha256: $(digest "$dist/checksums.txt")
cask-sha256: $(digest "$dist/$cask")"

assets=("$dist/checksums.txt" "$dist/$cask")
while read -r _ name; do
  assets+=("$dist/$name")
done <"$dist/checksums.txt"
pre=()
[[ $tag == *-* ]] && pre=(--prerelease)
gh release create "$tag" "${assets[@]}" --repo "$repo" --draft --target "$commit" --title "$tag" \
  --notes-file "$dist/CHANGELOG.md" ${pre[@]+"${pre[@]}"}

git tag -a "$tag" "$commit" -m "$message"
if ! git push "$remote" "refs/tags/$tag"; then
  # The server can have taken the tag although its answer was lost.
  now=$(git ls-remote "$remote" "refs/tags/$tag") ||
    stop "nobody knows whether $tag was pushed. Look at $remote; the local tag and the draft are left"
  if [[ -z $now ]]; then
    git tag -d "$tag"
    stop "the tag was not pushed, so nothing is released; the draft of $tag is left"
  fi
  [[ ${now%%[[:space:]]*} == "$(git rev-parse "refs/tags/$tag")" ]] ||
    stop "$remote has another $tag; the local tag and the draft are left"
fi
echo "release-stage: GitHub checks, signs and publishes $tag now: https://github.com/$repo/actions/workflows/release.yml"
