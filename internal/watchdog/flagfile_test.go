package watchdog

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

const (
	line1 = "watchdog web RSS 2B>1B"
	line2 = "watchdog web FDS 9>4"
	gone  = 1 << 30 // no process has this number
)

func safeDir(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "flags")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	return dir
}

// put writes a file as something else than this process would.
func put(t *testing.T, path, body string, age time.Duration) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	at := time.Now().Add(-age)
	if err := os.Chtimes(path, at, at); err != nil {
		t.Fatal(err)
	}
}

func body(lines ...string) string { return Version + "\n" + strings.Join(lines, "\n") + "\n" }

func has(t *testing.T, path, want string) {
	t.Helper()
	if got, err := os.ReadFile(path); err != nil || string(got) != want {
		t.Fatalf("%s = %q, %v; want %q", filepath.Base(path), got, err, want)
	}
}

func isGone(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		t.Fatalf("%s is there: %v", filepath.Base(path), err)
	}
}

func write(t *testing.T, f *flagFile, lines ...string) {
	t.Helper()
	if err := f.Write(lines); err != nil {
		t.Fatal(err)
	}
}

func TestResolveDir(t *testing.T) {
	const f = "/" + flagFolder
	for _, c := range []struct {
		env     map[string]string
		private string
		want    string
	}{
		{map[string]string{"HERDSMAN_WATCHDOG_DIR": "/w", "HERDSMAN_STATE_DIR": "/s", "HOME": "/h"}, "/d", "/w" + f},
		{map[string]string{"HERDSMAN_STATE_DIR": "/s", "HERDSMAN_PRIVATE_HOME": "/p", "HOME": "/h"}, "/d", "/d" + f},
		{map[string]string{"HERDSMAN_STATE_DIR": "/s", "HERDSMAN_PRIVATE_HOME": "/p", "HOME": "/h"}, "", "/s" + f},
		{map[string]string{"HERDSMAN_PRIVATE_HOME": "/p", "HOME": "/h"}, "", "/p" + f},
		{map[string]string{"HERDSMAN_STATE": "/scratch", "HOME": "/h"}, "", "/h/.herdsman-private" + f},
		{map[string]string{"HERDSMAN_WATCHDOG_DIR": "rel", "HOME": "/h"}, "", ""},
		{map[string]string{}, "", ""},
	} {
		if got := ResolveDir(mapGetenv(c.env), c.private); got != c.want {
			t.Errorf("ResolveDir(%v, %q) = %q, want %q", c.env, c.private, got, c.want)
		}
	}
}

func TestFlagFileOfOneProcess(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "private", flagFolder)
	f := newFlagFile(dir, "watch prs")
	write(t, f) // nothing was published: nothing to take away
	isGone(t, dir)
	write(t, f, "watchdog watch prs RSS 2B>1B", "watchdog watch prs FDS 9>4")
	has(t, f.path, body("watchdog watch prs FDS 9>4", "watchdog watch prs RSS 2B>1B"))
	if filepath.Base(f.path) != fmt.Sprintf("watch-prs-%d.flag", os.Getpid()) {
		t.Fatalf("path = %s", f.path)
	}
	for path, want := range map[string]os.FileMode{filepath.Dir(dir): 0o700, dir: 0o700, f.path: 0o600} {
		if fi, err := os.Stat(path); err != nil || fi.Mode().Perm() != want {
			t.Fatalf("mode of %s = %v, %v", path, fi, err)
		}
	}
	write(t, f, "watchdog watch prs FDS 9>4")
	has(t, f.path, body("watchdog watch prs FDS 9>4"))
	write(t, f)
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Fatalf("left behind: %v", entries)
	}
	write(t, f, "watchdog watch prs FDS 9>4")
	has(t, f.path, body("watchdog watch prs FDS 9>4"))
}

func TestFirstFlagTakesNoOtherFile(t *testing.T) {
	for name, old := range map[string]struct {
		body string
		age  time.Duration
	}{
		"text of a person":  {"my notes\n", 2 * time.Hour},
		"a recent flag":     {body(line1), time.Minute},
		"another command":   {body("watchdog wait RSS 2B>1B"), 2 * time.Hour},
		"one line too many": {body(line1, "my notes"), 2 * time.Hour},
		"no last newline":   {strings.TrimSuffix(body(line1), "\n"), 2 * time.Hour},
		"an unknown format": {"watchdog/9.0.0\n" + line1 + "\n", 2 * time.Hour},
		"an empty file":     {"", 2 * time.Hour},
		// Its process has the number of a living one: this one. It is not surely gone.
		"an old flag": {body(line1), 2 * time.Hour},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFlagFile(safeDir(t), "web")
			put(t, f.path, old.body, old.age)
			for range 2 {
				if err := f.Write([]string{line2}); err == nil || !strings.Contains(err.Error(), "it stays") {
					t.Fatalf("err = %v", err)
				}
			}
			write(t, f)
			has(t, f.path, old.body)
			if entries, _ := os.ReadDir(filepath.Dir(f.path)); len(entries) != 1 {
				t.Fatalf("left behind: %v", entries)
			}
		})
	}
	t.Run("a link", func(t *testing.T) {
		f := newFlagFile(safeDir(t), "web")
		target := filepath.Join(t.TempDir(), "target")
		put(t, target, body(line1), 2*time.Hour)
		if err := os.Symlink(target, f.path); err != nil {
			t.Fatal(err)
		}
		if err := f.Write([]string{line2}); err == nil {
			t.Fatal("wrote over a link")
		}
		write(t, f)
		has(t, target, body(line1))
		if _, err := os.Readlink(f.path); err != nil {
			t.Fatal(err)
		}
	})
}

