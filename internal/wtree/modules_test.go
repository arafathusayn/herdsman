package wtree

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/arafathusayn/herdsman/internal/gitrefs"
	"github.com/arafathusayn/herdsman/internal/snapshot"
	"github.com/arafathusayn/herdsman/internal/sys"
)

// newSubmoduleRig lands a tree with the submodule dep, which has one of its own
// named inner. It returns the folders the two are checked out in.
func newSubmoduleRig(t *testing.T) (r *cleanRig, dep, inner string) {
	t.Helper()
	r = newCleanRig(t)
	root := filepath.Dir(r.tree)
	origin := func(name string) string {
		path := filepath.Join(root, name)
		rigGit(t, r.main, "init", "-q", "-b", "main", path)
		write(t, filepath.Join(path, name+".txt"), "base\n")
		rigGit(t, path, "add", ".")
		rigGit(t, path, "commit", "-qm", "base")
		return path
	}
	add := []string{"-c", "protocol.file.allow=always", "submodule", "add", "-q"}
	outer := origin("dep")
	rigGit(t, outer, append(add, origin("inner"), "inner")...)
	rigGit(t, outer, "commit", "-qm", "inner")
	rigGit(t, r.tree, append(add, outer, "dep")...)
	rigGit(t, r.tree, "-c", "protocol.file.allow=always", "submodule", "update", "-q", "--init", "--recursive")
	rigGit(t, r.tree, "commit", "-qm", "dep")
	r.req.Head = rigGit(t, r.tree, "rev-parse", "HEAD")
	r.land()
	dep = filepath.Join(r.tree, "dep")
	return r, dep, filepath.Join(dep, "inner")
}

// commitAside commits in a submodule and leaves it as it was recorded.
func commitAside(t *testing.T, repo string, leave ...string) string {
	t.Helper()
	at := rigGit(t, repo, "rev-parse", "HEAD")
	rigGit(t, repo, "switch", "-q", "--detach")
	write(t, filepath.Join(repo, "work.txt"), "only here\n")
	rigGit(t, repo, "add", ".")
	rigGit(t, repo, "commit", "-qm", "work")
	tip := rigGit(t, repo, "rev-parse", "HEAD")
	rigGit(t, repo, append(leave, tip)...)
	rigGit(t, repo, "switch", "-q", "--detach", at)
	return tip
}

// The repository of a submodule goes with the worktree, and a snapshot holds
// none of it.
func TestCleanKeepsWorkThatOnlyASubmodulesRepositoryHas(t *testing.T) {
	for name, test := range map[string]struct {
		leave func(t *testing.T, r *cleanRig, dep, inner string) (tip, repo string)
		want  []string
	}{
		"a branch": {func(t *testing.T, _ *cleanRig, dep, _ string) (string, string) {
			return commitAside(t, dep, "branch", "personal"), "dep"
		}, []string{"dep", "refs/heads/personal"}},
		"a tag": {func(t *testing.T, _ *cleanRig, dep, _ string) (string, string) {
			return commitAside(t, dep, "tag", "mine"), "dep"
		}, []string{"dep", "refs/tags/mine"}},
		"a stash": {func(t *testing.T, _ *cleanRig, dep, _ string) (string, string) {
			write(t, filepath.Join(dep, "dep.txt"), "put aside\n")
			rigGit(t, dep, "stash", "-q")
			return rigGit(t, dep, "rev-parse", "refs/stash"), "dep"
		}, []string{"dep", "refs/stash"}},
		"a branch of a nested one": {func(t *testing.T, _ *cleanRig, _, inner string) (string, string) {
			return commitAside(t, inner, "branch", "deeper"), "dep/modules/inner"
		}, []string{"dep/inner", "refs/heads/deeper"}},
		"a branch of one that is no longer checked out": {func(t *testing.T, r *cleanRig, dep, _ string) (string, string) {
			tip := commitAside(t, dep, "branch", "personal")
			rigGit(t, r.tree, "submodule", "deinit", "-q", "-f", "dep")
			return tip, "dep"
		}, []string{"dep", "refs/heads/personal"}},
	} {
		t.Run(name, func(t *testing.T) {
			r, dep, inner := newSubmoduleRig(t)
			tip, repo := test.leave(t, r, dep, inner)
			_, err := Clean(t.Context(), r.deps, r.req)
			r.assertKept(err)
			for _, want := range append(test.want, "--force") {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("%q does not say %q", err, want)
				}
			}
			r.req.Force = true
			report, err := Clean(t.Context(), r.deps, r.req)
			if err != nil || r.exists(r.tree) || r.exists(r.req.Tree.GitDir) {
				t.Fatalf("%+v %v", report, err)
			}
			if got := r.kept(report, "git/modules/"+repo, "cat-file", "-t", tip); got != "commit" {
				t.Errorf("%s is a %q", tip, got)
			}
		})
	}
}

