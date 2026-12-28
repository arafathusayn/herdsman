package snapshot

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/arafathusayn/herdsman/internal/sys"
)

// A snapshot that cannot be held can be removed at any time, so nothing may rely
// on it. Who removes it has nobody to wait for.
func TestNothingIsHeldWithoutALock(t *testing.T) {
	swap(t, &lockFolder, func(string) (func(), error) { return nil, sys.ErrNoLock })
	folder := filepath.Join(t.TempDir(), "s1")
	writeT(t, folder, ManifestName, `{"schema":"1.0.0","op":"s1"}`, 0o600)
	if _, err := Hold(folder); !errors.Is(err, sys.ErrNoLock) || !strings.Contains(err.Error(), "--archive-only") {
		t.Errorf("held a snapshot without a lock: %v", err)
	}
	asked := false
	if err := Remove(folder, "s1", func() error { asked = true; return nil }, func() error { return nil }); err != nil || !asked || exists(folder) {
		t.Errorf("%v, asked %t", err, asked)
	}
}

// A removal that was cut off is finished by the next one. Until then nobody can
// hold the snapshot, and its folder still says whose it is.
func TestAnInterruptedRemovalIsFinished(t *testing.T) {
	folder := filepath.Join(t.TempDir(), "s1")
	writeT(t, folder, ManifestName, `{"schema":"1.0.0","op":"s1"}`, 0o600)
	writeT(t, folder, BundleName, "x", 0o600)
	before, fail := 0, errors.New("cut off")
	count := func() error { before++; return nil }
	if err := Remove(folder, "s1", func() error { return fail }, nil); !errors.Is(err, fail) || PartlyRemoved(folder) {
		t.Fatalf("a refusal did not leave it whole: %v", err)
	}
	if err := Remove(folder, "s1", count, func() error { return fail }); !errors.Is(err, fail) || !PartlyRemoved(folder) {
		t.Fatalf("%v", err)
	}
	if _, err := Hold(folder); err == nil {
		t.Error("held what is partly removed")
	}
	if err := Remove(folder, "s2", nil, nil); err == nil || CheckIs(folder, "s1") != nil {
		t.Errorf("another one was accepted: %v", err)
	}
	if err := Remove(folder, "s1", count, func() error { return nil }); err != nil || before != 1 || exists(folder) {
		t.Errorf("%v, asked %d times", err, before)
	}
}

// A repository can come into the tree after the clean looked. It is written down
// before it is moved, or nothing would ever remove it.
func TestKeepGitDirsWritesDownWhatIsNew(t *testing.T) {
	base := t.TempDir()
	tree, kept := filepath.Join(base, "tree"), filepath.Join(base, "kept")
	writeT(t, tree, "dep/.git/HEAD", "x", 0o600)
	if err := (Owner{Snapshot: "s1", Folder: "f"}).Claim(kept); err != nil {
		t.Fatal(err)
	}
	if err := KeepGitDirs(tree, kept, &Manifest{Submodules: []Submodule{{Path: "dep"}}}); err != nil {
		t.Fatal(err)
	}
	owner, err := ReadOwner(kept)
	if err != nil || !reflect.DeepEqual(owner.Repositories, []string{"tree/dep/.git"}) || !exists(filepath.Join(kept, "tree", "dep", ".git", "HEAD")) {
		t.Fatalf("%+v %v", owner, err)
	}
	if left, err := owner.Drop(kept); err != nil || len(left) != 0 || exists(kept) {
		t.Errorf("%v %v", left, err)
	}
}

// What is written down is removed in the folder, and never through a link.
func TestDropFollowsNoLinkOutOfTheFolder(t *testing.T) {
	base := t.TempDir()
	kept, live := filepath.Join(base, "kept"), filepath.Join(base, "live")
	writeT(t, live, "dep/.git/HEAD", "x", 0o600)
	owner := Owner{Snapshot: "s1", Folder: "f", Repositories: []string{"tree/dep/.git", "../live"}}
	if err := owner.Claim(kept); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(live, filepath.Join(kept, KeptInTree)); err != nil {
		t.Fatal(err)
	}
	if _, err := owner.Drop(kept); err == nil || !exists(filepath.Join(live, "dep", ".git", "HEAD")) || !exists(filepath.Join(kept, ownerName)) {
		t.Errorf("%v", err)
	}
}
