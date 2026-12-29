# 0047: What is a plugin in the Cloud

Status: accepted

## Context

Everything in Herdsman Cloud should be a plugin, so that a new task tool or another place for copies needs no change to the core. A plugin that runs as its own process is also code from somebody else, next to the data of a whole organisation.

## Decision

This is the contract for what gets built. So far there is the manifest of a task tool with the way out that uses it, and the check of Google's tokens. The common registry and the other kinds do not exist yet.

A plugin must register itself in one registry, with a manifest: its name, its version, what it can do, and the operations that it offers. The core must own the interfaces, act on what the manifest says, and never on a plugin's name. Each kind must have one set of checks that every plugin of that kind passes.

| Kind of plugin | What it is to do | What it is to get |
| --- | --- | --- |
| Surface: commands, web, MCP | Turns a request into a call, and an answer into bytes | The guard for one request, and nothing else |
| Identity provider | Says where to sign in and which claims count | Public settings, and the token to read |
| Task tool | Says which of its operations comes next, and reads the answers | A task's fields and the ids of its list. No key |
| Usage format | Turns a report into usage | The report |
| Backup target | Takes a copy away | The encrypted copy |

**All of them are compiled in.** Such a plugin is reviewed code that shares the memory of the server. The layers are kept by tests on imports, and nothing isolates it.

A task tool gives the name of an operation from its manifest and the values for it. The core has the host, adds the key and sends it, and never repeats a write. So a mistake in an adapter cannot send a key elsewhere.

**Never a plugin:** the rights and the guard, sessions, the storage, the keys, the audit, and the cleaning of text from outside. Each of these could grant itself everything. The check and the write also have to be in one transaction, which does not reach into another process.

**The option that lost:** outside programs from the start, over the contract that herdsman has for its [plugins](../plugins.md). Nobody has asked for one yet, and the contract would be fixed before a second tool has shown what it needs.

## Consequences

The Cloud starts no outside program. If one is wanted, it must not see keys, tokens, sessions, the database, the environment of the server, people's rights, the audit, or a project that it was not switched on for. The core would take the project of an answer from its own question, never from the answer. Today's plugin host lacks this for it:

- A boundary. A plugin runs as the same user as herdsman, so it can read the database file and the server's environment. It needs its own user or container.
- A place in the manifest for the data and the hosts that it wants, for a Platform Admin to approve.
- Approval on a server. Today a person approves at a terminal, by checksum.
- One folder to look in. Today the host also searches `PATH`, and passes `HOME` on.
- A refusal of a plugin with the name of a built-in. Today it replaces the built-in.
- A new start after a crash, a limit on memory and on calls at once, and a shorter limit for a call than two minutes.
- Extension points for the kinds above. The five that it has are for the program on a person's computer.

A tool that needs a second host or a connection that stays open needs another way to send, which is a change of the core.
