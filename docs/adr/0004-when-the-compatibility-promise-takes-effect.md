# 0004: When the compatibility promise takes effect

Status: accepted; the web API's part amended by 0037

## Context

Early interfaces were experimental, and freezing them would leave two APIs for good.

## Decision

The promise applies in full from 1.0.0. Interfaces carried into that release count from the 0.x version that introduced them. The daemon's early socket routes are an exception: they get replaced before the tag, as SemVer permits below 1.0. The web app's HTTP API is internal and is not covered at all ([0037](0037-the-web-app-s-http-api-is-internal.md)).

There is one more exception, for data that a start would convert for good. `herdsman up` and `herdsman eval run` started the daemon by themselves whatever data was there. They now do so only when the data is surely of the same version, or when there is none, and only through a service that surely runs this program in this folder. Else they start nothing, say what to do next, and end with 1, also in a script. A refusal costs one typed command, and a wrong start cannot be taken back. A start that a person names, such as `herdsman daemon start`, goes on as before.

## Consequences

Nobody has to maintain a legacy API beside its replacement.
