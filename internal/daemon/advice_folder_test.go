package daemon

import (
	"bytes"
	"errors"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/statedir"
)

// copied is each command of a text with all that a person copies.
var copied = func() *regexp.Regexp {
	const word = `(?:'[^']*'|\\'|[^\s'\\])+`
	return regexp.MustCompile(`(?:[A-Z_]+=(?:` + word + `)? )*` + word + ` (?:cloud login|cloud logout|daemon (?:--private-home ` + word + ` )?(?:run|install|uninstall|start|stop|restart|status))\b`)
}()

// copyShell makes a herdsman that says what it gets. typed runs a command in a shell with these
// variables, and returns the two that name a folder, and the arguments.
func copyShell(t *testing.T, dir, home string) (program string, typed func(command string, vars map[string]string) (map[string]string, []string)) {
	t.Helper()
	t.Setenv("HOME", home)
	program = filepath.Join(dir, "bin", "herdsman")
	if err := os.Mkdir(filepath.Dir(program), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(program, []byte("#!/bin/sh\nprintf '%s\\n' \"$HERDSMAN_STATE_DIR\" \"$HERDSMAN_PRIVATE_HOME\" \"$@\"\necho \"$*\" >> \"$0.ran\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	return program, func(command string, vars map[string]string) (map[string]string, []string) {
		t.Helper()
		sh := exec.CommandContext(t.Context(), "/bin/sh", "-c", command)
		sh.Env = []string{"PATH=" + filepath.Dir(program) + ":/usr/bin:/bin", "HOME=" + home}
		for name, value := range vars {
			sh.Env = append(sh.Env, name+"="+value)
		}
		out, err := sh.Output()
		words := strings.Split(string(out), "\n")
		if err != nil || len(words) < 5 {
			t.Fatalf("%s: %v, %q", command, err, out)
		}
		return map[string]string{statedir.Env: words[0], statedir.PrivateHomeEnv: words[1]}, words[2 : len(words)-1]
	}
}

// folderOf is the folder that herdsman takes from these variables and arguments.
func folderOf(vars map[string]string, args []string) (statedir.Dir, error) {
	option := ""
	if at := slices.Index(args, "--private-home"); at >= 0 {
		option = args[at+1]
	}
	return statedir.Resolve(option, func(name string) string { return vars[name] })
}

// A person copies the command to a shell that has the variables of this one, or to a shell that
// has none of them. It reaches the folder that the text speaks of in both. This runs what is
// printed, as sh reads it, and resolves the folder as herdsman does.
func TestACopiedCommandReachesItsFolder(t *testing.T) {
	const state, private = statedir.Env, statedir.PrivateHomeEnv
	both := []string{state, private}
	type asked struct {
		*ensureCase
		a     *AdminEnv
		errs  *bytes.Buffer
		usual string // The usual folder, where the daemon of the harness is.
	}
	daemon := func(args ...string) func(asked) (string, []string) {
		return func(c asked) (string, []string) {
			RunDaemon(c.a, args)
			said, _, _ := strings.Cut(c.errs.String(), "\nusage: ")
			return said, nil
		}
	}
	for name, k := range map[string]struct {
		variables []string
		// says returns a text, and the folder of each command in it when that is not this one.
		says func(asked) (string, []string)
	}{
		"a command that asks": {both, daemon("ops", "list")},
		"a refused install":   {[]string{state}, daemon("install")},
		"a refused uninstall": {[]string{state}, daemon("uninstall")},
		"a refused start":     {[]string{state}, daemon("start")},
		"a refused stop":      {[]string{state}, daemon("stop")},
		"a refused restart":   {[]string{state}, daemon("restart")},
		"start, not installed": {both, func(c asked) (string, []string) {
			return c.a.supervisor(c.home, c.ph, "").notInstalled().Error(), nil
		}},
		"a look": {both, func(c asked) (string, []string) { return c.a.Advice("").Look("it is older"), nil }},
		"the usage doctor": {both, func(c asked) (string, []string) {
			status, start, note := c.a.Advice("").Commands()
			return status + "\n" + start + "\n" + note, []string{c.ph, c.ph}
		}},
		"a way to the sign-in":  {both, func(c asked) (string, []string) { return c.a.Advice("").SignIn(), nil }},
		"a way to the sign-out": {both, func(c asked) (string, []string) { return c.a.Advice("").SignOut(), nil }},
		"an export": {both, func(c asked) (string, []string) {
			return c.a.Advice("").Missing("no daemon", SocketPath(c.ph), true), nil
		}},
		"a sign-in": {both, func(c asked) (string, []string) { return c.a.EnsureRunning(t.Context()).Error(), nil }},
		"no service manager": {both, func(c asked) (string, []string) {
			return c.a.supervisor(c.home, c.ph, "").runItYourself(errors.New("there is none")).Error(), nil
		}},
		"an older daemon": {both, func(c asked) (string, []string) {
			c.cfg.Version = older
			c.start()
			return daemon("status")(c)
		}},
		"a second daemon": {both, func(c asked) (string, []string) {
			c.start()
			return New(c.cfg).Start().Error(), nil
		}},
		"the service of another folder": {[]string{private}, func(c asked) (string, []string) {
			c.s.PrivateHome = filepath.Join(c.dir, "o'ther one")
			text, err := c.s.UnitText()
			if err != nil {
				t.Fatal(err)
			}
			writeUnit(t, c.s, text)
			c.s.PrivateHome = c.ph
			said, _ := daemon("start")(c)
			return said, []string{filepath.Join(c.dir, "o'ther one"), c.ph}
		}},
		"the daemon of another folder": {[]string{private}, func(c asked) (string, []string) {
			c.cfg.PrivateHome = c.usual
			c.start()
			said, _ := daemon("ops", "list")(c)
			return said, []string{c.usual}
		}},
	} {
		for _, variable := range k.variables {
			t.Run(name+", "+variable, func(t *testing.T) {
				c := asked{ensureCase: newEnsureCase(t, "linux"), errs: &bytes.Buffer{}}
				c.usual, c.ph = c.ph, filepath.Join(c.dir, "a b's")
				program, typed := copyShell(t, c.dir, c.home)
				c.s.Binary, c.s.PrivateHome = program, c.ph
				c.cfg.Executable, c.cfg.PrivateHome = program, c.ph
				if variable == state {
					c.cfg.Home = c.ph
				}
				c.a = &AdminEnv{Getenv: func(name string) string {
					return map[string]string{"PATH": filepath.Dir(program), variable: c.ph}[name]
				}, Stdout: &bytes.Buffer{}, Stderr: c.errs, Version: testVersion, Supervisor: c.s}
				said, folders := k.says(c)
				commands := copied.FindAllString(said, -1)
				if len(commands) == 0 {
					t.Fatalf("no command: %s", said)
				}
				for i, command := range commands {
					want := statedir.Dir{Root: c.ph, Overridden: variable == state}
					if len(folders) != 0 {
						want.Root = folders[i]
					}
					for _, vars := range []map[string]string{nil, {variable: c.ph}} {
						if got, err := folderOf(typed(command, vars)); err != nil || got != want {
							t.Errorf("%s with %q reaches %+v, want %+v: %v", command, vars, got, want, err)
						}
					}
				}
			})
		}
	}
}

// The address comes from outside. A shell must take it as one word and run nothing of it.
func TestTheAddressOfASignInIsOneWord(t *testing.T) {
	home := shortDir(t)
	program, typed := copyShell(t, home, home)
	a := &AdminEnv{Getenv: func(string) string { return "" }, Supervisor: &Supervisor{Home: home, Binary: program, GOOS: "linux"}}
	for _, address := range []string{"https://cloud.example.com:8443", "https://[::1]:8443", "https://a.example/$(id)'; id #"} {
		if _, args := typed(a.Advice("").SignInAt(address), nil); !slices.Equal(args, []string{"cloud", "login", "--url", address}) {
			t.Errorf("%q arrives as %q", address, args)
		}
	}
}

// An assignment before the first command ends with it, so the shell that gets the copy can have
// other values. The copy reaches the same folder there, and the same lock.
func TestACopiedCommandInTheShellOfTheFirst(t *testing.T) {
	const state, private = statedir.Env, statedir.PrivateHomeEnv
	home := shortDir(t)
	program, typed := copyShell(t, home, home)
	usual, other, own := filepath.Join(home, ".herdsman-private"), filepath.Join(home, "o'ther one"), filepath.Join(home, "a st'ate")
	type vars = map[string]string
	shells := []vars{}
	for _, s := range []string{"-", "", usual, other} {
		for _, p := range []string{"-", "", usual, other} {
			shell := vars{state: s, private: p}
			maps.DeleteFunc(shell, func(_, value string) bool { return value == "-" })
			shells = append(shells, shell)
		}
	}
	seen := map[statedir.Dir]int{}
	for _, shell := range shells {
		for _, first := range []struct {
			before vars
			option string
		}{
			{}, {vars{private: usual}, ""}, {vars{private: other}, ""}, {vars{private: ""}, ""}, {vars{state: own}, ""}, {vars{state: usual}, ""},
			{vars{state: "", private: usual}, ""}, {vars{state: "", private: other}, ""}, {nil, usual}, {nil, other}, {vars{state: ""}, usual}, {vars{state: ""}, other},
		} {
			has := maps.Clone(shell)
			maps.Copy(has, first.before)
			getenv := func(name string) string {
				if name == "PATH" {
					return filepath.Dir(program)
				}
				return has[name]
			}
			want, err := statedir.Resolve(first.option, getenv)
			if err != nil {
				continue // The first command was refused.
			}
			seen[want]++
			a := &AdminEnv{Getenv: getenv, LookupEnv: func(name string) (string, bool) { value, there := has[name]; return value, there },
				Supervisor: &Supervisor{Home: home, PrivateHome: want.Root, Binary: program, GOOS: "linux"}}
			advice := a.Advice(first.option)
			said := []string{advice.Look("it is older"), advice.Missing("no daemon", SocketPath(want.Root), false)}
			if first.option == "" { // Neither has that option.
				said = append(said, advice.SignIn())
				if !advice.Usual() {
					said = append(said, a.EnsureRunning(t.Context()).Error())
				}
			}
			short := len(has) == 0 && first.option == ""
			for _, text := range said {
				command := copied.FindString(text)
				if command == "" {
					t.Fatalf("no command: %s", text)
				}
				if got, err := folderOf(typed(command, shell)); err != nil || got != want || got.LockHome(home) != want.LockHome(home) {
					t.Errorf("the shell has %q, the first command %q and %q: %s reaches %+v, want %+v: %v", shell, first.before, first.option, command, got, want, err)
				}
				if bare := strings.HasPrefix(command, "herdsman ") && !strings.Contains(command, "--private-home"); bare != (short && !strings.HasSuffix(command, " install") && !strings.HasSuffix(command, " run")) {
					t.Errorf("the shell has %q, the first command %q and %q: %s", shell, first.before, first.option, command)
				}
			}
		}
	}
	if len(seen) != 5 {
		t.Errorf("not each kind of folder: %v", seen)
	}
}

// What was taken away from the first command alone, as env -u does, is not seen. A copy of what
// it advises then runs with the folder of the shell, and must not move the service to that one.
func TestACopiedCommandMovesNoService(t *testing.T) {
	another := func(c *ensureCase) {
		now := c.s.Binary
		c.s.Binary = "/opt/old/herdsman"
		c.stopped()
		c.s.Binary = now
	}
	for verb, k := range map[string]struct {
		before func(*ensureCase)
		first  []string
		code   int // That of the copy where the shell has a private home.
	}{
		"install": {another, []string{"ops", "list"}, 0},
		"start":   {(*ensureCase).stopped, []string{"ops", "list"}, 1},
		"restart": {func(c *ensureCase) {
			if _, err := c.s.Install(); err != nil {
				c.t.Fatal(err)
			}
			c.answersAs(older)
			c.f.calls = nil
		}, []string{"status"}, 0},
	} {
		for _, variable := range []string{statedir.Env, statedir.PrivateHomeEnv} {
			t.Run(verb+", "+variable, func(t *testing.T) {
				onBoth(t, func(t *testing.T, c *ensureCase) {
					program, typed := copyShell(t, c.dir, c.home)
					c.s.Binary = program
					k.before(c)
					path := filepath.Dir(program)
					var errs bytes.Buffer
					first := &AdminEnv{Getenv: func(name string) string { return map[string]string{"PATH": path}[name] }, Stdout: &bytes.Buffer{}, Stderr: &errs, Version: testVersion, Supervisor: c.s}
					RunDaemon(first, k.first)
					command := copied.FindString(errs.String())
					if !strings.HasSuffix(command, " "+verb) {
						t.Fatalf("no %s: %s", verb, errs.String())
					}
					had := c.unit()
					c.f.calls = nil
					c.cfg.Version = testVersion

					shell := map[string]string{variable: filepath.Join(c.dir, "b")}
					vars, args := typed(command, shell)
					errs.Reset()
					sup := *c.s
					want := k.code
					if folder, err := folderOf(vars, args); err != nil || folder.Overridden {
						want = -1 // Refused, by one of two exit codes.
					} else {
						sup.PrivateHome = folder.Root
					}
					second := &AdminEnv{Getenv: func(name string) string { return vars[name] }, Stdout: &bytes.Buffer{}, Stderr: &errs, Version: testVersion, Supervisor: &sup}
					code := RunDaemon(second, args[1:])
					if want >= 0 && code != want || want < 0 && code == 0 {
						t.Errorf("%s: exit %d: %s", command, code, errs.String())
					}
					unit := c.unit()
					if u := c.s.installedUnit(); u.folder != c.ph || code != 0 && unit != had {
						t.Errorf("%s: the service is for %s, want %s", command, u.folder, c.ph)
					}
					if code != 0 && (c.f.index("enable") >= 0 || c.f.index("restart") >= 0 || c.f.index("kickstart") >= 0) {
						t.Errorf("%s: %q", command, c.f.calls)
					}
				})
			})
		}
	}
}

// Without a service file nothing refuses the folder of the shell. A daemon that starts there can
// convert the data for good.
func TestACopiedCommandStartsNoOtherDaemon(t *testing.T) {
	for _, verb := range []string{"run", "restart"} {
		for _, variable := range []string{statedir.Env, statedir.PrivateHomeEnv} {
			t.Run(verb+", "+variable, func(t *testing.T) {
				c := newEnsureCase(t, "linux")
				program, typed := copyShell(t, c.dir, c.home)
				c.s.Binary = program
				a := &AdminEnv{Getenv: func(name string) string { return map[string]string{"PATH": filepath.Dir(program)}[name] }, Supervisor: c.s}
				s := a.supervisor(c.home, c.ph, "")
				said := s.runItYourself(errors.New("there is none")).Error()
				if verb == "restart" {
					c.start()
					l, ok := ReadAccountLock(c.home)
					if !ok {
						t.Fatal("no record")
					}
					said = s.checkIdentity(l).Error()
					c.stop() // As the text says to do first.
				}
				command := copied.FindString(said)
				if !strings.HasSuffix(command, " "+verb) {
					t.Fatalf("no %s: %s", verb, said)
				}
				vars, args := typed(command, map[string]string{variable: filepath.Join(c.dir, "b")})
				folder, err := folderOf(vars, args)
				if err != nil {
					if variable != statedir.Env {
						t.Error(err)
					}
					return // Two folders are named, so herdsman refuses.
				}
				if folder.Root != c.ph {
					t.Errorf("%s reaches %s, want %s", command, folder.Root, c.ph)
				}
				if verb == "run" {
					return
				}
				c.s.PrivateHome, c.s.Wait = folder.Root, time.Second
				if err := os.Remove(program + ".ran"); err != nil {
					t.Fatal(err)
				}
				_, _ = c.s.Restart() // The program here only says how it was started.
				if ran, err := os.ReadFile(program + ".ran"); string(ran) != "daemon run --private-home "+c.ph+"\n" {
					t.Errorf("it started %q, %v", ran, err)
				}
			})
		}
	}
}
