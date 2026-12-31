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

// A dry run starts nothing, and names no start that would convert the data. The form says that
// Enter does not help either.
func TestThePlanOfUpWithOlderData(t *testing.T) {
	_, starts := upWithoutADaemon(t, 1)
	var out, errs bytes.Buffer
	if code := runUp(append([]string{"--dry-run"}, upArgs[1:]...), noInput{t}, &out, &errs); code == 0 {
		t.Error("a plan without a daemon")
	}
	out.Reset()
	errs.Reset()
	code := runUp(append(append([]string{}, upArgs...), "--dry-run"), noInput{t}, &out, &errs)
	if code != 1 || *starts != 0 || strings.Contains(errs.String(), rpc.NotRunning) || strings.Count(errs.String(), "make an export with it: herdsman export <new folder>") != 1 {
		t.Errorf("exit %d, %d starts: %s", code, *starts, errs.String())
	}
	if got := withoutDaemon(errs.String()); !strings.Contains(got, "Enter cannot start the route: ") || !strings.Contains(got, "make an export") || strings.Contains(got, "Enter starts") || strings.Count(got, "is not running") != 1 {
		t.Errorf("got %q", got)
	}
	// With data of this version the plan needs a daemon, and Enter tries to start it.
	_, starts = upWithoutADaemon(t, 0)
	errs.Reset()
	code = runUp(append(append([]string{}, upArgs...), "--dry-run"), noInput{t}, &out, &errs)
	if got := withoutDaemon(errs.String()); code != 1 || *starts != 0 || !strings.Contains(errs.String(), rpc.NotRunning) || !strings.Contains(got, "Enter tries to start the installed service") {
		t.Errorf("data of this version: exit %d, %d starts: %s, and the form: %s", code, *starts, errs.String(), got)
	}
}

// When the start would refuse the service, neither the dry run nor the form promises one.
func TestThePlanOfUpWithAServiceThatIsNotSure(t *testing.T) {
	_, starts := upWithoutADaemon(t, 0)
	real := upPreview
	t.Cleanup(func() { upPreview = real })
	upPreview = func() error { return errors.New("not running, " + notStarted + ": a stand-in") }
	var out, errs bytes.Buffer
	code := runUp(append(append([]string{}, upArgs...), "--dry-run"), noInput{t}, &out, &errs)
	if code != 1 || *starts != 0 || !strings.Contains(errs.String(), "a stand-in") || strings.Contains(errs.String(), rpc.NotRunning) {
		t.Errorf("exit %d, %d starts: %s", code, *starts, errs.String())
	}
	if got := withoutDaemon(errs.String()); !strings.Contains(got, "Enter cannot start the route: ") || !strings.Contains(got, "a stand-in") || strings.Contains(got, "Enter tries") {
		t.Errorf("got %q", got)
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
