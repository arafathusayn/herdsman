#!/usr/bin/env bash
# The external-consumer smoke test: a throwaway module outside the repository
# requires the SDK at one commit and builds, the way a third party would.
# Usage: sdk-consumer.sh <full commit id> [<clone url>]
# The clone url is where the commit was pushed, when that is a fork: Go finds a
# commit only through a branch or tag of the repository it asks.
set -euo pipefail

commit=${1:-}
source=${2:-}
if [[ ! $commit =~ ^[0-9a-f]{40}$ ]]; then
  echo "sdk-consumer: need a full commit id, got '$commit'" >&2
  exit 2
fi

module=github.com/arafathusayn/herdsman/sdk

if [[ -n $source ]]; then
  if [[ ! $source =~ ^https://github\.com/[A-Za-z0-9._-]+/[A-Za-z0-9._-]+$ ]]; then
    echo "sdk-consumer: not a GitHub clone url: '$source'" >&2
    exit 2
  fi
  # Only this run's git calls see the redirect.
  export GIT_CONFIG_COUNT=1
  export GIT_CONFIG_KEY_0="url.$source.insteadOf"
  export GIT_CONFIG_VALUE_0=https://github.com/arafathusayn/herdsman
fi

# Refuse, never clear: an inherited -mod=vendor would turn this independence
# test into a vendored build, so its arrival is the failure to report.
inherited=$(go env GOFLAGS)
if [[ -n $inherited ]]; then
  echo "sdk-consumer: GOFLAGS must be empty, got '$inherited'" >&2
  exit 1
fi

# GOSUMDB is off because a commit under test is not a release: looking it up
# would wait on, and permanently record it in, the public checksum database.
export GOWORK=off GOPROXY=direct GOSUMDB=off

work=$(mktemp -d)
trap 'chmod -R u+w "$work"; rm -rf "$work"' EXIT
cd "$work"

go mod init example.com/sdk-consumer
cat >main.go <<EOF
package main

import (
	"fmt"

	"$module/client"
	"$module/version"
)

// The client pulls in the generated services and the wire binding, so this
// fails when any of them cannot build outside the repository.
var _ client.Options

func main() { fmt.Println(version.Version) }
EOF

# Naming the packages records the sums of what they import.
go get "$module/version@$commit" "$module/client@$commit"
go build -o consumer .
# The rest of the module, for a consumer that uses another package of it.
go get "$module/...@$commit"
go build "$module/..."

resolved=$(go list -m -f '{{.Version}}' "$module")
if ! go mod download -json "$module@$resolved" | grep -q "\"Hash\": \"$commit\""; then
  echo "sdk-consumer: $resolved is not commit $commit" >&2
  exit 1
fi

printed=$(./consumer)
if [[ -z $printed ]]; then
  echo "sdk-consumer: the consumer printed no version" >&2
  exit 1
fi
echo "sdk consumer ok at $commit (sdk version $printed)"
