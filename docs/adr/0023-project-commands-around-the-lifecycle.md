# 0023: Project commands around the lifecycle

Status: accepted

## Context

Projects need their own steps when a task starts, lands or ends.

## Decision

A project may run commands before or after each lifecycle verb, each time-limited and logged per task. No hook runs until a person approved its command text. `herdsman hook <type> --approve` shows that text and takes a typed yes, and standard input and output must both be a terminal.

## Consequences

An approval that a preview of 0.7.0 recorded stays valid, although the previews did not ask at a terminal. `herdsman config approvals list` shows those of hooks and `clear` takes them back.

Editing an approved hook means approving it again. A script or an agent that runs the command without a terminal approves nothing. A program that runs as the user can still imitate a terminal or edit the file of approvals, so this stops those that follow the rules, not malware. The [automations](../experimental.md) take their approvals the same way.
