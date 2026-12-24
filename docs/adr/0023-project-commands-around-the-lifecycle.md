# 0023: Project commands around the lifecycle

Status: accepted

## Context

Projects need their own steps when a task starts, lands or ends.

## Decision

A project may run commands before or after each lifecycle verb, each time-limited and logged per task. No hook runs until its command text is approved.

## Consequences

Editing an approved hook means approving it again. The approval is a command, `herdsman hook <type> --approve`, that any program running as the user can give, so it does not prove that a person read the text.
