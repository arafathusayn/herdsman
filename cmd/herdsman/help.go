package main

// The --help texts of the slice-1 commands: the usage, the settings, and
// one table of exit codes each (A25).

const runCheckHelp = `usage: herdsman run-check [--] <command> [args]
       herdsman run-check --publish <hours>

Runs one heavy check at a time on this machine, under a shared lock, behind
a load gate, at a lower priority. --publish writes the machine's load
reading every HERDSMAN_PUBLISH_EVERY for <hours> (or
HERDSMAN_PUBLISH_SECONDS), at most a day.

settings: HERDSMAN_LOCK, HERDSMAN_READING, HERDSMAN_LOCK_WAIT (5400),
HERDSMAN_GATE_WAIT (600), HERDSMAN_GATE_POLL (15), HERDSMAN_MIN_FREE (10),
HERDSMAN_NICE (10), HERDSMAN_LOAD_LIMIT (the core count), HERDSMAN_PROBES,
HERDSMAN_PUBLISH_EVERY (15), HERDSMAN_PUBLISH_SECONDS. Durations are seconds
or a number with s, m, h or d.

` + watchdogHelpText + `exit codes:
  N   the check's own exit code
  2   an invalid setting or hour count; nothing ran
  64  usage error
  69  the lock file cannot be opened or locked
  70  the start marker cannot be written
  73  the publisher cannot write its reading (--publish)
  75  the load gate gave up, or no lock came within HERDSMAN_LOCK_WAIT
  76  HERDSMAN_WATCHDOG=exit: a sustained watchdog breach (--publish)
  126 the command cannot be started
  127 the command was not found
`

const statusHelp = `usage: herdsman status [--json]
       herdsman status --route <route> [--json]

Prints a health snapshot of every agent in HERDSMAN_STATUS_SPECS
("name:pane:tree ...") and of the machine. LIMIT_MIN (30) flags a
background job running that many minutes or more.

With --route, prints one route's lifecycle state and its pair, flagging
a pair left pending, then each execution as the daemon's RuntimeService
reports it: identity, process, readiness, program status, visibility
(with the app open or closed), why it waits on a person, unresolved
items, notices by state, and the controls its backend allows, each on
its own line. <route> is a route name, a route folder, or @.

With HERDSMAN_WATCHDOG=warn or exit (beta, off by default) the snapshot ends
with the flags that watched commands keep, under == watchdog, and --json has
them in watchdog. One line on stderr then says that this is a beta. Without a
flag there is neither. --route has none. They are read below HERDSMAN_WATCHDOG_DIR,
else HERDSMAN_STATE_DIR, HERDSMAN_PRIVATE_HOME or ~/.herdsman-private. Give a
daemon run --private-home and this command the same folder.

exit codes:
  0  the snapshot was printed
  1  --route: no such route, or the daemon refused or is not running
  2  usage error, HERDSMAN_STATUS_SPECS is not set, or an invalid
     LIMIT_MIN or HERDSMAN_WATCHDOG
`

const routeHelp = `usage: herdsman route check <route folder> [plan|launch|close] [--json]
       herdsman route log <route folder | path to 00-route.md> "<text>"

route check prints an "ok" or "MISSING" line per item of the route at a stage
(plan by default); route log appends a dated run-state line.

exit codes:
  0  nothing is missing, or the line was written
  1  something is missing, or the line could not be written
  2  usage error
`

const waitHelp = `usage: herdsman wait [--json]

Polls every POLL (60) and returns after the first pass with events
(REPORT, REPORT-UPDATED, REVIEW, BLOCKED, GOAL-DONE-NO-REPORT, STALL,
OVERDUE, HEALTH), or after DEADLINE (1500) with a TICK line.
HERDSMAN_HEALTH_EVERY (300) paces the health check; HERDSMAN_DUE_<name> is
a due time in Unix seconds. Durations are seconds or a number with s, m, h
or d, at most a day.

` + watchdogHelpText + `exit codes:
  0  events or a TICK were printed, or the wait was stopped
  1  the state could not be saved
  2  usage error, or an invalid setting; nothing ran
  76  HERDSMAN_WATCHDOG=exit: a sustained watchdog breach
`

const watchHelp = `usage: herdsman watch implementers|reviewer|prs [--json]

implementers and reviewer print events until interrupted, polling every
HERDSMAN_IMPLEMENTERS_POLL (120) and HERDSMAN_REVIEWER_POLL (60); prs
returns on the first pull request change, or after HERDSMAN_PR_DEADLINE
(1500) with a TICK line, polling every HERDSMAN_PR_INTERVAL (120). A pull
request delta over 4096 lines or 4 MiB prints one PR #<n> delta truncated
after ... line and still updates the baseline; only comments and reviews
are cut, never a change of the state, the head or a check.

` + watchdogHelpText + `exit codes:
  0  a change or a TICK was printed, or the watcher was stopped
  1  no gh token, a pull request could not be read three polls in a row, or
     the state could not be saved
  2  usage error, or a missing or invalid setting; nothing ran
  76  HERDSMAN_WATCHDOG=exit: a sustained watchdog breach
`

const gateHelp = `usage: herdsman approval-gate [--json] consume <go-file> <action> <target> <revision> <draft-file|->
       herdsman approval-gate [--json] complete <request-id> <outcome>

Binds a relayed go to one effect: consume checks the go and records the
request (CONSUME, DUPLICATE, RECONCILE or REFUSED lines); complete records
its outcome (COMPLETED). --json prints each line as an Event object.

settings: HERDSMAN_INBOX (the inbox folder) is required. HERDSMAN_PREFLIGHT
names the setup proof, <inbox>/setup.json, which must name this herdsman
binary with its checksum. HEALTH_AFTER (1 to 86400) and LOCK_WAIT (1 to 60) are
strict settings. Herdr is reached through HERDR_SOCKET_PATH.

exit codes:
  0  consumed or completed; act once
  1  refused: the go does not bind this effect
  2  usage error, HERDSMAN_INBOX is not set, an invalid setting, or the
     inbox cannot be used
  3  a human must repeat the setup: the proof is missing, stale, or does
     not name this herdsman binary (an old proof that lists scripts too)
  4  a duplicate: the request already has an outcome
  5  reconcile: consumed without an outcome; inspect external state first
  129 ended by SIGHUP
  130 ended by SIGINT
  143 ended by SIGTERM
`

const auditHelp = `usage: herdsman transcript-audit [--json] claude|codex <transcript> <session-id> [allowed-write-root/ ...]

Audits a transcript for writes: GAP, FLAG and AUDIT lines. --json prints
each line as an Event object. AUDIT_GRANT_FILE names the exact command
lines an administrative grant permits.

exit codes:
  0  clean
  1  flagged calls: report each to the human and stop work
  2  a gap: the transcript could not be audited
`
