package daemon

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

// A bare herdsman is only for the one that a shell finds first.
func TestTheWordForTheProgram(t *testing.T) {
	dir := t.TempDir()
	put := func(name string, mode os.FileMode) string {
		t.Helper()
		file := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, nil, mode); err != nil {
			t.Fatal(err)
		}
		return file
	}
	old := put("old/herdsman", 0o700)
	own := put("Cellar/herdsman/1.0.0/bin/herdsman", 0o700)
	put("no program/herdsman", 0o600)
	if err := os.MkdirAll(filepath.Join(dir, "a folder", "herdsman"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "bin"), 0o700); err != nil {
		t.Fatal(err)
	}
	linkTo(t, own, filepath.Join(dir, "bin", "herdsman"))
	spaced := put("my own/herdsman", 0o700)
	in := func(names ...string) string {
		for i, name := range names {
			if name != "" && name != "." {
				names[i] = filepath.Join(dir, name)
			}
		}
		return strings.Join(names, string(filepath.ListSeparator))
	}
	for name, k := range map[string]struct{ path, program, word string }{
		"a link to it is first":          {in("bin", "old"), own, "herdsman"},
		"others do not count":            {in("missing", "no program", "a folder", "bin"), own, "herdsman"},
		"an old one is first":            {in("old", "bin"), own, own},
		"it is the old one":              {in("old", "bin"), old, "herdsman"},
		"none":                           {"", own, own},
		"a blank in it":                  {in("old"), spaced, "'" + spaced + "'"},
		"no other one before it matters": {in("missing", "my own", "old"), spaced, "herdsman"},
	} {
		if got := programWord(k.program, firstOnPath(k.path)); got != k.word {
			t.Errorf("%s: %s, want %s", name, got, k.word)
		}
	}
	t.Chdir(filepath.Join(dir, "bin"))
	if got := firstOnPath(in(".", "bin")); got != "" {
		t.Errorf("it depends on the folder: %s", got)
	}
}

// advised is each command of a text, as far as it changes something.
var advised = regexp.MustCompile(`('[^']*'|/\S+|herdsman) daemon (--private-home ('[^']*'|\S+) )?(install|uninstall|start|stop|restart|status|run)\b`)

// Each place that advises a command is asked in each state of the service file, on one system
// with this herdsman first on PATH and the usual folder, and on the other one with an older one
// there and a folder of its own. What a text advises is then done, as a shell reads it. The service must not move to
// another folder or program, and a changed file is lost only where the text says so.
func TestEveryAdviceIsFollowed(t *testing.T) {
	asService := func(c *ensureCase) {
		c.f.loaded = true
		c.answersAs(older)
	}
	places := map[string]func(*testing.T, *ensureCase, func(...string) string) string{
		"start, an older daemon answers": func(_ *testing.T, c *ensureCase, run func(...string) string) string {
			asService(c)
			return run("start")
		},
		"status, an older daemon answers": func(_ *testing.T, c *ensureCase, run func(...string) string) string {
			asService(c)
			return run("status")
		},
		"status, an older daemon by hand": func(_ *testing.T, c *ensureCase, run func(...string) string) string {
			c.answersAs(older)
			return run("status")
		},
		"start, nothing runs": func(_ *testing.T, _ *ensureCase, run func(...string) string) string { return run("start") },
		"start, a daemon by hand": func(_ *testing.T, c *ensureCase, run func(...string) string) string {
			c.start()
			return run("start")
		},
		"cloud login, older data": func(t *testing.T, c *ensureCase, _ func(...string) string) string {
			oldAccount(t, c.ph)
			return c.ensureSays()
		},
		"cloud login, data that cannot be read": func(t *testing.T, c *ensureCase, _ func(...string) string) string {
			path := filepath.Join(c.ph, "daemon", "account.db")
			_ = os.MkdirAll(filepath.Dir(path), 0o700)
			if err := os.WriteFile(path, []byte(strings.Repeat("x", 4096)), 0o600); err != nil {
				t.Fatal(err)
			}
			defer os.Remove(path) // No daemon of this test could start with it.
			return c.ensureSays()
		},
		"cloud login": func(_ *testing.T, c *ensureCase, _ func(...string) string) string { return c.ensureSays() },
		"a restart outside the service manager": func(_ *testing.T, c *ensureCase, _ func(...string) string) string {
			return c.s.backToTheService(true)
		},
		"such a restart that failed": func(_ *testing.T, c *ensureCase, _ func(...string) string) string {
			return c.s.backToTheService(false)
		},
		"a restart of the service that failed": func(_ *testing.T, c *ensureCase, _ func(...string) string) string {
			return c.s.staleUnit(errors.New("it failed")).Error()
		},
	}
	files := []string{"none", "own", "own, changed", "another program", "another folder", "no folder"}
	for place, ask := range places {
		t.Run(place, func(t *testing.T) {
			onBoth(t, func(t *testing.T, first *ensureCase) {
				for i, file := range files {
					c := first
					if i > 0 {
						c = newEnsureCase(t, first.s.GOOS)
					}
					// Each state is there with both on one of the systems.
					plain := (i%2 == 0) == (c.s.GOOS == "linux")
					t.Log(file, plain)
					followAdvice(t, c, file, plain, ask)
					c.stop()
				}
			})
		})
	}
}

