package sys

import "golang.org/x/sys/unix"

// elapsedClock: clock_gettime(3) of macOS says that CLOCK_MONOTONIC "will continue to
// increment while the system is asleep". CLOCK_MONOTONIC_RAW does so too, but nothing
// corrects its speed, and after some months it is a minute away from the time of day.
// CLOCK_UPTIME_RAW is the one that stops, and the
// one that Go uses.
const elapsedClock = unix.CLOCK_MONOTONIC
