package daemon

import (
	"bytes"
	"context"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// treeOf is every file below dir with its content.
func treeOf(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(dir, func(p string, e fs.DirEntry, err error) error {
		if err != nil || !e.Type().IsRegular() {
			out[p] = ""
			return err
		}
		b, err := os.ReadFile(p)
		out[p] = string(b)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// An inspecting daemon runs no route. It answers a route's status from the
// files and says so, refuses for good what only a running route can answer, and
// writes nothing for either.
func TestInspectAnswersForARouteItDoesNotRun(t *testing.T) {
	original := inspectState(t, "")
	epoch := strings.Repeat("e1", 16)
	writeFile(t, filepath.Join(original, "inbox", "state"), "owner.json", `{"owner":"daemon","epoch":"`+epoch+`","contract":2,"protocol":1}`)
	root := copyState(t, original)
	mustWrite(t, filepath.Join(original, "inbox", "worker", "ready", "m000000000002.md"), "later")
	c, stop := serving(t, root, true)
	defer stop()
	inbox := filepath.Join(root, "inbox")
	before := treeOf(t, inbox)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	st, err := c.Status(ctx, "alpha")
	if err != nil {
		t.Fatal(err)
	}
	if st.Daemon.State != "up" || st.Daemon.Version != testVersion || st.Status != heldInspect || strings.Join(st.Flags, ",") != heldInspect ||
		st.Inbox != inbox || st.Epoch != epoch || len(st.Boxes) == 0 {
		t.Errorf("status %+v", st)
	}
	for _, b := range st.Boxes {
		if b.Name == "worker" && b.Ready != 1 {
			t.Errorf("box %+v, want the copy's one message", b)
		}
	}
	routes, err := c.ListRoutes(ctx)
	if err != nil || len(routes) != 1 || routes[0].Status != heldInspect || routes[0].Epoch != epoch {
		t.Errorf("routes %+v, %v", routes, err)
	}
	if _, err := c.Status(ctx, "missing"); code(err) != "unknown_route" {
		t.Errorf("status of an unregistered route: %v", err)
	}

	_, setup := c.GetSetup(ctx, "alpha")
	_, authority := c.Authority(ctx, "alpha")
	_, wait := c.Events(ctx, "alpha", "")
	for name, err := range map[string]error{"setup": setup, "authority": authority, "wait": wait} {
		e, ok := AsAPIError(err)
		if !ok || e.Code != "failed_precondition" || e.Retryable || ExitCode(e.Code) != 2 ||
			!strings.Contains(e.Message, "not available in inspect mode") || !strings.Contains(e.Message, "without --inspect") {
			t.Errorf("%s: %v", name, err)
		}
	}

	run := func(args ...string) (string, int) {
		env := map[string]string{"HERDSMAN_PRIVATE_HOME": root, "HERDSMAN_ROUTE": "alpha", "HERDSMAN_NAME": "worker", "HERDR_PANE_ID": "p1"}
		var out, errOut bytes.Buffer
		code := RunMessage(&MessageEnv{Getenv: func(k string) string { return env[k] }, Stdout: &out, Stderr: &errOut, Version: testVersion}, args)
		return out.String() + errOut.String(), code
	}
	if out, code := run("status"); code != 0 || !strings.Contains(out, "status inspect") {
		t.Errorf("message status: %d %s", code, out)
	}
	start := time.Now()
	for _, args := range [][]string{{"authority"}, {"wait"}} {
		if out, code := run(args...); code != 2 || !strings.Contains(out, "not available in inspect mode") {
			t.Errorf("message %s: %d %s", args[0], code, out)
		}
	}
	if took := time.Since(start); took > 10*time.Second {
		t.Errorf("the refusals took %s: they were retried", took)
	}
	if after := treeOf(t, inbox); !sameTree(before, after) {
		t.Errorf("the inbox changed:\n%v\n%v", before, after)
	}
}

func sameTree(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for p, text := range a {
		if other, ok := b[p]; !ok || other != text {
			return false
		}
	}
	return true
}

// A route whose inbox is kept in its database is read there, and a database
// that is missing is named and not made.
func TestInspectStatusOfARouteInItsDatabase(t *testing.T) {
	root := inspectState(t, "")
	db := filepath.Join(root, "daemon", "routes", "alpha.db")
	writeFile(t, filepath.Join(root, "inbox", "state"), "owner.json",
		`{"owner":"daemon","epoch":"`+strings.Repeat("e1", 16)+`","contract":3,"protocol":1,"store":"`+db+`"}`)
	flags := func() string {
		c, stop := serving(t, root, true)
		defer stop()
		st, err := c.Status(context.Background(), "alpha")
		if err != nil {
			t.Fatal(err)
		}
		out := st.Status + " " + strings.Join(st.Flags, ",")
		for _, b := range st.Boxes {
			if b.Ready > 0 {
				out += fmt.Sprintf(" %s %s:%d", st.Registry.State, b.Name, b.Ready)
			}
		}
		return out
	}
	if got := flags(); got != "store-missing inspect,store-missing" {
		t.Errorf("without its database: %s", got)
	}
	if _, err := os.Lstat(db); err == nil {
		t.Error("the status made the database")
	}
	s16DB(t, db)
	if got := flags(); got != "inspect inspect approved orch:1" {
		t.Errorf("with its database: %s", got)
	}
}
