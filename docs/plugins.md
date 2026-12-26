# Plugins

**herdsman does not run plugins.** What exists is the contract for them and the Go package for writing one, both [experimental](experimental.md): they can change between minor releases.

- `herdsman plugin` refuses every verb and exits with code 1.
- An [automation](config.md) with a `plugin` action does not run it, and its outcome is `unavailable`.
- The daemon does not serve `PluginService`.

## The contract

A plugin is a separate executable that serves the `herdsman.plugin.v1` package, printed by `herdsman spec proto`, on a Unix socket. It prints one handshake line that names the socket and the checksum of its manifest. The manifest declares its extension points. Every plugin serves `ManifestService`, plus the service of each point it declares:

| Extension point | What its service is for |
| --- | --- |
| Config codec | Reading and writing another configuration language |
| Resource detector | Finding resources a task created |
| Landing backend | Landing work on another forge |
| Message generator | Writing commit messages |
| List column | Adding a column to worktree listings |

## The Go package

`sdk/plugin` provides `Serve` for the plugin's side, `Host` to start one from a program of your own, and `Verify` for the conformance checks of its extension points. `examples/plugins/` holds one example per extension point.
