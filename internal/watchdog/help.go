package watchdog

// HelpText is the one watchdog paragraph used by every command help and by
// the generated docs and CLI spec.
const HelpText = "Watchdog: HERDSMAN_WATCHDOG=warn (default), exit (exit 76 after a sustained breach) or off; any other value is an exit 2 setting error before work. No budgets are committed yet, so nothing is reported. HERDSMAN_WATCHDOG_DEBUG=1 logs a missing budget. Flags appear in herdsman status under == watchdog and in wait as HEALTH events. Flags live under HERDSMAN_WATCHDOG_DIR, else (daemon run) <private home>/watchdog, else $HERDSMAN_STATE_DIR, else HERDSMAN_PRIVATE_HOME, else ~/.herdsman-private, with /watchdog appended. With daemon run --private-home <dir>, give status and wait the same HERDSMAN_PRIVATE_HOME, or set HERDSMAN_WATCHDOG_DIR for all of them.\n\n"
