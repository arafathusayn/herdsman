// Package setting is HERDSMAN_WATCHDOG and what is said about it. It needs no
// other package, so that every command can read it.
package setting

import "fmt"

// Mode is what the watchdog does about a breach that lasts.
type Mode string

const (
	ModeOff  Mode = "off"
	ModeWarn Mode = "warn"
	ModeExit Mode = "exit"
)

// ParseMode reads HERDSMAN_WATCHDOG. Unset is off.
func ParseMode(v string) (Mode, error) {
	switch Mode(v) {
	case "", ModeOff:
		return ModeOff, nil
	case ModeWarn:
		return ModeWarn, nil
	case ModeExit:
		return ModeExit, nil
	}
	return ModeOff, fmt.Errorf("HERDSMAN_WATCHDOG must be warn, exit or off (got %q)", v)
}
