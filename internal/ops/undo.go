package ops

import (
	"archive/tar"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"github.com/arafathusayn/herdsman/internal/gitrefs"
	"github.com/arafathusayn/herdsman/internal/snapshot"
)

// ResourcesName is the file beside a snapshot's manifest that lists what was
// captured outside the worktree. A snapshot without one has no such resources.
const ResourcesName = "resources.json"

// ErrNoVolumeRuntime means a snapshot holds volumes and nothing can import them.
var ErrNoVolumeRuntime = errors.New("the snapshot holds volumes and no container runtime is configured")

// gitSymlinkMode is how a snapshot records a link.
const gitSymlinkMode = 0o120000

// UndoMarkerName is a file in the restored tree's git folder naming the
// operation that published it: a matching head alone could be anyone's tree.
const UndoMarkerName = "herdsman-undo"

// ScratchArchive is one scratch folder, as a tar in the snapshot folder.
type ScratchArchive struct {
	Path    string `json:"path"`
	Archive string `json:"archive"`
	SHA256  string `json:"sha256"`
}

// VolumeArchive is one exported volume, as a tar in the snapshot folder.
type VolumeArchive struct {
	Name    string `json:"name"`
	Archive string `json:"archive"`
	SHA256  string `json:"sha256"`
}

// Resources lists what a snapshot holds beyond the worktree.
type Resources struct {
	Scratch []ScratchArchive `json:"scratch,omitempty"`
	Volumes []VolumeArchive  `json:"volumes,omitempty"`
}

// VolumeStore re-imports volumes under their names.
type VolumeStore interface {
	// Compare reports whether the volume exists and holds what archive holds.
	Compare(ctx context.Context, name, archive string) (exists, same bool, err error)
	Import(ctx context.Context, name, archive string) error
}

func readResources(dir string) (*Resources, error) {
	raw, err := os.ReadFile(filepath.Join(dir, ResourcesName))
	if errors.Is(err, fs.ErrNotExist) {
		return &Resources{}, nil
	}
	if err != nil {
		return nil, err
	}
	var res Resources
	if err := json.Unmarshal(raw, &res); err != nil {
		return nil, fmt.Errorf("%s: %w", ResourcesName, err)
	}
	return &res, nil
}

// checkArchive refuses a name outside the snapshot folder or changed bytes.
func checkArchive(dir, name, want string) (string, error) {
	if !filepath.IsLocal(name) {
		return "", fmt.Errorf("%w: archive %q", snapshot.ErrUnsafePath, name)
	}
	file := filepath.Join(dir, name)
	f, err := os.Open(file)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != want {
		return "", fmt.Errorf("archive %s: checksum %s, the snapshot recorded %s", name, got, want)
	}
	return file, nil
}

func (r *Recovery) checkResources(dir string, res *Resources) error {
	for _, a := range res.Scratch {
		if _, err := checkArchive(dir, a.Archive, a.SHA256); err != nil {
			return err
		}
	}
	for _, a := range res.Volumes {
		if _, err := checkArchive(dir, a.Archive, a.SHA256); err != nil {
			return err
		}
	}
	if len(res.Volumes) > 0 && r.opt.Volumes == nil {
		return fmt.Errorf("%w: %s", ErrNoVolumeRuntime, res.Volumes[0].Name)
	}
	return nil
}

// UndoRequest names a snapshot and, optionally, where it goes.
type UndoRequest struct {
	Snapshot string `json:"snapshot"`
	// Target is where to restore; empty means the original path when it is
	// free and a new path beside it otherwise.
	Target string `json:"target,omitempty"`
}

// UndoResult says where the snapshot went.
type UndoResult struct {
	Op       *Operation `json:"operation"`
	Target   string     `json:"target"`
	Original bool       `json:"original"`
}

type undoSpec struct {
	Snapshot string `json:"snapshot"`
	Target   string `json:"target"`
}

// KindUndo is the kind of an undo operation.
const KindUndo = "undo"

// UndoneSnapshots are the snapshots a finished undo restored, by id, out of
// the operations given.
func UndoneSnapshots(all []*Operation) map[string]bool {
	out := map[string]bool{}
	for _, op := range all {
		if op.Kind != KindUndo || op.State != OpDone {
			continue
		}
		for _, st := range op.Steps {
			var spec undoSpec
			if st.Effect == effectUndo && json.Unmarshal([]byte(st.Spec), &spec) == nil && spec.Snapshot != "" {
				out[spec.Snapshot] = true
			}
		}
	}
	return out
}

