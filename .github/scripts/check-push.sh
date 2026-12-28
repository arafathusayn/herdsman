#!/usr/bin/env bash
# Every check of the repository on this machine; GitHub runs none. The hook
# .githooks/pre-push runs it before a push. Parts that do not depend on each other
# run at the same time. Needs the network, make tools, Bun and Chrome, on macOS or
# Linux. It checks the system that it is on, without Docker.
# Usage: check-push.sh (make check-push)
set -uo pipefail
cd "$(dirname "$0")/../.." || exit 1

if [[ ! -e web/vendor/reactre/packages/core/src/index.ts ]]; then
  echo "check-push: run git submodule update --init web/vendor/reactre" >&2
  exit 1
fi
for tool in go bun jq curl; do
  command -v "$tool" >/dev/null || { echo "check-push: $tool is not installed" >&2; exit 1; }
done

# A test must not reach the herdr of the terminal that it is started from.
for name in $(compgen -e | grep '^HERDR_'); do unset "$name"; done

third=$((($(getconf _NPROCESSORS_ONLN) + 2) / 3))
# The output of the last run; git ignores it.
export LOGS=$PWD/.tools/check-push
mkdir -p "$LOGS" || exit 1

# The parts in the background have process groups of their own, so a stop ends them and
# what they started, and nothing else.
running=()
stop() {
  trap - INT TERM
  for pid in ${running[@]+"${running[@]}"}; do kill -TERM -- "-$pid" 2>/dev/null; done
  wait
  echo "check-push: stopped" >&2
  exit 130
}
trap stop INT TERM

fail() {
  echo "check-push: failed; the whole output is in $LOGS" >&2
  exit 1
}

# part <name> <command> runs one part, and shows its output only when it fails. A log
# that cannot be written fails it too.
part() {
  local begin=$SECONDS
  if bash -euo pipefail -c "$2" >"$LOGS/$1.log" 2>&1 </dev/null; then
    echo "ok    $1, $((SECONDS - begin)) s"
    return 0
  fi
  echo "FAIL  $1
$(tail -n 200 "$LOGS/$1.log")"
  return 1
}

modules() {
  local bad=0
  for module in check-sdk check-conformance check-sdk-ts check-web; do
    part "$module" "make $module" || bad=1
  done
  # The schema of the pinned herdr is the committed one.
  part herdr-contract 'go run ./cmd/herdr-pin fetch -out "$LOGS/herdr"
    "$LOGS/herdr" api schema --json >"$LOGS/schema.json"
    diff -u internal/herdr/testdata/herdr-schema.golden.json "$LOGS/schema.json"' || bad=1
  return $bad
}

# These change vendor/ and the built web app, which the others read.
part deps 'make deps-verify' || fail
part web-app 'make web' || fail

export GOMAXPROCS=$third
failed=0
set -m
TEST_JOBS=$third GOMAXPROCS=2 part test-slow 'make test-slow' &
running+=($!)
part test-rest 'make test-rest' &
running+=($!)
part lint 'make lint guard-report vuln release-check' &
running+=($!)
modules &
running+=($!)
set +m
# Each one is asked for, so that one which was killed counts as failed.
for pid in "${running[@]}"; do wait "$pid" || failed=1; done
running=()

# These write into docs/ and build the web app again.
part docs 'make docs; changed=$(git status --porcelain --untracked-files=all -- docs)
  [[ -z $changed ]] || { echo "$changed"; git --no-pager diff -- docs; echo "run make docs and commit the result"; exit 1; }' || failed=1
part build 'make build && ./bin/herdsman version' || failed=1
part web-e2e 'make web-e2e' || failed=1
part sdk-docs 'env -u GOFLAGS -u GOPROXY .github/scripts/sdk-docs.sh' || failed=1
# The first results come from a quiet machine; until then there is nothing to judge.
if compgen -G 'bench/worktrees/results/*.md' >/dev/null; then
  part bench-results 'make bench-results' || failed=1
fi

[[ $failed == 0 ]] || fail
echo "check-push: everything passed"
