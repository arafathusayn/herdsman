#!/usr/bin/env bash
# Passes when the workflow tests.yml has passed on main for exactly this commit,
# and waits while it still runs. A release does not repeat those tests, so a
# commit that never passed them there cannot be released.
# Usage: tested-commit.sh <commit>, with GITHUB_REPOSITORY and GH_TOKEN set.
# TESTED_PAUSE is the number of seconds between two looks.
set -euo pipefail

commit=${1:?usage: tested-commit.sh <commit>}
query="repos/${GITHUB_REPOSITORY:?}/actions/workflows/tests.yml/runs?event=push&branch=main&head_sha=$commit"
pause=${TESTED_PAUSE:-30}

missing=0
broken=0
for _ in $(seq 120); do
  # The newest run counts; a rerun keeps its place and changes its conclusion.
  if ! run=$(gh api "$query" --jq '.workflow_runs | max_by(.run_number) // empty | "\(.head_sha) \(.head_branch) \(.status) \(.conclusion) \(.html_url)"'); then
    broken=$((broken + 1))
    if ((broken == 5)); then
      echo "tested-commit: GitHub does not say whether $commit was tested" >&2
      exit 1
    fi
    sleep "$pause"
    continue
  fi
  broken=0
  read -r sha branch status conclusion url <<<"$run" || true
  [ -z "$status" ] || missing=0
  case "$status" in
    completed)
      if [ "$sha" = "$commit" ] && [ "$branch" = main ] && [ "$conclusion" = success ]; then
        echo "tested-commit: $commit passed on main: $url"
        exit 0
      fi
      echo "tested-commit: the tests of $commit on main ended with: $conclusion ($url). Rerun what failed there, then this job." >&2
      exit 1
      ;;
    "")
      # A run shows up some seconds after its push.
      missing=$((missing + 1))
      if ((missing == 5)); then
        echo "tested-commit: main has no test run for $commit. Tag a commit that was pushed to main as its head." >&2
        exit 1
      fi
      ;;
    *) echo "tested-commit: $status: $url" ;;
  esac
  sleep "$pause"
done
echo "tested-commit: the tests of $commit did not end in time" >&2
exit 1
