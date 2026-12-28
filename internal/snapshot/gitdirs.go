package snapshot

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/arafathusayn/herdsman/internal/gitrefs"
	"github.com/arafathusayn/herdsman/internal/sys"
)

// The places in KeptGitDirs.
const (
	// KeptOwn is the tree's own git directory. That of a linked worktree is
	// what its repository keeps about it, with the repositories of its
	// submodules.
	KeptOwn = "git"
	// KeptInTree has the git directories of submodules that stood in the tree,
	// each at its place there.
	KeptInTree = "tree"

	keptSuffix = "-repositories"
)

// Folder is where a repository keeps a snapshot, by its common folder.
func Folder(common, id string) string {
	return filepath.Join(common, "herdsman", "snapshots", id)
}

// TrashedTree is where a cleaned tree is until it is deleted, in the repository
// with that common folder.
func TrashedTree(common, task, id string) string {
	return filepath.Join(common, "herdsman", "trash", task+"-"+id)
}

// KeptGitDirs is where the git directories of a cleaned tree are, because its
// snapshot holds none of them: beside the tree, for as long as the snapshot is.
func KeptGitDirs(common, task, id string) string {
	return TrashedTree(common, task, id) + keptSuffix
}

// ownerName is the file in KeptGitDirs that says whose it is, and
// ownerSchema is the version it is written in.
const (
	ownerName   = "owner.json"
	ownerSchema = "1.0.0"
)

// Owner says whose the folder of KeptGitDirs is, and the tree in the trash. The
// names of the two alone say nothing: other files can stand there.
type Owner struct {
	Schema   string `json:"schema"`
	Snapshot string `json:"snapshot"`
	// Folder is where the snapshot is. An imported copy of it is elsewhere, and
	// owns nothing here.
	Folder string `json:"folder"`
	// RootID is what the file system knows the cleaned tree by. It is empty when
	// no clean took the tree, but an undo keeps something here.
	RootID string `json:"root_id,omitempty"`
	// Repositories are the places of all git directories that the clean keeps.
	Repositories []string `json:"repositories,omitempty"`
	// Replaced are the places of what git had on record about worktrees that made
	// room for a restored one.
	Replaced []string `json:"replaced,omitempty"`
}

// Claim makes the folder with its owner in it, in one step. It fails when
// something is there.
func (o Owner) Claim(kept string) error {
	return o.write(kept, func(made string) error { return os.Rename(made, kept) })
}

