# Compatibility contract

These are the two contract rows added for the herdr-core backend: how herdsman
couples to herdr-core, and how it refers to runtime executions. The compatible
core and app versions for this release are in the versions table of the
[v0.11.0 release notes](releases/v0.11.0.md#compatible-versions).

## herdr-core coupling

| Promise | Where the code does it |
| --- | --- |
| One core protocol generation per release. A core at another generation is refused at hello; another core release at the same generation is accepted and the doctor reports it as untested. | `Generation` and `TestedVersion` in `internal/hc/capabilities.go`; `open` in `internal/hc/client.go` sends hello and calls `checkHello` in `internal/hc/capabilities.go`; `coreRuntime.doctor` in `internal/daemon/core_doctor.go` warns when core's version is not `TestedVersion`. |
| Every core method, hello feature, notification and event type herdsman uses is listed in one file, and the client refuses to send a method not on the list. | `Methods`, `Features`, `Notifications` and `EventTypes` in `internal/hc/methods.go`; `Client.call` in `internal/hc/client.go` checks `listed` in `internal/hc/methods.go` before sending. |
| A capability check runs before any other call: hello's advertised methods and features are compared with those lists. | `Missing` and `checkHello` in `internal/hc/capabilities.go`, called by `open` in `internal/hc/client.go`; both `Dial` in `internal/hc/client.go` and `Subscribe` in `internal/hc/subscribe.go` connect through `open`. |
| CI runs a fake core at the pinned generation and at the previous generation. | `Pinned` and `Previous` in `internal/hc/hctest/fake.go`; `TestScenariosAtPinnedGeneration` and `TestScenariosAtPreviousGeneration` in `internal/hc/methods_test.go`. The `root` job in `.github/workflows/tests.yml` runs `make check-root`, whose `test` target in `Makefile` runs `go test -race -count=1 -timeout=20m ./...`, so both run on every CI run. |

Planned but not in the code today: the plan's capability check "against core's
schema" is `Missing` and `checkHello` in `internal/hc/capabilities.go`, a check
of the methods and features core announces at hello; there is no bundled
herdr-core schema golden to compare against. The only schema golden is for the
pinned herdr TUI, `internal/herdr/testdata/herdr-schema.golden.json`. Linux
support is also absent: `acceptance/requirements.md` declares `herdr-core` and
`herdr-app` absent on Linux, the live core tests in
`internal/hc/hclive/hclive.go` skip unless darwin/arm64, `supportedPlatform`
and `appSupport` in `internal/daemon/runtime_service.go` refuse core on other
machines, and `plans/herdr-core-backend-spec.md` says Linux is unproven.

## Runtime references

| Promise | Where the code does it |
| --- | --- |
| Runtime references are typed values beside the older pane fields: backend, execution id, generation, verified endpoint, terminal address and pane. Pane fields keep their meaning for the TUI and are not filled with invented values. | `RuntimeRef` in `proto/herdsman/core/v1/core.proto`; carried beside panes on `Execution.ref` in `proto/herdsman/daemon/v1/runtime.proto` and on peer and inventory entries in `proto/herdsman/daemon/v1/message.proto`. Production code fills it in `executionMessage` and `tuiRef` in `internal/daemon/runtime_service.go` and in `ResumeGoal` in `internal/daemon/core_resume.go`; `tuiRef` sets only backend and pane, never an invented execution id. |
| Core execution references come from stored execution records in the account store, not from a pane or an address. The account store's `executions` table keeps, per execution, the execution id, generation, backend, endpoint id, terminal address and pane. | Writes: `recordExecution` in `internal/daemon/runtime_service.go` and `storeRecords.Put` in `internal/daemon/core_runtime.go` both call `store.PutExecution` in `internal/daemon/store/executions.go` on the account store (`d.ops`). Table: `executions` in `internal/daemon/store/schema/account/0005_runtime.sql`. Wire reference: `executionMessage` in `internal/daemon/runtime_service.go` and `ResumeGoal` in `internal/daemon/core_resume.go`. |
| An existing route keeps the backend its latest start recorded (`route.BackendOf` in `internal/route/up.go`, resolved by `Resolve` in `internal/runtime/backend.go`). Only a `--backend` flag that names another one is refused with `backend_migration_required`; a different valid `runtime.backend` in the config is ignored for that route (a value that names no backend is refused wherever it comes from). | `route.BackendOf` in `internal/route/up.go`, `Resolve` in `internal/runtime/backend.go`, and `selectRuntime` in `internal/daemon/runtime_service.go`; production callers `routeService.upOnce` in `internal/daemon/route_service.go` and `runtimeService.Doctor` in `internal/daemon/runtime_service.go` pass the latest start's backend. |
| An existing herdr-core route keeps its endpoint (`keptEndpoint` in `internal/daemon/core_config.go`). Only a config that explicitly names another endpoint (a socket, or a session that resolves to a different socket) is refused with `backend_migration_required`. | `keptEndpoint` in `internal/daemon/core_config.go`, reading the journaled endpoint through `route.CoreEndpointOf` in `internal/route/core_endpoint.go` and `Settings.Explicit` in `internal/runtime/coreconfig/coreconfig.go`; production callers `routeService.upOnce` in `internal/daemon/route_service.go` and `runtimeService.Doctor` in `internal/daemon/runtime_service.go`. |
| `herdsman route check` checks the `Runtime` column instead of `Pane` for a herdr-core route: the column must be present and every task cell filled. A TUI route keeps the `Pane` check. | `Check` and `referenceCheck` in `internal/route/check.go`; production caller `runRoute` in `cmd/herdsman/cmd_route.go` (`herdsman route check`). |

Narrower than the plan's sentence, or absent:

- Execution records live only in the account store. The route store schema has
  `executions` and `route_runtime` tables
  (`internal/daemon/store/schema/route/0002_executions.sql`), but nothing
  writes them today: `BindRouteRuntime` and `RouteRuntime` in
  `internal/daemon/store/executions.go` have no caller outside tests, and
  every production `store.PutExecution` call goes through the account store
  (`recordExecution` in `internal/daemon/runtime_service.go` and
  `storeRecords.Put` in `internal/daemon/core_runtime.go`).
- Legacy Herdr TUI references are still built from the pane by `tuiRef`
  (`internal/daemon/runtime_service.go`), used for inventory and peers in
  `GetSetup` and `Status` (`internal/daemon/rpc.go`), and carry no execution
  id, as `RuntimeRef` in `proto/herdsman/core/v1/core.proto` says. "Never
  derived from a pane" holds for herdr-core execution references, not those
  legacy TUI ones.
- `ListExecutions` in `internal/daemon/runtime_service.go` also reports a
  `Source: "legacy"` entry for each agent of a journaled start that has no
  execution record; its reference carries only the backend and endpoint id
  from the journaled start (`route.AgentsOf` in `internal/route/up.go`), with
  no execution id, generation, terminal address or pane.
- `herdsman route check` only tests that the `Runtime` cell is present and not
  blank (`referenceCheck` in `internal/route/check.go`); it does not match the
  cell to a stored execution. No production code writes that column.

## What you can rely on

- A herdsman release speaks one herdr-core protocol generation and stops at
  connect with a clear error for another generation instead of attempting calls
  it cannot make (`open` and `checkHello` in `internal/hc/client.go` and
  `internal/hc/capabilities.go`; both `Dial` and `Subscribe` connect through
  `open`).
- Before sending anything else, it checks that core offers every method and
  hello feature it uses (`Missing` and `checkHello` in
  `internal/hc/capabilities.go`, called by `open` in `internal/hc/client.go`),
  from one list (`Methods` and `Features` in `internal/hc/methods.go`).
- A recorded herdr-core execution is identified by values stored with it
  (execution id, generation, endpoint and terminal address), not read back
  from a pane title or a live address (`executionMessage` in
  `internal/daemon/runtime_service.go`; `executions` in
  `internal/daemon/store/schema/account/0005_runtime.sql`). A route keeps the
  backend its latest start recorded and the core endpoint it started with
  (`Resolve` in `internal/runtime/backend.go`; `keptEndpoint` in
  `internal/daemon/core_config.go`).
- For the Herdr TUI, the reference remains the pane itself and carries no
  execution id (`tuiRef` in `internal/daemon/runtime_service.go`;
  `RuntimeRef` in `proto/herdsman/core/v1/core.proto`).
- The versions this release is tested with live in the
  [versions table](releases/v0.11.0.md#compatible-versions); this page does not
  repeat it.
