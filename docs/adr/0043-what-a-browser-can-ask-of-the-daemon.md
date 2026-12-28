# 0043: What a browser can ask of the daemon

Status: accepted; amends 0037

## Context

`herdsman web` passes the RPCs of a paired browser on to the daemon. It passed on all of them, and the daemon refused a browser only a few, while the app needs only a few. A paired browser could start a route with a command of its choice, change a setting that names a program, or change where usage is reported. The app says that a browser cannot start a route, and record 0039 makes the terminals of herdr-core read-only in it. A fault in the app's code, or a hostile copy of it, would have been enough to run a program.

Asking for a yes at the terminal is the rule for such decisions, and a browser is no terminal. What 1.0.0 leaves open cannot be closed in 1.x.

## Decision

The daemon has a list of the methods that a paired browser can call, and refuses every other one. The list has what the web app uses: the lists of projects, tasks, routes, executions, resources and suggestions, the record of a project, a task or a suggestion, and the submit of a line to an agent, which has its own check of the person. `RouteService.Up` answers a browser only for a dry run. In `RouteService.Up` and `ProjectService.Create` a browser can set only the fields that the app sets: it cannot name a configuration file or a server for a preview, or a folder for a new project.

The list is in the daemon and not in the web server, beside the methods themselves. A new method is closed to browsers until somebody adds it.

## Consequences

The promise of record 0037 for the RPCs under `/rpc/` covers these methods. One more can be opened in any release. A client that is no browser, on the daemon's socket, can call what it could before.

With the Herdr TUI, a paired browser can still type into a terminal through the app's internal API. That is what this app is for there, and only pairing protects it.
