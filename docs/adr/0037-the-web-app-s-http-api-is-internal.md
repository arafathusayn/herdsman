# 0037: The web app's HTTP API is internal

Status: accepted; amends 0004 and 0014; amended by 0043

## Context

Record 0004 excepted two interfaces from the promise because they would be replaced before 1.0.0. The daemon's early socket routes were. The web app's HTTP API was not: the panes, the route folders, the diffs, the artifacts, the lists of harnesses and models, and the form that opens an orchestrator have no contract. The daemon's RPCs also answer a browser only on the same machine, while the app is used from a phone too.

A contract written only to meet a date is frozen with its mistakes. Among these would be a copy of Herdr's own session format, and calls that type into a terminal.

## Decision

The paths under `/api/` and `/artifact/` that `herdsman web` serves are internal: they connect a herdsman server with herdsman's own app. They can change or go in any release, without a deprecation, and nothing outside herdsman should call them. This is an exception to 0003, and it does not end at 1.0.0.

The promise covers the `herdsman web` command and its options, the links it prints, and the RPCs under `/rpc/`. An outside client builds on the RPCs.

Record 0014 holds for what has a contract. A part of the app moves to the SDK when its contract exists, and the list of files that may still call the internal API, in `web/src/sdk/boundary.ts`, only shrinks.

Internal does not mean that a user's host may break. The hosted app is built from `main`. It has to work with every released 1.x server, or say that the host needs a newer herdsman. `GET /api/pair` keeps its fields `status` and `revision`, because apps and commands from other releases read them.

## Consequences

The bundled app can do things that an outside client cannot do. Contracts can be designed one at a time without a new major version. Whoever built on `/api/` during 0.x has no promise and, for most of it, no replacement.
