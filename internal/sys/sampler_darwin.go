//go:build darwin && cgo

package sys

/*
#include <errno.h>
#include <libproc.h>
#include <mach/mach_time.h>
#include <stdlib.h>
#include <string.h>
#include <sys/proc_info.h>
#include <sys/resource.h>

static int hs_rusage_v4(int pid, struct rusage_info_v4 *out) {
	memset(out, 0, sizeof(*out));
	return proc_pid_rusage(pid, RUSAGE_INFO_V4, (rusage_info_t *)out);
}

static void hs_timebase(uint64_t *numer, uint64_t *denom) {
	struct mach_timebase_info tb;
	mach_timebase_info(&tb);
	*numer = tb.numer;
	*denom = tb.denom;
}

static int hs_fd_size(void) {
	return (int)PROC_PIDLISTFD_SIZE;
}

static int hs_list_fds(int pid, void *buf, int bufsize) {
	errno = 0;
	return proc_pidinfo(pid, PROC_PIDLISTFDS, 0, buf, bufsize);
}

static int hs_children(int pid, void *buf, int maxpids) {
	return proc_listchildpids(pid, buf, maxpids * (int)sizeof(int));
}
*/
import "C"

import (
	"errors"
	"fmt"
	"math"
	"math/bits"
	"os"
	"sync"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
)

func tree(pid int) (Sample, error) {
	numer, denom := timebase()
	if _, err := rusageV4(pid); err != nil {
		return Sample{}, err
	}
	seen := map[int]bool{pid: true}
	queue := []int{pid}
	children := 0
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		pids, err := readChildPIDs(cur, procChildPIDs)
		if err != nil {
			if cur == pid {
				return Sample{}, err
			}
			continue
		}
		for _, child := range pids {
			p := int(child)
			if p <= 0 || seen[p] {
				continue
			}
			seen[p] = true
			children++
			queue = append(queue, p)
		}
	}
	out := Sample{At: time.Now(), Children: children}
	for p := range seen {
		info, err := rusageV4(p)
		if err != nil {
			if p == pid {
				return Sample{}, err
			}
			continue
		}
		cpu, err := scaleTicks(cpuTicks(uint64(info.ri_user_time), uint64(info.ri_system_time), uint64(info.ri_child_user_time), uint64(info.ri_child_system_time)), numer, denom)
		if err != nil {
			return Sample{}, err
		}
		fds, err := fdCountDarwin(p)
		if err != nil {
			if p == pid {
				return Sample{}, err
			}
			continue
		}
		out.CPU += cpu
		out.PeakRSSBytes += int64(info.ri_lifetime_max_phys_footprint)
		out.RSSBytes += int64(info.ri_resident_size)
		out.PrivateBytes += int64(info.ri_phys_footprint)
		out.FDs += fds
	}
	return out, nil
}

func cpuTicks(user, system, childUser, childSystem uint64) uint64 {
	return user + system + childUser + childSystem
}

func self() (Sample, error) {
	var ru unix.Rusage
	if err := unix.Getrusage(unix.RUSAGE_SELF, &ru); err != nil {
		return Sample{}, err
	}
	pid := os.Getpid()
	info, err := rusageV4(pid)
	if err != nil {
		return Sample{}, err
	}
	fds, err := fdCountDarwin(pid)
	if err != nil {
		return Sample{}, err
	}
	cpu := time.Duration(int64(ru.Utime.Sec))*time.Second + time.Duration(int64(ru.Utime.Usec))*time.Microsecond
	cpu += time.Duration(int64(ru.Stime.Sec))*time.Second + time.Duration(int64(ru.Stime.Usec))*time.Microsecond
	return Sample{At: time.Now(), CPU: cpu, PeakRSSBytes: int64(info.ri_lifetime_max_phys_footprint),
		RSSBytes: int64(info.ri_resident_size), PrivateBytes: int64(info.ri_phys_footprint), FDs: fds}, nil
}

func rusageError(errno error, pid int) error {
	if errors.Is(errno, unix.ESRCH) {
		return ErrNoProcess
	}
	return fmt.Errorf("proc_pid_rusage(%d) failed: %v", pid, errno)
}

