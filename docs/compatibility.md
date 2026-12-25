# Compatibility contract

These are the two contract rows added for the herdr-core backend: how herdsman
couples to herdr-core, and how it refers to runtime executions. The compatible
core and app versions for this release are in the versions table of the
[v0.11.0 release notes](releases/v0.11.0.md#compatible-versions).

## herdr-core coupling

| Promise | Where the code does it |
| --- | --- |
| One core protocol generation per release. A core at another generation is refused at hello; another core release at the same generation is accepted. | `Generation` is pinned in `internal/hc/capabilities.go:12`; hello sends it and checks core's answer in `internal/hc/client.go:203-213`, with `checkHello` in `internal/hc/capabilities.go:64-77`. |
| Every core method, hello feature, notification and event type herdsman uses is listed in one file, and the client refuses to send a method not on the list. | `internal/hc/methods.go:35-88` lists `Methods`, `Features`, `Notifications` and `EventTypes`; `internal/hc/client.go:375-380` refuses an unlisted method. |
| A capability check runs before any other call: hello's advertised methods and features are compared with those lists. | `Missing` in `internal/hc/capabilities.go:48-62`, called from `checkHello` at `internal/hc/capabilities.go:73-75`; the check runs at `internal/hc/client.go:213`. |
| CI runs a fake core at the pinned generation and at the previous generation. | The fake speaks both in `internal/hc/hctest/fake.go:26-32`; every listed method has a scenario at both generations in `internal/hc/methods_test.go:289-320`. CI's `root` job runs `make check-root` (`.github/workflows/tests.yml:34-35`), whose `test` target runs `go test -race -count=1 -timeout=20m ./...` (`Makefile:156-157,209`), so both run on every CI run. |

Planned but not in the code today: the plan's capability check "against core's
schema" is a check of the methods and features core announces at hello
(`internal/hc/capabilities.go:50-75`); there is no bundled herdr-core schema
golden to compare against (the only schema golden is for the pinned herdr TUI,
`internal/herdr/testdata/herdr-schema.golden.json`). Linux support is also
absent: `acceptance/requirements.md:18-19,23` declares `herdr-core` and
`herdr-app` absent on Linux, and `plans/herdr-core-backend-spec.md:1389` says
Linux is unproven.

## Runtime references

| Promise | Where the code does it |
| --- | --- |
| Runtime references are typed values beside the older pane fields: backend, execution id, generation, verified endpoint, terminal address and pane. Pane fields keep their meaning for the TUI and are not filled with invented values. | `RuntimeRef` is defined in `proto/herdsman/core/v1/core.proto:126-145` and carried beside panes in `proto/herdsman/daemon/v1/runtime.proto:96` and `proto/herdsman/daemon/v1/message.proto:94,325,365`. |
| Core execution references come from stored execution records, not from a pane or an address. Each route store and the account store keep a row per execution with the execution id, generation, backend, endpoint id, terminal address and pane. | Tables: `internal/daemon/store/schema/route/0002_executions.sql:5-43` and `internal/daemon/store/schema/account/0005_runtime.sql:23-57`. The wire reference is built from that row in `internal/daemon/runtime_service.go:198-202` and `internal/daemon/core_resume.go:104-106`. |
| A route keeps the backend and endpoint recorded at its first execution: `route_runtime` is written once, another backend is refused with `backend_migration_required`, and a command naming another core for an existing core route is refused the same way. | `internal/daemon/store/schema/route/0002_executions.sql:46-51`; `internal/daemon/store/executions.go:246-262`; `internal/daemon/core_config.go:75-97`. |
| A herdr-core route's task table names a `Runtime` reference beside `Pane`, and `herdsman route check` requires the cell to be filled; a TUI route keeps the `Pane` check. | `internal/route/check.go:277-284,306-346`. |

Narrower than the plan's sentence, or absent:

- Legacy Herdr TUI references are still built from the pane
  (`internal/daemon/runtime_service.go:49-56`, used for inventory and peers at
  `internal/daemon/rpc.go:203,608`) and carry no execution id, as the proto says
  (`proto/herdsman/core/v1/core.proto:132-134`). "Never derived from a pane"
  holds for herdr-core execution references, not those legacy TUI ones.
- `herdsman route check` only tests that the `Runtime` cell is present and not
  blank (`internal/route/check.go:325-345`); it does not match the cell to a
  stored execution.

## What you can rely on

- A herdsman release speaks one herdr-core protocol generation and stops at
  connect with a clear error for another generation instead of attempting calls
  it cannot make (`internal/hc/capabilities.go:12,64-77`;
  `internal/hc/client.go:203-213`).
- Before sending anything else, it checks that core offers every method and
  hello feature it uses (`internal/hc/capabilities.go:48-75`;
  `internal/hc/client.go:213`), from one list (`internal/hc/methods.go:35-88`).
- A herdr-core execution is identified by values stored with it—execution id,
  generation, endpoint and terminal address—not guessed back from a pane title
  or an address (`internal/daemon/runtime_service.go:198-202`;
  `internal/daemon/store/schema/route/0002_executions.sql:5-43`), and a route
  stays on the core it started with (`internal/daemon/core_config.go:75-97`).
- For the Herdr TUI, the reference remains the pane itself and carries no
  execution id (`internal/daemon/runtime_service.go:49-56`;
  `proto/herdsman/core/v1/core.proto:132-134`).
- The versions this release is tested with live in the
  [versions table](releases/v0.11.0.md#compatible-versions); this page does not
  repeat it.
