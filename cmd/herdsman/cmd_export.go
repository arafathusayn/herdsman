package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"

	daemonv1 "github.com/arafathusayn/herdsman/sdk/daemon/v1"
	"github.com/arafathusayn/herdsman/sdk/rpc"
)

const exportHelp = `usage: herdsman export <destination> [--leave-out <snapshot-id>]... [--json]

Copies the whole account to a new folder: every database, every snapshot the
records name and the rest of the state directory. Other operations wait until
it ends. The folder appears complete or not at all.

The repositories that clean keeps with a snapshot, those of submodules and of a
task's own clone, are not in it: they stay in the project's repository. The
export names each and where it is on standard error, in its export.json and with
--json. Copy them yourself before you delete the project: work that was never
pushed can be only there. An undo from the export says what to fetch. A daemon
from before 0.8.0 cannot name them: the export then warns, and --json has
"repositories_checked": false.

The daemon has to run. Its start can convert the data of an earlier herdsman for
good. To be able to go back to that version, export with it before you replace
the program.

A snapshot whose folder is missing stops the export, which names all of them:
connect the volume that they are on and export again. If they are gone for good,
name each with --leave-out. The export goes on without those, and names them on
standard error, in its export.json and with --json. This account forgets each of
those too, once it has expired and is still missing.

exit codes:
  0  exported, also without the snapshots of --leave-out
  1  refused or failed
  2  bad usage
`

func init() {
	register(command{name: "export", summary: "Copy the whole account to a new folder.", help: exportHelp, run: runExport})
}

// exportWithoutADaemon stands in for the plain advice to start the daemon. A start would
// convert the very data that somebody wants to save before an upgrade.
const exportWithoutADaemon = "the daemon is not running (socket %s), and only a running daemon can export. Do not start it yet if an earlier herdsman ran here last: this one can convert the data of an earlier herdsman for good. To be able to go back, start the daemon of that version, after you put it back if you replaced it, and export with it. If this version ran here last, you can start it"

func runExport(args []string, _ io.Reader, stdout, stderr io.Writer) int {
	fs := verbFlags("export", stderr)
	asJSON := fs.Bool("json", false, "print the result as JSON")
	var without repeatedFlag
	fs.Var(&without, "leave-out", "the id of a snapshot that is gone for good; repeatable")
	positional, _, err := parseVerb(fs, args)
	if err != nil {
		return 2
	}
	if len(positional) != 1 {
		return usageError(stderr, "export takes one destination")
	}
	dest, err := filepath.Abs(positional[0])
	if err != nil {
		return fail(stderr, err)
	}
	service, closeService, err := dialOps()
	if err != nil {
		return fail(stderr, err)
	}
	defer closeService()
	result, err := service.Export(context.Background(), &daemonv1.ExportRequest{Dest: dest, LeaveOut: without})
	if down, missing := errors.AsType[*rpc.NotRunningError](err); missing {
		return fail(stderr, errors.New(daemonAdvice().Missing(fmt.Sprintf(exportWithoutADaemon, down.Socket), down.Socket, true)))
	}
	if err != nil {
		return fail(stderr, err)
	}
	lost := []lostSnapshot{}
	for _, s := range result.GetLostSnapshots() {
		lost = append(lost, lostSnapshot{ID: s.GetId(), Task: s.GetTask(), Folder: s.GetFolder()})
		fmt.Fprintf(stderr, "herdsman: warning: snapshot %s of task %s was left out: its folder %s is missing\n", s.GetId(), s.GetTask(), s.GetFolder())
	}
	not := []repositoryNotExported{}
	for _, r := range result.GetRepositoriesNotExported() {
		not = append(not, repositoryNotExported{Snapshot: r.GetSnapshot(), Task: r.GetTask(), Folder: r.GetFolder(), Problem: r.GetProblem()})
		what := "the repository " + r.GetFolder()
		if r.GetProblem() != "" {
			what = fmt.Sprintf("whatever repositories are in %s (%s)", r.GetFolder(), r.GetProblem())
		}
		fmt.Fprintf(stderr, "herdsman: warning: not in the export: %s, which clean set aside with snapshot %s of task %s; copy it yourself before you delete the project, because work that was never pushed can be only there\n", what, r.GetSnapshot(), r.GetTask())
	}
	if !result.GetRepositoriesChecked() {
		fmt.Fprintln(stderr, "herdsman: warning: "+daemonAdvice().Look("the daemon that runs is older and cannot say which Git repositories, set aside by clean with a snapshot, are not in the export; keep them yourself, and take a new folder when you export again with a newer daemon"))
	}
	if *asJSON {
		data, err := json.Marshal(struct {
			Operation     string                  `json:"operation"`
			Destination   string                  `json:"destination"`
			LostSnapshots []lostSnapshot          `json:"lost_snapshots"`
			NotExported   []repositoryNotExported `json:"repositories_not_exported"`
			Checked       bool                    `json:"repositories_checked"`
		}{result.GetOperationId(), dest, lost, not, result.GetRepositoriesChecked()})
		if err != nil {
			return fail(stderr, err)
		}
		fmt.Fprintln(stdout, string(data))
		return 0
	}
	fmt.Fprintf(stdout, "exported to %s (operation %s)\n", dest, result.GetOperationId())
	return 0
}

// repositoryNotExported is a repository that an export does not have, as --json
// prints it.
type repositoryNotExported struct {
	Snapshot string `json:"snapshot"`
	Task     string `json:"task"`
	Folder   string `json:"folder"`
	Problem  string `json:"problem,omitempty"`
}

// lostSnapshot is a snapshot that an export left out, as --json prints it.
type lostSnapshot struct {
	ID     string `json:"id"`
	Task   string `json:"task"`
	Folder string `json:"folder"`
}