// pathFree is true for a missing path or an empty folder.
func pathFree(p string) (bool, error) {
	info, err := os.Lstat(p)
	if errors.Is(err, fs.ErrNotExist) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	if !info.IsDir() {
		return false, nil
	}
	entries, err := os.ReadDir(p)
	return err == nil && len(entries) == 0, err
}

// dropEmptyFolder makes room for a rename onto p. It is rmdir and not remove: an
// empty folder may be replaced, a file that appeared there never.
func dropEmptyFolder(p string) error {
	if err := syscall.Rmdir(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return &fs.PathError{Op: "rmdir", Path: p, Err: err}
	}
	return nil
}

func chooseTarget(q UndoRequest, id, original string) (string, bool, error) {
	if q.Target != "" {
		if !filepath.IsAbs(q.Target) {
			return "", false, fmt.Errorf("undo: target %q must be absolute", q.Target)
		}
		free, err := pathFree(q.Target)
		if err != nil {
			return "", false, err
		}
		if !free {
			return "", false, fmt.Errorf("%w: %s holds other files and the snapshot %s would replace them", snapshot.ErrTargetOccupied, q.Target, id)
		}
		return q.Target, q.Target == original, nil
	}
	free, err := pathFree(original)
	if err != nil {
		return "", false, err
	}
	if free {
		return original, true, nil
	}
	return original + ".undo-" + strings.ToLower(id[len(id)-6:]), false, nil
}

// Undo restores a snapshot. Everything that can refuse is checked here, before
// the operation is journaled, so a refusal changes nothing.
func (r *Recovery) Undo(ctx context.Context, q UndoRequest) (*UndoResult, error) {
	rec, err := r.snapshotByID(q.Snapshot)
	if err != nil {
		return nil, err
	}
	m, err := snapshot.Verify(ctx, rec.Dir)
	if err != nil {
		return nil, err
	}
	res, err := readResources(rec.Dir)
	if err != nil {
		return nil, err
	}
	if err := r.checkResources(rec.Dir, res); err != nil {
		return nil, err
	}
	target, original, err := chooseTarget(q, rec.ID, m.Worktree)
	if err != nil {
		return nil, err
	}
	if linksWorktree(ctx, rec, m) {
		if _, err := replaceable(ctx, rec.Repo, m, "", "", target); err != nil {
			return nil, err
		}
	}
	spec, err := json.Marshal(undoSpec{Snapshot: rec.ID, Target: target})
	if err != nil {
		return nil, err
	}
	op, err := r.run(ctx, Spec{Kind: KindUndo, Plan: "restore snapshot " + rec.ID + " to " + target,
		Locks: []string{TaskLock(rec.Task), SnapshotLock(rec.ID)},
		Steps: []StepSpec{{Name: "restore " + rec.ID, Effect: effectUndo, Key: "undo:" + target, Spec: string(spec)}}})
	if err != nil {
		return nil, err
	}
	return &UndoResult{Op: op, Target: target, Original: original}, nil
}

type undoEffect struct{ r *Recovery }

func (fx undoEffect) load(st Step) (*undoSpec, *SnapshotRecord, *snapshot.Manifest, error) {
	var spec undoSpec
	if err := json.Unmarshal([]byte(st.Spec), &spec); err != nil {
		return nil, nil, nil, err
	}
	rec, err := fx.r.snapshotByID(spec.Snapshot)
	if err != nil {
		return nil, nil, nil, err
	}
	m, err := snapshot.ReadManifest(rec.Dir)
	if err != nil {
		return nil, nil, nil, err
	}
	return &spec, rec, m, nil
}

