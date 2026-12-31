package daemon

import (
	"path/filepath"
	"slices"
	"strings"
)

// systemUnitRoots are the folders in which only root puts units for every user.
var systemUnitRoots = []string{
	"/usr/lib/systemd/user", "/lib/systemd/user", "/usr/local/lib/systemd/user", "/etc/systemd/user", "/run/systemd/user",
}

// allServices is the folder, below a folder of units, whose drop-ins are for every service.
const allServices = "service.d"

// maxDropIn is more than a few timeouts take.
const maxDropIn = 16 << 10

// timeouts are the settings of a service that change only how long systemd waits for it and
// how it ends it then. A distribution sets some of them for every service.
var timeouts = []string{
	"TimeoutStartSec", "TimeoutStopSec", "TimeoutAbortSec", "TimeoutSec", "TimeoutStartFailureMode", "TimeoutStopFailureMode",
}

// harmless reports whether every drop-in of the list that systemd gives leaves the service
// what herdsman writes. Anything that is not clear is not harmless.
func (s *Supervisor) harmless(dropIns string) bool {
	if dropIns == "" {
		return true
	}
	// systemd can quote a path with a blank in it, or not, so such a list has no clear parts.
	if strings.ContainsFunc(dropIns, misreadInList) {
		return false
	}
	for path := range strings.SplitSeq(dropIns, " ") {
		if !s.onlyTimeouts(path) {
			return false
		}
	}
	return true
}

// keepsProgram reports whether the drop-ins of the list surely leave the program and the folder
// of the service as they are, wherever they come from.
func keepsProgram(dropIns string) bool {
	if strings.ContainsFunc(dropIns, misreadInList) {
		return false
	}
	for _, path := range strings.Fields(dropIns) {
		if text, err := readSmall(path, maxDropIn); err != nil || !setsOnlyTimeouts(string(text)) {
			return false
		}
	}
	return true
}

func misreadInList(r rune) bool {
	return r < ' ' || r == 0x7f || r == '"' || r == '\'' || r == '\\'
}

// onlyTimeouts reports whether path is a drop-in of the system for every service, and sets
// nothing but timeouts.
func (s *Supervisor) onlyTimeouts(path string) bool {
	if filepath.Clean(path) != path || filepath.Ext(path) != ".conf" {
		return false
	}
	roots := s.UnitRoots
	if roots == nil {
		roots = systemUnitRoots
	}
	// The file is judged where it really is. A root can itself be a link, as /lib is.
	file, err := filepath.EvalSymlinks(path)
	named, inside := false, false
	for _, root := range roots {
		named = named || filepath.Dir(path) == filepath.Join(root, allServices)
		if real, rootErr := filepath.EvalSymlinks(root); rootErr == nil {
			inside = inside || filepath.Dir(file) == filepath.Join(real, allServices)
		}
	}
	if err != nil || !named || !inside {
		return false
	}
	text, err := readSmall(file, maxDropIn)
	return err == nil && setsOnlyTimeouts(string(text))
}

// setsOnlyTimeouts reports whether a drop-in has nothing but comments, the section of a
// service and timeouts in it.
func setsOnlyTimeouts(text string) bool {
	service := false
	for line := range strings.SplitSeq(text, "\n") {
		if strings.HasSuffix(line, `\`) || strings.ContainsFunc(line, func(r rune) bool { return r < ' ' && r != '\t' }) {
			return false // It goes on in the next line, or systemd can see another line in it.
		}
		line = strings.Trim(line, " \t")
		key, _, setting := strings.Cut(line, "=")
		switch {
		case line == "" || line[0] == '#' || line[0] == ';':
		case line == "[Service]":
			service = true
		case !service || !setting || !slices.Contains(timeouts, strings.TrimRight(key, " \t")):
			return false
		}
	}
	return true
}
