# Threat model

herdsman runs coding agents on a developer's machine, with that developer's privileges. It defends the machine's owner from other local users, from web pages in the owner's browser, and from data that agents and remote services hand it. It does not defend against code running as the owner, which can already do anything herdsman can.

Review this file in the yearly routine (`MAINTAINING.md`), and whenever a new input is added.

## Inputs today

| Input | From | Handling | Where |
| --- | --- | --- | --- |
| Daemon requests | A process on the Unix socket | Socket only; the peer's credentials are checked | `internal/daemon` |
| Web API and page requests | A browser, over TCP on the host `herdsman web` binds | Pairing code and token | `internal/web` |
| Messages between agents | Files in a route's inbox | A pair must be approved before messages flow; content is data, never a command | `internal/message`, `internal/inbox` |
| Route folders | Files agents can write | Parsed as data | `internal/route`, `internal/routedb` |
| Agent and terminal output | Harnesses through Herdr, or through herdr-core's read on that backend | Displayed or matched as text; a side-agent card is relayed to the adjutant as data through the approved pair's channel; nothing is typed or answered | `internal/herdr`, `internal/watch`, `internal/daemon` |
| Another execution's screen text on herdr-core | The runtime's read | Read by the daemon's card watch and shown to a person; never served as an MCP tool, since it can hold task content the pair channel does not carry | `internal/daemon`, `internal/mcp` |
| Harness session files | Claude Code's projects folder and Codex's sessions folder, writable by any process of the user | Read only under those two folders, never through a link out of them, within size bounds; a session counts only when its recorded folder is the execution's, it was written since registration and no other execution holds it; when two qualify, only a notice id of the execution settles it, otherwise nothing is recorded. The id is evidence for transcripts, never identity | `internal/runtime` |
| Output of `git`, `gh` and other programs | Subprocesses | Parsed as text | Callers of each program |
| Dependencies at build time | Upstream releases | Pinned copies, offline release build, daily advisories | `third_party/`, `vendor/`, `MAINTAINING.md` |
| CI actions | GitHub Actions | New or changed actions are pinned to a commit | `.github/workflows/` |
| Terminal status on herdr-core (OSC 7501) | Any program in a core terminal | Can block a send; never permits one alone and never proves identity | `internal/runtime` |
| The herdr-core API | Any process of the same user | Not a boundary: labels, names and addresses prove nothing; registration and process evidence do | `internal/hc`, `internal/runtime` |
| herdr-core state on disk | herdr-core, in plain text | Holds each terminal's launch environment, screens and history; herdsman puts no secret in a launch environment, label, argument or title | `internal/launch` |
| Other agents on a shared core | The user's other work | Outside a route's inventory by default; a fault under the restricted profile, which needs a core of its own | `internal/runtime` |
| Worker socket requests | Commands of a managed agent, sandboxed or not | Serves only the calling execution's notice calls, identified by its process; own request and wait limits | `internal/daemon`, `internal/notice` |
| Restricted Codex configuration | User and project configuration layers | A fresh permission profile prevents inherited grants; resolved diagnostics must prove the selected profile, restricted filesystem and network proxy before registration; only the exact worker socket is allowed | `internal/profile`, `internal/launch` |
| Codex queue wakes | The notice outbox | A fixed line only, with process, endpoint, version and notice-backed conversation provenance checked before writing; uncertain calls are never replayed | `internal/notice`, `internal/runtime/core` |
| Optional TUI mirror | A separate Herdr server | Immutable terminal mapping and foreground evidence; expiring display metadata and daemon lease; no lifecycle override, native conversation identity or authority over core dispatch | `internal/coreview` |
| A person's typed submit | `herdsman runtime submit` over the main socket | Needs the person's confirmation; refused when the caller's process descends from an execution; one outstanding per execution; sent once with `if` and force off, never retried; the text is never stored | `internal/daemon`, `internal/runtime` |
| Final-report notices | The daemon's stop operation | Fixed text, one per execution, only while the route is stopping; no API call issues one | `internal/notice` |
| Launch environment before registration | An authenticated launch wrapper | Granted secrets reach the prelude and the harness only; authentication gives no standing as an agent | `internal/launch` |
| Terminals a member starts on core | A managed agent | Classified by evidence; an agent that reports nothing and carries no known harness name is not recognised | `internal/runtime` |
| Recovery shells | herdr-core, after a lost program | May be a person's shell by then; never stopped unless a person names it | `internal/runtime`, `internal/ledger` |
| Configuration files in TOML, YAML, JSON or the binary form | The user's folder, a file in the repository or in the folder beside it, or a file that a person names with `-c` or `HERDSMAN_CONFIG` | TOML and YAML are bounded in size and nesting; YAML anchors, aliases and tags are refused, and so is a key that a text file states twice. An unknown key stops the command in `[policy]`, `[launch]`, `[runtime]` and `[usage]`, and is a warning elsewhere. A project's file can only tighten a `[policy]` value that the user set. A message generator, a herdr-core program or an app that a file inside a repository names is not run, unless a person named that file. `[launch]` is read only from the file that a person names for `up` | `sdk/config`, `internal/repoconfig`, `internal/daemon`, `internal/runtime/coreconfig` |
| A repository's own configuration file | Whoever can change the repository | It cannot name the core, the app or their programs; where worktrees go and which ignored files they get counts only after a person approved those exact values ([ADR 0036](adr/0036-what-a-repository-s-own-file-may-choose.md)); its `[policy]` can only tighten the user's | `internal/runtime/coreconfig`, `internal/daemon`, `sdk/config` |
| The `[usage]` settings, such as the address that usage is reported to | The user's own configuration file, or a file outside every checkout that a person names with `-c` or `HERDSMAN_CONFIG` | Off unless set, and nothing uses them yet. A file inside a checkout, a file found beside a repository, `[projects]`, a variable and a flag cannot set any of these keys, and no approval allows it ([ADR 0038](adr/0038-usage-reports-go-only-where-the-owner-says.md)). An unknown key stops the command. A key named like a secret and an address with a user name, password or query are refused without showing the value | `sdk/config` |
| Project hooks, `setup.install` and automations | Configuration files, a repository's own included | Run as the user, without a sandbox, and only after its exact text was approved; a changed command needs a new approval. An approval takes a typed yes at a terminal. One that a preview of 0.7.0 recorded stays valid, and the previews did not ask. No API call, MCP tool or web page approves one, and `config set` cannot write the approvals. The same holds for an install command that herdsman works out from the project's own files. An approval is for a command's text and not for the code it runs, so in a worktree that `herdsman new --from pr:<n>` or `herdsman go pr:<n>` made, herdsman runs no install and no hook by itself when it makes, enters, tears down or cleans it, approved or not, and copies no private file there. A person who read the pull request runs them there with `herdsman hook`. What someone does there on purpose is theirs: `herdsman commit` runs its approved hooks, and an agent named with `--agent` starts | `internal/hooks`, `internal/automations`, `internal/approvals`, `internal/daemon` |
| RPC bodies | A process on the daemon's socket, or a paired browser through `herdsman web` | At most 160 KiB on the daemon's sockets; a compressed body is refused. The web server passes a browser's call on only when it arrived over loopback without a proxy, from a paired browser and an allowed origin | `sdk/rpc`, `internal/daemon`, `internal/web` |
| WebSocket frames of the event stream | The same callers | At most 64 KiB and 1,024 fragments in one message of a client, and a limit on the open streams. The rules for a browser are those of its calls, checked before the upgrade | `sdk/events`, `sdk/internal/ws`, `internal/daemon`, `internal/web` |
| Remote `suggest` catalogs | Git repositories added as a source, by a person or by any caller of the daemon | Pinned to a full commit id, and fetched only when a source is added or an update is looked at. Entries are read as Git objects: nothing is checked out, links are not followed, and the number and the size of the entries are bounded. A recipe runs only from `suggest apply --run` on a terminal, after its checksum was approved, and never through the daemon | `internal/suggest`, `internal/daemon` |
| MCP tool calls | An agent, on the standard input of `herdsman mcp` | A tool is one method of the daemon, with the daemon's own checks. Decisions that belong to a person have no tool, such as approving a pair, changing the configuration, exporting the account or typing into a terminal. The commands that start, pause, resume, stop or delete a route answer a dry run only. The deny list is read again for each call, and every call is refused while it cannot be read. A message is at most 4 MiB, and at most eight calls run at a time | `internal/mcp`, `cmd/herdsman` |

## Inputs still to come

Plugins as processes. herdsman runs none: the daemon does not serve `PluginService`, and `herdsman plugin` refuses every verb. Only the contract and its Go package exist; see [plugins](plugins.md). The guard is recorded here by the change that starts to run them. The rules are in the Longevity and Guardrails records under `docs/adr/`.

## Rules

- herdsman sends nothing about its use unless the machine's owner configures an address for it, and never sends anything to its authors.
- herdsman never asks for more privileges than the user has, and never applies an update on its own.
- A remote catalog can run nothing until someone approves it.
- A binding of the web server beyond localhost is the owner's explicit choice, and the pairing token is then the only barrier.

## Out of scope

- Code running as the same user, including the agents themselves when they are given full access. Such a program can imitate a terminal and type the yes of an approval, or edit the file of approvals or the user's own configuration. The terminal question stops scripts and agents that follow the rules, not malware.
- A compromised operating system, toolchain or GitHub account.
- Windows, which herdsman does not support.