// kept runs git in one of the git directories that a clean kept, whose report
// has to say where they are.
func (r *cleanRig) kept(report *CleanReport, repo string, args ...string) string {
	r.t.Helper()
	at := snapshot.KeptGitDirs(r.common, r.req.Task, report.Snapshot)
	if !strings.Contains(strings.Join(report.Kept, " "), at) || !strings.Contains(strings.Join(report.Kept, " "), "MiB") || len(report.Warnings) != 0 {
		r.t.Errorf("%+v does not say where %s is, and its size", report, at)
	}
	return rigGit(r.t, filepath.Join(at, repo), append([]string{"--git-dir=.", "--work-tree=."}, args...)...)
}

// What only a repository has cannot be told for sure. So the clean that finds
// nothing to refuse loses nothing either.
func TestCleanKeepsTheRepositoriesWhateverTheyHave(t *testing.T) {
	aside := func(name string, args ...string) func(*testing.T, *cleanRig, string) string {
		return func(t *testing.T, _ *cleanRig, inner string) string {
			tip := commitAside(t, inner, "branch", name)
			if len(args) > 0 {
				rigGit(t, inner, args...)
			}
			return tip
		}
	}
	for name, leave := range map[string]func(t *testing.T, r *cleanRig, inner string) string{
		"an annotated tag of a published commit": func(t *testing.T, _ *cleanRig, inner string) string {
			rigGit(t, inner, "tag", "-a", "only-here", "-m", "private notes", "HEAD")
			return rigGit(t, inner, "rev-parse", "refs/tags/only-here")
		},
		"a ref to a file": func(t *testing.T, _ *cleanRig, inner string) string {
			draft := filepath.Join(t.TempDir(), "draft")
			write(t, draft, "only copy")
			tip := rigGit(t, inner, "hash-object", "-w", draft)
			rigGit(t, inner, "update-ref", "refs/drafts/private", tip)
			return tip
		},
		"a commit that a branch left": aside("mine", "branch", "-f", "mine", "HEAD"),
		"a ref in herdsman's own space": func(t *testing.T, _ *cleanRig, inner string) string {
			return commitAside(t, inner, "update-ref", "refs/herdsman/notes")
		},
		"an earlier stash": func(t *testing.T, _ *cleanRig, inner string) string {
			write(t, filepath.Join(inner, "inner.txt"), "private\n")
			rigGit(t, inner, "stash", "-q")
			tip := rigGit(t, inner, "rev-parse", "refs/stash")
			rigGit(t, inner, "update-ref", "refs/stash", "HEAD")
			return tip
		},
		"a branch that its remote has no more": func(t *testing.T, r *cleanRig, inner string) string {
			tip := commitAside(t, inner, "branch", "personal")
			rigGit(t, inner, "push", "-q", "origin", "personal")
			rigGit(t, filepath.Join(filepath.Dir(r.tree), "inner"), "branch", "-q", "-D", "personal")
			return tip
		},
		"a stash after the last question": func(t *testing.T, r *cleanRig, inner string) string {
			write(t, filepath.Join(inner, "inner.txt"), "late\n")
			tip := rigGit(t, inner, "stash", "create")
			rigGit(t, inner, "checkout", "-q", "inner.txt")
			asked := 0
			r.deps.StillPlanned = func(context.Context) error {
				if asked++; asked == 2 {
					rigGit(t, inner, "stash", "store", tip)
				}
				return nil
			}
			return tip
		},
		"nothing": func(t *testing.T, _ *cleanRig, inner string) string { return rigGit(t, inner, "rev-parse", "HEAD") },
	} {
		t.Run(name, func(t *testing.T) {
			r, _, inner := newSubmoduleRig(t)
			tip := leave(t, r, inner)
			r.deps.Drain = os.RemoveAll
			report, err := Clean(t.Context(), r.deps, r.req)
			if err != nil || r.exists(r.req.Tree.GitDir) {
				t.Fatalf("%+v %v", report, err)
			}
			r.kept(report, "git/modules/dep/modules/inner", "cat-file", "-e", tip)
		})
	}
}

