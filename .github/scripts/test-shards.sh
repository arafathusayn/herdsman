#!/usr/bin/env bash
# Runs the tests of slow packages with the race detector, split over several
# processes. Their tests replace variables of the package, so they cannot share
# one process with t.Parallel; each process here has the variables to itself.
# Fails when a test fails, and when a test of the package did not run.
# Usage: test-shards.sh <package directory>...
# TEST_JOBS processes run at a time (one for each processor); TEST_SHARDS is the
# number of processes that a package is split over.
set -euo pipefail
mark=$'\026'

if [[ ${1:-} == --shard ]]; then
  # One process: --shard <work folder> <package> <name of the list of its tests>
  work=$2 package=$3 list=$4
  name=${list##*/}
  log=$list.log
  begin=$SECONDS
  code=0
  # paniconexit0 is what go test passes too: os.Exit(0) in a test is a failure.
  (cd "$package" && exec "$work/${package//\//_}.test" -test.v=test2json -test.paniconexit0 \
    -test.timeout=30m -test.run "^($(paste -sd '|' - <"$list"))\$") >"$log" 2>&1 </dev/null || code=$?
  # The framework marks its own lines with a SYN byte, wherever they begin, so
  # what a test prints is not taken for a result. Subtests have a slash.
  results() { LC_ALL=C grep -aoE "$mark--- ($1): [^ /]+ \(" "$log" | awk '{ print $3 }' | LC_ALL=C sort; }
  results 'PASS|SKIP' >"$list.done" || true
  missing=$(LC_ALL=C sort "$list" | LC_ALL=C comm -3 - "$list.done" | tr -d '\t')
  skipped=$(results SKIP | tr '\n' ' ') || true
  if [[ $code == 0 && -z $missing ]]; then
    echo "ok    $package $name: $(wc -l <"$list" | tr -d ' ') tests, $((SECONDS - begin)) s${skipped:+, skipped: $skipped}"
    exit 0
  fi
  # One write, so that the output of two processes does not mix.
  echo "FAIL  $package $name (exit $code)${missing:+, not passed once: $(tr '\n' ' ' <<<"$missing")}
$(tr -d "$mark" <"$log" | LC_ALL=C grep -avE '^(=== (RUN|PAUSE|CONT|NAME)| *--- PASS)')"
  exit 1
fi

[[ $# -gt 0 ]] || { echo "usage: test-shards.sh <package directory>..." >&2; exit 2; }
jobs=${TEST_JOBS:-$(getconf _NPROCESSORS_ONLN)}
shards=${TEST_SHARDS:-8}
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

for package in "$@"; do
  key=${package//\//_}
  go test -race -c -o "$work/$key.test" "./$package"
  (cd "$package" && "$work/$key.test" -test.list '^(Test|Fuzz|Example)') >"$work/$key.all"
  [[ -s $work/$key.all ]] || { echo "test-shards: $package has no tests" >&2; exit 1; }
  # Neighbours in a file often take equally long, so they are dealt out in turn.
  awk -v out="$work/$key" -v n="$shards" '{ print > (out "." (NR - 1) % n) }' "$work/$key.all"
  for list in "$work/$key".[0-9]*; do
    printf '%s\0%s\0%s\0' "$work" "$package" "$list" >>"$work/units"
  done
done

# go test puts its own toolchain first, for tests that call go.
PATH="$(go env GOROOT)/bin:$PATH"
export PATH
# Several processes share the processors, so none of them starts a thread for each.
export GOMAXPROCS=${GOMAXPROCS:-2}
if ! xargs -0 -n 3 -P "$jobs" bash "$0" --shard <"$work/units"; then
  echo "test-shards: failed" >&2
  exit 1
fi
