# Schema migrations

Every change a migration makes to data that already exists is listed here, one
line per change, in the form the fixture test reads:

    - <kind> <version>: <changed|removed|added> <table>.<column>

`migrate_fixture_test.go` migrates a database of every released schema forward
and fails on any difference this file does not name, so a migration can never
rewrite a payload or an association silently.

A migration that only adds empty tables or indexes changes no existing data and
needs no line. Those are noted below for the reader.

## Account

- Version 2 adds the operation journal: `operations`, `operation_steps`,
  `operation_locks` and `outbox`. Existing rows are untouched.
- Version 4 adds the snapshot records: `snapshots`. Existing rows are untouched.
- Version 5 adds the installation default backend, `installation`, and the
  execution records of routes the operation journal starts, `executions`. It
  writes one row into `installation`, once: `herdr-tui` with source
  `existing-store` when it upgrades a store that already existed, and
  `herdr-core` with source `new-store` when the store is created new. On a
  machine that does not support herdr-core, `migrate` sets the new store's value
  to `herdr-tui` in the same transaction. Existing rows are untouched. An older herdsman refuses a store of version 5 with
  `ErrSchemaNewer`; going back to the Herdr TUI is the config line
  `backend = "herdr-tui"` on this version, not a downgrade. Fixture:
  `testdata/schema-4`.
- Version 6 adds the notices of herdr-core executions and what their gates
  read: `notices`, `notice_waits`, `notice_routes`, `notice_approvals`, and a
  person's typed submits, `typed_submits`. Every table starts empty and
  existing rows are untouched.
- Version 7 adds `executions.experiment`, the version label of the
  experimental backend that wrote an execution record. It is a new column
  only. Existing rows get one value: `runtime.core/0.1.0` on a `herdr-core`
  record, which only the experiment has written, and empty on a `herdr-tui`
  record. No other column changes. Fixture: `testdata/schema-6`.
- Version 8 adds usage reporting: the person who is signed in,
  `usage_person`, the switches for personal accounts, `usage_personal`, and
  the events that wait to be sent, `usage_outbox`. Every table starts empty
  and existing rows are untouched. Fixture: `testdata/schema-7`.
- Version 9 makes the three tables of version 8 again, with an organisation in
  each and an address in `usage_outbox`. No release has version 8, and in it
  nobody could sign in, so its tables hold no rows. Existing rows of other tables
  are untouched.
- Version 10 makes the switches for personal accounts say what the person said
  yes to: the sign-in, in `usage_personal.sign_in`, and the addresses, in
  `usage_personal_address`. `usage_personal.series` names the totals that began
  with it. `usage_person.sign_in` is the ID of each sign-in; one of version 9
  gets one that its keychain item lacks, so that person signs in again.
  `usage_outbox` gets the service of each event and whether it needs a yes,
  both read from its body. No release has version 9. Its switches do not say
  what they were a yes to, so they are off again, and what waited under them
  is deleted. Limit readings that were sent or refused are deleted too,
  because version 9 does not say whose they were. Those that wait stay.
- Version 11 adds `usage_outbox.queued_at`, since when an event waits. Events that
  wait already get the time of the migration, and the others 0. No release has
  version 10.

## Route

- Version 2 adds the execution records, `executions`, and the route's backend,
  `route_runtime`. Both start empty; `parties` and `launches` keep their
  columns. Fixture: `testdata/schema-1` and `testdata/schema-4`.
- Version 3 adds `executions.experiment`, as account version 7 does, with
  the same values for existing rows. Fixture: `testdata/schema-6`.

## Listed transformations

- account 5: added installation.*
- account 7: added executions.experiment
- account 10: added usage_person.sign_in
- account 10: removed usage_personal.*
- account 10: added usage_outbox.service
- account 10: added usage_outbox.personal
- account 10: removed usage_outbox.*
- account 11: added usage_outbox.queued_at
- route 3: added executions.experiment