var withoutFolder = regexp.MustCompile(`(?s) --private-home "[^"]*"|<string>--private-home</string>\s*<string>[^<]*</string>`)

// Only a file in the form that herdsman writes says which program runs in which folder.
func TestTheAdviceForAnUnclearServiceFile(t *testing.T) {
	for _, goos := range []string{"darwin", "linux"} {
		s := &Supervisor{Home: t.TempDir(), PrivateHome: "/srv/own", Plain: "/srv/own", Binary: "/opt/herdsman", OnPath: "/opt/herdsman", GOOS: goos}
		text, err := s.UnitText()
		if err != nil {
			t.Fatal(err)
		}
		for name, text := range map[string]string{
			"no folder":          withoutFolder.ReplaceAllString(text, ""),
			"another form":       "[Service]\nExecStart=/bin/sh -c 'exec herdsman'\n",
			"empty":              "",
			"a state folder":     text + "Environment=HERDSMAN_STATE_DIR=/srv/other\n",
			"a program before":   strings.NewReplacer(`ExecStart="`, `ExecStart="/usr/bin/env" "`, "<string>/opt", "<string>/usr/bin/env</string><string>/opt").Replace(text),
			"a relative program": strings.Replace(text, "/opt/herdsman", "herdsman", 1),
		} {
			writeUnit(t, s, text)
			t.Log(goos, name)
			says(t, s.serviceAdvice("start"), "look at it before you change anything", "herdsman daemon status", "not", "install", "daemon start")
			says(t, s.backToTheService(true), "herdsman daemon status", "not", "install", "daemon start")
			if u := s.installedUnit(); u.program != "" && u.folder != "" {
				t.Errorf("it is not clear, and reads %q", u)
			}
		}
	}
}

func (c *ensureCase) ensureSays() string {
	if err := c.ensure(); err != nil {
		return err.Error()
	}
	return ""
}

// oldAccount is an account database that a start would convert.
func oldAccount(t *testing.T, ph string) {
	t.Helper()
	path := filepath.Join(ph, "daemon", "account.db")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
}

