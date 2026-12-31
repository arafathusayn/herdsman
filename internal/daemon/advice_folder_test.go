package daemon

import (
	"bytes"
	"errors"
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
	return regexp.MustCompile(`(?:[A-Z_]+=` + word + ` )?` + word + ` (?:cloud login|daemon (?:--private-home ` + word + ` )?(?:run|install|uninstall|start|stop|restart|status))\b`)
}()

// A person copies the command to a shell that has the variables of this one, or to a shell that
// has none of them. It reaches the folder that the text speaks of in both. This runs what is
// printed, as sh reads it, and resolves the folder as herdsman does.
func TestACopiedCommandReachesItsFolder(t *testing.T) {
	const state, private = statedir.Env, "HERDSMAN_PRIVATE_HOME"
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
			return c.a.supervisor(c.home, c.ph).notInstalled().Error(), nil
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
			return c.a.supervisor(c.home, c.ph).runItYourself(errors.New("there is none")).Error(), nil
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
				t.Setenv("HOME", c.home)
				c.usual, c.ph = c.ph, filepath.Join(c.dir, "a b's")
				bin := filepath.Join(c.dir, "bin")
				program := filepath.Join(bin, "herdsman")
				if err := os.Mkdir(bin, 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(program, []byte("#!/bin/sh\nprintf '%s\\n' \"$HERDSMAN_STATE_DIR\" \"$HERDSMAN_PRIVATE_HOME\" \"$@\"\n"), 0o700); err != nil {
					t.Fatal(err)
				}
				c.s.Binary, c.s.PrivateHome = program, c.ph
				c.cfg.Executable, c.cfg.PrivateHome = program, c.ph
				if variable == state {
					c.cfg.Home = c.ph
				}
				path := "PATH=" + bin + ":/usr/bin:/bin"
				c.a = &AdminEnv{Getenv: func(name string) string {
					return map[string]string{"PATH": bin, "HOME": c.home, variable: c.ph}[name]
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
					for _, environ := range [][]string{{path, "HOME=" + c.home}, {path, "HOME=" + c.home, variable + "=" + c.ph}} {
						sh := exec.CommandContext(t.Context(), "/bin/sh", "-c", command)
						sh.Env = environ
						out, err := sh.Output()
						words := strings.Split(string(out), "\n")
						if err != nil || len(words) < 4 {
							t.Fatalf("%s: %v, %q", command, err, out)
						}
						option := ""
						if at := slices.Index(words, "--private-home"); at >= 0 {
							option = words[at+1]
						}
						got, err := statedir.Resolve(option, func(name string) string { return map[string]string{state: words[0], private: words[1]}[name] })
						if err != nil || got != want {
							t.Errorf("%s reaches %+v, want %+v: %v", command, got, want, err)
						}
					}
				}
			})
		}
	}
}
