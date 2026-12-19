# Plan: herdsman CLI, web app and landing page

Status: delivered baseline on `v0.7.0-rc.1` (`9e60fd6`, tagged as a pre-release on 2026-12-17; `v1.0.0` is not yet tagged). PR 1 (`herdsman` CLI, releases and `herdsman web`) and PR 3 (the script port into binary subcommands) shipped through `v0.6.0`, and the `herdsman daemon` on SQLite with the SDK landed on `main`. This plan began as a draft on 2026-10-24; its PR 2 `site/` landing page and hand-written no-framework frontend were superseded, the app is now Reactre TSX, and the docs page is at `/docs/`. Superseded items and draft deviations are marked below, and open release items are listed under Open release items.

## Goal

Ship one `herdsman` binary through GitHub releases. It carries every herdsman command, including a new `herdsman web` that opens a light and dark web app on localhost, where you watch and operate every agent of a route directly. A static docs page at `/docs/` explains the project. Users download one binary and install nothing else: no Node, Bun, Python or Go at run time.

## Decisions

| Topic | Decision |
| --- | --- |
| Control | Full direct control from the browser: prompt any agent, send keys, start and delete panes and agents, rename and split panes |
| Layout | Same repo. `cmd/` and `internal/` hold the Go CLI, `sdk/` the Go and TypeScript SDK, `web/` the app's TypeScript and docs page (`web/docs/index.html`). The draft's `site/` landing page was superseded by the `/docs/` page. `skills/` stays installable with `gh skill install` |
| Binary | Go, one static binary per OS and architecture. The built web app is embedded with `embed.FS`. goreleaser publishes the GitHub releases |
| Frontend | Delivered as Reactre TSX components with signals (`@reactre/core`), vendored as the `web/vendor/reactre` submodule pinned to v0.0.4 (`web/README.md:1-46`). No npm manifest and no `node_modules`. Bun 1.4.4 or later compiles TSX and bundles the app through `web/build.ts` (`make web`); `make web-check` runs `bun fmt --check`, `bun check` and tests. Bun is a build-time tool only. The draft's hand-written `h()` helper and signal store were superseded |
| Access | Binds to `127.0.0.1` by default, with a random token per run and a paired device secret; `--host` is an explicit opt-in for one LAN or Tailscale address (`cmd/herdsman/cmd_web.go:29-44,80-83`, `internal/web/server.go:117-124`) |
| Scripts | All bash scripts move into CLI subcommands in a stack of five pull requests; the last one deletes the scripts. Bash defects are fixed in Go, not ported. Done through `v0.6.0`; `skills/herdsman/scripts/` is deleted |
| PRs | 1) CLI skeleton, releases and `herdsman web`: done. 2) Landing page: superseded by the `/docs/` page. 3) Port every script: done. Next: the `herdsman daemon` on SQLite storage: landed on `main`, tagged pre-release `v0.7.0-rc.1` |
| Release | `v0.1.0` and `v0.2.0` shipped PR 1. PR 3, the script port, shipped through `v0.6.0`. The `herdsman daemon` on SQLite and the SDK landed on `main`; pre-release `v0.7.0-rc.1` is tagged (`9e60fd6`). `v1.0.0` is not yet tagged and its release notes remain open |
| Homebrew | goreleaser publishes the Homebrew cask to `arafathusayn/homebrew-tap` (`.goreleaser.yaml:1-3,151-161`); publication remains to verify |
| Agents | Agent-type agnostic: no harness-specific UI. Starting an agent takes any `kind` and command line. PR 1 operated existing routes only; the delivered app also creates routes and starts agents (`internal/web/server.go:187`, `web/src/views/agent.tsx:716-766`) |
| Machines | The local herdr session only |

## How it talks to herdr

herdr already has a socket API (`herdr api schema --json`, protocol 22 on herdr 0.9.4). It sends newline-delimited JSON requests and responses over `~/.config/herdr/herdr.sock` and has:

- `session.snapshot`: every workspace, tab, pane and agent, with its status, folder and title.
- `events.subscribe`: `pane.agent_status_changed`, `pane.created`, `pane.closed`, `pane.exited`, `tab.*`, `workspace.*`, `pane.output_matched` and more.
- Writes: `agent.start`, `agent.prompt`, `agent.send_keys`, `pane.split`, `pane.close`, `pane.rename`, `tab.create`, `tab.focus` and the rest.

