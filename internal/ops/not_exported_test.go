package ops_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/arafathusayn/herdsman/internal/gitrefs"
	"github.com/arafathusayn/herdsman/internal/ops"
	"github.com/arafathusayn/herdsman/internal/snapshot"
)

// makeRepositories puts something that looks like a repository at each path.
func makeRepositories(t *testing.T, paths ...string) {
	t.Helper()
	for _, path := range paths {
		mustNot(t, os.MkdirAll(filepath.Join(path, "objects"), 0o700))
	}
}

// Work that is only in a repository that a clean set aside is not in the export,
// so the export says where that is.
func TestExportNamesTheRepositoriesThatItLeavesWhereTheyAre(t *testing.T) {
	r := newRig(t, rigOptions{})
	ctx := context.Background()
	repo, tree := dirtyWorktree(t)
	common := filepath.Join(repo, ".git")
	identity, err := gitrefs.IdentityAt(common, tree)
	mustNot(t, err)

	plain := snapshotOf(t, r, "plain", tree)
	cleaned := snapshotOf(t, r, "cleaned", tree)
	cleanedAt := snapshot.KeptGitDirs(common, "cleaned", cleaned)
	// The first is git's record of a worktree, and the last is gone.
	places := []string{"git", "git/modules/dep", "tree/lib/.git", "tree/gone/.git"}
	mustNot(t, snapshot.Owner{Snapshot: cleaned, Folder: snapshot.Folder(common, cleaned), Repositories: places}.Claim(cleanedAt))
	makeRepositories(t, filepath.Join(cleanedAt, places[1]), filepath.Join(cleanedAt, places[2]))

	unknown := snapshotOf(t, r, "unknown", tree)
	unknownAt := snapshot.KeptGitDirs(common, "unknown", unknown)
	makeRepositories(t, filepath.Join(unknownAt, "git"))

	away := snapshotOf(t, r, "away", tree)
	awayAt := snapshot.KeptGitDirs(common, "away", away)
	mustNot(t, os.Symlink(filepath.Join(t.TempDir(), "volume"), awayAt))

	// The snapshot is lost, and what was set aside with it is not.
	lost := snapshotOf(t, r, "lost", tree)
	lostAt := snapshot.KeptGitDirs(common, "lost", lost)
	mustNot(t, snapshot.Owner{Snapshot: lost, Folder: snapshot.Folder(common, lost), Repositories: []string{"git"}}.Claim(lostAt),
		os.RemoveAll(snapshot.Folder(common, lost)))
	makeRepositories(t, filepath.Join(lostAt, "git"))

	// A clean that was killed after it took the tree moved none of them.
	killed := snapshotOf(t, r, "killed", tree)
	mustNot(t, snapshot.Owner{Snapshot: killed, Folder: snapshot.Folder(common, killed), RootID: identity.RootID, Repositories: places[:3]}.Claim(snapshot.KeptGitDirs(common, "killed", killed)))
	trashed := snapshot.TrashedTree(common, "killed", killed)
	makeRepositories(t, filepath.Join(identity.GitDir, "modules", "dep"), filepath.Join(tree, "lib", ".git"))
	mustNot(t, os.Rename(tree, trashed))

	dest := filepath.Join(t.TempDir(), "export")
	if _, err := r.rec.Export(ctx, dest, lost); err != nil {
		t.Fatal(err)
	}
	got, err := ops.ExportNotExported(dest)
	mustNot(t, err)
	if len(got) != 7 || got[2].Problem == "" || got[3].Problem == "" {
		t.Fatalf("got %+v", got)
	}
	if !strings.Contains(got[3].Problem, "leads through a link") {
		t.Errorf("the problem of a link that leads nowhere: %q", got[3].Problem)
	}
	got[2].Problem, got[3].Problem = "", ""
	want := []ops.NotExported{
		{Snapshot: cleaned, Task: "cleaned", Folder: filepath.Join(cleanedAt, places[1])},
		{Snapshot: cleaned, Task: "cleaned", Folder: filepath.Join(cleanedAt, places[2])},
		{Snapshot: unknown, Task: "unknown", Folder: unknownAt},
		{Snapshot: away, Task: "away", Folder: awayAt},
		{Snapshot: lost, Task: "lost", Folder: filepath.Join(lostAt, "git")},
		{Snapshot: killed, Task: "killed", Folder: filepath.Join(identity.GitDir, "modules", "dep")},
		{Snapshot: killed, Task: "killed", Folder: filepath.Join(trashed, "lib", ".git")},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got  %+v\nwant %+v", got, want)
	}
	for _, s := range got {
		if s.Snapshot == plain {
			t.Errorf("%+v was not set aside", s)
		}
	}
	var manifest struct {
		Schema string            `json:"schema"`
		Not    []ops.NotExported `json:"repositories_not_exported"`
	}
	mustNot(t, json.Unmarshal([]byte(read(t, filepath.Join(dest, ops.ExportManifestName))), &manifest))
	// Every version that imports asks for major version 1.
	if len(manifest.Not) != 7 || !strings.HasPrefix(manifest.Schema, "1.") {
		t.Errorf("manifest %+v", manifest)
	}

	state := filepath.Join(t.TempDir(), "imported")
	mustNot(t, ops.Import(ctx, dest, state))
	again := filepath.Join(t.TempDir(), "again")
	if _, err := openRig(t, state, rigOptions{}).rec.Export(ctx, again); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(read(t, filepath.Join(again, ops.ExportManifestName)), "repositories_not_exported") {
		t.Error("an export that leaves no repository names the field")
	}
}