// What takes the place of the flag after it was published stays: also when it
// has the same text, and also when it is the same file with another text.
func TestReplacedFlagStays(t *testing.T) {
	replace := map[string]func(t *testing.T, path string) string{
		"another file": func(t *testing.T, path string) string {
			next := path + ".next"
			put(t, next, "my notes\n", 0)
			if err := os.Rename(next, path); err != nil {
				t.Fatal(err)
			}
			return "my notes\n"
		},
		"another file with the same text": func(t *testing.T, path string) string {
			next := path + ".next"
			put(t, next, body(line1), 0)
			if err := os.Rename(next, path); err != nil {
				t.Fatal(err)
			}
			return body(line1)
		},
		"another text": func(t *testing.T, path string) string {
			put(t, path, "my notes\n", 0)
			return "my notes\n"
		},
		"an old flag of the same command": func(t *testing.T, path string) string {
			next := path + ".next"
			put(t, next, body(line2), 2*time.Hour)
			if err := os.Rename(next, path); err != nil {
				t.Fatal(err)
			}
			return body(line2)
		},
		"an old edit in place": func(t *testing.T, path string) string {
			put(t, path, body(line2), 2*time.Hour)
			return body(line2)
		},
	}
	for name, by := range replace {
		t.Run(name+", then the end", func(t *testing.T) {
			f := newFlagFile(safeDir(t), "web")
			write(t, f, line1)
			want := by(t, f.path)
			write(t, f)
			has(t, f.path, want)
		})
		t.Run(name+", then another metric", func(t *testing.T) {
			f := newFlagFile(safeDir(t), "web")
			write(t, f, line1)
			want := by(t, f.path)
			if err := f.Write([]string{line1, line2}); err == nil {
				t.Fatal("took the place of a file that is not its own")
			}
			has(t, f.path, want)
			write(t, f) // the recovery
			has(t, f.path, want)
			if err := f.Write([]string{line1}); err == nil { // and the next breach
				t.Fatal("took the place of a file that is not its own")
			}
			has(t, f.path, want)
		})
		t.Run(name+" between a recovery and the next breach", func(t *testing.T) {
			f := newFlagFile(safeDir(t), "web")
			write(t, f, line1)
			write(t, f)
			want := by(t, f.path)
			if err := f.Write([]string{line1}); err == nil {
				t.Fatal("took the place of a file that is not its own")
			}
			has(t, f.path, want)
		})
	}
	t.Run("removed by someone", func(t *testing.T) {
		f := newFlagFile(safeDir(t), "web")
		write(t, f, line1)
		if err := os.Remove(f.path); err != nil {
			t.Fatal(err)
		}
		write(t, f, line2)
		has(t, f.path, body(line2))
	})
}

func TestTrimStale(t *testing.T) {
	dir := safeDir(t)
	old := 2 * time.Hour
	name := func(command string, pid int) string { return filepath.Join(dir, flagFileName(command, pid)) }
	put(t, name("old", gone), body("watchdog old RSS 2B>1B"), old)
	keep := map[string]string{
		name("recent", gone):              body("watchdog recent RSS 2B>1B"),
		name("live", os.Getpid()):         body("watchdog live RSS 2B>1B"),
		name("root", 1):                   body("watchdog root RSS 2B>1B"), // lives, and no signal reaches it
		name("mixed", gone):               body("watchdog mixed RSS 2B>1B", "my notes"),
		name("other", gone):               body("watchdog web RSS 2B>1B"),
		name("big", gone):                 body(slices.Repeat([]string{"watchdog big RSS 2B>1B"}, maxFlagBytes/20)...),
		name("later", gone):               "watchdog/9.0.0\nwatchdog later RSS 2B>1B\n",
		filepath.Join(dir, "notes.flag"):  body("watchdog notes RSS 2B>1B"),
		filepath.Join(dir, "old-007.txt"): "text",
	}
	for path, b := range keep {
		age := old
		if strings.Contains(path, "recent") {
			age = time.Minute
		}
		put(t, path, b, age)
	}
	shared := name("shared", gone)
	put(t, shared, body("watchdog shared RSS 2B>1B"), old)
	if err := os.Chmod(shared, 0o666); err != nil {
		t.Fatal(err)
	}
	trimStale(dir, time.Now())
	isGone(t, name("old", gone))
	for path, b := range keep {
		has(t, path, b)
	}
	has(t, shared, body("watchdog shared RSS 2B>1B"))
}

