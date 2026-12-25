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
	writeT(t, folder, ManifestName, "{}", 0o600)
	if _, err := Hold(folder); !errors.Is(err, sys.ErrNoLock) || !strings.Contains(err.Error(), "--archive-only") {
		t.Errorf("held a snapshot without a lock: %v", err)
	}
	asked := false
	if err := Remove(folder, func() error { asked = true; return nil }); err != nil || !asked || exists(folder) {
		t.Errorf("%v, asked %t", err, asked)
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
