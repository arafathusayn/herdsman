# Platform requirements of the acceptance suite

What each platform promises to `make acceptance`. The suite reads the table below when it starts.

- `provided`: the suite probes the capability before any gate that needs it. A failed probe fails the run.
- `absent`: gates that need the capability are skipped and reported by name, with the capability that caused it.
- A capability with no row is an error for any gate that needs it. A test that skips itself fails the run.
- `make acceptance LACKS=<capability>` names a capability that the platform provides and this one machine does not have. Its gates are skipped and reported by name. The run refuses a capability that is not `provided` on the platform, and one that works on the machine. No other condition may skip a gate.

| Capability | darwin | linux | How it is checked |
| --- | --- | --- | --- |
| `ps` | provided | provided | Reads this process's start time, then its environment column (`-E` on macOS, `e` on Linux) |
| `lsof` | provided | provided | Lists this process's working directory |
| `signals` | provided | provided | Sends signal 0 to this process |
| `docker` | absent | provided | `docker info` answers and the local image `alpine:3` exists; the gate never pulls |
| `btrfs-loopback` | absent | provided | `mkfs.btrfs` and `losetup` exist, and the user is root or has passwordless `sudo` |
| `keychain` | provided | absent | `security list-keychains` answers on macOS; `secret-tool` exists on Linux |
| `pty` | provided | provided | `/dev/ptmx` opens |
| `herdr-core` | provided | absent | `hc --version` answers; a gate starts its own private core and never the user's |
| `herdr-app` | provided | absent | `herdr-app` is on the path; nothing runs it, so no window opens |
| `disposable-account` | provided | provided | `GITHUB_ACTIONS` is `true` and `RUNNER_ENVIRONMENT` is `github-hosted`, the service manager of the account answers and has no herdsman service, and the account has no `~/.herdsman-private`, no lock and no service file of the daemon |

Docker is declared absent on macOS because the hosted macOS runners have no container engine. They do not have `hc` either, but herdr-core is what a new installation on a Mac with Apple silicon uses, so it stays `provided` and `.github/workflows/acceptance.yml` names it with `LACKS`. The core gate runs on a Mac that has `hc`.

herdr-core and its app are claimed for macOS on Apple silicon only, so both are declared absent on Linux, and on an Intel Mac both probes fail with that reason. The core gate runs the installed `hc` in a session of its own, with every XDG directory under a temporary folder, and stops it at the end. It never opens the app: app behaviour is proved with the fake app in `internal/runtime/core` and `internal/route`.

The gate `daemon-service-upgrade` installs the daemon as a real service, of launchd or of the systemd user manager. Both start it with the account's own home, so a scratch `HOME` would not keep it away from a person's daemon. It runs only on an account that is thrown away, which means a GitHub-hosted runner, and its test checks that once more before it does anything. On your own machine, run `make acceptance LACKS=disposable-account`.

The gate downloads the published release that its constant `published` names, checks the signature and the checksum, and upgrades from it to this checkout. Raise that constant after each release. It is the only gate that needs the network. On Linux the user manager must run and `XDG_RUNTIME_DIR` must be set, as `.github/workflows/acceptance.yml` does.

Gates run with a scratch `HOME` and no login tokens. Stand-ins for `gh`, `claude` and `codex` come first on `PATH` and record any call, and a recorded call fails the gate, so a result cannot depend on what the machine has installed or logged in to.

The package `acceptance/landing` is not in the suite. It tests the landing rules and the GitHub backend in `internal/landing`, and no command of herdsman lands or merges a change, so its results say nothing about what a release does. Run it with `go test -tags acceptance ./acceptance/landing`.

The two budget gates run the limits of `internal/policy` directly. No command applies them, and the settings for them are marked as not enforced.

The separate package `acceptance/restricted` needs `git` with `clone --reference --dissociate` and `maintenance run`. Its folder sandbox gate also needs `codex` with its `sandbox` command, and is skipped by name when `codex` is not on the path.
