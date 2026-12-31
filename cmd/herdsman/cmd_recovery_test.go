package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	daemonv1 "github.com/arafathusayn/herdsman/sdk/daemon/v1"
	"github.com/arafathusayn/herdsman/sdk/rpc"
)

// fakeOps answers as the daemon would and records what it was asked.
type fakeOps struct {
	daemonv1.OpsService
	undo   *daemonv1.UndoRequest
	export *daemonv1.ExportRequest
	notes  []string
	route  *daemonv1.RestoredRoute
	lost   []*daemonv1.LostSnapshot
	not    []*daemonv1.RepositoryNotExported
	old    bool // a daemon that does not look for repositories
	fail   error
}

func (f *fakeOps) Undo(_ context.Context, q *daemonv1.UndoRequest) (*daemonv1.UndoResponse, error) {
	f.undo = q
	return &daemonv1.UndoResponse{OperationId: "OP1", Target: "/x/tree", Original: true, Notes: f.notes, Route: f.route}, f.fail
}

func (f *fakeOps) Export(_ context.Context, q *daemonv1.ExportRequest) (*daemonv1.ExportResponse, error) {
	f.export = q
	return &daemonv1.ExportResponse{OperationId: "OP2", Dest: q.GetDest(), LostSnapshots: f.lost, RepositoriesNotExported: f.not, RepositoriesChecked: !f.old}, f.fail
}

func withFakeOps(t *testing.T, fail error) *fakeOps {
	t.Helper()
	fake := &fakeOps{fail: fail}
	saved := dialOps
	dialOps = func() (daemonv1.OpsService, func(), error) { return fake, func() {}, nil }
	t.Cleanup(func() { dialOps = saved })
	return fake
}

func withFakeImport(t *testing.T, fail error) *[2]string {
	t.Helper()
	got := &[2]string{}
	saved := importCall
	importCall = func(_ context.Context, source, state string) (string, error) {
		got[0], got[1] = source, state
		return "/x/state", fail
	}
	t.Cleanup(func() { importCall = saved })
	return got
}

// Without a daemon the advice is to start it, which would convert what somebody wants to
// save before an upgrade. So the export says that too, and only then.
func TestAnExportWithoutADaemonWarnsOfTheConversion(t *testing.T) {
	const warning = "can convert the data of an earlier herdsman for good"
	t.Setenv("HOME", t.TempDir())
	inUsualFolder(t)
	socket := filepath.Join(os.Getenv("HOME"), ".herdsman-private", "run", "daemon.sock")
	// With data in the folder, the advice has a word about an export of its own.
	if err := os.MkdirAll(filepath.Join(os.Getenv("HOME"), ".herdsman-private", "daemon"), 0o700); err != nil {
		t.Fatal(err)
	}
	for name, k := range map[string]struct {
		err   error
		warns bool
	}{
		"no daemon":     {&rpc.NotRunningError{Socket: socket, Err: os.ErrNotExist}, true},
		"another error": {errors.New("the disk is full"), false},
	} {
		withFakeOps(t, k.err)
		var out, errs bytes.Buffer
		code := runExport([]string{"/srv/export"}, nil, &out, &errs)
		if code != 1 || strings.Contains(errs.String(), k.err.Error()) == k.warns || strings.Contains(errs.String(), warning) != k.warns || strings.Contains(errs.String(), socket) != k.warns {
			t.Errorf("%s: %d, %q", name, code, errs.String())
		}
		// Whoever does the first thing that it says must not lose the way back.
		if before, _, found := strings.Cut(errs.String(), " install"); found != k.warns || found && (!strings.Contains(before, "export with it") || strings.Count(before, "To be able to go back")+strings.Count(before, "make an export") != 1) {
			t.Errorf("%s: it says to start the daemon first: %q", name, errs.String())
		}
	}
}