The Go side talks to this socket directly rather than running `herdr` subprocesses. At startup `Client.Check` pings the server and refuses any protocol other than 22 with an error naming both versions (`internal/herdr/client.go:46-49,196-205`). The draft's named `endpoint_compatible` and `private_protocol` fields are not used. Because the protocol is private and can change with herdr releases, the CI herdr pin and recorded-event contract remain open (see Open release items).

```mermaid
%%{init: {"theme": "base"}}%%
flowchart LR
    B["Browser (Reactre app)"]:::ui -- "SSE: snapshot + events" --> S
    B -- "POST /api/actions (bearer secret)" --> S
    S["herdsman web (Go)"]:::go -- "events.subscribe / snapshot" --> H
    S -- "one mutation at a time" --> H
    S -- "reads route files" --> R
    S -- "appends web: lines" --> R
    H["herdr socket"]:::herdr
    R[".herdsman/route/00-route.md, reports/"]:::files
    classDef ui fill:#e0ecff,stroke:#3b6fd8,color:#0b1a33
    classDef go fill:#e3f6ec,stroke:#2f9e62,color:#0b2a18
    classDef herdr fill:#fff1d6,stroke:#c98a12,color:#2e1f00
    classDef files fill:#f1e6ff,stroke:#8a4fd8,color:#1f0b33
    linkStyle default stroke:#555
```

The browser gets live state over one SSE stream and sends every action as a POST. The Go server is the only process that touches herdr, and it writes each human action into the route log.

## PR 1: CLI skeleton, releases and `herdsman web`

### CLI

- `herdsman version`, `herdsman help` and `herdsman web` (`cmd/herdsman/cmd_web.go:31-44` lists `--host`, `--port`, `--no-qr`, `--open`, `--session`, `--inbox`, `--client`, `--public-url`, repeated `--route` and repeated `--allow-host`).
- Go standard library first. Each extra module must earn its place. Markdown was expected to need a server-side library such as Goldmark, but it is parsed and rendered in the browser (`web/src/markdown.tsx:1-80`), and `go.mod` has no goldmark module; SQLite (`github.com/mattn/go-sqlite3`, vendored) serves the daemon.
- Layout: `cmd/herdsman/main.go`, `internal/herdr` (socket client and types), `internal/route` (finds and parses route folders), `internal/web` (HTTP server, SSE, action queue, embedded `dist/`). The daemon and SDK add `internal/daemon` and `sdk/`.

### Server

- **Security.** Binds to `127.0.0.1`, and a `--host` flag needs an explicit opt-in. It prints `http://127.0.0.1:7878/#t=<token>`. The token sits in the URL fragment, so it never reaches logs, and only lets a browser ask to pair: the terminal prints a 6-digit code that the browser must send back. A paired browser gets a device secret that it sends as a bearer token; no cookies, so a request carries authority only when the app adds the header. Every request checks the `Host` header against DNS rebinding (loopback, `--host` and `--allow-host` names). Reason: pane input runs any command as the user.
- **Hosts and CORS.** The app may be hosted on its own site and reach any host across origins. The browser API (`/api/*`) answers CORS preflights for any origin, including Chrome's private network access preflight, and needs no origin check beyond the Host allow-list: without the bearer device secret a call does nothing (`internal/web/server.go:221-254`). The daemon RPC gateway additionally checks exact origins (its own host plus the hosted app origin configured at startup) and answers only on loopback (`internal/web/session.go:48-60`, `internal/web/gateway.go:46-65,81-104`). Artifact pages get no CORS grant for a real origin, only for the frame's opaque `null` origin (`internal/web/artifacts.go:660-668`). The app keeps a list of hosts with a device secret each, and a hosted link carries `#host=<url>&t=<token>`.
- **Live state.** On connect the server sends one snapshot over SSE, then forwards each herdr event as it arrives.
- **Pane view.** The socket has no raw output stream. The browser polls `GET /api/pane/{id}` for the pane it shows, about once a second (faster in the terminal view); the server reads `pane.read` (`recent-unwrapped`) and returns a SHA-256 ETag, so unchanged text gets a bodyless 304 (`internal/web/server.go:172,436-466`, `web/src/api.ts:233-247`, `web/src/views/agent.tsx:626-636`). The draft's server hash-diff push loop and 8-pane cap were not built; `maxRoutes = 8` caps route folders read on each refresh (`internal/web/hub.go:22-23,422-423`).
- **Action queue.** A single goroutine runs mutations one at a time, following herdr etiquette in [`references/herdr.md`](../skills/herdsman/references/herdr.md):
  - It records the focused tab before a start, prompt, key or zoom, and restores it with `tab.focus` as the next mutation.
  - Delete (`close`) asks for confirmation with `needs_force` for every pane, and names the orchestrator or adjutant when it is their pane (`internal/web/actions.go:395-404`, `internal/web/server.go:508-509`). The draft's `force` guard on orchestrator actions such as `esc`, beyond `close`, was not built.
  - The draft's post-prompt read-back check for `agent_prompted` was not built; a prompt is sent with `agent.prompt` and summarized in the route log (`internal/web/actions.go:350-355`).