func followAdvice(t *testing.T, c *ensureCase, file string, plain bool, ask func(*testing.T, *ensureCase, func(...string) string) string) {
	t.Helper()
	put := func(name string) string {
		path := filepath.Join(c.dir, name, "herdsman")
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("#!/bin/sh\nexit 0\n"), 0o700); err != nil {
			t.Fatal(err)
		}
		return path
	}
	own, before := put("new bin"), put("old bin")
	path := filepath.Dir(own) + ":" + filepath.Dir(before)
	if !plain {
		path = filepath.Dir(before) + ":" + filepath.Dir(own)
		folder := filepath.Join(c.dir, "a folder")
		if err := os.Mkdir(folder, 0o700); err != nil {
			t.Fatal(err)
		}
		c.ph, c.cfg.PrivateHome, c.s.PrivateHome, c.s.Plain = folder, folder, folder, filepath.Join(c.dir, "usual")
	}
	c.s.Binary, c.s.OnPath, c.s.Wait = own, firstOnPath(path), 500*time.Millisecond
	text, err := c.s.UnitText()
	if err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(c.dir, "other")
	switch file {
	case "own, changed":
		text += "\n"
	case "another program":
		text = strings.Replace(text, own, before, 1)
	case "another folder":
		text = strings.ReplaceAll(text, c.ph, other)
	case "no folder":
		text = withoutFolder.ReplaceAllString(text, "")
	}
	if file != "none" {
		writeUnit(t, c.s, text)
	}
	// run is one command as a shell starts it, with the program that it finds.
	run := func(program string, args ...string) (string, int) {
		sup := *c.s
		if sup.Binary = program; program == "herdsman" {
			sup.Binary = firstOnPath(path)
		}
		if at := slices.Index(args, "--private-home"); at >= 0 {
			if sup.PrivateHome = args[at+1]; sup.PrivateHome != c.ph {
				sup.Wait = 200 * time.Millisecond // No daemon of this test answers there.
			}
		} else {
			sup.PrivateHome = c.s.Plain
		}
		var errs bytes.Buffer
		a := &AdminEnv{Getenv: func(k string) string {
			return map[string]string{"PATH": path, "HERDSMAN_PRIVATE_HOME": c.s.Plain}[k]
		}, Stdout: &bytes.Buffer{}, Stderr: &errs, Version: testVersion, Supervisor: &sup}
		code := RunDaemon(a, args)
		return errs.String(), code
	}
	said := ask(t, c, func(args ...string) string {
		said, _ := run(own, append([]string{"--private-home", c.ph}, args...)...)
		return said
	})
	had, _ := os.ReadFile(c.s.UnitPath())
	c.s.Wait = 3 * time.Second
	c.f.calls = nil
	replaces := strings.Contains(said, "It replaces the service file "+c.s.UnitPath()+", also your own changes in it")
	// The way to another folder is a choice of its own, which says what it takes.
	said, choice, moves := strings.Cut(said, "To have a service for this folder in its place:")
	if moves && (file != "another folder" || !replaces || !strings.Contains(choice, "ends what that service does now")) {
		t.Errorf("it moves the service: %s%s", said, choice)
	}
	for _, m := range advised.FindAllStringSubmatch(said, -1) {
		out, err := exec.CommandContext(context.Background(), "/bin/sh", "-c", "printf '%s\\n' "+m[0]).Output()
		if err != nil {
			t.Fatal(err)
		}
		words, verb := strings.Split(strings.TrimSuffix(string(out), "\n"), "\n"), m[4]
		if verb == "status" || verb == "run" {
			continue
		}
		if verb == "restart" && !c.f.loaded {
			c.s.Wait = 700 * time.Millisecond // The program that it starts never answers.
		}
		errs, code := run(words[0], words[2:]...)
		if (verb == "install" || verb == "start") && code != 0 && file != "another folder" {
			t.Errorf("%s: exit %d, %s", m[0], code, errs)
		}
		if verb == "install" {
			if got := c.s.installedUnit(); got != (installedUnit{own, c.ph}) {
				t.Errorf("%s: the service is now %q", m[0], got)
			}
		}
	}
	now, _ := os.ReadFile(c.s.UnitPath())
	if file != "none" && !bytes.Equal(had, now) && !replaces {
		t.Errorf("the file was changed without a word: %s", said)
	}
	u, want := c.s.installedUnit(), installedUnit{own, c.ph}
	if file == "another folder" {
		want.folder = other
	}
	for _, call := range c.f.calls {
		starts := strings.Contains(call, "enable --now") || strings.Contains(call, "bootstrap") || strings.Contains(call, "kickstart") || strings.Contains(call, "restart "+systemdUnit)
		changes := starts || strings.Contains(call, "disable") || strings.Contains(call, "bootout")
		if starts && u != want || changes && file == "another folder" && !strings.Contains(said, "--private-home "+other+" start") {
			t.Errorf("%s: it started or changed %q: %s", call, u, said)
		}
		if changes && file == "no folder" {
			t.Errorf("%s: it changed a service that is not known: %s", call, said)
		}
	}
}

// systemd can have the service from a folder that is not looked at. An install would then go
// before that file, whatever it is for.
func TestAServiceFromElsewhereIsNotMissing(t *testing.T) {
	c := newEnsureCase(t, "linux")
	c.f.fail = map[string]error{"enable": errors.New("it failed")}
	if err := c.s.Start(); err == nil || !strings.Contains(err.Error(), "not installed") {
		t.Errorf("there is none: %v", err)
	}
	c.s.Query = func(name string, args ...string) (string, error) {
		out, err := c.f.query(name, args...)
		return strings.Replace(strings.Replace(out, "LoadState=not-found", "LoadState=loaded", 1), "FragmentPath=\n", "FragmentPath=/etc/systemd/user/herdsman-daemon.service\n", 1), err
	}
	if err := c.s.Start(); err == nil || strings.Contains(err.Error(), "install") || !strings.Contains(err.Error(), "herdsman daemon status") {
		t.Errorf("there is one: %v", err)
	}
}
