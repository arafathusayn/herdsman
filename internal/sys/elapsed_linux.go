package sys

import "golang.org/x/sys/unix"

// elapsedClock: by clock_gettime(2) of Linux, CLOCK_BOOTTIME is like CLOCK_MONOTONIC but
// also counts the time that the system is suspended.
const elapsedClock = unix.CLOCK_BOOTTIME
