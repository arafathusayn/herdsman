package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/arafathusayn/herdsman/internal/daemon/store"
	daemonv1 "github.com/arafathusayn/herdsman/sdk/daemon/v1"
	"github.com/arafathusayn/herdsman/sdk/rpc"
)

// noInput fails the test when somebody reads it.
type noInput struct{ t *testing.T }

func (n noInput) Read([]byte) (int, error) {
	n.t.Error("it read from standard input")
	return 0, io.EOF
}

// upWithoutADaemon is a computer without a daemon, and with an account of this version less back.
// starts counts the starts, and none of them works.
func upWithoutADaemon(t *testing.T, back int) (home string, starts *int) {
	t.Helper()
	upDaemonWith(t, &fakeRuntime{}, &upRoutes{})
	home = filepath.Join(os.Getenv("HOME"), "q")
	t.Setenv("HERDSMAN_PRIVATE_HOME", home)
	path := filepath.Join(home, "daemon", "account.db")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(path, store.Writer, store.KindAccount)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(fmt.Sprintf("PRAGMA user_version = %d", store.Newest(store.KindAccount)-back)); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	starts = new(int)
	real := upStart
	t.Cleanup(func() { upStart = real })
	upStart = func(context.Context) error { *starts++; return errors.New("a stand-in") }
	return home, starts
}

var upArgs = []string{"r", "-p", "x", "-o", "true", "--no-adjutant", "--no-attach"}

// up and a route-based eval start the daemon only when that converts nothing. They ask nobody, and
// say what to do first.
func TestUpStartsNoDaemonOverOlderData(t *testing.T) {
	callers := map[string]func(*testing.T) (string, int){
		"up": func(t *testing.T) (string, int) {
			var out, errs bytes.Buffer
			code := runUp(upArgs, noInput{t}, &out, &errs)
			return out.String() + errs.String(), code
		},
		"eval run": func(t *testing.T) (string, int) {
			_, _, err := dialEvalRoutes(context.Background())
			if err == nil {
				return "", 0
			}
			return err.Error(), 1
		},
	}
	for name, call := range callers {
		t.Run(name, func(t *testing.T) {
			_, starts := upWithoutADaemon(t, 0)
			if said, code := call(t); code != 1 || *starts != 1 || !strings.Contains(said, "start the daemon: a stand-in") {
				t.Errorf("data of this version: exit %d, %d starts: %s", code, *starts, said)
			}
			home, starts := upWithoutADaemon(t, 1)
			said, code := call(t)
			export, command := strings.Index(said, "make an export with it"), strings.Index(said, " daemon --private-home "+home+" run")
			if code != 1 || *starts != 0 || export < 0 || command < export || !strings.Contains(said, "this command does not start it") {
				t.Errorf("older data: exit %d, %d starts: %s", code, *starts, said)
			}
		})
	}
}

// dryRunHere makes the form ask up for its plan in this process.
func dryRunHere(t *testing.T) {
	old := planProgram
	t.Cleanup(func() { planProgram = old })
	planProgram = func(argv []string) (string, bool) {
		var out, errs bytes.Buffer
		code := runUp(argv, noInput{t}, &out, &errs)
		return out.String() + errs.String(), code == 0
	}
}

// A dry run starts nothing, and names no start that would convert the data. The form says that
// it cannot start the route either.
func TestThePlanOfUpWithOlderData(t *testing.T) {
	dryRunHere(t)
	dry := append(append([]string{}, upArgs...), "--dry-run")
	_, starts := upWithoutADaemon(t, 1)
	said, planned := planProgram(dry)
	if planned || *starts != 0 || strings.Contains(said, rpc.NotRunning) || strings.Count(said, "make an export with it:\n  herdsman export <new folder>\n") != 1 {
		t.Errorf("a plan is %v, %d starts: %s", planned, *starts, said)
	}
	if got := upPlan(dry); !strings.Contains(got, "the route cannot start yet:\nthe daemon is not running (socket ") || strings.Count(got, "make an export with it:\n  herdsman export <new folder>\nTo start it there:\n  ") != 1 || !strings.Contains(got, " run\nOnce that") || strings.Contains(got, "tries to start") {
		t.Errorf("got %q", got)
	}
	// With data of this version the plan needs a daemon, and the form tries to start it.
	_, starts = upWithoutADaemon(t, 0)
	if said, planned = planProgram(dry); planned || !strings.Contains(said, rpc.NotRunning) {
		t.Errorf("data of this version: a plan is %v: %s", planned, said)
	}
	if got := upPlan(dry); *starts != 0 || !strings.Contains(got, "tries to start the installed service") {
		t.Errorf("data of this version: %d starts: %s", *starts, got)
	}
}

// When the start would refuse the service, the form promises none. It asks once for each plan,
// and the command asks again.
func TestThePlanOfUpWithAServiceThatIsNotSure(t *testing.T) {
	dryRunHere(t)
	home, starts := upWithoutADaemon(t, 0)
	real, asked := upPreview, 0
	t.Cleanup(func() { upPreview = real })
	reason := "the daemon is not running (socket " + filepath.Join(home, "run", "daemon.sock") + "), " + notStarted + ": a stand-in"
	upPreview = func() error {
		asked++
		return errors.New(reason)
	}
	got := upPlan(append(append([]string{}, upArgs...), "--dry-run"))
	if asked != 1 || *starts != 0 || !strings.Contains(got, "the route cannot start yet:\n"+reason+"\n") {
		t.Errorf("%d questions, %d starts: %s", asked, *starts, got)
	}
	var out, errs bytes.Buffer
	if runUp(upArgs, noInput{t}, &out, &errs); *starts != 1 {
		t.Errorf("after the refusal is gone: %d starts: %s", *starts, errs.String())
	}
}

type refusingRoutes struct{ daemonv1.RouteService }

func (refusingRoutes) List(context.Context, *daemonv1.RouteServiceListRequest) (*daemonv1.RouteServiceListResponse, error) {
	return nil, rpc.Errorf(rpc.FailedPrecondition, "this daemon refuses the list")
}

// A daemon that answers with an error runs. Its own error stays, and nobody is told to start it,
// whatever the data is.
func TestUpKeepsTheErrorOfADaemonThatRuns(t *testing.T) {
	for _, back := range []int{0, 1} {
		home, starts := upWithoutADaemon(t, back)
		if err := os.Mkdir(filepath.Join(home, "run"), 0o700); err != nil {
			t.Fatal(err)
		}
		l, err := net.Listen("unix", filepath.Join(home, "run", "daemon.sock"))
		if err != nil {
			t.Fatal(err)
		}
		mux := http.NewServeMux()
		mux.Handle(rpc.BasePath+"herdsman.daemon.v1.RouteService/", daemonv1.NewRouteServiceHandler(refusingRoutes{}))
		srv := &http.Server{Handler: mux}
		go func() { _ = srv.Serve(l) }()
		var out, errs bytes.Buffer
		code := runUp(upArgs, noInput{t}, &out, &errs)
		_ = srv.Close()
		if code != 1 || *starts != 0 || !strings.Contains(errs.String(), "this daemon refuses the list") || strings.Contains(errs.String(), "start") || strings.Contains(errs.String(), "herdsman daemon") {
			t.Errorf("exit %d, %d starts: %s", code, *starts, errs.String())
		}
	}
}
