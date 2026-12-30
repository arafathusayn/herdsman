package sys

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"time"

	"golang.org/x/sys/unix"
)

type procStat struct {
	State   byte
	PPID    int
	UTicks  int64
	STicks  int64
	CuTicks int64
	CsTicks int64
}

func (s procStat) dead() bool {
	return s.State == 'Z' || s.State == 'X'
}

type procStatus struct {
	RSSBytes     int64
	PeakRSSBytes int64
	PrivateBytes int64
}

func tree(pid int) (Sample, error) {
	return treeFromProc("/proc", pid, clockTicks())
}

func treeFromProc(root string, pid int, hz int64) (Sample, error) {
	rootStat, err := readProcStat(root, pid)
	if err != nil {
		return Sample{}, err
	}
	if rootStat.dead() {
		return Sample{}, ErrNoProcess
	}
	stats := map[int]procStat{pid: rootStat}
	entries, err := os.ReadDir(root)
	if err != nil {
		return Sample{}, err
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		other, err := strconv.Atoi(e.Name())
		if err != nil || other <= 0 {
			continue
		}
		if other == pid {
			continue
		}
		st, err := readProcStat(root, other)
		if err != nil {
			continue
		}
		stats[other] = st
	}
	children := make(map[int][]int, len(stats))
	for p, st := range stats {
		if p != pid {
			children[st.PPID] = append(children[st.PPID], p)
		}
	}
	queue := []int{pid}
	seen := map[int]bool{pid: true}
	var pids []int
	var totalTicks int64
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		pids = append(pids, cur)
		if st, ok := stats[cur]; ok {
			totalTicks += st.UTicks + st.STicks + st.CuTicks + st.CsTicks
		}
		for _, child := range children[cur] {
			if !seen[child] {
				seen[child] = true
				queue = append(queue, child)
			}
		}
	}
	out := Sample{At: time.Now(), CPU: ticksToDuration(totalTicks, hz)}
	liveChildren := 0
	for _, p := range pids {
		if p != pid {
			if stats[p].dead() {
				continue
			}
			liveChildren++
		}
		usage, err := readProcStatus(root, p)
		if err != nil {
			if p == pid {
				return Sample{}, err
			}
			continue
		}
		out.RSSBytes += usage.RSSBytes
		out.PeakRSSBytes += usage.PeakRSSBytes
		out.PrivateBytes += usage.PrivateBytes
		fds, err := countFDs(root, p)
		if err != nil {
			if p == pid {
				return Sample{}, err
			}
			continue
		}
		out.FDs += fds
	}
	out.Children = liveChildren
	return out, nil
}

func self() (Sample, error) {
	var ru unix.Rusage
	if err := unix.Getrusage(unix.RUSAGE_SELF, &ru); err != nil {
		return Sample{}, err
	}
	pid := os.Getpid()
	usage, err := readProcStatus("/proc", pid)
	if err != nil {
		return Sample{}, err
	}
	fds, err := countFDs("/proc", pid)
	if err != nil {
		return Sample{}, err
	}
	return Sample{At: time.Now(), CPU: rusageCPU(&ru), PeakRSSBytes: usage.PeakRSSBytes, RSSBytes: usage.RSSBytes,
		PrivateBytes: usage.PrivateBytes, FDs: fds}, nil
}

func rusageCPU(ru *unix.Rusage) time.Duration {
	cpu := time.Duration(int64(ru.Utime.Sec))*time.Second + time.Duration(int64(ru.Utime.Usec))*time.Microsecond
	cpu += time.Duration(int64(ru.Stime.Sec))*time.Second + time.Duration(int64(ru.Stime.Usec))*time.Microsecond
	return cpu
}

func readProcStat(root string, pid int) (procStat, error) {
	data, err := os.ReadFile(filepath.Join(root, strconv.Itoa(pid), "stat"))
	if err != nil {
		return procStat{}, mapGone(err, os.ErrNotExist, unix.ESRCH)
	}
	return parseProcStat(data)
}

