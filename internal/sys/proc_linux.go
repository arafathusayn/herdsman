package sys

import (
	"time"

	"golang.org/x/sys/unix"
)

func processStart(pid int) (time.Time, error) {
	return startFromProc("/proc", pid)
}

// processBegan counts back from now by the clock that the kernel stamps
// processes with. The btime line that processStart adds to has whole seconds
// only, so that time can be a second early. The stamp is cut to a tick, so one
// tick is added.
func processBegan(pid int) (time.Time, error) {
	ticks, err := ticksFromProc("/proc", pid)
	if err != nil {
		return time.Time{}, err
	}
	var up unix.Timespec
	if err := unix.ClockGettime(unix.CLOCK_BOOTTIME, &up); err != nil {
		return time.Time{}, err
	}
	age := time.Duration(up.Nano()) - time.Duration(ticks+1)*(time.Second/userHZ)
	return time.Now().Add(-age), nil
}
