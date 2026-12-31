package main

import (
	"bytes"
	"encoding/base64"
	"errors"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestThePauseOfWorkIsLoggedOnce(t *testing.T) {
	var log bytes.Buffer
	paused, now := pausedWork(slog.New(slog.NewJSONHandler(&log, nil))), time.Now()
	last, wrong := now.Add(time.Hour), errors.New("the clock is wrong")
	for _, c := range []struct {
		now  time.Time
		err  error
		want string
	}{
		{last, nil, ""}, {last.Add(-time.Minute), nil, ""}, // So little is over at once.
		{now, wrong, ""}, {now, nil, "is paused"}, {now, nil, ""}, {last.Add(-time.Millisecond), nil, ""},
		{last, wrong, ""}, {last, nil, "has caught up"}, {last, nil, ""}, {now, nil, "is paused"},
	} {
		if err := paused(last, c.now, c.err); err != c.err {
			t.Errorf("the check gives %v, want %v", err, c.err)
		}
		if c.want == "" && log.Len() > 0 || !strings.Contains(log.String(), c.want) {
			t.Errorf("%v before the last date it says %q, want %q", last.Sub(c.now), log.String(), c.want)
		}
		log.Reset()
	}
}

// The clock of the server is ten years ahead for a while. The real program says so with a
// backup, and a restore needs the time of another clock.
func TestTheRealProgramRestoresDatesThatHaveNotCome(t *testing.T) {
	g := newPretendGoogle(t)
	program := g.program()
	t.Setenv("HERDSMAN_CLOUD_TEST", g.folder)
	t.Setenv("HOME", t.TempDir())
	t.Setenv("TMPDIR", t.TempDir())
	key, _ := receiptKey(t)
	dir := t.TempDir()
	at := func(name string) string { return filepath.Join(dir, name) }
	if err := os.WriteFile(at("key"), []byte(base64.StdEncoding.EncodeToString([]byte("0123456789abcdef0123456789abcdef"))+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	do := func(code int, says, not []string, args ...string) string {
		t.Helper()
		c := exec.Command(program, append([]string{"cloud"}, args...)...)
		text, _ := c.CombinedOutput()
		if c.ProcessState.ExitCode() != code {
			t.Fatalf("%v: %v\n%s", args[0], c.ProcessState, text)
		}
		for _, want := range says {
			if !strings.Contains(string(text), want) {
				t.Errorf("%s does not say %q:\n%s", args[0], want, text)
			}
		}
		for _, no := range not {
			if strings.Contains(string(text), no) {
				t.Errorf("%s says %q:\n%s", args[0], no, text)
			}
		}
		return string(text)
	}
	listen := freePort(t)
	address := "http://" + listen
	serve := func(folder string) (stop func() string) {
		t.Helper()
		run := startCloud(t, program, append(cloudOptions(folder, key), "--listen", listen)...)
		return func() string {
			t.Helper()
			if err := run.Process.Signal(syscall.SIGTERM); err != nil {
				t.Fatal(err)
			}
			if err := run.Wait(); err != nil {
				t.Fatalf("%v\n%s", err, run.log)
			}
			return run.log.String()
		}
	}
	backup := func(folder, out string, says, not []string) string {
		t.Helper()
		return do(0, says, not, "backup", "--folder", at(folder), "--backup-key-file", at("key"), "--out", at(out))
	}
	restore := func(code int, says, not []string, from, to string, more ...string) string {
		t.Helper()
		return do(code, says, not, append(append([]string{"restore", "--from", at(from), "--backup-key-file", at("key"), "--admin", "ada@example.org"}, cloudOptions(at(to), key)...), more...)...)
	}
	// dateAfter reads the date behind these words.
	dateAfter := func(text, words string) time.Time {
		t.Helper()
		_, rest, _ := strings.Cut(text, words)
		date, err := time.Parse(time.DateTime, rest[:min(len(rest), len(time.DateTime))])
		if err != nil {
			t.Fatalf("no date behind %q: %v\n%s", words, err, text)
		}
		return date
	}
	now := func(ahead time.Duration) string { return time.Now().Add(ahead).Format(time.RFC3339) }

	do(0, nil, nil, append(append(append([]string{"init"}, cloudOptions(at("cloud"), key)...), cloudSettings...), "--url", address)...)
	stop := serve(at("cloud"))
	g.computer(address, "ada@example.org").enter()
	if log := stop(); strings.Contains(log, "paused") {
		t.Errorf("a sound Cloud is paused:\n%s", log)
	}
	backup("cloud", "sound", nil, []string{"WARNING"})
	// A time that is over is refused for a sound copy too, and before all else.
	restore(1, []string{"more than 5 minutes before the clock"}, nil, "sound", "new", "--time", now(-6*time.Minute))
	restore(1, []string{"more than a minute behind the time"}, nil, "nothing-is-here", "new", "--time", now(2*time.Minute))
	restore(0, []string{"Nothing runs yet", "It is as it was on ", "Write this date down", "this date is wrong too", "from another clock of when this backup job started", "arrived elsewhere later"}, []string{"CAN BE WRONG", "This Cloud has dates up to"}, "sound", "from-sound")
	// Whoever gives the time does not trust the clock of the server, also when nothing shows it.
	repeat := []string{"Nothing runs yet", "BOTH DATES CAN BE WRONG", "from another clock of when this backup job started", "or an earlier time that you know", "If you know only when it arrived, or nothing, compare the people", "IT IS CLOSED"}
	noStart := []string{"Write this date down", "It is as it was on", "what was changed after 2"}
	noPause := append([]string{"This Cloud has dates up to", "takes no work in projects"}, noStart...)
	restore(0, repeat, noPause, "sound", "from-sound-too", "--time", now(0))

	const years = 10 * 365 * 24 * time.Hour
	g.pass(years)
	begun := time.Now().Add(years).Truncate(time.Second)
	stop = serve(at("cloud"))
	g.computer(address, "ada@example.org").enter()
	stop()
	// This one is made while the clock is ahead, and nothing shows it.
	backup("cloud", "meanwhile", nil, []string{"WARNING"})
	ended := time.Now().Add(years)
	g.pass(-years)
	text := backup("cloud", "later", []string{"WARNING", "more than a minute ahead", "--time", "encrypted"}, nil)
	date := dateAfter(text, "the last date in this backup is ")
	if date.Before(begun) || date.After(ended) {
		t.Errorf("the warning names %v, and the last change was between %v and %v", date, begun, ended)
	}
	for i, from := range []string{"meanwhile", "later"} {
		to := []string{"new", "newer"}[i]
		text := restore(1, []string{"set the clock right", "--time"}, nil, from, to)
		if got := dateAfter(text, "That date is "); !got.Equal(date) {
			t.Errorf("the restore of %q names %v, want %v", from, got, date)
		}
		if _, err := os.Lstat(at(to)); !os.IsNotExist(err) {
			t.Errorf("a refused restore leaves something: %v", err)
		}
		// Whoever repeats changes from a wrong date on leaves some out.
		text = restore(0, append([]string{"it takes no work in projects"}, repeat...), noStart, from, to, "--time", now(0))
		if got := dateAfter(text, "This Cloud has dates up to "); got.Before(date) || got.After(date.Add(time.Second)) {
			t.Errorf("the restore of %q names %v, want about %v", from, got, date)
		}
	}
	// The first try was refused, and the date has nearly come when somebody gives the time. The
	// pause is over then, and the date of the backup is as wrong as before.
	later := time.Until(date) - 45*time.Second
	g.pass(later)
	restore(0, repeat, noPause, "meanwhile", "nearly", "--time", now(later))
	g.pass(-later)
	g.pass(time.Second) // Google's times are whole seconds, and the epoch is not.
	stop = serve(at("new"))
	if p := g.computer(address, "ada@example.org").enter(); !p.GetPlatformAdmin() {
		t.Errorf("ada is %v", p)
	}
	log := stop()
	if got := dateAfter(log, `"until":"`); strings.Count(log, "work in projects is paused") != 1 || got.Before(date) || got.After(date.Add(time.Second)) {
		t.Errorf("the log does not say once that work is paused until %v:\n%s", date, log)
	}
	backup("new", "again", []string{"WARNING"}, nil)
}
