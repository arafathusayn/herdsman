package watchdog

import (
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// A flag file is named <command>-<pid>.flag. Its first line is the version of
// the format, and each other line is one active breach of that command.

const (
	maxFlagBytes = 64 << 10
	// flagLife is how long the flag of an ended process is shown and kept.
	flagLife = time.Hour
)

// flagVersions are the formats that this program reads and clears away.
var flagVersions = []string{Version}

// flagFolder is the folder that holds flags and nothing else.
const flagFolder = "herdsman-watchdog-flags"

// ResolveDir is the one place that names the flag folder. privateHome is that
// of daemon run --private-home, or "". It is "" when there is no absolute
// folder.
func ResolveDir(getenv func(string) string, privateHome string) string {
	base := getenv("HERDSMAN_WATCHDOG_DIR")
	for _, next := range []string{privateHome, getenv("HERDSMAN_STATE_DIR"), getenv("HERDSMAN_PRIVATE_HOME")} {
		if base == "" {
			base = next
		}
	}
	if home := getenv("HOME"); base == "" && home != "" {
		base = filepath.Join(home, ".herdsman-private")
	}
	if !filepath.IsAbs(base) {
		return ""
	}
	return filepath.Join(base, flagFolder)
}

// sanitizeCommand is a command as it stands in a file name.
func sanitizeCommand(command string) string {
	name := strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '.' || r == '_' || r == '-' {
			return r
		}
		return '-'
	}, command)
	if name == "" {
		return "watchdog"
	}
	return name
}

func flagFileName(command string, pid int) string {
	return fmt.Sprintf("%s-%d.flag", sanitizeCommand(command), pid)
}

// parseFlagName is the command, as in the name, and the process.
func parseFlagName(name string) (command string, pid int, ok bool) {
	base, ok := strings.CutSuffix(name, ".flag")
	i := strings.LastIndex(base, "-")
	if !ok || i <= 0 {
		return "", 0, false
	}
	pid, err := strconv.Atoi(base[i+1:])
	if err != nil || pid <= 0 || flagFileName(base[:i], pid) != name {
		return "", 0, false
	}
	return base[:i], pid, true
}

func canonicalFlag(command, metric string, r reading) string {
	return fmt.Sprintf("watchdog %s %s %s>%s", command, metric, r.actual, r.budget)
}

// canonicalFlagRE matches exactly the line canonicalFlag writes, so no other
// text, such as a control character, is ever shown.
var canonicalFlagRE = regexp.MustCompile(`^watchdog ([A-Za-z0-9][A-Za-z0-9._ -]*) (?:CPU -?[0-9]+ms>-?[0-9]+ms/30s|(?:RSS|GROWTH) -?[0-9]+B>-?[0-9]+B|FDS -?[0-9]+>-?[0-9]+)$`)

func flagBody(lines []string) []byte {
	lines = slices.Sorted(slices.Values(lines))
	return []byte(Version + "\n" + strings.Join(lines, "\n") + "\n")
}

// parseFlagBody is the flags of a file named after command. It refuses a file
// with any line that this program does not write under that name.
func parseFlagBody(command string, body []byte) ([]string, bool) {
	text, ok := strings.CutSuffix(string(body), "\n")
	lines := strings.Split(text, "\n")
	if !ok || len(lines) < 2 || !slices.Contains(flagVersions, lines[0]) {
		return nil, false
	}
	for _, line := range lines[1:] {
		m := canonicalFlagRE.FindStringSubmatch(line)
		if m == nil || sanitizeCommand(m[1]) != command {
			return nil, false
		}
	}
	return lines[1:], true
}