// Apply puts the resources back first and publishes the tree last, by one
// rename: the tree's presence means the undo finished.
func (fx undoEffect) Apply(ctx context.Context, st Step) (err error) {
	spec, rec, m, err := fx.load(st)
	if err != nil {
		return err
	}
	// What an interrupted attempt locked must be free to be dropped below.
	if err := releaseUndoLocks(ctx, rec.Repo, st.OpID); err != nil {
		return err
	}
	staging := filepath.Join(filepath.Dir(spec.Target), ".herdsman-undo-"+st.OpID)
	holder := staging + "-link"
	defer func() {
		ctx := context.WithoutCancel(ctx)
		if err = errors.Join(err, releaseUndoLocks(ctx, rec.Repo, st.OpID)); err != nil {
			err = errors.Join(err, dropUndoRecord(ctx, rec.Repo, st.OpID, holder, spec.Target))
		}
	}()
	if free, err := pathFree(spec.Target); err != nil {
		return err
	} else if !free {
		return fmt.Errorf("%w: %s", snapshot.ErrTargetOccupied, spec.Target)
	}
	res, err := readResources(rec.Dir)
	if err != nil {
		return err
	}
	if err := fx.restoreResources(ctx, rec.Dir, res); err != nil {
		return err
	}
	if err := errors.Join(os.RemoveAll(staging), os.RemoveAll(holder)); err != nil {
		return err
	}
	defer os.RemoveAll(staging)
	defer os.RemoveAll(holder)
	if err := snapshot.Restore(ctx, rec.Dir, staging); err != nil {
		return err
	}
	if linksWorktree(ctx, rec, m) {
		if err := linkWorktree(ctx, rec, m, st.OpID, staging, holder, spec.Target); err != nil {
			return err
		}
	}
	gitDir, err := runGit(ctx, staging, "rev-parse", "--absolute-git-dir")
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(gitDir, UndoMarkerName), []byte(st.OpID+"\n"), 0o600); err != nil {
		return err
	}
	fx.r.eng.fault("undo:staged")
	if err := dropEmptyFolder(spec.Target); err != nil {
		return err
	}
	if err := os.Rename(staging, spec.Target); err != nil {
		return err
	}
	fx.r.eng.fault("undo:published")
	return nil
}

func repoAvailable(ctx context.Context, repo string) bool {
	if repo == "" {
		return false
	}
	_, err := runGit(ctx, repo, "rev-parse", "--git-common-dir")
	return err == nil
}

// linksWorktree says whether the tree comes back as a worktree of the repository
// it was taken from, and not as a repository of its own.
func linksWorktree(ctx context.Context, rec *SnapshotRecord, m *snapshot.Manifest) bool {
	return m.Head != "" && repoAvailable(ctx, rec.Repo)
}

// worktreeLockName is git's file for the reason a worktree is locked.
const worktreeLockName = "locked"

func undoLockReason(opID string) string { return "herdsman undo " + opID }

// releaseUndoLocks unlocks what one undo locked in the repository, and nothing
// that a person or another undo did.
func releaseUndoLocks(ctx context.Context, repo, opID string) error {
	if !repoAvailable(ctx, repo) {
		return nil
	}
	common, err := runGit(ctx, repo, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return err
	}
	records, err := os.ReadDir(filepath.Join(common, "worktrees"))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	for _, record := range records {
		lock := filepath.Join(common, "worktrees", record.Name(), worktreeLockName)
		reason, err := os.ReadFile(lock)
		if err != nil || strings.TrimSpace(string(reason)) != undoLockReason(opID) {
			continue
		}
		if err := os.Remove(lock); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	return nil
}

// linkWorktree turns the standalone restored repository into a worktree of
// the source repository: the objects and the branch go into the repository,
// and the folder keeps only the link and its index. The worktree's record is
// written with its final path, so nothing has to change after the rename. Until
// then git takes that record for a deleted tree's, so a lock keeps it from any
// other `git worktree prune`.
func linkWorktree(ctx context.Context, rec *SnapshotRecord, m *snapshot.Manifest, opID, staging, holder, target string) error {
	bundle := filepath.Join(rec.Dir, snapshot.BundleName)
	if _, err := runGit(ctx, rec.Repo, "fetch", "-q", "--no-auto-maintenance", bundle, "+"+m.SnapshotRef+":"+m.SnapshotRef); err != nil {
		return err
	}
	gone, err := replaceable(ctx, rec.Repo, m, opID, holder, target)
	if err != nil {
		return err
	}
	detach, err := branchTaken(ctx, rec.Repo, m, target, gone)
	if err != nil {
		return err
	}
	// No snapshot holds the repositories of submodules, so they go from the old
	// record to the new one.
	modules, err := modulesAside(ctx, rec.Repo, opID)
	if err != nil {
		return err
	}
	for _, tree := range gone {
		if err := tree.id.Retire(tree.Path, modules); err != nil {
			return err
		}
	}
	add := []string{"worktree", "add", "-q", "--no-checkout"}
	if detach {
		add = append(add, "--detach", holder, m.Head)
	} else {
		if err := recreateBranch(ctx, rec.Repo, m); err != nil {
			return err
		}
		add = append(add, holder, strings.TrimPrefix(m.Branch, "refs/heads/"))
	}
	if _, err := runGit(ctx, rec.Repo, add...); err != nil {
		return err
	}
	admin, err := runGit(ctx, holder, "rev-parse", "--absolute-git-dir")
	if err != nil {
		return err
	}
	if err := os.Rename(modules, filepath.Join(admin, gitrefs.ModulesDir)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if err := copyFile(filepath.Join(staging, ".git", "index"), filepath.Join(admin, "index"), 0o644); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(admin, worktreeLockName), []byte(undoLockReason(opID)+"\n"), 0o644); err != nil {
		return err
	}
	// Before the record names the target, so that it is known as this undo's.
	if err := os.WriteFile(filepath.Join(admin, UndoMarkerName), []byte(opID+"\n"), 0o600); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(admin, "gitdir"), []byte(filepath.Join(target, ".git")+"\n"), 0o644); err != nil {
		return err
	}
	if err := os.RemoveAll(filepath.Join(staging, ".git")); err != nil {
		return err
	}
	return os.Rename(filepath.Join(holder, ".git"), filepath.Join(staging, ".git"))
}