func parseProcStat(stat []byte) (procStat, error) {
	end := bytes.LastIndexByte(stat, ')')
	if end < 0 {
		return procStat{}, errors.New("process stat has no command name")
	}
	fields := bytes.Fields(stat[end+1:])
	const need = 20
	if len(fields) < need {
		return procStat{}, fmt.Errorf("process stat has %d fields after the command name", len(fields))
	}
	parse := func(i int) (int64, error) {
		return strconv.ParseInt(string(fields[i]), 10, 64)
	}
	var st procStat
	var err error
	if st.PPID, err = strconv.Atoi(string(fields[1])); err != nil {
		return procStat{}, err
	}
	if len(fields[0]) > 0 {
		st.State = fields[0][0]
	}
	if st.UTicks, err = parse(11); err != nil {
		return procStat{}, err
	}
	if st.STicks, err = parse(12); err != nil {
		return procStat{}, err
	}
	if st.CuTicks, err = parse(13); err != nil {
		return procStat{}, err
	}
	if st.CsTicks, err = parse(14); err != nil {
		return procStat{}, err
	}
	return st, nil
}

func readProcStatus(root string, pid int) (procStatus, error) {
	data, err := os.ReadFile(filepath.Join(root, strconv.Itoa(pid), "status"))
	if err != nil {
		return procStatus{}, mapGone(err, os.ErrNotExist, unix.ESRCH)
	}
	return parseProcStatus(data)
}

func parseProcStatus(status []byte) (procStatus, error) {
	var out procStatus
	for _, line := range bytes.Split(status, []byte("\n")) {
		fields := bytes.Fields(line)
		if len(fields) < 2 {
			continue
		}
		v, err := strconv.ParseInt(string(fields[1]), 10, 64)
		if err != nil {
			continue
		}
		switch string(fields[0]) {
		case "VmRSS:":
			out.RSSBytes = v * 1024
		case "VmHWM:":
			out.PeakRSSBytes = v * 1024
		case "RssAnon:":
			out.PrivateBytes = v * 1024
		}
	}
	if out.RSSBytes == 0 && out.PeakRSSBytes == 0 {
		return procStatus{}, errors.New("process status has no memory fields")
	}
	return out, nil
}

// countFDs counts /proc/<pid>/fd entries. Opening the directory uses a
// descriptor of the reader, which appears in the listing only when the reader
// is the sampled process itself, so subtract it only for self.
func countFDs(root string, pid int) (int, error) {
	f, err := os.Open(filepath.Join(root, strconv.Itoa(pid), "fd"))
	if err != nil {
		return 0, mapGone(err, os.ErrNotExist, unix.ESRCH)
	}
	defer f.Close()
	skip := -1
	if pid == os.Getpid() {
		skip = int(f.Fd())
	}
	return countFDEntries(f, skip)
}

func countFDEntries(f *os.File, skipFD int) (int, error) {
	names, err := f.Readdirnames(-1)
	if err != nil {
		return 0, mapGone(err, os.ErrNotExist, unix.ESRCH)
	}
	n := 0
	for _, name := range names {
		if skipFD >= 0 && name == strconv.Itoa(skipFD) {
			continue
		}
		n++
	}
	return n, nil
}

var (
	tickOnce sync.Once
	tickHZ   int64 = 100
)

func clockTicks() int64 {
	tickOnce.Do(func() {
		data, err := os.ReadFile("/proc/self/auxv")
		if err == nil {
			tickHZ = clockTicksFromAuxv(data, strconv.IntSize/8)
		}
	})
	return tickHZ
}

func clockTicksFromAuxv(data []byte, wordSize int) int64 {
	if hz, ok := parseAuxvClockTicks(data, wordSize); ok {
		return hz
	}
	return 100
}

func parseAuxvClockTicks(data []byte, wordSize int) (int64, bool) {
	if wordSize != 4 && wordSize != 8 {
		return 0, false
	}
	read := func(off int) uint64 {
		if wordSize == 8 {
			return binary.NativeEndian.Uint64(data[off : off+8])
		}
		return uint64(binary.NativeEndian.Uint32(data[off : off+4]))
	}
	stride := 2 * wordSize
	for off := 0; off+stride <= len(data); off += stride {
		typ := read(off)
		if typ == 0 {
			break
		}
		if typ == 17 {
			val := read(off + wordSize)
			if val == 0 {
				return 0, false
			}
			return int64(val), true
		}
	}
	return 0, false
}

func ticksToDuration(ticks, hz int64) time.Duration {
	if hz <= 0 {
		hz = 100
	}
	sec := ticks / hz
	rem := ticks % hz
	return time.Duration(sec)*time.Second + time.Duration(rem)*time.Second/time.Duration(hz)
}
