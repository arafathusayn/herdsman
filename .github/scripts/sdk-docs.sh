#!/usr/bin/env bash
# Follows docs/sdk.md word for word, before there is a tag: its commands and its
# programs, for Go and for TypeScript, against a daemon built from this commit.
# Usage: sdk-docs.sh
# The commit under test takes the place of the public repository, with the tag
# that the SDK's version gives it. The module proxy and the checksum database
# know a version only once its tag is public, so neither is asked for the SDK.
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
docs=$root/docs/sdk.md
version=$(sed -n 's/^const Version = "\(.*\)"$/\1/p' "$root/sdk/version/version.go")

fail() {
  echo "sdk-docs: $*" >&2
  exit 1
}

# block <heading> <language>: the first code block of that language in a section.
block() {
  awk -v heading="## $1" -v fence="\`\`\`$2" '
    /^## / { inside = $0 == heading }
    inside && $0 == "```" && open { exit }
    open { print }
    inside && $0 == fence { open = 1 }
  ' "$docs" | grep . || fail "docs/sdk.md has no $2 block under $1"
}

[[ $version =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]] || fail "sdk/version holds no release version: '$version'"
[[ -z $(go env GOFLAGS) ]] || fail "GOFLAGS must be empty, got '$(go env GOFLAGS)'"

work=$(mktemp -d)
daemon=
cleanup() {
  [[ -z $daemon ]] || kill "$daemon" 2>/dev/null || true
  chmod -R u+w "$work"
  rm -rf "$work"
}
trap cleanup EXIT

(cd "$root" && GOFLAGS=-mod=vendor GOPROXY=off go build -o "$work/herdsman" ./cmd/herdsman)

git init -q --bare -b main "$work/public.git"
git -C "$work/public.git" fetch -q --depth 1 "file://$root" HEAD:refs/heads/main
git -C "$work/public.git" tag "sdk/v$version" main

# Only this run's git calls see the stand-in, and only its own module cache can
# hold a version that was never published.
export GIT_CONFIG_COUNT=1
export GIT_CONFIG_KEY_0="url.file://$work/public.git.insteadOf"
export GIT_CONFIG_VALUE_0=https://github.com/arafathusayn/herdsman
export GOWORK=off GOPROXY=direct GONOSUMDB=github.com/arafathusayn GOMODCACHE="$work/mod"
export GOCACHE=${GOCACHE:-$(go env GOCACHE)}

# A daemon of an account of its own.
export HOME="$work/home" HERDSMAN_PRIVATE_HOME="$work/p"
mkdir -m 700 "$HOME" "$HERDSMAN_PRIVATE_HOME"
"$work/herdsman" daemon run >/dev/null 2>"$work/daemon.log" &
daemon=$!
socket=$HERDSMAN_PRIVATE_HOME/run/daemon.sock
for _ in $(seq 100); do
  [[ -S $socket ]] && break
  sleep 0.1
done
[[ -S $socket ]] || fail "the daemon did not start: $(cat "$work/daemon.log")"

mkdir "$work/go" "$work/ts" "$work/ts/your-project"

cd "$work/go"
go mod init example.com/your-project
block Go sh >steps.sh
bash -e steps.sh
block Go go >main.go
go mod tidy
go build -o your-program .
[[ $(go list -m -f '{{.Version}}' github.com/arafathusayn/herdsman/sdk) == "v$version" ]] || fail "go get did not resolve v$version"
[[ -f $(go list -m -f '{{.Dir}}' github.com/arafathusayn/herdsman/sdk)/LICENSE ]] || fail "the module carries no licence"
go build github.com/arafathusayn/herdsman/sdk/...
./your-program | tee status
grep -q "$HERDSMAN_PRIVATE_HOME" status || fail "the Go program did not reach the daemon"

cd "$work/ts"
echo '{"name":"your-project","type":"module"}' >your-project/package.json
block TypeScript sh >steps.sh
bash -e steps.sh
cd your-project
block TypeScript ts >main.ts
# The settings of a project that bun init made: no DOM library.
cat >tsconfig.json <<'JSON'
{
  "compilerOptions": {
    "lib": ["ESNext"],
    "target": "ESNext",
    "module": "Preserve",
    "moduleResolution": "bundler",
    "types": ["bun-types"],
    "strict": true,
    "noUncheckedIndexedAccess": true,
    "skipLibCheck": true,
    "noEmit": true
  }
}
JSON
bun add -d "bun-types@$(sed -n 's/^BUN_TYPES_VERSION := //p' "$root/Makefile")"
# Every contract, not only the one that the program uses.
(cd node_modules/@herdsman/sdk/src/generated && find . -name '*.ts') | sort | awk '{ sub(/^\.\//, ""); sub(/\.ts$/, ""); printf "export * as m%d from \"@herdsman/sdk/%s\";\n", NR, $0 }' >every.ts
bun check --no-pretty
bun run main.ts "$socket" | tee status
grep -q "$HERDSMAN_PRIVATE_HOME" status || fail "the TypeScript program did not reach the daemon"

echo "docs/sdk.md works for sdk/v$version at $(git -C "$root" rev-parse HEAD)"
