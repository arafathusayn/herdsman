# Compatibility contract

These are the two contract rows added for the herdr-core backend: how herdsman
couples to herdr-core, and how it refers to runtime executions. The compatible
core and app versions for this release are in the versions table of the
[v1.0.0 release notes](releases/v1.0.0.md#compatible-versions).

## herdr-core coupling

| Promise | Where the code does it |
| --- | --- |
| One core protocol generation per release. A core at another generation is refused at hello; another core release at the same generation is accepted and the doctor reports it as untested. | `Generation` and `TestedVersion` in `internal/hc/capabilities.go`; `open` in `internal/hc/client.go` sends hello and calls `checkHello` in `internal/hc/capabilities.go`; `coreRuntime.doctor` in `internal/daemon/core_doctor.go` warns when core's version is not `TestedVersion`. |
| Every core method, hello feature, notification and event type herdsman uses is listed in one file, and the client refuses to send a method not on the list. | `Methods`, `Features`, `Notifications` and `EventTypes` in `internal/hc/methods.go`; `Client.call` in `internal/hc/client.go` checks `listed` in `internal/hc/methods.go` before sending. |
| A capability check runs before any other call: hello's advertised methods and features are compared with those lists. | `Missing` and `checkHello` in `internal/hc/capabilities.go`, called by `open` in `internal/hc/client.go`; both `Dial` in `internal/hc/client.go` and `Subscribe` in `internal/hc/subscribe.go` connect through `open`. |
| Before a push, the tests run a fake core at the pinned generation and at the previous generation. | `Pinned` and `Previous` in `internal/hc/hctest/fake.go`; `TestScenariosAtPinnedGeneration` and `TestScenariosAtPreviousGeneration` in `internal/hc/methods_test.go`. `.githooks/pre-push` runs `make check-push`, whose `test-rest` part runs the tests of every package but the slow ones, so both run before a push from a clone with `make hooks`, once for the same files. |

Planned but not in the code today: the plan's capability check "against core's
schema" is `Missing` and `checkHello` in `internal/hc/capabilities.go`, a check
of the methods and features core announces at hello; there is no bundled
herdr-core schema golden to compare against. The only schema golden is for the
pinned herdr TUI, `internal/herdr/testdata/herdr-schema.golden.json`. herdr-core
is claimed and tested only for macOS on Apple silicon: `acceptance/requirements.md`
declares `herdr-core` and `herdr-app` absent on Linux, the live core tests in
`internal/hc/hclive/hclive.go` skip unless darwin/arm64, and
`plans/herdr-core-backend-spec.md` says Linux is unproven. Elsewhere
`runtime doctor` reports `app-support` as failed when core is selected
(`appSupport` and `supportedPlatform` in `internal/daemon/runtime_service.go`,
called only from `runtimeService.Doctor`); a start is not blocked by this check
(`launchRuntime` in `internal/daemon/runtime_service.go` and `Registry.Available`
in `internal/runtime/provider.go` check no platform).

## Runtime references

| Promise | Where the code does it |
| --- | --- |
| Runtime references are typed values beside the older pane fields: backend, execution id, generation, verified endpoint, terminal address and pane. Pane fields keep their meaning for the TUI and are not filled with invented values. | `RuntimeRef` in `proto/herdsman/core/v1/core.proto`; carried beside panes on `Execution.ref` in `proto/herdsman/daemon/v1/runtime.proto` and on peer and inventory entries in `proto/herdsman/daemon/v1/message.proto`. Production code fills it in `executionMessage` and `tuiRef` in `internal/daemon/runtime_service.go` and in `ResumeGoal` in `internal/daemon/core_resume.go`; `tuiRef` sets only backend and pane. |
| Execution records live in the account store: a TUI route start writes its record through `recordExecution` in `internal/route/up.go` via `Deps.Executions` (wired to `d.recordExecution` in `internal/daemon/route_service.go`), and a core launch writes and updates its records through `storeRecords.Put` in `internal/daemon/core_runtime.go`; both call `store.PutExecution` in `internal/daemon/store/executions.go` on the account store (`d.ops`). The account store's `executions` table keeps the execution id, generation, backend, endpoint id, terminal address and pane. | `recordExecution` in `internal/route/up.go`; `d.recordExecution` in `internal/daemon/runtime_service.go`; `storeRecords.Put` in `internal/daemon/core_runtime.go`; `PutExecution` in `internal/daemon/store/executions.go`; table `executions` in `internal/daemon/store/schema/account/0005_runtime.sql`. `executionMessage` in `internal/daemon/runtime_service.go` and `ResumeGoal` in `internal/daemon/core_resume.go` build `RuntimeRef` from that row. |
| An existing route keeps the backend its latest start recorded (`route.BackendOf` in `internal/route/up.go`, resolved by `Resolve` in `internal/runtime/backend.go`). Only a `--backend` flag that names another one is refused with `backend_migration_required`; a different valid `runtime.backend` in the config is ignored for that route. A value that names no backend is refused, except in the user's settings for one repository (`[projects]`): there it stops only new starts. | `existingRuntimeConfig` in `internal/daemon/core_config.go`, `route.BackendOf` in `internal/route/up.go`, `Resolve` in `internal/runtime/backend.go`, and `selectRuntime` in `internal/daemon/runtime_service.go`; production callers `routeService.upOnce` in `internal/daemon/route_service.go` and `runtimeService.Doctor` in `internal/daemon/runtime_service.go` pass the latest start's backend. |
| An existing herdr-core route keeps the endpoint and the app that its latest start recorded; a start from before they were recorded has the default core program and the daemon's own app. Only a config that explicitly names another endpoint (a socket, or a session that resolves to a different socket) is refused with `backend_migration_required`. A socket or session in the user's settings for one repository (`[projects]`) counts for new routes only. | `keptEndpoint` and `keptApp` in `internal/daemon/core_config.go`, reading the journaled endpoint through `route.CoreEndpointOf` in `internal/route/core_endpoint.go` and `Settings.Explicit` in `internal/runtime/coreconfig/coreconfig.go`; production callers `routeService.upOnce` in `internal/daemon/route_service.go` and `runtimeService.Doctor` in `internal/daemon/runtime_service.go`. |
| `herdsman route check` chooses its task-table column check from a `Backend: herdr-core` line in `00-route.md` (`coreBackendLine`), not from the backend the route runs. At the plan stage, or with the no-agent-panes line, neither column is checked. Otherwise that line selects the `Runtime` check, and without it the `Pane` check is used; the chosen column must be present and every task cell filled. | `Check`, `coreBackendLine` and `referenceCheck` in `internal/route/check.go`; production caller `runRoute` in `cmd/herdsman/cmd_route.go` (`herdsman route check`). |

Narrower than the plan's sentence, or absent:

- Execution records live only in the account store. The route store schema has
  `executions` and `route_runtime` tables
  (`internal/daemon/store/schema/route/0002_executions.sql`), but nothing writes
  them today: nothing outside tests calls `BindRouteRuntime` (the only caller
  of `RouteRuntime`) in `internal/daemon/store/executions.go`, and every
  production `store.PutExecution` call goes through the account store
  (`recordExecution` in `internal/daemon/runtime_service.go` and
  `storeRecords.Put` in `internal/daemon/core_runtime.go`).
- References built from a pane by `tuiRef` (`internal/daemon/runtime_service.go`),
  used for inventory and peers in `GetSetup` and `Status`
  (`internal/daemon/rpc.go`), have only backend and pane and no execution id,
  as `RuntimeRef` in `proto/herdsman/core/v1/core.proto` says. A TUI route
  start also has a stored execution record, returned with an execution id and
  pane by `ListExecutions` and `GetExecution`; the plan's "never derived from a
  pane" holds for those stored execution references, not the pane-built ones.
- `ListExecutions` in `internal/daemon/runtime_service.go` also reports a
  `Source: "legacy"` entry for each agent of the latest journaled Herdr TUI
  start of a route when the agent has no execution record (`latestStarts`);
  its reference carries only backend and endpoint id from the journaled start
  (`route.AgentsOf` in `internal/route/up.go`), with no execution id,
  generation, terminal address or pane.
- `herdsman route check` only tests that the chosen cell is present and is
  not blank or a placeholder such as `TBD`, `?`, `-` or `none`
  (`referenceCheck` in `internal/route/check.go`); it does not match the cell
  to a stored execution. No production code writes the `Runtime` column.