// modulesAside is where one undo keeps the repositories of submodules while no
// record has them. It is beside the trees that were cleaned.
func modulesAside(ctx context.Context, repo, opID string) (string, error) {
	common, err := runGit(ctx, repo, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return "", err
	}
	trash := filepath.Join(common, "herdsman", "trash")
	return filepath.Join(trash, "undo-"+opID+"-repositories"), os.MkdirAll(trash, 0o700)
}

// goneTree is a worktree whose folder is gone from where git lists it.
type goneTree struct {
	gitrefs.LinkedTree
	id gitrefs.Identity
}

// madeBy says whether an undo that did not publish its tree made the record.
func (tree goneTree) madeBy(opID, holder string) bool {
	mark, _ := os.ReadFile(filepath.Join(tree.GitDir, UndoMarkerName))
	return opID != "" && (gitrefs.SamePlace(tree.Path, holder) || strings.TrimSpace(string(mark)) == opID)
}

// goneAt lists the worktrees whose folder is gone from one of the paths.
func goneAt(ctx context.Context, repo string, paths ...string) ([]goneTree, error) {
	common, err := runGit(ctx, repo, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return nil, err
	}
	linked, err := gitrefs.LinkedTrees(common)
	if err != nil {
		return nil, err
	}
	var gone []goneTree
	for _, tree := range linked {
		_, err := os.Stat(filepath.Join(tree.Path, ".git"))
		missing := errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR)
		if !missing || !slices.ContainsFunc(paths, func(path string) bool { return gitrefs.SamePlace(path, tree.Path) }) {
			continue
		}
		id, err := gitrefs.IdentityOf(tree.GitDir)
		if err != nil {
			return nil, err
		}
		gone = append(gone, goneTree{tree, id})
	}
	return gone, nil
}

// replaceable lists the records that make room for the restored tree: what an
// interrupted attempt of this undo left, and the one of the tree that the
// snapshot was taken of. It refuses any other at the target. That tree can have
// been moved by hand, and only its record can bring it back.
func replaceable(ctx context.Context, repo string, m *snapshot.Manifest, opID, holder, target string) ([]goneTree, error) {
	paths := []string{target}
	if holder != "" {
		paths = append(paths, holder)
	}
	gone, err := goneAt(ctx, repo, paths...)
	if err != nil {
		return nil, err
	}
	for _, tree := range gone {
		if tree.madeBy(opID, holder) || takenOf(ctx, m, tree) {
			continue
		}
		return nil, fmt.Errorf("undo: git has another worktree on record at %s, in %s; if it was moved, run git worktree repair <its new path>, if it is gone, run git worktree remove %s, or restore elsewhere", tree.Path, tree.GitDir, tree.Path)
	}
	return gone, nil
}

// takenOf says whether the snapshot was taken of the tree. One of schema 1.0
// does not say which that was, so its branch and commit must be the same.
func takenOf(ctx context.Context, m *snapshot.Manifest, tree goneTree) bool {
	if m.WorktreeIdentity != nil {
		return m.WorktreeIdentity.SameTree(tree.id)
	}
	branch, _ := runGit(ctx, tree.GitDir, "--git-dir=.", "symbolic-ref", "-q", "HEAD") // It fails when detached.
	head, err := runGit(ctx, tree.GitDir, "--git-dir=.", "rev-parse", "-q", "--verify", "HEAD^{commit}")
	return err == nil && branch == m.Branch && head == m.Head
}

