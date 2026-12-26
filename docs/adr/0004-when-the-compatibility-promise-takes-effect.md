# 0004: When the compatibility promise takes effect

Status: accepted; the web API's part amended by 0037

## Context

Early interfaces were experimental, and freezing them would leave two APIs for good.

## Decision

The promise applies in full from 1.0.0. Interfaces carried into that release count from the 0.x version that introduced them. The daemon's early socket routes are an exception: they get replaced before the tag, as SemVer permits below 1.0. The web app's HTTP API is internal and is not covered at all ([0037](0037-the-web-app-s-http-api-is-internal.md)).

## Consequences

Nobody has to maintain a legacy API beside its replacement.