// A git directory that would lose something by the move, or make another
// worktree lose it, stops the clean before anything is moved.
func TestCleanRefusesARepositoryThatCannotBeKeptWhole(t *testing.T) {
	borrow := func(where func(r *cleanRig, admin string) (store, line string)) func(*testing.T, *cleanRig, string, string) {
		return func(t *testing.T, r *cleanRig, _, admin string) {
			store, line := where(r, admin)
			if err := os.MkdirAll(store, 0o755); err != nil {
				t.Fatal(err)
			}
			write(t, filepath.Join(admin, "objects", "info", "alternates"), line+"\n")
		}
	}
	for name, test := range map[string]struct {
		change func(t *testing.T, r *cleanRig, inner, admin string)
		want   string
	}{
		"it borrows from the tree": {borrow(func(r *cleanRig, _ string) (string, string) {
			store := filepath.Join(r.tree, "node_modules", "objects")
			return store, store
		}), "git repack -a -d"},
		"it borrows by a file that is a link": {func(t *testing.T, r *cleanRig, _, admin string) {
			store, file := filepath.Join(r.tree, "node_modules", "objects"), filepath.Join(admin, "objects", "info", "alternates")
			if err := os.MkdirAll(store, 0o755); err != nil {
				t.Fatal(err)
			}
			write(t, file+".local", store+"\n")
			if err := os.Symlink("alternates.local", file); err != nil {
				t.Fatal(err)
			}
		}, "git repack -a -d"},
		"it borrows by a file in a folder that is a link": {func(t *testing.T, r *cleanRig, _, admin string) {
			store, info := filepath.Join(r.tree, "node_modules", "objects"), filepath.Join(admin, "objects", "info")
			if err := os.MkdirAll(store, 0o755); err != nil {
				t.Fatal(err)
			}
			write(t, filepath.Join(admin, "shared", "alternates"), store+"\n")
			if err := errors.Join(os.RemoveAll(info), os.Symlink("../shared", info)); err != nil {
				t.Fatal(err)
			}
		}, "git repack -a -d"},
		"it borrows through another store": {func(t *testing.T, r *cleanRig, _, admin string) {
			store, outside := filepath.Join(r.tree, "node_modules", "objects"), filepath.Join(t.TempDir(), "objects")
			if err := os.MkdirAll(store, 0o755); err != nil {
				t.Fatal(err)
			}
			write(t, filepath.Join(outside, "info", "alternates"), store+"\n")
			write(t, filepath.Join(admin, "objects", "info", "alternates"), outside+"\n")
		}, "git repack -a -d"},
		"it borrows by a relative path": {borrow(func(r *cleanRig, admin string) (string, string) {
			store := filepath.Join(filepath.Dir(r.tree), "objects")
			line, err := filepath.Rel(filepath.Join(admin, "objects"), store)
			if err != nil {
				r.t.Fatal(err)
			}
			return store, line
		}), "git repack -a -d"},
		"a part of it is in the tree": {func(t *testing.T, r *cleanRig, _, admin string) {
			logs := filepath.Join(r.tree, "node_modules", "logs")
			if err := os.MkdirAll(filepath.Dir(logs), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Rename(filepath.Join(admin, "logs"), logs); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(logs, filepath.Join(admin, "logs")); err != nil {
				t.Fatal(err)
			}
		}, "is a link to"},
		"it has a worktree of its own": {func(t *testing.T, r *cleanRig, inner, _ string) {
			rigGit(t, inner, "worktree", "add", "-q", "--detach", filepath.Join(filepath.Dir(r.tree), "mine"))
		}, "remove that worktree first"},
		"it cannot be read": {func(t *testing.T, _ *cleanRig, _, admin string) {
			heads := filepath.Join(admin, "refs", "heads")
			if err := os.Chmod(heads, 0); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { os.Chmod(heads, 0o755) })
		}, "readable"},
	} {
		t.Run(name, func(t *testing.T) {
			r, _, inner := newSubmoduleRig(t)
			admin := rigGit(t, inner, "rev-parse", "--absolute-git-dir")
			test.change(t, r, inner, admin)
			r.deps.Drain = func(string) error { t.Error("something was drained"); return nil }
			for _, force := range []bool{false, true} {
				r.req.Force = force
				_, err := Clean(t.Context(), r.deps, r.req)
				r.assertKept(err)
				if !strings.Contains(err.Error(), test.want) || !r.exists(admin) {
					t.Errorf("forced %v: %v", force, err)
				}
			}
		})
	}
}