- **Route awareness.** The server finds `.herdsman/<route>/00-route.md` from `--route` or from the agents' folders, then parses the task table, which maps agent names to task, role, branch and contract. Every web action except terminal-mode `input` keystrokes is appended to the run-state list as `- HH:MM web: <action>`, the same format as `herdsman route log`, so the orchestrator sees what the human did (`internal/web/actions.go:159-162,200-209`, `internal/route/route.go:353-365`).

### App (Reactre TSX)

Superseded: the draft's hand-written `h()` DOM helper and signal-style store of about 100 lines were replaced by Reactre TSX components with signals (`web/README.md:17-46`). Reactre is vendored as the `web/vendor/reactre` submodule (v0.0.4); there is no npm manifest or `node_modules`. `web/src/main.tsx` mounts the app, `web/build.ts` builds `index.html` and `docs/index.html` with its TSX compiler into `internal/web/dist`, and `make web` and `make web-check` run the build and checks (`web/build.ts:9-19`, `Makefile:110-130`).

- Views:
  - **Team board**: cards grouped by role or by status, switchable in the board bar (`web/src/views/team.tsx:17-67,96-137`). A card shows title, status pill, task and branch, pane id, tab and terminal title. The draft's model, time-in-state and latest report line were not built.
  - **Agent detail**: a live pane view and terminal view; a prompt box (multi-line, with Cmd/Ctrl+Enter to send); a key bar (`esc`, `enter`, `tab`, `alt+up`, `ctrl+]`, `ctrl+c`, arrows and other key names) that sends keys without per-key confirmation; and panel tools for focus, start an agent, rename, split right or down and delete pane (`web/src/views/agent.tsx:716-766,909-936,940-990`, `web/src/agent-actions.ts:6-58`). Explicit `/exit` and restart buttons were not built.
  - **Route**: tabs for Team, Checklist, Run state, Docs, Changes, Artifacts, Messages and Activity (`web/src/views/route.tsx:92-110,245-278`). The draft's route view with reports and reviews as a single timeline was replaced by these tabs; the checklist, run state, route docs, code changes, artifacts and messages each have their own tab.
  - **Activity**: events since the page opened, filtered to the route's panes and shown newest first, with no user-facing filter (`web/src/views/route.tsx:245-278`).
- Theme: CSS custom-property tokens with `prefers-color-scheme`, plus a switch for light, dark and system, stored in `localStorage` (`web/src/ui.ts:16-32`, `web/src/components/theme-switch.tsx:7-9`). The app works at phone width, for use through an SSH tunnel.
- Keyboard: `j`/`k` move between team cards, `/` focuses the prompt or the active tab's filter, and Cmd/Ctrl+K opens the command palette (`web/src/main.tsx:598-646`). The draft's `g r` chord was not built.

### Build and release

- `make web` builds `web/index.html` and `web/docs/index.html` through `web/build.ts` (Bun 1.4.4 or later with the Reactre TSX compiler) into `internal/web/dist`. `make web-check` runs format, type and test checks; `make web-e2e` runs headless Chrome checks; `make pages` copies `web/public/_headers` for the static docs site. Go checks are `go vet`, `go test` and `go build`, with `make build` and `make check` (`Makefile:110-137`).
- `dist/` is gitignored, and `.gitkeep` keeps `go:embed all:dist` compiling (`internal/web/server.go:40-41`). goreleaser's `before` hook runs `make web` (`.goreleaser.yaml:14-16`).
- Targets: darwin and linux on amd64 and arm64. Windows is skipped unless herdr supports it.
- Install: a GitHub release archive with checksums, and the Homebrew cask published to `arafathusayn/homebrew-tap` (`.goreleaser.yaml:151-161`). Publication remains to verify; the README's tap commands name `arafathusayn/tap` (`README.md:310-312`).
- Tests: Go tests use a fake herdr socket server speaking protocol 22, and `internal/herdr` tests protocol refusal (`internal/herdr/client_test.go:18-36`). The draft's CI herdr pin and recorded-schema contract test remain open (see Open release items).

