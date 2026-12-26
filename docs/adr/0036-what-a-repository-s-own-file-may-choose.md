# 0036: What a repository's own file may choose

Status: accepted

## Context

A configuration file inside a repository comes with whatever was cloned or pulled, and a pull can change it. Some of its keys decide where herdsman writes, which ignored files it copies into a new worktree, such as one with secrets, and which core an agent is started on.

## Decision

Such a file cannot set `runtime.core.binary`, `runtime.core.socket`, `runtime.core.session`, `runtime.app.binary` or `runtime.app.home`. A new start stops and names the key.

Its `worktree.path`, `setup.env` and `setup.share` count after a person approved those exact values for that repository. The approval is the one of [hooks](0023-project-commands-around-the-lifecycle.md), in the same file: `herdsman hook setup --approve` shows the values and takes a typed yes at a terminal. Until then a command that would make a worktree with them stops before it creates anything, shows them and names that command. Another value asks again.

A file counts as the repository's own when it, or what a link there leads to, lies in any checkout. The user's file with its `[projects]`, a file beside the repository, and one named with `-c` or `HERDSMAN_CONFIG` need no approval. Neither does a value that herdsman uses by itself, such as the default path.

## Consequences

A repository that sets these values works again after one approval on each machine. A route that exists goes on with the core and the app that its start recorded, and `herdsman runtime doctor` names what it leaves out. A worktree that exists can be listed, stopped, cleaned and restored without an approval.

The user's file ranks below the repository's, so a value set there counts only once the repository's file no longer sets it. Names of branches, ports and the socket of the optional TUI view need no approval. A program that runs as the user can still imitate a terminal or edit the user's files.