func TestUndoVerb(t *testing.T) {
	fake := withFakeOps(t, nil)
	out, _, code := call(t, "undo", "OP1", "--json")
	if code != 0 || strings.Contains(out, "notes") {
		t.Fatalf("%d %q", code, out)
	}
	fake.notes = []string{"run git restore . in dep"}
	out, errOut, code := call(t, "undo", "OP1", "--to", "/x/tree")
	if code != 0 || out != "restored to /x/tree\n  note: run git restore . in dep\n" {
		t.Fatalf("%d %q %q", code, out, errOut)
	}
	if fake.undo.GetSnapshot() != "OP1" || fake.undo.GetTarget() != "/x/tree" {
		t.Fatalf("%v", fake.undo)
	}
	out, _, code = call(t, "undo", "OP1", "--json")
	var parsed map[string]any
	if code != 0 || json.Unmarshal([]byte(out), &parsed) != nil || parsed["target"] != "/x/tree" ||
		!reflect.DeepEqual(parsed["notes"], []any{"run git restore . in dep"}) {
		t.Fatalf("%d %q", code, out)
	}
}

// The undo of a deleted route names where its files are. Other undos say nothing about a route.
func TestUndoVerbNamesTheRoute(t *testing.T) {
	fake := withFakeOps(t, nil)
	if out, _, _ := call(t, "undo", "OP1", "--json"); strings.Contains(out, "route") {
		t.Errorf("without a route: %q", out)
	}
	for inbox, want := range map[string][2]string{
		"":      {"", "{\"name\":\"r1\",\"folder\":\"/r/f\"}"},
		"/in/x": {"  /in/x\n", "{\"name\":\"r1\",\"folder\":\"/r/f\",\"inbox\":\"/in/x\"}"},
	} {
		fake.route = &daemonv1.RestoredRoute{Name: "r1", Folder: "/r/f", Inbox: inbox}
		fake.notes = []string{"a note"}
		if out, _, code := call(t, "undo", "OP1"); code != 0 || out != "restored to /x/tree\nroute r1 is stopped, and its files are in their own places again:\n  /r/f\n"+want[0]+"  note: a note\n" {
			t.Errorf("%d %q", code, out)
		}
		if out, _, _ := call(t, "undo", "OP1", "--json"); !strings.Contains(out, "\"route\":"+want[1]) {
			t.Errorf("JSON: %q", out)
		}
	}
}

func TestExportVerbMakesTheDestinationAbsolute(t *testing.T) {
	fake := withFakeOps(t, nil)
	t.Chdir(t.TempDir())
	out, errOut, code := call(t, "export", "backup")
	if code != 0 || !strings.Contains(out, "OP2") {
		t.Fatalf("%d %q %q", code, out, errOut)
	}
	if dest := fake.export.GetDest(); !filepath.IsAbs(dest) || filepath.Base(dest) != "backup" {
		t.Fatalf("dest = %q", dest)
	}
}

// The rest was exported, so the command succeeds and still says what is not in it.
func TestExportVerbNamesWhatItLeavesOut(t *testing.T) {
	fake := withFakeOps(t, nil)
	out, errOut, code := call(t, "export", "/x/backup", "--json")
	if want := `{"operation":"OP2","destination":"/x/backup","lost_snapshots":[],"repositories_not_exported":[],"repositories_checked":true}` + "\n"; code != 0 || out != want || errOut != "" {
		t.Fatalf("%d %q %q", code, out, errOut)
	}
	if got := fake.export.GetLeaveOut(); len(got) != 0 {
		t.Errorf("left out %v unasked", got)
	}
	fake.lost = []*daemonv1.LostSnapshot{{Id: "S1", Task: "t1", Folder: "/x/gone"}}
	out, errOut, code = call(t, "export", "--leave-out", "S1", "/x/backup", "--leave-out", "S2")
	if got := fake.export.GetLeaveOut(); !slices.Equal(got, []string{"S1", "S2"}) {
		t.Errorf("left out %v", got)
	}
	if code != 0 || !strings.Contains(out, "OP2") {
		t.Fatalf("%d %q %q", code, out, errOut)
	}
	for _, want := range []string{"S1", "t1", "/x/gone", "missing"} {
		if !strings.Contains(errOut, want) {
			t.Errorf("%q does not name %s", errOut, want)
		}
	}
	out, errOut, code = call(t, "export", "/x/backup", "--json")
	want := `{"operation":"OP2","destination":"/x/backup","lost_snapshots":[{"id":"S1","task":"t1","folder":"/x/gone"}],"repositories_not_exported":[],"repositories_checked":true}` + "\n"
	if code != 0 || out != want || !strings.Contains(errOut, "S1") {
		t.Fatalf("%d %q %q", code, out, errOut)
	}
}

