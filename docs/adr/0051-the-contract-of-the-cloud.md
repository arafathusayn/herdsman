# 0051: The contract of the Cloud

Status: accepted

## Context

The daemon, the command line, web pages and other people's programs will all call a Cloud, over networks that lose answers. The stable contracts may never lose a field, and nobody has used this one yet.

## Decision

**It is a beta with a baseline of its own.** The package is `herdsman.cloud.v1beta1`, unary, on the binding that every herdsman service uses. `proto/beta.binpb` holds it apart from the stable baseline. A breaking change fails the check until somebody writes that file anew, so it can happen, and not by accident.

**The rules are for all calls.** They stand in the contract's README, and tests read the descriptors for their shape: an `operation_id` on every change, pages with a limit, times in milliseconds, and secrets only where somebody signs in. "Does not exist" and "not yours" are one failure.

**Each call names its right.** `internal/cloud/surface/rpc` has the table from call to action. A guard test holds it against the contract and against the table of rights, and a call without an entry fails it. A change is one action, so there is no "set role" and no call that changes a role on the way.

**The Go client carries the difficult part.** `sdk/cloud` renews the access token a minute before it ends, once for all calls that wait, and finishes a renewal although its caller gave up. It sends the same bytes again after a trouble that can pass, so the id stays. A request with a token that works once is repeated only when nobody can have used it. Where the session is kept is a port with two methods.

**Secrets are marked in the contract** with `debug_redact`. `fmt` and `slog` leave them out in Go.

## What lost

- **An operation id at the sign-in.** To answer a repeat, the Cloud would have to store tokens in plain text.
- **Different answers for "not there" and "not yours".** They help an honest person a little, and somebody who guesses ids a lot.
- **`google.protobuf.Timestamp`.** The other contracts have numbers, and the clock of a project record needs a rule for rounding.
- **The stable baseline from the start.** Every early mistake would stay for good.

## Consequences

A client that loses the answer to a renewal has to sign in again.

The generated `String` method still prints secrets, and so does JSON. Only `fmt` and `slog` are closed.

`herdsman spec` prints the stable contracts and not this one.
