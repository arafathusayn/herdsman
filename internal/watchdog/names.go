package watchdog

import "github.com/arafathusayn/herdsman/internal/watchdog/setting"

// The setting under the names of this package.
type Mode = setting.Mode

const (
	ModeOff  = setting.ModeOff
	ModeWarn = setting.ModeWarn
	ModeExit = setting.ModeExit

	Version  = setting.Version
	Notice   = setting.Notice
	HelpText = setting.HelpText
)

// ParseMode reads HERDSMAN_WATCHDOG.
func ParseMode(v string) (Mode, error) { return setting.ParseMode(v) }
