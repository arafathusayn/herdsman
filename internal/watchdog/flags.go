package watchdog

import (
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const maxFlagBytes = 64 << 10

func ResolveDir(getenv func(string) string) string {
	if v := getenv("HERDSMAN_WATCHDOG_DIR"); v != "" {
		if !filepath.IsAbs(v) {
			return ""
		}
		return filepath.Clean(v)
	}
	base := getenv("HERDSMAN_STATE_DIR")
	if base == "" {
		base = getenv("HERDSMAN_PRIVATE_HOME")
	}
	if base == "" {
		base = filepath.Join(getenv("HOME"), ".herdsman-private")
	}
	dir := filepath.Join(base, "watchdog")
	if !filepath.IsAbs(dir) {
		return ""
	}
	return dir
}

func resolveOptionsDir(opts Options, getenv func(string) string) string {
	if v := getenv("HERDSMAN_WATCHDOG_DIR"); v != "" {
		if !filepath.IsAbs(v) {
			return ""
		}
		return filepath.Clean(v)
	}
	if opts.StateDir != "" {
		if !filepath.IsAbs(opts.StateDir) {
			return ""
		}
		return filepath.Clean(opts.StateDir)
	}
	return ResolveDir(getenv)
}

func sanitizeCommand(command string) string {
	var b strings.Builder
	for _, r := range command {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '.' || r == '_' || r == '-' {
			b.WriteRune(r)
		} else {
			b.WriteByte('-')
		}
	}
	if b.Len() == 0 {
		return "watchdog"
	}
	return b.String()
}

func flagFileName(command string, pid int) string {
	return fmt.Sprintf("%s-%d.flag", sanitizeCommand(command), pid)
}

func flagDirOK(dir string) error {
	if dir == "" || !filepath.IsAbs(dir) {
		return fmt.Errorf("flag folder %q is not an absolute path", dir)
	}
	dir = filepath.Clean(dir)
	fi, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if !fi.IsDir() {
		return fmt.Errorf("flag folder %s is not a directory", dir)
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok || int(st.Uid) != os.Getuid() {
		return fmt.Errorf("flag folder %s is not owned by this user", dir)
	}
	if fi.Mode().Perm()&0o022 != 0 {
		return fmt.Errorf("flag folder %s is writable by group or others", dir)
	}
	return nil
}

func writeFlagFile(dir, path string, flags map[string]string) error {
	if len(flags) == 0 {
		if path == "" {
			return nil
		}
		if err := flagDirOK(dir); err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return nil
			}
			return err
		}
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}
	if dir == "" || !filepath.IsAbs(dir) || path == "" {
		return fmt.Errorf("flag folder %q is not an absolute path", dir)
	}
	dir = filepath.Clean(dir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	if err := flagDirOK(dir); err != nil {
		return err
	}
	lines := make([]string, 0, len(flags))
	for _, line := range flags {
		lines = append(lines, line)
	}
	sort.Strings(lines)
	f, err := os.CreateTemp(dir, ".watchdog-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	cleanup := func() {
		_ = f.Close()
		_ = os.Remove(tmp)
	}
	if err := f.Chmod(0o600); err != nil {
		cleanup()
		return err
	}
	if _, err := f.WriteString(strings.Join(lines, "\n") + "\n"); err != nil {
		cleanup()
		return err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

func ReadFlags(dir string) []string {
	if flagDirOK(dir) != nil {
		return nil
	}
	dir = filepath.Clean(dir)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	seen := map[string]bool{}
	now := time.Now()
	for _, e := range entries {
		name := e.Name()
		if !strings.HasSuffix(name, ".flag") {
			continue
		}
		fd, err := syscall.Open(filepath.Join(dir, name), syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
		if err != nil {
			continue
		}
		f := os.NewFile(uintptr(fd), filepath.Join(dir, name))
		fi, err := f.Stat()
		if err != nil || !fi.Mode().IsRegular() || fi.Size() < 0 || fi.Size() > maxFlagBytes {
			_ = f.Close()
			continue
		}
		if st, ok := fi.Sys().(*syscall.Stat_t); !ok || int(st.Uid) != os.Getuid() {
			_ = f.Close()
			continue
		}
		if fi.Mode().Perm()&0o022 != 0 {
			_ = f.Close()
			continue
		}
		b, err := io.ReadAll(io.LimitReader(f, maxFlagBytes+1))
		_ = f.Close()
		if err != nil || len(b) > maxFlagBytes {
			continue
		}
		pid, hasPID := parseFlagPID(name)
		exited := false
		if hasPID && !pidAlive(pid) {
			if now.Sub(fi.ModTime()) > time.Hour {
				continue
			}
			exited = true
		}
		for _, line := range strings.Split(string(b), "\n") {
			line = strings.TrimSpace(line)
			if !canonicalFlagRE.MatchString(line) {
				continue
			}
			if exited {
				line += " (exited)"
			}
			seen[line] = true
		}
	}
	out := make([]string, 0, len(seen))
	for line := range seen {
		out = append(out, line)
	}
	sort.Strings(out)
	return out
}

// pidAlive checks whether pid belongs to a live process of this user. A
// same-user reused pid is not detected; EPERM means another user owns pid, so
// it is not our process.
func pidAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	p, err := os.FindProcess(pid)
	if err != nil {
		return false
	}
	return p.Signal(syscall.Signal(0)) == nil
}

func parseFlagPID(name string) (int, bool) {
	if !strings.HasSuffix(name, ".flag") {
		return 0, false
	}
	base := strings.TrimSuffix(name, ".flag")
	i := strings.LastIndex(base, "-")
	if i < 0 || i == len(base)-1 {
		return 0, false
	}
	pid, err := strconv.Atoi(base[i+1:])
	if err != nil || pid <= 0 {
		return 0, false
	}
	return pid, true
}

func trimStale(dir string, now time.Time) {
	if flagDirOK(dir) != nil {
		return
	}
	dir = filepath.Clean(dir)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	cutoff := now.Add(-time.Hour)
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".flag") {
			continue
		}
		pid, ok := parseFlagPID(e.Name())
		if !ok {
			continue
		}
		info, err := e.Info()
		if err != nil || !info.ModTime().Before(cutoff) {
			continue
		}
		if pidAlive(pid) {
			continue
		}
		_ = os.Remove(filepath.Join(dir, e.Name()))
	}
}

type reading struct {
	actual string
	budget string
}

func formatBytes(v int64) string {
	return fmt.Sprintf("%dB", v)
}

func formatCPU(ms float64) string {
	return fmt.Sprintf("%.0fms", math.Round(ms))
}

func canonicalFlag(command, metric string, r reading) string {
	return fmt.Sprintf("watchdog %s %s %s>%s", command, metric, r.actual, r.budget)
}

// canonicalFlagRE matches exactly the line canonicalFlag writes. Reading only
// this shape rejects control characters, ANSI escapes and "<-- " at once.
var canonicalFlagRE = regexp.MustCompile(`^watchdog [A-Za-z0-9][A-Za-z0-9._ -]* (?:CPU -?[0-9]+ms>-?[0-9]+ms/30s|(?:RSS|GROWTH) -?[0-9]+B>-?[0-9]+B|FDS -?[0-9]+>-?[0-9]+)$`)

func warningLine(command, metric string, r reading, sustained time.Duration, mode Mode) string {
	ending := "(warning only; HERDSMAN_WATCHDOG=exit to exit)"
	if mode == ModeExit {
		ending = fmt.Sprintf("(exiting with code %d)", ExitWatchdog)
	}
	return fmt.Sprintf("herdsman watchdog: %s %s=%s budget=%s sustained=%s %s",
		command, metric, r.actual, r.budget, sustained, ending)
}

func recoveryLine(command, metric string) string {
	return fmt.Sprintf("herdsman watchdog: %s %s=recovered", command, metric)
}