### Manual test

1. Start a two-implementer route under herdr, then run `herdsman web --open`.
2. Every agent shows with its role. Status pills change within a second when an agent starts or stops working.
3. Prompt an idle implementer from the browser. The prompt arrives, your herdr focus returns to the tab you were on, and `00-route.md` gets a `web:` line.
4. Toggle light, dark and system, and narrow the window to 375 px.
5. A request without the device secret gets 401; a request for another `Host` gets 403.
6. Serve `internal/web/dist` from another origin, open the printed hosted link, pair, and use the app; add a second host from the Hosts dialog.
7. Artifacts lists the HTML pages in the route's workspace folders and shows one; Messages shows the adjutant's channel when `--inbox` names it.

## PR 2: Landing page (`site/`), replaced by the docs page at `/docs/`

Superseded: no `site/` directory exists on `v0.7.0-rc.1`. The docs page is static HTML at `web/docs/index.html` with interactive controls authored in Reactre TSX (`web/src/docs.tsx:1-60,72-135`). `make web` builds both `index.html` and `docs/index.html` into `internal/web/dist` (`web/build.ts:9-19`), and `make pages` copies `web/public/_headers` for the static site (`Makefile:118-120`). The server serves the `docs` folder with a trailing-slash redirect (`internal/web/server.go:518-536`).

Original draft rationale, superseded:

- Static HTML and CSS, plus a little TypeScript compiled by `bun build`. Deployed to GitHub Pages by an Actions workflow on changes to `site/`.
- Sections: hero ("Run a whole team of coding agents from one conversation"), the team (four roles), how a route runs (the six steps as a diagram), a screenshot of the web app in light and dark, install (`brew` or a release download, then `herdsman web`), and links to the README and the skill.
- It shares the web app's design tokens (`web/styles/tokens.css`), so the page and the product look like one system. It works in light and dark, with no tracking and no external scripts.

## PR 3: Port every script into the CLI (before `v1.0.0`)

Done through `v0.6.0` in a stack of five pull requests, in this order: the core commands (status, route check and log, run-check, wait, watch, transcript-audit, approval-gate), the checkpointer, the message channel, the tools (`herdsman doctor`, `herdsman review start` and a leaner `herdsman web`), and last the switch of the skill, README, docs page and CI to the binary, which deletes the scripts. The skill names binary subcommands only and needs no bash, jq or nc of its own (`skills/herdsman/SKILL.md:26`); `skills/herdsman/scripts/` is deleted.

| Script | Subcommand |
| --- | --- |
| `agent-status.sh` | `herdsman status` |
| `checkpointer.sh`, `checkpointer-guard.sh` | `herdsman checkpointer [--once\|--probe]`, `herdsman checkpointer guard` |
| `route-check.sh` | `herdsman route check <folder> [plan\|launch\|close]` |
| `route-log.sh` | `herdsman route log <00-route.md> "<text>"` |
| `run-check.sh` | `herdsman run-check <command>`, `herdsman run-check --publish <hours>` |
| `wait-event.sh` | `herdsman wait` |
| `watch-implementers.sh`, `watch-prs.sh`, `watch-reviewer.sh` | `herdsman watch implementers\|prs\|reviewer` |
| `transcript-audit.sh`, `approval-gate.sh` | `herdsman transcript-audit`, `herdsman approval-gate` |
| `messages/*.sh` | `herdsman message <action>` and `herdsman message register\|courier\|card-watch\|resume-goal\|authority\|leak-gate` |

