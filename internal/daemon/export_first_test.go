package daemon

import (
	"bytes"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/arafathusayn/herdsman/sdk/rpc"
)

// Only an earlier herdsman can make the export that leads back to it, so the word about that
// comes before each command that can put this one in its place, and it comes once.
func TestTheExportComesBeforeTheCommand(t *testing.T) {
	missing := func(c *ensureCase) error {
		return &DownError{Err: &rpc.NotRunningError{Socket: SocketPath(c.ph), Err: os.ErrNotExist}}
	}
	another := func(c *ensureCase) {
		now := c.s.Binary
		c.s.Binary = "/opt/old/herdsman"
		c.stopped()
		c.s.Binary = now
	}
	nothing := func(*ensureCase) {}
	for name, k := range map[string]struct {
		before  func(*ensureCase)
		command string
		says    func(*ensureCase) string
	}{
		"a daemon command, another program": {another, "-private install", func(c *ensureCase) string {
			_, errs, _ := c.daemon("ops", "list")
			return errs
		}},
		"a daemon command, another folder": {func(c *ensureCase) { c.s.Home = filepath.Join(c.dir, "h") }, "herdsman daemon --private-home", func(c *ensureCase) string {
			_, errs, _ := c.daemon("ops", "list")
			if !strings.HasSuffix(errs, " run\n") {
				c.t.Error(errs)
			}
			return errs
		}},
		"its JSON": {another, "-private install", func(c *ensureCase) string {
			out, _, _ := c.daemon("--json", "ops", "list")
			return out
		}},
		"a daemon command, no service": {nothing, "-private install", func(c *ensureCase) string {
			_, errs, _ := c.daemon("ops", "list")
			return errs
		}},
		"the usage doctor": {another, "-private install", func(c *ensureCase) string {
			status, start, note := c.advice().Commands()
			if status != "herdsman daemon status" || !strings.Contains(note, ". The command replaces the service file "+c.s.UnitPath()) {
				c.t.Errorf("status %s, note %s", status, note)
			}
			return note + " next: " + start // The order in which a person reads them.
		}},
		"an export that warned": {another, "-private install", func(c *ensureCase) string {
			return c.advice().Missing("first make an export with it", SocketPath(c.ph), true)
		}},
		"a state folder": {nothing, "-private run", func(c *ensureCase) string {
			a := c.advice()
			a.dir.Overridden = true
			return a.Explain(missing(c))
		}},
		"an install for a state folder": {nothing, "daemon run", func(c *ensureCase) string {
			var errs bytes.Buffer
			a := &AdminEnv{Getenv: func(name string) string { return map[string]string{"HERDSMAN_STATE_DIR": c.ph}[name] }, Stderr: &errs, Supervisor: c.s}
			if code := RunDaemon(a, []string{"install"}); code != 2 {
				c.t.Errorf("exit code %d", code)
			}
			said, _, _ := strings.Cut(errs.String(), "\n") // The help follows.
			return said
		}},
		"a sign-in, another program": {another, "-private install", func(c *ensureCase) string { return fmt.Sprint(c.ensure()) }},
		"a sign-in, older data": {func(c *ensureCase) { another(c); oldAccount(c.t, c.ph) }, "-private install", func(c *ensureCase) string {
			return fmt.Sprint(c.s.checkAccount())
		}},
		"a start without a service": {nothing, "-private install", func(c *ensureCase) string { return c.s.notInstalled().Error() }},
		"a start in another folder": {func(c *ensureCase) {
			ours := c.s.PrivateHome
			c.s.PrivateHome = "/srv/another"
			text, err := c.s.UnitText()
			if c.s.PrivateHome = ours; err != nil {
				c.t.Fatal(err)
			}
			writeUnit(c.t, c.s, text)
		}, "-private install", func(c *ensureCase) string {
			_, errs, _ := c.daemon("start")
			return errs
		}},
		"a daemon command, a replaced program and older data": {func(c *ensureCase) { c.stopped(); olderData(c) }, "herdsman daemon start", func(c *ensureCase) string {
			_, errs, _ := c.daemon("ops", "list")
			return errs
		}},
		"a daemon command, a replaced program and data that cannot be read": {func(c *ensureCase) { c.stopped(); olderData(c); c.dropSides("-shm") }, "herdsman daemon start", func(c *ensureCase) string {
			_, errs, _ := c.daemon("ops", "list")
			return errs
		}},
		"a start in another folder, whose own service has older data": {func(c *ensureCase) { c.stopped(); olderData(c); c.elsewhere() }, "For that service: herdsman daemon", func(c *ensureCase) string {
			_, errs, _ := c.daemon("start")
			return errs
		}},
		"no service manager": {nothing, " run", func(c *ensureCase) string {
			return c.s.runItYourself(errors.New("there is none")).Error()
		}},
		"status, another program": {func(c *ensureCase) {
			c.cfg.Version, c.s.Version = older, older
			now := c.s.Binary
			c.s.Binary = "/opt/old/herdsman"
			if _, err := c.s.Install(); err != nil {
				c.t.Fatal(err)
			}
			c.s.Binary, c.s.Version = now, testVersion
		}, "-private install", func(c *ensureCase) string {
			_, errs, _ := c.daemon("status")
			return errs
		}},
	} {
		t.Run(name, func(t *testing.T) {
			onBoth(t, func(t *testing.T, c *ensureCase) {
				k.before(c)
				said := k.says(c)
				export, command := strings.Index(said, "make an export"), strings.Index(said, k.command)
				if export < 0 || command < export || strings.Count(said, "make an export") != 1 {
					t.Errorf("the export is at %d and the command at %d: %s", export, command, said)
				}
			})
		})
	}
}