// What a repository borrows from a place that stays is there afterwards, and a
// hook that is a link to the tree's own script is no loss.
func TestCleanKeepsARepositoryThatNeedsWhatStays(t *testing.T) {
	r, _, inner := newSubmoduleRig(t)
	admin := rigGit(t, inner, "rev-parse", "--absolute-git-dir")
	store := filepath.Join(t.TempDir(), "store")
	rigGit(t, r.main, "init", "-q", "--bare", store)
	tip := rigGit(t, store, "commit-tree", "-m", "borrowed", rigGit(t, store, "mktree"))
	write(t, filepath.Join(admin, "objects", "info", "alternates"), filepath.Join(store, "objects")+"\n")
	if err := errors.Join(os.MkdirAll(filepath.Join(admin, "hooks"), 0o755), os.Symlink(filepath.Join(r.tree, "a.txt"), filepath.Join(admin, "hooks", "post-merge"))); err != nil {
		t.Fatal(err)
	}
	report, err := Clean(t.Context(), r.deps, r.req)
	if err != nil {
		t.Fatal(err)
	}
	r.kept(report, "git/modules/dep/modules/inner", "cat-file", "-e", tip)
}

// What clean owns is written down before the tree is in the trash, with the
// repositories that are not checked out.
func TestCleanWritesDownWhatItKeeps(t *testing.T) {
	r, dep, _ := newSubmoduleRig(t)
	rigGit(t, dep, "submodule", "deinit", "-q", "-f", "inner")
	rigGit(t, r.tree, "submodule", "deinit", "-q", "-f", "dep")
	report, err := Clean(t.Context(), r.deps, r.req)
	if err != nil {
		t.Fatal(err)
	}
	owner, err := snapshot.ReadOwner(snapshot.KeptGitDirs(r.common, "a", report.Snapshot))
	if err != nil {
		t.Fatal(err)
	}
	want := snapshot.Owner{Schema: "1.0.0", Snapshot: report.Snapshot, Folder: snapshot.Folder(r.common, report.Snapshot), RootID: r.req.Tree.RootID,
		Repositories: []string{"git", "git/modules/dep", "git/modules/dep/modules/inner"}}
	if !reflect.DeepEqual(*owner, want) {
		t.Errorf("%+v, want %+v", *owner, want)
	}
}

// Git takes a record without its tree for that of a deleted worktree. Until clean
// has it, a prune must not.
func TestAPruneLeavesTheRecordThatCleanCouldNotTake(t *testing.T) {
	r, _, inner := newSubmoduleRig(t)
	tip := commitAside(t, inner, "branch", "personal")
	r.req.Force = true
	records := filepath.Join(r.common, "worktrees")
	if err := os.Chmod(records, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(records, 0o700) })
	report, err := Clean(t.Context(), r.deps, r.req)
	if err != nil || r.exists(r.tree) || !strings.Contains(strings.Join(report.Warnings, "\n"), "stays") {
		t.Fatalf("%+v %v", report, err)
	}
	if err := os.Chmod(records, 0o700); err != nil {
		t.Fatal(err)
	}
	rigGit(t, r.main, "worktree", "prune", "--expire=now")
	rigGit(t, filepath.Join(r.req.Tree.GitDir, "modules", "dep", "modules", "inner"), "--git-dir=.", "--work-tree=.", "cat-file", "-e", tip)
}

