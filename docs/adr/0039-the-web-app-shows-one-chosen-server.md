# 0039: The web app shows one chosen server

Status: accepted

## Context

`herdsman web` read its terminals from the Herdr TUI only. New installations on a Mac with Apple silicon run their agents on herdr-core (record 0032), so there the app did not start, or it did not show the agents.

Both servers can run on one machine. A silent choice can show the wrong team, and a silent change to the other server can do so later. Core also differs in what it lets a program do: anything written into its terminals looks as if a person typed it.

## Decision

At a terminal, `herdsman web` asks which server to use. It lists both, says which one runs, and puts herdr-core first where it is supported and the Herdr TUI first elsewhere. `--backend` answers the question. The web app that `herdsman up` starts gets the server and the socket that the route's start was recorded with. Without a terminal nothing is asked: `[runtime] backend` decides, then the installation default. Only the daemon knows that default, so when the setting is absent too, the command without a daemon takes the Herdr TUI, as before there was a choice, and prints a warning. A chosen server that is not running ends the command with a message that says how to start it. The app never changes to the other one.

Record 0032 allows herdr-core by explicit choice on every platform, and so does `--backend`.

Terminals on core are read-only in the app. It gets no keys, no typing, no scrolling, and no command that opens, renames or closes a terminal, and the server refuses each of them too. Text reaches core only through the daemon's confirmed submit, for agents that herdsman started, and the app offers that only while the daemon runs and the server listens on this computer alone. Core's screen text passes the same secret filter as the TUI's.

The name, the role and the route of an agent come from the daemon's records, never from a label, which any program can write. A record counts only while the terminal runs the process that registered, so a shell that takes a lost agent's place is nobody's agent. When the daemon does not answer, the terminals are still shown, and the app says what can be missing.

`internal/web` owns the interface that a server has to meet and imports no core client. Core's adapter imports that interface, and only the command joins the two.

## Consequences

A script or a service that ran `herdsman web` behaves as before where the default is the Herdr TUI, which an existing installation keeps. Where it is herdr-core, the script shows that server; `--backend herdr-tui` keeps the old one. A person gets one more question; Enter accepts the recommended server.

On core the app is a view. The daemon's submit needs an agent at `idle`, while some harnesses rest at `done`, so it refuses text after most turns until core offers a safer condition. Core sends plain text, so its screens have no colours. The form that opens an orchestrator in Herdr tabs is not offered on core; the New route page gives the `herdsman up` command instead, once the daemon has previewed the route.