// A command that can start this herdsman is written in supervisor_advice.go, where the export
// comes before it. The functions that are named here say what comes first themselves.
func TestOnlyTheAdviceNamesAStart(t *testing.T) {
	allowed := []string{`checkIdentity "restart"`, `staleUnit "install"`, `ownFile "install"`}
	command := regexp.MustCompile(`(^|\.)(command|commandFor)$`)
	files, err := filepath.Glob("*.go")
	if err != nil || len(files) == 0 {
		t.Fatal(files, err)
	}
	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") || file == "supervisor_advice.go" {
			continue
		}
		tree, err := parser.ParseFile(token.NewFileSet(), file, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		in := ""
		ast.Inspect(tree, func(n ast.Node) bool {
			if f, ok := n.(*ast.FuncDecl); ok {
				in = f.Name.Name
			}
			if call, ok := n.(*ast.CallExpr); ok && command.MatchString(types.ExprString(call.Fun)) {
				verb := types.ExprString(call.Args[len(call.Args)-1])
				if !slices.Contains([]string{`"status"`, `"stop"`, `"uninstall"`}, verb) && !slices.Contains(allowed, in+" "+verb) {
					t.Errorf("%s, %s: %s", file, in, types.ExprString(call))
				}
			}
			return true
		})
	}
}

// Where no daemon has left anything there is nothing to save.
func TestNoExportFromAnEmptyFolder(t *testing.T) {
	c := newEnsureCase(t, "linux")
	c.s.PrivateHome = filepath.Join(c.home, "new")
	now := c.s.Binary
	c.s.Binary = "/opt/old/herdsman"
	text, err := c.s.UnitText()
	if err != nil {
		t.Fatal(err)
	}
	writeUnit(t, c.s, text)
	c.s.Binary = now
	anothers := c.s.say(c.s.serviceAdvice("start"))
	says(t, anothers, "The service file is for another program", " install")
	if err := os.Remove(c.s.UnitPath()); err != nil {
		t.Fatal(err)
	}
	for name, said := range map[string]string{
		"no service":         c.s.say(c.s.serviceAdvice("start")),
		"no service manager": c.s.runItYourself(errors.New("there is none")).Error(),
		"another program":    anothers,
	} {
		if strings.Contains(said, "export") || strings.Contains(said, "..") || strings.Contains(said, ". . ") {
			t.Errorf("%s: %s", name, said)
		}
	}
}