func (o Owner) write(kept string, publish func(made string) error) error {
	o.Schema = ownerSchema
	raw, err := json.MarshalIndent(o, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(kept), 0o700); err != nil {
		return err
	}
	made, err := os.MkdirTemp(filepath.Dir(kept), ".owner-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(made)
	if err := os.WriteFile(filepath.Join(made, ownerName), append(raw, '\n'), 0o600); err != nil {
		return err
	}
	return publish(made)
}

// add writes down another place, before something is put there.
func (o *Owner) add(kept string, places *[]string, place string) error {
	if slices.Contains(o.Repositories, place) || slices.Contains(o.Replaced, place) {
		return nil
	}
	*places = append(*places, place)
	return o.write(kept, func(made string) error {
		return os.Rename(filepath.Join(made, ownerName), filepath.Join(kept, ownerName))
	})
}

// PlaceRecord returns where to put a record of git's that makes room, and writes
// the place down. That of the cleaned tree itself goes where clean puts it,
// unless something is there.
func (o *Owner) PlaceRecord(kept string, itsOwn bool) (string, error) {
	place, there := KeptOwn, true
	if itsOwn {
		there = exists(filepath.Join(kept, place))
	}
	for n := 1; there; n++ {
		place = path.Join(fmt.Sprintf("replaced-%d", n), KeptOwn)
		there = exists(filepath.Join(kept, place))
	}
	return filepath.Join(kept, place), o.add(kept, &o.Replaced, place)
}

// exists counts what cannot be looked at as there.
func exists(path string) bool {
	_, err := os.Lstat(path)
	return !gone(err)
}

// ReadOwner says whose the folder is. The error is fs.ErrNotExist when the
// folder does not say.
func ReadOwner(kept string) (*Owner, error) {
	raw, err := os.ReadFile(filepath.Join(kept, ownerName))
	if err != nil {
		return nil, err
	}
	var o Owner
	if err := json.Unmarshal(raw, &o); err != nil {
		return nil, fmt.Errorf("%s: %w", filepath.Join(kept, ownerName), err)
	}
	if !strings.HasPrefix(o.Schema, "1.") {
		return nil, fmt.Errorf("%s: unsupported schema %q", filepath.Join(kept, ownerName), o.Schema)
	}
	return &o, nil
}

// Drop removes from the folder what its owner wrote down, and the folder unless
// something else is in it. It lists that. The owner goes last, so that an
// interrupted call can be repeated.
func (o Owner) Drop(kept string) (left []string, err error) {
	root, err := os.OpenRoot(kept) // No link leads out of it.
	if err != nil {
		return nil, err
	}
	defer root.Close()
	for _, place := range slices.Concat(o.Repositories, o.Replaced) {
		if removeErr := root.RemoveAll(filepath.FromSlash(place)); removeErr != nil && !errors.Is(removeErr, fs.ErrNotExist) {
			err = errors.Join(err, removeErr)
			continue
		}
		// The folders that led there go when nothing else is in them.
		for up := path.Dir(place); up != "." && root.Remove(filepath.FromSlash(up)) == nil; {
			up = path.Dir(up)
		}
	}
	entries, listErr := os.ReadDir(kept)
	for _, entry := range entries {
		if entry.Name() != ownerName {
			left = append(left, filepath.Join(kept, entry.Name()))
		}
	}
	if err = errors.Join(err, listErr); err != nil {
		return nil, err
	}
	if err := root.Remove(ownerName); err != nil || len(left) > 0 {
		return left, err
	}
	return nil, os.Remove(kept)
}

// IsLeftLock says whether the lock with this reason, on git's record of the tree,
// is that of a clean which was killed before it took the tree: the snapshot that
// the reason names is there, and what is kept for it is of this tree.
func IsLeftLock(common string, tree gitrefs.Identity, reason string) bool {
	id := filepath.Base(strings.TrimPrefix(reason, gitrefs.CleanLock("")))
	if reason != gitrefs.CleanLock(id) || tree.RootID == "" {
		return false
	}
	folder := Folder(common, id)
	m, err := ReadManifest(folder)
	if err != nil {
		return false
	}
	owner, err := ReadOwner(KeptGitDirs(common, m.Task, id))
	return err == nil && owner.Snapshot == id && gitrefs.SamePlace(owner.Folder, folder) && owner.RootID == tree.RootID
}

// IsStore says whether something is in the folder that goes when a snapshot
// goes: the folder is a snapshot, has what is kept for one, or is in the place of
// a cleaned tree beside that.
func IsStore(folder string) bool {
	if m, err := ReadManifest(folder); err == nil && m.Op != "" && m.SnapshotRef != "" {
		return true
	}
	for _, kept := range []string{folder, folder + keptSuffix} {
		owner, err := ReadOwner(kept)
		if err == nil && owner.Snapshot != "" && owner.Folder != "" {
			return true
		}
		// One that cannot be read can be such a folder.
		if err != nil && strings.HasSuffix(kept, keptSuffix) && exists(filepath.Join(kept, ownerName)) {
			return true
		}
	}
	return false
}

// lockFolder is a variable for the tests of a filesystem without locks.
var lockFolder = sys.LockFolder

// Hold keeps the snapshot in a folder from being removed, also by another
// process, until release is called. It fails when the snapshot is gone, and when
// its filesystem has no lock to hold it with.
func Hold(folder string) (release func(), err error) {
	release, err = lockFolder(folder)
	if errors.Is(err, sys.ErrNoLock) {
		return nil, fmt.Errorf("the snapshot cannot be held against its removal, so a tree with its snapshot there is not cleaned; take one with --archive-only and remove the worktree with git: %w", err)
	}
	if err == nil {
		// Whoever removes a snapshot starts with its manifest.
		if _, err = os.Lstat(filepath.Join(folder, ManifestName)); err != nil {
			release()
		}
	}
	if err != nil {
		return nil, fmt.Errorf("the snapshot is gone, or cannot be held: %w", err)
	}
	return release, nil
}

// removedName is what the manifest is called while the snapshot is removed. Nobody
// can use the snapshot then, and it still says whose the rest of the folder is.
const removedName = ManifestName + ".removed"

// CheckIs fails unless the folder is the snapshot of the operation, whole or
// partly removed.
func CheckIs(folder, op string) error {
	m, err := ReadManifest(folder)
	if errors.Is(err, fs.ErrNotExist) {
		if left, leftErr := readManifest(folder, removedName); leftErr == nil {
			m, err = left, nil
		}
	}
	if err != nil {
		return fmt.Errorf("nothing says that %s is the snapshot %s: %w", folder, op, err)
	}
	return m.CheckOp(folder, op)
}

// PartlyRemoved says whether Remove has started to delete the folder, after all
// that goes before it.
func PartlyRemoved(folder string) bool {
	_, err := os.Lstat(filepath.Join(folder, removedName))
	return err == nil && !exists(filepath.Join(folder, ManifestName))
}

// Remove deletes the folder of the snapshot of an operation, and nothing when it
// is not that. It fails while somebody holds it. It calls before once nobody can
// hold it any more, and after when all but the manifest is gone: an interrupted
// call can be repeated until after has returned.
func Remove(folder, op string, before, after func() error) error {
	release, err := lockFolder(folder)
	switch {
	case gone(err):
		if err := before(); err != nil {
			return err
		}
		return after()
	case err == nil:
		defer release()
	case !errors.Is(err, sys.ErrNoLock): // Without a lock nobody can hold it.
		return err
	}
	if err := CheckIs(folder, op); err != nil {
		return err
	}
	manifest, removed := filepath.Join(folder, ManifestName), filepath.Join(folder, removedName)
	if !PartlyRemoved(folder) {
		if err := before(); err != nil {
			return err
		}
		if err := os.Rename(manifest, removed); err != nil {
			return err
		}
	}
	entries, err := os.ReadDir(folder)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if entry.Name() != removedName {
			if err := os.RemoveAll(filepath.Join(folder, entry.Name())); err != nil {
				return err
			}
		}
	}
	if err := after(); err != nil {
		return err
	}
	return errors.Join(os.Remove(removed), os.Remove(folder))
}

