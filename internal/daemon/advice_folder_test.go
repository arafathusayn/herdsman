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

	"github.com/arafathusayn/herdsman/internal/statedir"
)

// copied is each command of a text with all that a person copies.
var copied = func() *regexp.Regexp {
	const word = `(?:'[^']*'|\\'|[^\s'\\])+`
	return regexp.MustCompile(`(?:[A-Z_]+=(?:` + word + `)? )*` + word + ` (?:cloud login|daemon (?:--private-home ` + word + ` )?(?:run|install|uninstall|start|stop|restart|status))\b`)
}()

// copyShell makes a herdsman that says what it gets, and returns it with a function that runs a
// command in a shell with these variables, and resolves the folder as herdsman does.
func copyShell(t *testing.T, dir, home string) (string, func(command string, vars map[string]string) statedir.Dir) {
	t.Helper()
	t.Setenv("HOME", home)
	program := filepath.Join(dir, "bin", "herdsman")
	if err := os.Mkdir(filepath.Dir(program), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(program, []byte("#!/bin/sh\nprintf '%s\\n' \"$HERDSMAN_STATE_DIR\" \"$HERDSMAN_PRIVATE_HOME\" \"$@\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	return program, func(command string, vars map[string]string) statedir.Dir {
		t.Helper()
		sh := exec.CommandContext(t.Context(), "/bin/sh", "-c", command)
		sh.Env = []string{"PATH=" + filepath.Dir(program) + ":/usr/bin:/bin", "HOME=" + home}
		for name, value := range vars {
			sh.Env = append(sh.Env, name+"="+value)
		}
		out, err := sh.Output()
		words := strings.Split(string(out), "\n")
		if err != nil || len(words) < 4 {
			t.Fatalf("%s: %v, %q", command, err, out)
		}
		option := ""
		if at := slices.Index(words, "--private-home"); at >= 0 {
			option = words[at+1]
		}
		got, err := statedir.Resolve(option, func(name string) string {
			return map[string]string{statedir.Env: words[0], statedir.PrivateHomeEnv: words[1]}[name]
		})
		if err != nil {
			t.Errorf("%s with %q: %v", command, vars, err)
		}
		return got
	}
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
		"a way to the sign-in": {both, func(c asked) (string, []string) { return c.a.Advice("").SignIn(), nil }},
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
				program, reach := copyShell(t, c.dir, c.home)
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
						if got := reach(command, vars); got != want {
							t.Errorf("%s with %q reaches %+v, want %+v", command, vars, got, want)
						}
					}
				}
			})
		}
	}
}

// An assignment before the first command ends with it, so the shell that gets the copy can have
// other values. The copy reaches the same folder there, and the same lock.
func TestACopiedCommandInTheShellOfTheFirst(t *testing.T) {
	const state, private = statedir.Env, statedir.PrivateHomeEnv
	home := shortDir(t)
	program, reach := copyShell(t, home, home)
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
				if got := reach(command, shell); got != want || got.LockHome(home) != want.LockHome(home) {
					t.Errorf("the shell has %q, the first command %q and %q: %s reaches %+v, want %+v", shell, first.before, first.option, command, got, want)
				}
				if bare := strings.HasPrefix(command, "herdsman ") && !strings.Contains(command, "--private-home"); bare != short {
					t.Errorf("the shell has %q, the first command %q and %q: %s", shell, first.before, first.option, command)
				}
			}
		}
	}
	if len(seen) != 5 {
		t.Errorf("not each kind of folder: %v", seen)
	}
}
