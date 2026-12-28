#!/usr/bin/env bash
# Every check of the repository on this machine; GitHub runs none. The hook
# .githooks/pre-push runs it before a push. Parts that do not depend on each other
# run at the same time. Needs the network, make tools, Bun and Chrome, on macOS or
# Linux. It checks the system that it is on, without Docker.
# Usage: check-push.sh (make check-push)
set -uo pipefail
cd "$(dirname "$0")/../.." || exit 1

# A test must not reach the herdr of the terminal that it is started from.
for name in $(compgen -e | grep '^HERDR_'); do unset "$name"; done

third=$((($(getconf _NPROCESSORS_ONLN) + 2) / 3))
logs=$(mktemp -d)
trap 'rm -rf "$logs"' EXIT

# part <name> <command>: one part; it shows its output only when it fails.
part() {
  local begin=$SECONDS
  if bash -euo pipefail -c "$2" >"$logs/$1.log" 2>&1 </dev/null; then
    echo "ok    $1, $((SECONDS - begin)) s"
  else
    echo "FAIL  $1
$(tail -n 200 "$logs/$1.log")"
    touch "$logs/failed"
  fi
}

schema='go run ./cmd/herdr-pin fetch -out "$0/herdr" && "$0/herdr" api schema --json >"$0/schema.json" &&
  diff -u internal/herdr/testdata/herdr-schema.golden.json "$0/schema.json"'

# These change vendor/ and the built web app, which the others read.
part deps 'make deps-verify'
part web-app 'make web'
[[ ! -e $logs/failed ]] || exit 1

export GOMAXPROCS=$third
TEST_JOBS=$third GOMAXPROCS=2 part test-slow 'make test-slow' &
part test-rest 'make test-rest' &
part lint 'make lint guard-report vuln release-check' &
{
  for module in check-sdk check-conformance check-sdk-ts check-web; do part "$module" "make $module"; done
  part herdr-contract "set -- '$logs'; ${schema//\$0/\$1}"
} &
wait

# These write into docs/ and build the web app again.
part docs 'make docs && git diff --exit-code -- docs'
part build 'make build && ./bin/herdsman version'
part web-e2e 'make web-e2e'
part sdk-docs 'env -u GOFLAGS -u GOPROXY .github/scripts/sdk-docs.sh'

if [[ -e $logs/failed ]]; then
  echo "check-push: failed" >&2
  exit 1
fi
echo "check-push: everything passed"