// dropUndoRecord removes git's record of the worktree that a failed undo did
// not publish. Its own lock must be released before.
func dropUndoRecord(ctx context.Context, repo, opID, holder, target string) error {
	if !repoAvailable(ctx, repo) {
		return nil
	}
	gone, err := goneAt(ctx, repo, holder, target)
	if err != nil {
		return err
	}
	modules, err := modulesAside(ctx, repo, opID)
	if err != nil {
		return err
	}
	for _, tree := range gone {
		if tree.madeBy(opID, holder) {
			err = errors.Join(err, tree.id.Retire(tree.Path, modules))
		}
	}
	if _, absent := os.Lstat(modules); absent == nil {
		err = errors.Join(err, fmt.Errorf("the repositories of the tree's submodules are kept in %s", modules))
	}
	return err
}

// branchTaken reports whether the tree is restored at the recorded commit and on
// no branch: it had none, a worktree other than those gone has it checked out,
// or it moved since the snapshot and the tree goes elsewhere than it was.
func branchTaken(ctx context.Context, repo string, m *snapshot.Manifest, target string, gone []goneTree) (bool, error) {
	if m.Branch == "" {
		return true, nil
	}
	list, err := runGit(ctx, repo, "worktree", "list", "--porcelain")
	if err != nil {
		return false, err
	}
	for entry := range strings.SplitSeq(list, "\n\n") {
		lines := strings.Split(entry, "\n")
		path := strings.TrimPrefix(lines[0], "worktree ")
		if slices.Contains(lines, "branch "+m.Branch) && !slices.ContainsFunc(gone, func(tree goneTree) bool { return tree.Path == path }) {
			return true, nil
		}
	}
	at, err := runGit(ctx, repo, "for-each-ref", "--format=%(objectname)", m.Branch)
	return target != m.Worktree && at != "" && at != m.Head, err
}

// recreateBranch creates the branch, accepts it at the recorded commit and
// refuses it anywhere else: a branch that moved holds work the undo must not
// overwrite.
func recreateBranch(ctx context.Context, repo string, m *snapshot.Manifest) error {
	current, err := runGit(ctx, repo, "for-each-ref", "--format=%(objectname)", m.Branch)
	if err != nil {
		return err
	}
	switch current {
	case m.Head:
		return nil
	case "":
		_, err := runGit(ctx, repo, "update-ref", m.Branch, m.Head, "")
		return err
	}
	return fmt.Errorf("undo: branch %s is at %s and the snapshot recorded %s; move or delete the branch, or restore elsewhere", m.Branch, current, m.Head)
}

func (fx undoEffect) restoreResources(ctx context.Context, dir string, res *Resources) error {
	if err := fx.r.checkResources(dir, res); err != nil {
		return err
	}
	for _, a := range res.Scratch {
		if err := restoreScratch(filepath.Join(dir, a.Archive), a.Path); err != nil {
			return err
		}
	}
	for _, a := range res.Volumes {
		archive := filepath.Join(dir, a.Archive)
		exists, same, err := fx.r.opt.Volumes.Compare(ctx, a.Name, archive)
		if err != nil {
			return err
		}
		if exists && !same {
			return fmt.Errorf("undo: volume %s exists and differs from the snapshot's copy; nothing was overwritten", a.Name)
		}
		if !exists {
			if err := fx.r.opt.Volumes.Import(ctx, a.Name, archive); err != nil {
				return err
			}
		}
	}
	return nil
}

