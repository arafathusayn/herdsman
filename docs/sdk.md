# SDK

The daemon's services, the configuration file and the plugin protocol are contracts defined in Protocol Buffers. The `herdsman` command calls the daemon through them, and you can use the same contracts from your own program.

Not everything goes through them. Some commands do their work without the daemon, such as `herdsman run-check`. The web app uses the SDK for some of its pages; for the rest, `herdsman web` reads the inbox, the route folders and herdr itself, and serves them over an [internal HTTP API](experimental.md#internal-is-different-from-experimental) that is not meant for other programs.

## Reading the contracts

The binary prints what it was built with, so these always match the version you have:

| Command | Output |
| --- | --- |
| `herdsman spec cli` | Every command, flag and exit code, as JSON |
| `herdsman spec proto` | The source of every contract |
| `herdsman spec descriptor` | A serialized `FileDescriptorSet`, for generating code in another language |
| `herdsman config schema --format jsonschema` | A JSON Schema for the configuration file |

One exit code is in no table: every command but `help`, `version`, `doctor` and `daemon` exits 1 before it does anything when a secret it has to hide cannot be read.

## Go

The module is `github.com/arafathusayn/herdsman/sdk`. It has a version of its own, so its tag in the repository is `sdk/v1.0.0`:

```sh
go get github.com/arafathusayn/herdsman/sdk@v1.0.0
```

It needs Go 1.26 or later. The SDK supports the two Go releases that the Go project supports. A minor release of the SDK can raise the oldest one, and its notes say so.

`client.Dial` finds the daemon's socket the way the `herdsman` command does, and the returned client holds one field per service.

```go
package main

import (
	"context"
	"fmt"
	"log"

	"github.com/arafathusayn/herdsman/sdk/client"
	daemonv1 "github.com/arafathusayn/herdsman/sdk/daemon/v1"
)

func main() {
	daemon, err := client.Dial(client.Options{})
	if err != nil {
		log.Fatal(err)
	}
	status, err := daemon.Message.DaemonStatus(context.Background(), &daemonv1.DaemonStatusRequest{})
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(status)
}
```

`client.Options` can name the socket and add headers, for every call or per call. Failures are typed by the `sdk/rpc` package. A `*rpc.NotRunningError` means that no daemon listens on the socket, so the call was never sent.

## TypeScript

The package `@herdsman/sdk` is not published to npm or another registry. Use it from a clone of the repository. Build it with [Bun](https://bun.sh), then add its folder to your project:

```sh
git clone https://github.com/arafathusayn/herdsman
(cd herdsman/sdk/ts && bun run build.ts)
cd your-project
bun add ../herdsman/sdk/ts
```

Your project then refers to that folder, so keep the clone, and build again after you update it. The types are the TypeScript sources; the code is what the build writes to `dist`.

A type check needs `"moduleResolution": "bundler"` in your `tsconfig.json`, which `bun init` sets. It fails with `node16` and `nodenext`, because the sources import each other without file extensions.

```ts
import { createClient } from "@herdsman/sdk";
import { MessageService } from "@herdsman/sdk/herdsman/daemon/v1/message";

const daemon = createClient(MessageService, {
  baseUrl: "http://herdsman",
  init: { unix: process.argv[2] } as RequestInit, // ~/.herdsman-private/run/daemon.sock, unless you moved it
});
console.log(await daemon.daemonStatus({}));
```

It runs on plain `fetch` and JSON: `createClient(service, options)` takes a generated service table from `sdk/ts/src/generated` and a `baseUrl`, and returns one typed function per method. A failed call throws a `HerdsmanError` carrying its error code. `init: { unix: path }`, which reaches the daemon's Unix socket, works under Bun only. Elsewhere, pass a `fetch` that can reach it. `openStream` opens the frame stream.

## Policy checks

The daemon reads the `[policy]` that governs a repository itself, from the user's file, the repository's own file and the environment the daemon was started with. No field of a request loosens it. A stricter policy that the caller states elsewhere is checked in these places:

| What states a stricter policy | Checked by |
| --- | --- |
| The file that `RouteService.Up` names in `config_path` | The daemon. It refuses the start |
| `HERDSMAN_CONFIG` and `HERDSMAN_POLICY__...` in the `environ` field of `TaskService.New` and `TaskService.Go` | The daemon, before it makes a worktree, and only when the request fills the field |
| The same variables for a route's `Up` and `Resume` | Only the `herdsman` command, before it calls the daemon |
| `policy.deny` for MCP tools | Only `herdsman mcp`. The daemon serves the same method to a direct caller |

The SDK never sends your program's environment. `Up` and `Resume` have no field for it, so a stricter policy that only your environment states is ignored, without an error. Put the policy in the user's or the repository's file, or, for `Up`, name a file that states it in `config_path`. For `New` and `Go`, fill `environ` yourself.

## Compatibility

A released contract only grows; see [ADR 0003](adr/0003-public-interfaces-only-ever-grow.md). `sdk/version` holds the contract version. The daemon reports it as `version.contract` in its answers, and `spec cli` as `contract`; the Go module and the TypeScript package carry the same one. It is information: neither side refuses another version. The previews before 1.0.0 report `0.0.0-dev`. In Go, name the fields in a struct literal: a released struct can gain fields, and `rpc.Error{code, "text", nil}` does not compile any more, because `rpc.Error` has. `rpc.Errorf` makes one too. The exceptions are listed under [experimental surfaces](experimental.md), and so is what is internal.

## Mutation previews

Implemented MessageService mutations and route lifecycle methods accept `dry_run` (`DryRun` in Go, `dryRun` in TypeScript). They return a plan without performing the requested change. A plan describes current admission checks; it does not reserve the state or guarantee a later write. Runtime `ResumeGoal`, configuration edits, project/task records, plugins, suggestions and ledger mutations do not advertise previews until their handlers implement them.

The Go SDK, TypeScript SDK and MCP client send previews with `application/vnd.herdsman.preview+proto` or `application/vnd.herdsman.preview+json`. The payload remains ordinary protobuf or protobuf JSON and the response keeps its standard encoding. These media types are required for safe previews: an older daemon rejects them before calling a handler, instead of ignoring an unknown `dry_run` field and executing the write. Raw HTTP or stock Connect clients must select the preview media type explicitly. Never retry an unsupported preview using the ordinary media type.

A daemon also rejects preview encoding when the decoded method has no true `dry_run` field. MCP uses the schema spelling `dry_run` and refuses unsupported previews locally. Message previews retain caller authentication, admission and boundary checks; a refusal does not write stale-proof latches or exposure records. Real delivery still writes those safety records.