func rusageV4(pid int) (C.struct_rusage_info_v4, error) {
	var info C.struct_rusage_info_v4
	rc, errno := C.hs_rusage_v4(C.int(pid), &info)
	if rc != 0 {
		return info, rusageError(errno, pid)
	}
	return info, nil
}

var (
	timebaseOnce sync.Once
	timebaseNum  uint64
	timebaseDen  uint64
)

func timebase() (uint64, uint64) {
	timebaseOnce.Do(func() {
		var n, d C.uint64_t
		C.hs_timebase(&n, &d)
		timebaseNum, timebaseDen = uint64(n), uint64(d)
		if timebaseDen == 0 {
			timebaseNum, timebaseDen = 1, 1
		}
	})
	return timebaseNum, timebaseDen
}

func scaleTicks(ticks, numer, denom uint64) (time.Duration, error) {
	if denom == 0 {
		return 0, errors.New("sampler: zero timebase denominator")
	}
	if numer == 0 {
		return 0, nil
	}
	hi, lo := bits.Mul64(ticks, numer)
	if hi >= denom {
		return 0, errors.New("sampler: timebase scaling overflow")
	}
	q, _ := bits.Div64(hi, lo, denom)
	if q > math.MaxInt64 {
		return 0, errors.New("sampler: timebase scaling overflow")
	}
	return time.Duration(q), nil
}

func pidInfoError(retval int, errno error) error {
	if retval < 0 || (retval == 0 && errno != nil) {
		if errno != nil {
			return errno
		}
		return errors.New("proc_pidinfo failed")
	}
	return nil
}

func fdCountDarwin(pid int) (int, error) {
	size := int(C.hs_fd_size())
	if size <= 0 {
		return 0, errors.New("sampler: invalid PROC_PIDLISTFD_SIZE")
	}
	need, errno := C.hs_list_fds(C.int(pid), nil, 0)
	if err := pidInfoError(int(need), errno); err != nil {
		return 0, fmt.Errorf("proc_pidinfo(%d, PROC_PIDLISTFDS) size failed: %w", pid, err)
	}
	if int(need) == 0 {
		return 0, nil
	}
	capacity := (int(need)+size-1)/size + 16
	buf := make([]byte, capacity*size)
	got, errno := C.hs_list_fds(C.int(pid), unsafe.Pointer(&buf[0]), C.int(len(buf)))
	if err := pidInfoError(int(got), errno); err != nil {
		return 0, fmt.Errorf("proc_pidinfo(%d, PROC_PIDLISTFDS) failed: %w", pid, err)
	}
	if int(got) == 0 {
		return 0, nil
	}
	if int(got) >= len(buf) {
		capacity = (int(got)+size-1)/size + 16
		if capacity < 2*(len(buf)/size) {
			capacity = 2 * (len(buf) / size)
		}
		buf = make([]byte, capacity*size)
		got, errno = C.hs_list_fds(C.int(pid), unsafe.Pointer(&buf[0]), C.int(len(buf)))
		if err := pidInfoError(int(got), errno); err != nil {
			return 0, fmt.Errorf("proc_pidinfo(%d, PROC_PIDLISTFDS) retry failed: %w", pid, err)
		}
		if int(got) == 0 {
			return 0, nil
		}
		if int(got) >= len(buf) {
			return 0, fmt.Errorf("proc_pidinfo(%d, PROC_PIDLISTFDS) still fills buffer", pid)
		}
	}
	return int(got) / size, nil
}

func procChildPIDs(pid int, buf []int32) (int, error) {
	if len(buf) == 0 {
		return 0, nil
	}
	n := int(C.hs_children(C.int(pid), unsafe.Pointer(&buf[0]), C.int(len(buf))))
	if n < 0 {
		return 0, fmt.Errorf("proc_listchildpids(%d) failed", pid)
	}
	if n > len(buf) {
		n = len(buf)
	}
	return n, nil
}

func readChildPIDs(pid int, call func(int, []int32) (int, error)) ([]int32, error) {
	capacity := 64
	for i := 0; i < 16; i++ {
		buf := make([]int32, capacity)
		n, err := call(pid, buf)
		if err != nil {
			return nil, err
		}
		if n < capacity {
			return buf[:n], nil
		}
		capacity *= 2
	}
	return nil, fmt.Errorf("proc_listchildpids(%d): child list keeps filling the buffer", pid)
}
