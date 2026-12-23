package sys

import (
	"syscall"
	"time"
)

// BornAt reads when a folder was made. It is zero when that is not known.
func BornAt(path string) time.Time {
	var stat syscall.Stat_t
	if syscall.Stat(path, &stat) != nil || stat.Birthtimespec.Sec <= 0 {
		return time.Time{}
	}
	return time.Unix(stat.Birthtimespec.Unix())
}
