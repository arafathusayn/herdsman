# Experimental surfaces

Most of herdsman follows the compatibility promise in [ADR 0003](adr/0003-public-interfaces-only-ever-grow.md): a released interface can gain things but cannot lose or change them. The surfaces on this page are the exceptions. They are here so they can be tried and reshaped before anyone has to depend on them. What is [internal](#internal-is-different-from-experimental) is not covered either.

| Surface | How to turn it on | Version label |
| --- | --- | --- |
| Plugin protocol and its Go package | Use the contract or `sdk/plugin` in a program of your own. herdsman does not run [plugins](plugins.md), and `herdsman plugin` refuses every verb | `herdsman-plugin/<major>`, in the handshake line |
| `herdsman eval` and its reports | `--experimental-eval` on every use | `eval/<version>`, in the `experimental` field of the JSON report |
| `[automations]` in the configuration, `herdsman daemon automations` | `experimental = true` in the section, and an approval of each action: `herdsman daemon automations approve <event>` shows it and takes a typed yes at a terminal. A program that runs as you can still imitate a terminal or edit the file of approvals | `automations/0.1.0`, on each line of the action log |
| `herdsman cloud init`, `serve`, `backup`, `restore`, `open` and `export`, the folder, the form of a backup and what it serves | Run it: `herdsman cloud init`, then `herdsman cloud serve`. No flag is needed, because nothing else starts it. People can sign in with Google, and an admin can see them, end their access and make them admins. It has projects with their members and repositories, and takes records of the work in them. It takes the usage reports of herdsman 1.0.0-rc.1 and later, and shows them to the person and to the admins. With `--terminal-client-file` it gives the secret of its Desktop client to everybody who can reach it, so that people sign in with the address alone. With `--web-client-file` people can sign in with a browser too, and use pages for people, projects and usage, each as far as their rights go. With `--mcp` a person can let an AI tool read people and projects too, at `/mcp` | `cloud/<version>`, on stderr with each run |
| Herdsman Cloud's [contract](../proto/herdsman/cloud/v1beta1/README.md), and `sdk/cloud` in the Go SDK | Use them in a program of your own. `herdsman cloud serve` answers the calls about signing in, people, projects, usage and AI tools. It answers `unimplemented` to the others | `herdsman.cloud.v1beta1`, in the name of the contract |
| [`herdsman cloud login`, `whoami` and `logout`](commands/cloud.md), and the daemon's `CloudLinkService` behind them | Sign in: `herdsman cloud login --url <url>`. No flag is needed, because until then the daemon has nothing to do with a Cloud. `login` starts the daemon when it is not running, and installs it as your service when it is not installed. It says so on stderr | `cloud-link/0.1.0`, on stderr with each run, in the `experimental` field of `whoami --json` and in the daemon's `cloud.json`. The contract is `herdsman.daemon.v1beta1` |
| [`herdsman cloud people`](commands/cloud.md), and the Cloud's `PeopleService` on the daemon's socket behind it | Sign in first. No flag is needed, because without a sign-in every call is refused on this computer | `cloud-people/0.1.0`, on stderr with each run and in the `experimental` field of `--json`. The contract is `herdsman.cloud.v1beta1` |
| [`herdsman cloud projects`, `members` and `repositories`](commands/cloud.md), and the Cloud's `ProjectService` on the daemon's socket behind them | Sign in first, as for `herdsman cloud people` | `cloud-projects/0.1.0`, on stderr with each run and in the `experimental` field of `--json`. The contract is `herdsman.cloud.v1beta1` |
| [`herdsman cloud ai-tools`](commands/cloud.md), and the Cloud's `McpClientService` on the daemon's socket behind it. It registers AI tools. Each person then lets a tool in for themselves, when the Cloud runs with `--mcp` | Sign in first, as for `herdsman cloud people` | `cloud-ai-tools/0.1.0`, on stderr with each run and in the `experimental` field of `--json`. The contract is `herdsman.cloud.v1beta1` |
| The watchdog of the long-running commands: `HERDSMAN_WATCHDOG`, `HERDSMAN_WATCHDOG_DIR`, the exit code 76, the flag files, `== watchdog` in `herdsman status`, `watchdog` in its JSON, and the `HEALTH watchdog` lines of `herdsman wait` | `HERDSMAN_WATCHDOG=warn` or `HERDSMAN_WATCHDOG=exit`, for each command that is to be watched and for each one that is to show the flags. There are budgets for macOS on Apple silicon only | `watchdog/0.1.0`, on stderr with each run of a watched command, and of `herdsman status` when there are flags to show, in the first line of each flag file and in the `experimental` field in `watchdog` of `status --json` |

## What experimental means

- **You opt in each time.** Where the table names a flag, the command stops without it, with a usage error that names it.
- **You are told.** One line on stderr per run says the surface is experimental and gives its version.
- **Anything it writes says which version wrote it,** so a later release can tell old output from new.
- **It can change incompatibly between minor releases.** No old name is kept as an alias. The release notes describe each change, and stored data gets a migration or written manual steps.
- **Nothing stable relies on it.** You can ignore this page and lose nothing.

The herdr-core backend has graduated: new installations on a Mac with Apple silicon, the platform it is supported on, select it by default. The former `[runtime.core] experimental` marker is accepted without effect. Existing installations and routes retain their recorded backend. See [ADR 0032](adr/0032-herdr-core-runs-the-agents-of-new-installations.md).

## When a surface becomes stable

It stops needing the flag, and the normal promise applies from that release on. The flag is still accepted and does nothing, so scripts that pass it keep working.

## Deprecated is different

An experimental surface can change without notice. A stable one that is replaced is deprecated instead: the old name keeps working, and `herdsman doctor` names it with its replacement and the fix. `herdsman doctor --json` gives the same in each check's `deprecation` field.

## Internal is different from experimental

An experimental surface is there for you to try. An internal one is not for you to use at all: it connects two parts of herdsman, it can change or go in any release, and the release notes need not say so.

The web app's HTTP API is internal: every path under `/api/` and `/artifact/` that `herdsman web` serves. It needs no flag, because `herdsman web` itself relies on it. See [ADR 0037](adr/0037-the-web-app-s-http-api-is-internal.md).

These are stable, and the normal promise covers them:

- the `herdsman web` command and its options;
- the links it prints;
- the RPCs under `/rpc/`, which are the same [contracts](sdk.md) that the daemon serves on its socket. `herdsman web` serves them only to a paired browser on the same machine, and only the ones that the web app needs; see [ADR 0043](adr/0043-what-a-browser-can-ask-of-the-daemon.md).