func TestExportVerbNamesTheRepositoriesThatAreNotInIt(t *testing.T) {
	fake := withFakeOps(t, nil)
	fake.not = []*daemonv1.RepositoryNotExported{{Snapshot: "S1", Task: "t1", Folder: "/x/dep"}, {Snapshot: "S2", Task: "t2", Folder: "/x/away", Problem: "nobody knows"}}
	out, errOut, code := call(t, "export", "/x/backup")
	if code != 0 || !strings.Contains(out, "OP2") {
		t.Fatalf("%d %q %q", code, out, errOut)
	}
	lines := strings.Split(strings.TrimSpace(errOut), "\n")
	for i, want := range [][]string{{"S1", "t1", "/x/dep", "not in the export"}, {"S2", "t2", "/x/away", "nobody knows"}} {
		for _, text := range want {
			if len(lines) != 2 || !strings.Contains(lines[i], text) {
				t.Errorf("%q does not name %s", errOut, text)
			}
		}
	}
	out, _, code = call(t, "export", "/x/backup", "--json")
	want := `"repositories_not_exported":[{"snapshot":"S1","task":"t1","folder":"/x/dep"},{"snapshot":"S2","task":"t2","folder":"/x/away","problem":"nobody knows"}],"repositories_checked":true}` + "\n"
	if code != 0 || !strings.HasSuffix(out, want) {
		t.Fatalf("%d %q", code, out)
	}
}

func TestImportVerb(t *testing.T) {
	got := withFakeImport(t, nil)
	t.Chdir(t.TempDir())
	out, errOut, code := call(t, "import", "backup", "--state-dir", "/x/state")
	if code != 0 || !strings.Contains(out, "/x/state") {
		t.Fatalf("%d %q %q", code, out, errOut)
	}
	if !filepath.IsAbs(got[0]) || got[1] != "/x/state" {
		t.Fatalf("%v", got)
	}
}

func TestRecoveryVerbsReportUsageAndFailure(t *testing.T) {
	failure := errors.New("the cap is full")
	withFakeOps(t, failure)
	withFakeImport(t, failure)
	for _, args := range [][]string{{"undo"}, {"export"}, {"import"}, {"undo", "a", "b"}, {"export", "--nope", "x"}} {
		if _, _, code := call(t, args...); code != 2 {
			t.Errorf("%v: exit %d, want 2", args, code)
		}
	}
	for _, args := range [][]string{{"undo", "a"}, {"export", "/x"}, {"import", "/x"}} {
		_, errOut, code := call(t, args...)
		if code != 1 || !strings.Contains(errOut, "the cap is full") {
			t.Errorf("%v: exit %d, %q", args, code, errOut)
		}
	}
}

func TestVerbsReachTheDaemonThroughTheSDK(t *testing.T) {
	t.Setenv("HERDSMAN_STATE_DIR", t.TempDir())
	// No daemon is listening: the call reaches the socket and fails there.
	if _, errOut, code := call(t, "undo", "a"); code != 1 || errOut == "" {
		t.Fatalf("%d %q", code, errOut)
	}
	if _, errOut, code := call(t, "export", "/x"); code != 1 || errOut == "" {
		t.Fatalf("%d %q", code, errOut)
	}
}

// TestExportOfAnOlderDaemonSaysWhatItCannotTell: such a daemon leaves
// repositories out without a word, so an empty list must not read as none.
func TestExportOfAnOlderDaemonSaysWhatItCannotTell(t *testing.T) {
	fake := withFakeOps(t, nil)
	fake.old = true
	out, errOut, code := call(t, "export", "/x/backup", "--json")
	if code != 0 || !strings.Contains(out, `"repositories_checked":false`) || !strings.Contains(errOut, "cannot say which Git repositories") || !strings.Contains(errOut, "take a new folder") || !strings.HasSuffix(errOut, " daemon status\n") {
		t.Fatalf("exit %d: %q %q", code, out, errOut)
	}
}