// A name lets a submodule's work go, and does not put it into the snapshot.
func TestCleanSaysOnlyOfWhatTheSnapshotHoldsThatItDoes(t *testing.T) {
	r, dep, _ := newSubmoduleRig(t)
	write(t, filepath.Join(dep, "new.txt"), "mine\n")
	r.req.Named = []string{"dep"}
	_, err := Clean(t.Context(), r.deps, r.req)
	r.assertKept(err)
	if !strings.Contains(err.Error(), "does not hold what the submodule dep (it has untracked files) has") || strings.Contains(err.Error(), "the snapshot holds it") {
		t.Error(err)
	}

	// The change is the tree's own, and a submodule can have what nobody finds.
	r, _, _ = newSubmoduleRig(t)
	write(t, filepath.Join(r.tree, "new.txt"), "mine\n")
	_, err = Clean(t.Context(), r.deps, r.req)
	r.assertKept(err)
	if !strings.Contains(err.Error(), "only which commit each submodule is at") || strings.Contains(err.Error(), "the snapshot holds it") {
		t.Error(err)
	}
}

func TestAnArchiveSaysWhatItSavesOfSubmodules(t *testing.T) {
	const caveat = "only which commit each submodule is at, and the list of work found in them can be incomplete"
	r, _, _ := newSubmoduleRig(t)
	plain := newCleanRig(t)
	for _, one := range []struct {
		rig  *cleanRig
		says bool
	}{{r, true}, {plain, false}} {
		one.rig.req.ArchiveOnly = true
		report, err := Clean(t.Context(), one.rig.deps, one.rig.req)
		if err != nil {
			t.Fatal(err)
		}
		if len(report.UnsavedSubmodules) != 0 || strings.Contains(strings.Join(report.Warnings, "\n"), caveat) != one.says {
			t.Errorf("%+v", report)
		}
	}
}

// Git's name for a submodule need not be its path, and its repository can be
// anywhere.
func TestAnArchiveFindsTheRepositoryOfACheckout(t *testing.T) {
	newRig := func() (*cleanRig, string) {
		r := newCleanRig(t)
		origin := filepath.Join(filepath.Dir(r.tree), "library")
		rigGit(t, r.main, "init", "-q", "-b", "main", origin)
		write(t, filepath.Join(origin, "lib.txt"), "base\n")
		rigGit(t, origin, "add", ".")
		rigGit(t, origin, "commit", "-qm", "base")
		rigGit(t, r.tree, "-c", "protocol.file.allow=always", "submodule", "add", "-q", "--name", "lib", origin, "vendor/library")
		rigGit(t, r.tree, "commit", "-qm", "library")
		r.req.Head = rigGit(t, r.tree, "rev-parse", "HEAD")
		r.land()
		r.req.ArchiveOnly = true
		return r, filepath.Join(r.tree, "vendor", "library")
	}
	stash := func(folder string) {
		write(t, filepath.Join(folder, "lib.txt"), "mine\n")
		rigGit(t, folder, "stash", "-q")
	}
	const stashed = "it has commits on no remote, on refs/stash"
	is := func(r *cleanRig, submodule string, work ...string) {
		t.Helper()
		report, err := Clean(t.Context(), r.deps, r.req)
		if err != nil {
			t.Fatal(err)
		}
		if want := []UnsavedSubmodule{{submodule, work}}; !reflect.DeepEqual(report.UnsavedSubmodules, want) {
			t.Errorf("%+v, want %+v", report.UnsavedSubmodules, want)
		}
	}

	r, folder := newRig()
	stash(folder)
	is(r, "vendor/library", stashed)
	commitAside(t, folder, "branch", "mine")
	is(r, "vendor/library", stashed, "it has commits on no remote, on refs/heads/mine")

	// Nobody has the path of one that is not checked out.
	rigGit(t, r.tree, "submodule", "deinit", "-q", "-f", "--all")
	is(r, "lib", stashed, "it has commits on no remote, on refs/heads/mine")

	r, folder = newRig()
	separate := filepath.Join(filepath.Dir(r.tree), "separate")
	rigGit(t, folder, "init", "-q", "--separate-git-dir="+separate)
	rigGit(t, r.main, "config", "--file", filepath.Join(separate, "config"), "core.worktree", folder)
	stash(folder)
	is(r, "vendor/library", stashed)
	// It stays where it is, so it is no reason to keep the tree.
	r.req.ArchiveOnly = false
	if _, err := Clean(t.Context(), r.deps, r.req); err != nil {
		t.Error(err)
	}
}