// restoreScratch unpacks beside path and renames. A folder already holding
// the same content counts as restored, which also makes a retry safe.
func restoreScratch(archive, path string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	// A private folder of this attempt: a fixed name beside path could be
	// someone else's, and this code removes what it staged.
	stage, err := os.MkdirTemp(filepath.Dir(path), ".herdsman-undo-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(stage)
	tmp := filepath.Join(stage, "content")
	if err := unpackTar(archive, tmp); err != nil {
		return err
	}
	free, err := pathFree(path)
	if err != nil {
		return err
	}
	if !free {
		same, err := sameTree(tmp, path)
		if err != nil {
			return err
		}
		if !same {
			return fmt.Errorf("undo: the scratch folder %s exists and differs from the snapshot's copy; nothing was overwritten", path)
		}
		return nil
	}
	if err := dropEmptyFolder(path); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func unpackTar(archive, dest string) error {
	if err := os.Mkdir(dest, 0o700); err != nil {
		return err
	}
	root, err := os.OpenRoot(dest)
	if err != nil {
		return err
	}
	defer root.Close()
	f, err := os.Open(archive)
	if err != nil {
		return err
	}
	defer f.Close()
	reader := tar.NewReader(f)
	for {
		h, err := reader.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		if err := unpackEntry(root, reader, h); err != nil {
			return fmt.Errorf("%s: %w", h.Name, err)
		}
	}
}

func unpackEntry(root *os.Root, content io.Reader, h *tar.Header) error {
	name := filepath.Clean(h.Name)
	if !filepath.IsLocal(name) {
		return snapshot.ErrUnsafePath
	}
	if parent := filepath.Dir(name); parent != "." {
		if err := root.MkdirAll(parent, 0o700); err != nil {
			return err
		}
	}
	switch h.Typeflag {
	case tar.TypeDir:
		return root.MkdirAll(name, fs.FileMode(h.Mode).Perm())
	case tar.TypeSymlink:
		return root.Symlink(h.Linkname, name)
	case tar.TypeReg:
		out, err := root.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, fs.FileMode(h.Mode).Perm())
		if err != nil {
			return err
		}
		_, err = io.Copy(out, content)
		return errors.Join(err, out.Close())
	}
	return fmt.Errorf("unsupported entry type %q", h.Typeflag)
}

func treeListing(root string) (map[string]string, error) {
	out := map[string]string{}
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, p)
		if err != nil || rel == "." {
			return err
		}
		switch {
		case d.IsDir():
			out[rel] = "dir"
		case d.Type()&fs.ModeSymlink != 0:
			target, err := os.Readlink(p)
			out[rel] = "link:" + target
			return err
		default:
			b, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			h := sha256.Sum256(b)
			out[rel] = "file:" + hex.EncodeToString(h[:])
		}
		return nil
	})
	return out, err
}

func sameTree(a, b string) (bool, error) {
	left, err := treeListing(a)
	if err != nil {
		return false, err
	}
	right, err := treeListing(b)
	if err != nil || len(left) != len(right) {
		return false, err
	}
	for k, v := range left {
		if right[k] != v {
			return false, nil
		}
	}
	return true, nil
}

// Probe compares the target's head with the snapshot, not only its presence:
// another tree at that path is a conflict for a person.
func (fx undoEffect) Probe(ctx context.Context, st Step) (Verdict, string, error) {
	spec, rec, m, err := fx.load(st)
	if err != nil {
		return Unknown, "", err
	}
	// A kill can leave the lock on a tree that was published, or on one that
	// never will be, and no Apply follows this probe in either case.
	if err := releaseUndoLocks(ctx, rec.Repo, st.OpID); err != nil {
		return Unknown, "", err
	}
	free, err := pathFree(spec.Target)
	if err != nil {
		return Unknown, "", err
	}
	if free {
		return Absent, spec.Target + " is free", nil
	}
	gitDir, err := runGit(ctx, spec.Target, "rev-parse", "--absolute-git-dir")
	if err != nil {
		return Different, spec.Target + " holds another tree (not a repository)", nil
	}
	mark, err := os.ReadFile(filepath.Join(gitDir, UndoMarkerName))
	if err != nil || strings.TrimSpace(string(mark)) != st.OpID {
		return Different, spec.Target + " holds another tree (not published by this operation)", nil
	}
	staged, err := runGit(ctx, spec.Target, "write-tree")
	if err != nil || staged != m.StagedTree {
		return Different, fmt.Sprintf("%s holds index tree %q, the snapshot recorded %s", spec.Target, staged, m.StagedTree), nil
	}
	if why := restoredFilesDiffer(spec.Target, m); why != "" {
		return Different, why, nil
	}
	return Matches, "the tree is restored", nil
}

// restoredFilesDiffer compares the tree with what the restore wrote: every
// recorded file, by type, size and modified time, which the restore sets. It
// returns what differs, or "" when nothing does.
func restoredFilesDiffer(target string, m *snapshot.Manifest) string {
	for _, f := range m.Files {
		name := filepath.FromSlash(string(f.Path))
		info, err := os.Lstat(filepath.Join(target, name))
		if err != nil {
			return fmt.Sprintf("%s lost %s since the restore", target, name)
		}
		link := info.Mode()&fs.ModeSymlink != 0
		if link != (f.Mode == gitSymlinkMode) {
			return fmt.Sprintf("%s changed type since the restore", name)
		}
		if !link && (info.Size() != f.Size || info.ModTime().UnixNano() != f.MTimeNS) {
			return fmt.Sprintf("%s changed since the restore", name)
		}
	}
	return ""
}
