package gitrefs

import (
	"syscall"
	"time"
)

// bornAt reads when a folder was made. It is zero when that is not known.
func bornAt(path string) time.Time {
	var stat syscall.Stat_t
	if syscall.Stat(path, &stat) != nil || stat.Birthtimespec.Sec <= 0 {
		return time.Time{}
	}
	return time.Unix(stat.Birthtimespec.Unix())
}