// What clean keeps goes with the snapshot, so the snapshot must be there.
func TestCleanHoldsItsSnapshot(t *testing.T) {
	remove := func(r *cleanRig) error {
		nothing := func() error { return nil }
		return snapshot.Remove(snapshot.Folder(r.common, "s1"), "s1", nothing, nothing)
	}
	r := newCleanRig(t)
	r.land()
	r.deps.PreClean = func(context.Context) error { return remove(r) }
	_, err := Clean(t.Context(), r.deps, r.req)
	r.assertKept(err)
	if !strings.Contains(err.Error(), "the snapshot is gone") {
		t.Error(err)
	}

	r = newCleanRig(t)
	r.land()
	var held []error
	hooked := false
	r.deps.PreClean = func(context.Context) error { hooked = true; return nil }
	r.deps.StillPlanned = func(context.Context) error {
		if hooked { // The first question comes before the hold.
			held = append(held, remove(r))
		}
		return nil
	}
	r.deps.Drain = func(string) error { held = append(held, remove(r)); return nil }
	if _, err := Clean(t.Context(), r.deps, r.req); err != nil {
		t.Fatal(err)
	}
	if len(held) != 2 || !errors.Is(held[0], sys.ErrLocked) || !errors.Is(held[1], sys.ErrLocked) {
		t.Errorf("%v", held)
	}
	if err := remove(r); err != nil {
		t.Error(err)
	}
}

func TestCleanTakesNoPlaceThatHasSomething(t *testing.T) {
	for _, trash := range []bool{false, true} {
		r := newCleanRig(t)
		r.land()
		place := snapshot.KeptGitDirs(r.common, "a", "s1")
		if trash {
			place = snapshot.TrashedTree(r.common, "a", "s1")
		}
		write(t, filepath.Join(place, "private"), "mine")
		_, err := Clean(t.Context(), r.deps, r.req)
		r.assertKept(err)
		left, err := os.ReadDir(TrashDir(r.common))
		if err != nil || len(left) != 1 || !r.exists(filepath.Join(place, "private")) {
			t.Errorf("%v %v", left, err)
		}
	}
}

func TestCleanSaysNothingOfATreeWithoutOtherRepositories(t *testing.T) {
	r := newCleanRig(t)
	r.land()
	report, err := Clean(t.Context(), r.deps, r.req)
	if err != nil || len(report.Kept)+len(report.Warnings) != 0 {
		t.Fatalf("%+v %v", report, err)
	}
}

// A submodule can have its repository in its own folder, in the tree that is
// deleted.
func TestCleanKeepsARepositoryInsideASubmodulesFolder(t *testing.T) {
	r, dep, inner := newSubmoduleRig(t)
	admin := rigGit(t, inner, "rev-parse", "--absolute-git-dir")
	rigGit(t, dep, "submodule", "deinit", "-q", "-f", "inner")
	if err := os.RemoveAll(admin); err != nil {
		t.Fatal(err)
	}
	rigGit(t, dep, "clone", "-q", filepath.Join(filepath.Dir(r.tree), "inner"), "inner")
	tip := commitAside(t, inner, "branch", "personal")
	_, err := Clean(t.Context(), r.deps, r.req)
	r.assertKept(err)
	if !strings.Contains(err.Error(), "refs/heads/personal") {
		t.Errorf("%v", err)
	}
	r.req.Force, r.deps.Drain = true, os.RemoveAll
	report, err := Clean(t.Context(), r.deps, r.req)
	if err != nil {
		t.Fatal(err)
	}
	r.kept(report, "tree/dep/inner/.git", "cat-file", "-e", tip)
}

