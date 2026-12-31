package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"

	"github.com/arafathusayn/herdsman/sdk/client"
	daemonv1 "github.com/arafathusayn/herdsman/sdk/daemon/v1"
)

const undoHelp = `usage: herdsman undo <snapshot> [--to <path>] [--json]

Restores a snapshot: the tree, its index, the branch and the ignored files it
kept. Without --to it goes back to its original path, or beside it when that
path is taken. Nothing is overwritten; a conflict stops with both sides named.
A tree that goes elsewhere while its branch has moved or is checked out in
another worktree is restored at the recorded commit, on no branch.
A snapshot that is restored already is refused without --to, and the message
names the earlier operation and its path. When only a copy went elsewhere and
the original path is free, the tree goes back there. --to makes another copy.

The undo of a deleted route puts the route folder and the inbox back in their own
places and names them. The route is stopped then. When a later delete removed the
route again, it stays deleted and is not named. "restored to" names the tree of the
repository, which goes beside the one that is there. With --json the route is
in "route", with its name, folder and inbox.

A note says what did not come back with the tree, such as a repository that is
not kept with the snapshot, and what to do about it. With --json it is in
"notes", which is left out when there is none.

exit codes:
  0  restored
  1  refused or failed
  2  bad usage
`

// dialOps reaches the daemon through the SDK; tests replace it.
var dialOps = func() (daemonv1.OpsService, func(), error) {
	sdk, err := client.Dial(client.Options{})
	if err != nil {
		return nil, nil, err
	}
	return sdk.Ops, sdk.Close, nil
}

// restoredRoute is a deleted route that came back, as JSON, or nil.
func restoredRoute(r *daemonv1.RestoredRoute) any {
	if r == nil {
		return nil
	}
	return struct {
		Name   string `json:"name"`
		Folder string `json:"folder"`
		Inbox  string `json:"inbox,omitempty"`
	}{r.GetName(), r.GetFolder(), r.GetInbox()}
}

func init() {
	register(command{name: "undo", summary: "Restore a snapshot.", help: undoHelp, run: runUndo})
}

func runUndo(args []string, _ io.Reader, stdout, stderr io.Writer) int {
	fs := verbFlags("undo", stderr)
	to := fs.String("to", "", "restore to this path")
	asJSON := fs.Bool("json", false, "print the result as JSON")
	positional, _, err := parseVerb(fs, args)
	if err != nil {
		return 2
	}
	if len(positional) != 1 {
		return usageError(stderr, "undo takes one snapshot")
	}
	service, closeService, err := dialOps()
	if err != nil {
		return fail(stderr, err)
	}
	defer closeService()
	result, err := service.Undo(context.Background(), &daemonv1.UndoRequest{Snapshot: positional[0], Target: *to})
	if err != nil {
		return fail(stderr, err)
	}
	if *asJSON {
		data, err := json.Marshal(struct {
			Operation string   `json:"operation"`
			Target    string   `json:"target"`
			Original  bool     `json:"original"`
			Notes     []string `json:"notes,omitempty"`
			Route     any      `json:"route,omitempty"`
		}{result.GetOperationId(), result.GetTarget(), result.GetOriginal(), result.GetNotes(), restoredRoute(result.GetRoute())})
		if err != nil {
			return fail(stderr, err)
		}
		fmt.Fprintln(stdout, string(data))
		return 0
	}
	fmt.Fprintln(stdout, "restored to", result.GetTarget())
	if r := result.GetRoute(); r != nil {
		fmt.Fprintf(stdout, "route %s is stopped, and its files are in their own places again:\n  %s\n", r.GetName(), r.GetFolder())
		if r.GetInbox() != "" {
			fmt.Fprintln(stdout, "  "+r.GetInbox())
		}
	}
	for _, note := range result.GetNotes() {
		fmt.Fprintln(stdout, "  note:", note)
	}
	return 0
}
