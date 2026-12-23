package gitrefs

import (
	"time"

	"golang.org/x/sys/unix"
)

// bornAt reads when a folder was made. It is zero when that is not known, as on
// a file system that does not keep it.
func bornAt(path string) time.Time {
	var stat unix.Statx_t
	if unix.Statx(unix.AT_FDCWD, path, 0, unix.STATX_BTIME, &stat) != nil || stat.Mask&unix.STATX_BTIME == 0 || stat.Btime.Sec <= 0 {
		return time.Time{}
	}
	return time.Unix(stat.Btime.Sec, int64(stat.Btime.Nsec))
}
