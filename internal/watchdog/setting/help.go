package setting

// Version names this experimental surface. It is in the notice on stderr, in
// each flag file and in the JSON of status.
const Version = "watchdog/0.1.0"

// Notice is the one line on stderr of a command that uses the watchdog.
const Notice = "herdsman: the watchdog is a beta (" + Version + ") and can change between minor releases"

// HelpText is the one watchdog paragraph used by every command help and by
// the generated docs and CLI spec.
const HelpText = `Watchdog (beta, off by default): HERDSMAN_WATCHDOG=warn watches this process's
own CPU, memory and open files against budgets, and reports a breach that lasts.
web, mcp and daemon run do not watch open files. HERDSMAN_WATCHDOG=exit also
ends the command with exit code 76. Any other value than warn, exit and off is a
setting error, exit 2. The watchdog flags memory use after three consecutive
samples above the ceiling; the first two readings of a command only warm up. It
can miss a slow leak that stays below the ceiling. There are budgets for macOS
on Apple silicon only; elsewhere one line says that nothing is watched. A breach
is kept as a flag in the folder herdsman-watchdog-flags below
HERDSMAN_WATCHDOG_DIR, else below the private home (daemon run --private-home,
HERDSMAN_STATE_DIR, HERDSMAN_PRIVATE_HOME, ~/.herdsman-private). herdsman status
and herdsman wait show the flags when HERDSMAN_WATCHDOG is warn or exit for them
too.

`