// GitDir is a git directory that goes with a tree, and its place in KeptGitDirs.
type GitDir struct{ Path, Place string }

// Repositories lists the places of the git directories, and of those in them:
// the repositories of submodules, checked out or not, and of their submodules.
func Repositories(dirs []GitDir) ([]string, error) {
	var places []string
	for _, dir := range dirs {
		places = append(places, filepath.ToSlash(dir.Place))
		modules, err := modulesIn(filepath.Join(dir.Path, gitrefs.ModulesDir), path.Join(filepath.ToSlash(dir.Place), gitrefs.ModulesDir))
		if err != nil {
			return nil, err
		}
		places = append(places, modules...)
	}
	return places, nil
}

// modulesIn looks through a folder of submodule repositories. A name can have
// slashes, and each repository can have such a folder of its own.
func modulesIn(folder, place string) ([]string, error) {
	entries, err := os.ReadDir(folder)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var places []string
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		below, at := filepath.Join(folder, entry.Name()), path.Join(place, entry.Name())
		if _, err := os.Lstat(filepath.Join(below, "objects")); err == nil {
			places = append(places, at)
			below, at = filepath.Join(below, gitrefs.ModulesDir), path.Join(at, gitrefs.ModulesDir)
		}
		nested, err := modulesIn(below, at)
		if err != nil {
			return nil, err
		}
		places = append(places, nested...)
	}
	return places, nil
}

// GitDirsIn lists the git directories that stand in the tree: that of a clone,
// and those that submodules have in their own folders.
func GitDirsIn(tree string, m *Manifest) ([]GitDir, error) {
	var dirs []GitDir
	if info, err := os.Lstat(filepath.Join(tree, ".git")); err == nil && info.IsDir() {
		dirs = append(dirs, GitDir{filepath.Join(tree, ".git"), KeptOwn})
	}
	for _, submodule := range m.Submodules {
		below, err := gitDirsBelow(filepath.Join(tree, filepath.FromSlash(string(submodule.Path))))
		if err != nil {
			return nil, err
		}
		for _, dir := range below {
			rel, err := filepath.Rel(tree, dir)
			if err != nil {
				return nil, err
			}
			dirs = append(dirs, GitDir{dir, filepath.Join(KeptInTree, rel)})
		}
	}
	return dirs, nil
}

func gitDirsBelow(folder string) ([]string, error) {
	var dirs []string
	err := filepath.WalkDir(folder, func(p string, d fs.DirEntry, err error) error {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil || !d.IsDir() || d.Name() != ".git" {
			return err
		}
		dirs = append(dirs, p)
		return fs.SkipDir
	})
	return dirs, err
}

// KeepGitDirs moves the git directories that still stand in a tree to where they
// are kept. It goes on where an interrupted call stopped.
func KeepGitDirs(tree, kept string, m *Manifest) error {
	dirs, err := GitDirsIn(tree, m)
	if err != nil || len(dirs) == 0 {
		return err
	}
	owner, err := ReadOwner(kept)
	if err != nil {
		return err
	}
	for _, dir := range dirs {
		// One can have come after the clean looked.
		if err := owner.add(kept, &owner.Repositories, filepath.ToSlash(dir.Place)); err != nil {
			return err
		}
		to := filepath.Join(kept, dir.Place)
		if err := os.MkdirAll(filepath.Dir(to), 0o700); err != nil {
			return err
		}
		if err := os.Rename(dir.Path, to); err != nil {
			return err
		}
	}
	return nil
}

// KeptSubmodules lists the folders of the submodules in the tree whose git
// directories were in them, and are kept.
func KeptSubmodules(kept string) ([]string, error) {
	inTree := filepath.Join(kept, KeptInTree)
	dirs, err := gitDirsBelow(inTree)
	if err != nil {
		return nil, err
	}
	for i, dir := range dirs {
		if dirs[i], err = filepath.Rel(inTree, filepath.Dir(dir)); err != nil {
			return nil, err
		}
	}
	return dirs, nil
}