func TestReadFlags(t *testing.T) {
	dir := safeDir(t)
	me := os.Getpid()
	name := func(command string, pid int) string { return filepath.Join(dir, flagFileName(command, pid)) }
	put(t, name("web", me), body(line2, line1), 2*time.Hour)
	put(t, name("wait", gone), body("watchdog wait RSS 2B>1B"), 30*time.Minute)
	for command, b := range map[string]string{
		"ansi":  body("watchdog ansi FDS 99>3 \x1b[31mRED\x07"),
		"arrow": body("watchdog arrow <-- bar"),
		"shape": body("watchdog shape RSS 2B>=1B"),
		"mixed": body("watchdog mixed RSS 2B>1B", "watchdog mixed text"),
		"plain": "watchdog plain RSS 2B>1B\n",
		"big":   body(slices.Repeat([]string{"watchdog big RSS 2B>1B"}, maxFlagBytes/20)...),
	} {
		put(t, name(command, me), b, 0)
	}
	put(t, name("old", gone), body("watchdog old RSS 2B>1B"), 2*time.Hour)
	put(t, name("open", me), body("watchdog open RSS 2B>1B"), 0)
	if err := os.Chmod(name("open", me), 0o666); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(t.TempDir(), "target")
	put(t, target, body("watchdog link RSS 2B>1B"), 0)
	if err := os.Symlink(target, name("link", me)); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(name("fifo", me), 0o600); err != nil {
		t.Fatal(err)
	}
	read := make(chan []string, 1)
	go func() { read <- ReadFlags(dir) }()
	want := []string{"watchdog wait RSS 2B>1B (exited)", line2, line1}
	if got := within(t, read, "the flags beside a pipe"); !slices.Equal(got, want) {
		t.Fatalf("flags = %q, want %q", got, want)
	}
	if got := ReadFlags(filepath.Join(dir, "missing")); got != nil {
		t.Fatalf("no folder: %q", got)
	}
}

func TestUnsafeFolders(t *testing.T) {
	good := safeDir(t)
	put(t, filepath.Join(good, flagFileName("web", os.Getpid())), body(line1), 0)
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(good, link); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "file")
	put(t, file, "", 0)
	open := safeDir(t)
	put(t, filepath.Join(open, flagFileName("web", os.Getpid())), body(line1), 0)
	if err := os.Chmod(open, 0o770); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{link, link + "/", link + "/.", file, open, "rel"} {
		if got := ReadFlags(dir); got != nil {
			t.Errorf("ReadFlags(%s) = %q", dir, got)
		}
		if err := newFlagFile(dir, "mcp").Write([]string{"watchdog mcp RSS 2B>1B"}); err == nil {
			t.Errorf("wrote in %s", dir)
		}
	}
	has(t, filepath.Join(good, flagFileName("web", os.Getpid())), body(line1))
}

func TestFolderThatTurnsUnsafe(t *testing.T) {
	f := newFlagFile(safeDir(t), "web")
	write(t, f, line1)
	if err := os.Chmod(filepath.Dir(f.path), 0o777); err != nil {
		t.Fatal(err)
	}
	write(t, f)
	has(t, f.path, body(line1))
}

func TestFlagNames(t *testing.T) {
	for _, name := range []string{"noflag", "web-123", "web-abc.flag", "web-0.flag", "web-.flag", "-5.flag", "web-007.flag", "we b-5.flag", "web--5.flag.flag"} {
		if c, pid, ok := parseFlagName(name); ok {
			t.Errorf("parseFlagName(%q) = %q, %d", name, c, pid)
		}
	}
	if c, pid, ok := parseFlagName(flagFileName("launch --view", 12)); c != "launch---view" || pid != 12 || !ok {
		t.Errorf("got %q, %d, %v", c, pid, ok)
	}
	if got := sanitizeCommand(""); got != "watchdog" {
		t.Errorf("no command = %q", got)
	}
	if pidAlive(0) || pidAlive(-3) || !pidAlive(os.Getpid()) || os.Getuid() != 0 && pidAlive(1) {
		t.Error("pidAlive")
	}
}

func TestLines(t *testing.T) {
	for metric, r := range map[string]reading{"CPU": {"10ms", "5ms/30s"}, "RSS": {"40B", "30B"}, "FDS": {"12", "4"}} {
		line := canonicalFlag("watch prs", metric, r)
		if line != "watchdog watch prs "+metric+" "+r.actual+">"+r.budget {
			t.Errorf("flag = %q", line)
		}
		if got, ok := parseFlagBody("watch-prs", flagBody([]string{line})); !ok || !slices.Equal(got, []string{line}) {
			t.Errorf("%q does not read back: %q, %v", line, got, ok)
		}
	}
	if !bytes.HasPrefix(flagBody([]string{line1}), []byte("watchdog/0.1.0\n")) {
		t.Error("the file does not say its version")
	}
}
