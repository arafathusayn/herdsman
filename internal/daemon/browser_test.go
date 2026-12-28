package daemon

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/arafathusayn/herdsman/sdk/client"
	daemonv1 "github.com/arafathusayn/herdsman/sdk/daemon/v1"
	"github.com/arafathusayn/herdsman/sdk/rpc"
)

// Every method of the daemon is closed to a paired browser unless the web app needs
// it. Look twice before a name is added here: the page can be a hostile one.
func TestABrowserCanCallOnlyWhatTheWebAppNeeds(t *testing.T) {
	ask := func(path, session string) error {
		r := httptest.NewRequest(http.MethodPost, path, nil)
		r.Header.Set(webSessionHeader, session)
		var err error
		browserMark(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { err = refuseBrowser(r) })).ServeHTTP(httptest.NewRecorder(), r)
		return err
	}
	var open []string
	for _, procedure := range (&Daemon{}).rpcProcedures() {
		if ask(procedure.Path, "s-1") == nil {
			open = append(open, strings.TrimPrefix(procedure.Path, rpc.BasePath))
		}
		if err := ask(procedure.Path, ""); err != nil {
			t.Errorf("%s: refused without a browser: %v", procedure.Path, err)
		}
	}
	slices.Sort(open)
	want := []string{
		"herdsman.daemon.v1.LedgerService/Resources",
		"herdsman.daemon.v1.ProjectService/Create", "herdsman.daemon.v1.ProjectService/List",
		"herdsman.daemon.v1.RouteService/List", "herdsman.daemon.v1.RouteService/Up",
		"herdsman.daemon.v1.RuntimeService/ListExecutions", "herdsman.daemon.v1.RuntimeService/Show", "herdsman.daemon.v1.RuntimeService/Submit",
		"herdsman.daemon.v1.TaskService/Create", "herdsman.daemon.v1.TaskService/List", "herdsman.daemon.v1.TaskService/Update",
		"herdsman.suggest.v1.SuggestService/Add", "herdsman.suggest.v1.SuggestService/Get", "herdsman.suggest.v1.SuggestService/Search",
	}
	if !slices.Equal(open, want) {
		t.Errorf("open to a browser:\n%s\nwant:\n%s", strings.Join(open, "\n"), strings.Join(want, "\n"))
	}
	if len(browserMethods) != len(want) {
		t.Errorf("%d methods are listed and %d are served", len(browserMethods), len(want))
	}
}

// A start runs the command that the request names, on herdr-core too, whose terminals
// are read-only in the web app. So a browser only previews it.
func TestABrowserCannotStartARoute(t *testing.T) {
	h, w := newCoreHarness(t)
	repo := coreRepo(t, h)
	web, err := client.Dial(client.Options{Socket: SocketPath(h.ph), Header: http.Header{webSessionHeader: {"s-1"}}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(web.Close)
	req := coreUp(repo)
	req.NoAdjutant, req.AdjutantCommand = true, ""
	req.OrchestratorKind, req.OrchestratorCommand = "claude", "/bin/sh -c 'any command'"
	if res, err := web.Route.Up(testCtxD(t), req); codeOf(err) != rpc.PermissionDenied || !strings.Contains(err.Error(), "a browser cannot start a route") {
		start := waitHalt(t, routeClient(t, h), repo)
		t.Fatalf("a start: %v %v, then %s with %d programs started", res, err, start.GetReason(), w.Core.Calls("terminal.run"))
	}
	req.DryRun = true
	if res, err := web.Route.Up(testCtxD(t), req); codeOf(err) != rpc.PermissionDenied || !strings.Contains(err.Error(), "cannot set") {
		t.Errorf("a preview with fields that the app does not set: %v %v", res, err)
	}
	preview := &daemonv1.UpRequest{Route: req.Route, Repo: repo, Prompt: "x", NoAdjutant: true, OrchestratorKind: "claude", OrchestratorCommand: "claude", DryRun: true}
	if res, err := web.Route.Up(testCtxD(t), preview); err != nil || res.GetStart().GetState() != "planned" {
		t.Errorf("a preview: %v %v", res, err)
	}
	preview.ConfigPath = filepath.Join(repo, "other.toml")
	if _, err := web.Route.Up(testCtxD(t), preview); codeOf(err) != rpc.PermissionDenied {
		t.Errorf("a preview with a configuration file: %v", err)
	}
	c := h.d.coreRT()
	c.mu.Lock()
	watched := len(c.reconcilers)
	c.mu.Unlock()
	if watched != 0 {
		t.Errorf("a preview left %d cores watched", watched)
	}
}

// What a browser may read or record writes no file at a place of its choice.
func TestABrowserWritesNoFileWhereItLikes(t *testing.T) {
	h := newHarness(t)
	web, err := client.Dial(client.Options{Socket: SocketPath(h.ph), Header: http.Header{webSessionHeader: {"s-1"}}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(web.Close)
	folder := t.TempDir()
	if _, err := web.Project.Create(testCtxD(t), &daemonv1.ProjectServiceCreateRequest{Name: "p1", Folder: folder}); codeOf(err) != rpc.PermissionDenied {
		t.Errorf("a project with a folder: %v", err)
	}
	if _, err := web.Project.Create(testCtxD(t), &daemonv1.ProjectServiceCreateRequest{Name: "p1", Description: "d"}); err != nil {
		t.Errorf("a project: %v", err)
	}
	if _, err := web.Ledger.Resources(testCtxD(t), &daemonv1.ResourcesRequest{CommonDir: folder, Task: "x"}); codeOf(err) != rpc.NotFound {
		t.Errorf("the resources of a folder without worktrees: %v", err)
	}
	if left, err := os.ReadDir(folder); err != nil || len(left) != 0 {
		t.Errorf("left in the folder: %v %v", left, err)
	}
}
