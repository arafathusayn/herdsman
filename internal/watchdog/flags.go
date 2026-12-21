package watchdog

import (
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"
)

func ResolveDir(getenv func(string) string) string {
	if v := getenv("HERDSMAN_WATCHDOG_DIR"); v != "" {
		return v
	}
	base := getenv("HERDSMAN_STATE_DIR")
	if base == "" {
		base = getenv("HERDSMAN_PRIVATE_HOME")
	}
	if base == "" {
		base = filepath.Join(getenv("HOME"), ".herdsman-private")
	}
	return filepath.Join(base, "watchdog")
}

func resolveOptionsDir(opts Options, getenv func(string) string) string {
	if v := getenv("HERDSMAN_WATCHDOG_DIR"); v != "" {
		return v
	}
	if opts.StateDir != "" {
		return opts.StateDir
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

func writeFlagFile(dir, path string, flags map[string]string) error {
	if len(flags) == 0 {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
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
	if err := f.Chmod(0o644); err != nil {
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
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	seen := map[string]bool{}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".flag") {
			continue
		}
		b, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			continue
		}
		for _, line := range strings.Split(string(b), "\n") {
			line = strings.TrimSpace(line)
			if strings.HasPrefix(line, "watchdog ") {
				seen[line] = true
			}
		}
	}
	out := make([]string, 0, len(seen))
	for line := range seen {
		out = append(out, line)
	}
	sort.Strings(out)
	return out
}

func pidAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	p, err := os.FindProcess(pid)
	if err != nil {
		return false
	}
	err = p.Signal(syscall.Signal(0))
	if err == nil || errors.Is(err, syscall.EPERM) {
		return true
	}
	return false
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
	return fmt.Sprintf("watchdog %s %s %s>=%s", command, metric, r.actual, r.budget)
}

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