// What stands at the path can change between the last question and the rename.
func TestCleanPutsBackAFolderThatIsNotThePlannedTree(t *testing.T) {
	r := newCleanRig(t)
	r.land()
	asked := 0
	r.deps.StillPlanned = func(context.Context) error {
		if asked++; asked < 2 {
			return nil
		}
		if err := os.Rename(r.tree, r.tree+"-saved"); err != nil {
			return err
		}
		write(t, filepath.Join(r.tree, ".git"), "gitdir: "+r.req.Tree.GitDir+"\n")
		write(t, filepath.Join(r.tree, "other.txt"), "another folder\n")
		return nil
	}
	r.deps.Drain = func(string) error { t.Error("something was drained"); return nil }
	_, err := Clean(t.Context(), r.deps, r.req)
	if err == nil || !r.exists(filepath.Join(r.tree, "other.txt")) || !r.exists(filepath.Join(r.req.Tree.GitDir, "HEAD")) || r.exists(filepath.Join(r.req.Tree.GitDir, "locked")) || !r.branchExists() {
		t.Errorf("%v", err)
	}
	if rows, err := r.state.Worktrees(t.Context()); err != nil || len(rows) != 1 {
		t.Errorf("%+v %v", rows, err)
	}
}

// Once the tree is gone its task's name is free, so what is recorded under it
// can be another tree's before the clean is done.
func TestCleanForgetsOnlyTheRecordItPlannedFor(t *testing.T) {
	ctx := t.Context()
	for name, test := range map[string]struct {
		earlier bool
		remake  func(t *testing.T, r *cleanRig) error
		kept    bool
	}{
		"nothing came": {false, func(*testing.T, *cleanRig) error { return nil }, false},
		"another tree": {false, func(t *testing.T, r *cleanRig) error {
			rigGit(t, r.main, "worktree", "add", "-q", "-b", "next", r.tree)
			tree, err := gitrefs.IdentityAt(r.common, r.tree)
			if err != nil {
				return err
			}
			return r.state.PutWorktree(ctx, Worktree{Task: "a", Branch: "next", Path: r.tree, Tree: tree})
		}, true},
		"an earlier version's record of the same path and branch": {false, func(_ *testing.T, r *cleanRig) error {
			if _, err := r.state.DB().Exec(`DELETE FROM worktrees`); err != nil {
				return err
			}
			_, err := r.state.DB().Exec(`INSERT INTO worktrees (task, branch, path, created_at) VALUES ('a', 'feat/a', ?, 5)`, r.tree)
			return err
		}, true},
		"nothing came to an earlier version's record": {true, func(*testing.T, *cleanRig) error { return nil }, false},
		"another tree came to an earlier version's record": {true, func(_ *testing.T, r *cleanRig) error {
			return r.state.PutWorktree(ctx, Worktree{Task: "a", Branch: "feat/a", Path: r.tree, Tree: gitrefs.Identity{GitDir: "/n", GitDirID: "9"}})
		}, true},
	} {
		t.Run(name, func(t *testing.T) {
			r := newCleanRig(t)
			r.land()
			if test.earlier {
				if err := r.state.PutWorktree(ctx, Worktree{Task: "a", Branch: "feat/a", Path: r.tree}); err != nil {
					t.Fatal(err)
				}
			}
			r.deps.Drain = func(string) error {
				if err := test.remake(t, r); err != nil {
					t.Error(err)
				}
				_, err := r.state.DB().Exec(`INSERT INTO resources (task, execution, kind, id, registered_at) VALUES ('a', 'new', 'process', '5', 1)`)
				return err
			}
			report, err := Clean(ctx, r.deps, r.req)
			if err != nil {
				t.Fatal(err)
			}
			rows, err := r.state.Worktrees(ctx)
			if err != nil {
				t.Fatal(err)
			}
			resources, err := r.state.Resources(ctx, "a")
			if err != nil {
				t.Fatal(err)
			}
			if (len(rows) == 1) != test.kept || (len(resources) == 1) != test.kept {
				t.Errorf("records %+v, resources %+v", rows, resources)
			}
			if said := strings.Contains(strings.Join(report.Warnings, " "), "recorded"); said != test.kept {
				t.Errorf("warnings %q", report.Warnings)
			}
		})
	}
}