- Behavior parity first, for valid input. A script behavior that is a defect (an error on the wrong path, an ignored failure, a race, an unbounded wait) is fixed in Go with a test, not ported. Every case of the shell suites becomes a Go table test, with the fake `herdr` (as a fake socket) and the fake `gh` (still on `PATH`, because `watch-prs` keeps running `gh`).
- Update `SKILL.md` and every reference that names a script. The README documents the binary under Web app (`README.md:305-318`) but its Install steps (`README.md:125-163`) still omit a binary step. The skill's start gate still checks only `HERDR_ENV=1` and then runs `herdsman doctor` (`skills/herdsman/SKILL.md:112-118`); adding `herdsman version` remains open.
- `run-check`: the route folder keeps a small `run-check.sh` wrapper that sets the route's limits and runs `exec herdsman run-check "$@"` (`skills/herdsman/references/shared-environment.md:15-20`). The binary must sit on a `PATH` that every harness sandbox can run; the shared-environment reference documents that wrapper for Codex and Claude Code sandboxes.
- Long-running commands (`web`, `wait`, `watch`, `run-check --publish`, the checkpointer loop, the message waiter and services, the daemon) idle near zero CPU and keep memory flat: they wait on Herdr socket events instead of polling, bound their reads and prune what they remember. Bounded-cache and idle tests exist (`internal/web/hub_idle_test.go`, `internal/web/diff_cache_measure_test.go`); measured long-run resource limits on the built binary remain open (see Open release items).
- Done: `skills/herdsman/scripts/` was deleted in the last pull request of the stack after every case ran in Go; the directory does not exist on `v0.7.0-rc.1`.

## Risks

- **Private herdr protocol.** A herdr update can break the bridge. Mitigation: `Client.Check` refuses any protocol other than 22 at startup and names both versions (`internal/herdr/client.go:196-205`). The draft's pinned CI version and recorded-event contract remain open (see Open release items).
- **Direct control bypasses the orchestrator's judgment.** The route log line keeps it informed (`internal/web/actions.go:205-208`), but it does not stop a human and the orchestrator from prompting the same agent at once. The draft's optional "orchestrator paused" banner, set when the orchestrator's pane is idle, was not built.
- **Unauthenticated localhost exposure.** Covered by the pairing token and bearer device secret with no cookies (`internal/web/server.go:152-162,264-276`), the Host allow-list against DNS rebinding (`internal/web/server.go:221-237`), and the loopback bind by default (`--host` is an explicit opt-in). The API answers CORS preflights and Chrome's private network access preflight because every call needs the header secret (`internal/web/server.go:238-254`); the daemon gateway checks exact origins (`internal/web/session.go:48-60`) and answers only on loopback (`internal/web/gateway.go:46-50,81-104`); artifact pages restrict CORS to the frame's opaque `null` origin (`internal/web/artifacts.go:660-668`).
- **Polling cost.** The browser polls `GET /api/pane/{id}` for the pane it shows, with a SHA-256 ETag so unchanged text returns 304 (`internal/web/server.go:436-466`, `web/src/api.ts:233-247`). The draft's server push loop and 8-pane cap were not built; `maxRoutes = 8` bounds route folders read per refresh (`internal/web/hub.go:22-23,422-423`).

## Open release items

- `v1.0.0` tag and release notes: pre-release `v0.7.0-rc.1` is tagged (`9e60fd6`); `v1.0.0` is not yet tagged.
- `herdsman version` in the skill start gate: `skills/herdsman/SKILL.md:112-118` checks only `HERDR_ENV=1` and runs `herdsman doctor`.
- Measured long-run resource limits on the built binary: bounded caches and idle tests exist (`internal/web/hub_idle_test.go`, `internal/web/diff_cache_measure_test.go`), but measured long-run limits remain to record.
- CI herdr pin and recorded-event contract test: no herdr pin appears in `.github/workflows/`, and the recorded-schema contract remains open.
- Homebrew publication verification: `.goreleaser.yaml:151-161` targets `arafathusayn/homebrew-tap`; publication and the README tap name (`arafathusayn/tap`, `README.md:310-312`) remain to verify.

## Answered questions

1. Homebrew: goreleaser publishes the Homebrew cask to `arafathusayn/homebrew-tap` (`.goreleaser.yaml:151-161`). Publication remains to verify (see Open release items).
2. New routes: the delivered app creates routes (`POST /api/routes`, `internal/web/server.go:187`) and starts agents, and is agent-type agnostic.
3. Machines: the local session only.
4. Landing page domain: the PR 2 landing page was superseded by the docs page at `/docs/`; no separate landing page domain was chosen.
