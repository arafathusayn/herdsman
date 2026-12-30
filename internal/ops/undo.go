package ops

import (
	"archive/tar"
	"cmp"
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

	"github.com/arafathusayn/herdsman/internal/daemon/store"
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

// UndoUnfinishedName is a file beside that marker, naming the same operation,
// for as long as what follows the tree is still to be done. It is published
// with the tree, so an undo that was cut off has it too. Who does the rest calls
// Finish. A tree without it says nothing about what is left to do.
const UndoUnfinishedName = "herdsman-undo-unfinished"

// TaskMarkerName is a file in a tree's git folder naming the operation that
// made the tree for a task. A restored tree is not that one.
const TaskMarkerName = "made-by-herdsman"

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
	// Notes say what did not come back with the tree, and what to do about it.
	Notes []string `json:"notes,omitempty"`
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

// Unfinished is the last undo of a snapshot whose tree still waits for what
// follows it, without its notes, or nil when there is none.
func (r *Recovery) Unfinished(snapshotID string) (*UndoResult, error) {
	undos, err := r.unfinished(snapshotID)
	if err != nil || len(undos) == 0 {
		return nil, err
	}
	_, _, m, err := undoEffect{r}.load(undos[0].Op.Steps[0])
	if err != nil {
		return nil, err
	}
	undos[0].Original = undos[0].Target == m.Worktree
	return undos[0], nil
}

// Finish says that what follows a tree of the snapshot is done. It is done once
// for all of them, so none keeps its mark.
func (r *Recovery) Finish(snapshotID string) error {
	undos, err := r.unfinished(snapshotID)
	for _, undo := range undos {
		err = errors.Join(err, finishOne(undo))
	}
	return err
}

// finishOne drops the mark of one undo, when it is still there and still that
// undo's. Somebody else can do the same at this moment.
func finishOne(undo *UndoResult) error {
	mark, waits := unfinishedMark(undo)
	if !waits {
		return nil
	}
	if err := os.Remove(mark); !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

// unfinished lists the undos of a snapshot whose trees have the mark, the newest
// first.
func (r *Recovery) unfinished(snapshotID string) (undos []*UndoResult, err error) {
	all, err := r.eng.List()
	if err != nil {
		return nil, err
	}
	for _, op := range all {
		var spec undoSpec
		if !UndoneSnapshots([]*Operation{op})[snapshotID] || json.Unmarshal([]byte(op.Steps[0].Spec), &spec) != nil {
			continue
		}
		undo := &UndoResult{Op: op, Target: spec.Target}
		if _, waits := unfinishedMark(undo); waits {
			undos = append(undos, undo)
		}
	}
	return undos, nil
}

// unfinishedMark is the mark of an undo in its tree, and whether it is there.
func unfinishedMark(undo *UndoResult) (path string, waits bool) {
	gitDir, ok := gitrefs.FindGitDir(undo.Target)
	if !ok {
		return "", false
	}
	path = filepath.Join(gitDir, UndoUnfinishedName)
	raw, err := os.ReadFile(path)
	return path, err == nil && strings.TrimSpace(string(raw)) == undo.Op.ID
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

// ErrRestoredBefore means that an undo without a target would restore a snapshot
// a second time.
var ErrRestoredBefore = errors.New("undo: the snapshot was restored before")

// earlierUndo is a finished undo of a snapshot.
type earlierUndo struct{ op, target string }

// earlierUndos are the finished undos of a snapshot, newest first. One that a
// person marked as done is not among them: that frees the task, and does not say
// whether the tree is there.
func earlierUndos(c store.Conn, id string) ([]earlierUndo, error) {
	var out []earlierUndo
	err := c.Query(`SELECT o.id, s.spec FROM operations o JOIN operation_steps s ON s.op_id = o.id
		WHERE o.kind = ? AND o.state = 'done' AND s.effect = ? AND s.detail <> ? ORDER BY o.id DESC`, []any{KindUndo, effectUndo, resolvedByPerson}, func(row store.Row) error {
		var spec undoSpec
		if json.Unmarshal([]byte(row.Text(1)), &spec) == nil && spec.Snapshot == id {
			out = append(out, earlierUndo{op: row.Text(0), target: spec.Target})
		}
		return nil
	})
	return out, err
}

// refuseRepeat refuses to restore a snapshot again for somebody who did not say
// where to. An earlier copy at another path is no reason while the original one
// is free, because the original is not back then.
func refuseRepeat(c store.Conn, id, target, original string) error {
	earlier, err := earlierUndos(c, id)
	if err != nil || len(earlier) == 0 {
		return err
	}
	const again = "if that is gone, or for another copy, name the place: herdsman undo %s --to <new path>"
	at := slices.IndexFunc(earlier, func(u earlierUndo) bool { return gitrefs.SamePlace(u.target, original) })
	if at >= 0 {
		return fmt.Errorf("%w: operation %s put %s back at %s; "+again, ErrRestoredBefore, earlier[at].op, id, earlier[at].target, id)
	}
	if target == original {
		return nil
	}
	return fmt.Errorf("%w: operation %s put a copy of %s at %s, and the original path %s is taken; "+again, ErrRestoredBefore, earlier[0].op, id, earlier[0].target, original, id)
}

// refuseTaken refuses a target that holds something.
func refuseTaken(target, id string) error {
	free, err := pathFree(target)
	if err == nil && !free {
		err = fmt.Errorf("%w: %s holds other files and the snapshot %s would replace them", snapshot.ErrTargetOccupied, target, id)
	}
	return err
}

func chooseTarget(q UndoRequest, id, original string) (string, bool, error) {
	if q.Target != "" {
		if !filepath.IsAbs(q.Target) {
			return "", false, fmt.Errorf("undo: target %q must be absolute", q.Target)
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
	return r.UndoFor(ctx, ctx, q)
}

// UndoFor is Undo for a caller that can go away. Until the undo is journaled the
// caller's end ends it. From then on only the end of ctx does.
func (r *Recovery) UndoFor(caller, ctx context.Context, q UndoRequest) (*UndoResult, error) {
	rec, err := r.snapshotByID(q.Snapshot)
	if err != nil {
		return nil, err
	}
	if gone, err := rec.missing(); err != nil {
		return nil, err
	} else if gone {
		return nil, fmt.Errorf("%w: %s of task %s was at %s. Either it is on a volume that is not connected: connect it and try again. Or it is lost: somebody deleted or moved it, or it went with its task, because up to 0.7.0-rc.4 a task that is a clone kept its snapshots inside the clone",
			ErrSnapshotMissing, rec.ID, rec.Task, rec.Dir)
	}
	m, err := snapshot.Verify(caller, rec.Dir)
	if err == nil {
		err = m.CheckOp(rec.Dir, rec.ID)
	}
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
	admit := func(c store.Conn) error {
		if q.Target == "" {
			if err := refuseRepeat(c, rec.ID, target, m.Worktree); err != nil {
				return err
			}
		}
		return refuseTaken(target, rec.ID)
	}
	// This look answers at once. The one that decides is made with the locks,
	// because another undo can end while this one waits for them.
	if err := r.eng.Read(admit); err != nil {
		return nil, err
	}
	if err := r.refuseStore(rec, target); err != nil {
		return nil, err
	}
	if linksWorktree(caller, rec, m) {
		if _, err := replaceable(caller, rec, m, "", "", target); err != nil {
			return nil, err
		}
	}
	spec, err := json.Marshal(undoSpec{Snapshot: rec.ID, Target: target})
	if err != nil {
		return nil, err
	}
	op, err := r.runFor(caller, ctx, Spec{Kind: KindUndo, admit: admit, Plan: "restore snapshot " + rec.ID + " to " + target,
		Locks: []string{TaskLock(rec.Task), SnapshotLock(rec.ID)},
		Steps: []StepSpec{{Name: "restore " + rec.ID, Effect: effectUndo, Key: "undo:" + target, Spec: string(spec)}}})
	if err != nil {
		return nil, err
	}
	return &UndoResult{Op: op, Target: target, Original: original, Notes: undoNotes(ctx, rec, m, target)}, nil
}

// undoNotes says what a person has to know of a finished undo: which
// repositories are not back, whose files are not, and what git had on record
// before this one or an earlier one of the snapshot.
func undoNotes(ctx context.Context, rec *SnapshotRecord, m *snapshot.Manifest, target string) []string {
	var notes []string
	kept, owner, unknown := rec.kept()
	if unknown != nil {
		notes = append(notes, fmt.Sprintf("%v; nothing in it was used", unknown))
	}
	taken, err := gitrefs.IdentityOf(filepath.Join(m.Worktree, ".git"))
	stands := err == nil && m.WorktreeIdentity != nil && m.WorktreeIdentity.SameTree(taken)
	const onlyThere = "work that was only there is not in what a remote has"
	if owner != nil && owner.RootID != "" && !tookTree(owner, m.Worktree) {
		if missing := notPutBack(ctx, owner, kept, target); len(missing) > 0 {
			notes = append(notes, fmt.Sprintf("the clean kept these git directories in %s, and they were not put back because they are gone: %s; run git fetch, or git submodule update --init for a submodule, but %s", kept, strings.Join(missing, ", "), onlyThere))
		}
	} else {
		switch {
		case m.Head == "" || linksWorktree(ctx, rec, m) || stands:
		case rec.Repo != "":
			notes = append(notes, fmt.Sprintf("the repository %s was not found, so the tree is one of its own with only the history of its commit; run git fetch in it from where that repository is now, for its branches and tags", rec.Repo))
		default:
			notes = append(notes, "the repository of the tree was not put back, because none is kept with this snapshot: it has only the history of its commit; run git fetch in it from the remote, but "+onlyThere)
		}
		if missing := submodulesNotKept(ctx, m, owner, kept, target); len(missing) > 0 {
			notes = append(notes, fmt.Sprintf("the folders of the submodules %s are empty: a snapshot does not hold what is in them, and their repositories were not put back, because none is kept with this one; run git submodule update --init to fetch them, but %s", strings.Join(missing, ", "), onlyThere))
		}
	}
	if owner == nil {
		return notes
	}
	folders, err := snapshot.KeptSubmodules(kept)
	if err != nil {
		notes = append(notes, err.Error())
	}
	for _, folder := range folders {
		notes = append(notes, fmt.Sprintf("the submodule in %s has its repository, and not its files; run git restore . there", filepath.Join(target, folder)))
	}
	for _, place := range slices.Compact(slices.Sorted(slices.Values(append(owner.Replaced, snapshot.KeptOwn)))) {
		record := filepath.Join(kept, place)
		if path, err := os.ReadFile(filepath.Join(record, replacedMarkerName)); err == nil {
			notes = append(notes, fmt.Sprintf("git's record of the tree that was at %s made room for a restored one, and is kept in %s for as long as the snapshot; if that tree was moved by hand, it is no longer connected to the repository", path, record))
		}
	}
	return notes
}

// notPutBack lists the git directories that the clean kept and that are missing,
// there or in the restored tree. What git keeps about a linked worktree is made
// anew, so of that only the place where it is kept counts.
func notPutBack(ctx context.Context, owner *snapshot.Owner, kept, target string) []string {
	gitDir, _ := runGit(ctx, target, "rev-parse", "--absolute-git-dir")
	var missing []string
	for _, place := range owner.Repositories {
		in, rest, _ := strings.Cut(place, "/")
		at := filepath.Join(target, rest)
		if in == snapshot.KeptOwn {
			at = filepath.Join(gitDir, rest)
		}
		if !exists(filepath.Join(kept, place)) || !exists(at) {
			missing = append(missing, place)
		}
	}
	return missing
}

// submodulesNotKept lists the submodules that have no repository among those kept
// with the snapshot of a tree that no clean took. One that was not checked out
// counts, because it can have had one. Git keeps it by its name, which the
// restored tree has.
func submodulesNotKept(ctx context.Context, m *snapshot.Manifest, owner *snapshot.Owner, kept, target string) []string {
	var missing []string
	names := map[string]string{}
	if len(m.Submodules) > 0 {
		list, _ := runGit(ctx, target, "config", "--null", "--file", ".gitmodules", "--get-regexp", `^submodule\..*\.path$`)
		for entry := range strings.SplitSeq(list, "\x00") {
			key, path, _ := strings.Cut(entry, "\n")
			names[path] = strings.TrimSuffix(strings.TrimPrefix(key, "submodule."), ".path")
		}
	}
	for _, submodule := range m.Submodules {
		path := string(submodule.Path)
		name, named := names[path]
		if owner != nil && named && exists(filepath.Join(kept, snapshot.KeptOwn, gitrefs.ModulesDir, name)) {
			continue
		}
		missing = append(missing, path)
	}
	return missing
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
	if err == nil {
		err = m.CheckOp(rec.Dir, rec.ID)
	}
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
	if err := unlockWorktrees(ctx, rec.Repo, undoLockReason(st.OpID), gitrefs.Unlock); err != nil {
		return err
	}
	staging := filepath.Join(filepath.Dir(spec.Target), ".herdsman-undo-"+st.OpID)
	holder := staging + "-link"
	defer func() {
		ctx := context.WithoutCancel(ctx)
		if err = errors.Join(err, unlockWorktrees(ctx, rec.Repo, undoLockReason(st.OpID), gitrefs.Unlock)); err != nil {
			err = errors.Join(err, dropUndoRecord(ctx, rec, m, st.OpID, holder, spec.Target))
			kept, owner, _ := rec.kept()
			for _, place := range []string{snapshot.KeptOwn, snapshot.KeptInTree} {
				if at := filepath.Join(kept, place); owner != nil && exists(at) {
					err = errors.Join(err, fmt.Errorf("the git directory of the tree or its submodules is kept in %s, for as long as the snapshot", at))
				}
			}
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
	if err := finishClean(rec, m); err != nil {
		return fmt.Errorf("undo: the clean did not end, and repositories of the tree are still in %s, which goes with the snapshot: %w", rec.trashedTree(), err)
	}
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
	if err := putBackGitDirs(ctx, rec, m, staging, gitDir); err != nil {
		return fmt.Errorf("undo: the repositories of the tree were not put back: %w", err)
	}
	if err := markRequest(ctx, rec, m, gitDir); err != nil {
		return fmt.Errorf("undo: the pull request of the tree was not written back: %w", err)
	}
	for _, name := range []string{UndoMarkerName, UndoUnfinishedName} {
		if err := os.WriteFile(filepath.Join(gitDir, name), []byte(st.OpID+"\n"), 0o600); err != nil {
			return err
		}
	}
	fx.r.eng.fault("undo:staged")
	// The way to the target can lead elsewhere by now.
	if err := fx.r.refuseStore(rec, spec.Target); err != nil {
		return err
	}
	if err := dropEmptyFolder(spec.Target); err != nil {
		return err
	}
	if err := os.Rename(staging, spec.Target); err != nil {
		return err
	}
	fx.r.eng.fault("undo:published")
	return nil
}

// markRequest writes down which pull request the restored tree was made for,
// before anybody can enter the tree. Of a snapshot that does not say, the
// settings of its branch can still tell.
func markRequest(ctx context.Context, rec *SnapshotRecord, m *snapshot.Manifest, gitDir string) error {
	request := m.PullRequest
	if repo := rec.TaskRepository(); request == "" && repoAvailable(ctx, repo) {
		var err error
		if request, err = snapshot.BranchPullRequest(ctx, repo, m.Branch); err != nil {
			return err
		}
	}
	if request == "" {
		return nil
	}
	return gitrefs.MarkPullRequest(gitDir, request)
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

// unlockWorktrees unlocks those of the repository that are locked for this
// reason, and none that a person or another operation locked.
func unlockWorktrees(ctx context.Context, repo, reason string, unlock func(gitDir, reason string) error) error {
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
		if err := unlock(filepath.Join(common, "worktrees", record.Name()), reason); err != nil {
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
	// The fetch would follow a symbolic ref and move what it leads to.
	if _, err := RefExists(ctx, rec.Repo, m.SnapshotRef); err != nil {
		return err
	}
	if _, err := runGit(ctx, rec.Repo, "fetch", "-q", "--no-auto-maintenance", bundle, "+"+m.SnapshotRef+":"+m.SnapshotRef); err != nil {
		return err
	}
	gone, err := replaceable(ctx, rec, m, opID, holder, target)
	if err != nil {
		return err
	}
	detach, err := branchTaken(ctx, rec.Repo, m, target, gone)
	if err != nil {
		return err
	}
	for _, tree := range gone {
		if tree.work != "" {
			ref := rec.workRef(m) + tree.work
			if _, err := RefExists(ctx, rec.Repo, ref); err != nil {
				return err
			}
			if _, err := runGit(ctx, rec.Repo, "update-ref", "--no-deref", ref, tree.work); err != nil {
				return err
			}
		}
		at, err := keepRecord(rec, m, tree)
		if err == nil && !tree.madeBy(opID, holder) {
			err = os.WriteFile(filepath.Join(at, replacedMarkerName), []byte(tree.Path), 0o600)
		}
		if err != nil {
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

// exists counts what cannot be looked at as there.
func exists(path string) bool {
	_, err := os.Lstat(path)
	return !nothingThere(err)
}

// nothingThere says whether a look at a path failed because nothing can be
// there. A linked worktree can stand where a clone was, and its .git is a file.
func nothingThere(err error) bool {
	return errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR)
}

// finishClean moves what a clean that was killed left with the tree in the
// trash, or on git's record, to where it is kept. The tree is there for good
// then: retention removes it with the snapshot.
func finishClean(rec *SnapshotRecord, m *snapshot.Manifest) error {
	kept, owner, _ := rec.kept()
	if !tookTree(owner, rec.trashedTree()) {
		return nil
	}
	if err := snapshot.KeepGitDirs(rec.trashedTree(), kept, m); err != nil {
		return err
	}
	common, _ := rec.place()
	linked, err := gitrefs.LinkedTrees(common)
	if err != nil {
		return err
	}
	for _, tree := range linked {
		id, err := gitrefs.IdentityOf(tree.GitDir)
		if err != nil {
			return err
		}
		if record := (goneTree{LinkedTree: tree, id: id}); takenOf(m, record) {
			if _, err := keepRecord(rec, m, record); err != nil {
				return err
			}
		}
	}
	return nil
}

// replacedMarkerName is the file in a kept record that an undo replaced. It has
// the path of the tree, and clean leaves none.
const replacedMarkerName = "herdsman-replaced"

// keepRecord takes from git a record that makes room for the restored tree, and
// keeps it with the snapshot: its index can have what nothing else has. That of
// the tree the snapshot was taken of goes where clean puts it, also when the
// clean that was killed left it locked. It returns where the record is.
func keepRecord(rec *SnapshotRecord, m *snapshot.Manifest, tree goneTree) (string, error) {
	kept, owner, err := rec.kept()
	if err == nil && owner == nil {
		owner = &snapshot.Owner{Snapshot: rec.ID, Folder: rec.Dir}
		err = owner.Claim(kept)
	}
	if err != nil {
		return "", err
	}
	own, err := owner.PlaceRecord(kept, takenOf(m, tree))
	if err != nil {
		return "", err
	}
	lock := ""
	if owner.RootID != "" {
		lock = gitrefs.CleanLock(rec.ID)
	}
	return own, tree.id.Retire(tree.Path, own, lock)
}

// putBackGitDirs copies the git directories that are kept with the snapshot to
// the restored tree, whose own is gitDir. They stay where they are, so an undo
// can fail, and be repeated.
func putBackGitDirs(ctx context.Context, rec *SnapshotRecord, m *snapshot.Manifest, staging, gitDir string) error {
	kept, owner, _ := rec.kept()
	if owner == nil {
		return nil
	}
	own := filepath.Join(kept, snapshot.KeptOwn)
	modules, inTree := filepath.Join(own, gitrefs.ModulesDir), filepath.Join(kept, snapshot.KeptInTree)
	if exists(own) && !exists(filepath.Join(own, "commondir")) {
		if err := putBackClone(ctx, rec, m, own, staging, gitDir); err != nil {
			return err
		}
	} else if exists(modules) {
		if err := copyGitDir(modules, filepath.Join(gitDir, gitrefs.ModulesDir)); err != nil {
			return err
		}
	}
	if !exists(inTree) {
		return nil
	}
	return filepath.WalkDir(inTree, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.Name() != ".git" {
			return err
		}
		rel, err := filepath.Rel(inTree, p)
		if err != nil {
			return err
		}
		to := filepath.Join(staging, rel)
		return cmp.Or(os.MkdirAll(filepath.Dir(to), 0o755), copyGitDir(p, to), fs.SkipDir)
	})
}

// putBackClone gives a restored clone the repository it had, with what is staged
// in the snapshot.
func putBackClone(ctx context.Context, rec *SnapshotRecord, m *snapshot.Manifest, own, staging, gitDir string) error {
	index := staging + "-index"
	defer os.Remove(index)
	if err := os.Rename(filepath.Join(gitDir, "index"), index); err != nil {
		return err
	}
	if err := os.RemoveAll(gitDir); err != nil {
		return err
	}
	if err := copyGitDir(own, gitDir); err != nil {
		return err
	}
	if err := os.Remove(filepath.Join(gitDir, TaskMarkerName)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if _, err := runGit(ctx, staging, "fetch", "-q", "--no-auto-maintenance", "--no-write-fetch-head", filepath.Join(rec.Dir, snapshot.BundleName), m.SnapshotRef); err != nil {
		return err
	}
	return os.Rename(index, filepath.Join(gitDir, "index"))
}

// copyGitDir copies a git directory. Git never writes to an object that is
// there, so the two copies share those where the file system can.
func copyGitDir(from, to string) error {
	return copyTree(from, to, func(rel, source string, isDir bool) (bool, error) {
		if isDir || !strings.Contains("/"+filepath.ToSlash(rel), "/objects/") {
			return false, nil
		}
		info, err := os.Lstat(source)
		return err == nil && info.Mode().Perm()&0o222 == 0 && os.Link(source, filepath.Join(to, rel)) == nil, err
	})
}

// goneTree is a worktree whose folder is gone from where git lists it.
type goneTree struct {
	gitrefs.LinkedTree
	id   gitrefs.Identity
	work string // The commit of what it has that the snapshot has not, or "".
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
		if !nothingThere(err) || !slices.ContainsFunc(paths, func(path string) bool { return gitrefs.SamePlace(path, tree.Path) }) {
			continue
		}
		id, err := gitrefs.IdentityOf(tree.GitDir)
		if err != nil {
			return nil, err
		}
		gone = append(gone, goneTree{LinkedTree: tree, id: id})
	}
	return gone, nil
}

// replaceable lists the records that make room for the restored tree: what an
// interrupted attempt of this undo left, and the one of the tree that the
// snapshot was taken of. It refuses any other at the target. That tree can have
// been moved by hand, and only its record can bring it back. It also refuses the
// right one when what is in its index cannot be kept.
func replaceable(ctx context.Context, rec *SnapshotRecord, m *snapshot.Manifest, opID, holder, target string) ([]goneTree, error) {
	paths := []string{target}
	if holder != "" {
		paths = append(paths, holder)
	}
	gone, err := goneAt(ctx, rec.Repo, paths...)
	if err != nil {
		return nil, err
	}
	for i, tree := range gone {
		if tree.madeBy(opID, holder) {
			continue
		}
		which := "another worktree"
		if takenOf(m, tree) {
			if _, _, err := rec.kept(); err != nil {
				return nil, fmt.Errorf("undo: the place to keep what git has on record at %s: %w", tree.Path, err)
			}
			work, err := unsavedWork(ctx, m, tree.GitDir)
			if err == nil {
				gone[i].work = work
				continue
			}
			which = fmt.Sprintf("a worktree whose index cannot be kept (%v)", err)
		} else if m.WorktreeIdentity == nil {
			which = "a worktree, which can be another than the one of this older snapshot,"
		}
		return nil, fmt.Errorf("undo: git has %s on record at %s, in %s; if it was moved, run git worktree repair <its new path>, if it is gone, run git worktree remove %s, or restore elsewhere", which, tree.Path, tree.GitDir, tree.Path)
	}
	return gone, nil
}

// workRef starts the names of the refs that hold what replaced records had.
func (s *SnapshotRecord) workRef(m *snapshot.Manifest) string {
	_, name := s.place()
	return m.SnapshotRef + strings.TrimPrefix(name, s.ID) + "-work-"
}

// unsavedWork makes a commit of the index and the HEAD of a worktree when they
// are not those of the snapshot. Git keeps the objects of both only for as long
// as it has the record. The same work gives the same commit.
func unsavedWork(ctx context.Context, m *snapshot.Manifest, gitDir string) (string, error) {
	folder, err := os.MkdirTemp("", "herdsman-index-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(folder)
	tree := m.StagedTree
	// Git writes to an index that it reads, and the record has to stay as it is.
	index := filepath.Join(folder, "index")
	if err := copyFile(filepath.Join(gitDir, "index"), index, 0o600); err == nil {
		tree, err = runGitWith(ctx, gitDir, []string{"GIT_INDEX_FILE=" + index}, "--git-dir=.", "write-tree")
		if err != nil {
			return "", err
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return "", err
	}
	head, _ := runGit(ctx, gitDir, "--git-dir=.", "rev-parse", "--verify", "-q", "HEAD")
	if tree == m.StagedTree && head == m.Head {
		return "", nil
	}
	args := []string{"--git-dir=.", "commit-tree", tree, "-m", "herdsman: what the replaced worktree had staged"}
	if head != "" {
		args = append(args, "-p", head)
	}
	return runGitWith(ctx, gitDir, []string{
		"GIT_AUTHOR_NAME=herdsman", "GIT_AUTHOR_EMAIL=herdsman@localhost", "GIT_AUTHOR_DATE=@1 +0000",
		"GIT_COMMITTER_NAME=herdsman", "GIT_COMMITTER_EMAIL=herdsman@localhost", "GIT_COMMITTER_DATE=@1 +0000",
	}, args...)
}

// refuseStore refuses a target in a folder where a repository, whether this
// account knows it or not, keeps its snapshots and what goes with them: retention
// removes things there. Both the path and where it leads to count. A link can
// lead there without the usual names, so what is in the folders counts too, and
// for the repository of this snapshot where its own lead. What is in them does
// not show it for a snapshot that is half removed, so the folder of every one on
// record counts as well, and the folder that is in.
func (r *Recovery) refuseStore(rec *SnapshotRecord, target string) error {
	list, err := r.Snapshots()
	if err != nil {
		return err
	}
	var places []string
	for _, other := range list {
		places = append(places, other.Dir, filepath.Dir(other.Dir))
	}
	common, _ := rec.place()
	for _, repo := range []string{common, rec.Repo} {
		if repo != "" {
			places = append(places, filepath.Dir(snapshot.Folder(repo, rec.ID)), filepath.Dir(snapshot.TrashedTree(repo, rec.Task, rec.ID)))
		}
	}
	var stores []fs.FileInfo
	for _, at := range places {
		info, err := os.Stat(at)
		if err == nil {
			stores = append(stores, info)
		} else if !nothingThere(err) {
			return fmt.Errorf("undo: whether %s is where snapshots are kept cannot be told: %w", target, err)
		}
	}
	at, rest := filepath.Clean(target), ""
	for !exists(at) {
		at, rest = filepath.Dir(at), filepath.Join(filepath.Base(at), rest)
	}
	if at, err = filepath.EvalSymlinks(at); err != nil {
		return err
	}
	for _, folder := range []string{filepath.Join(at, rest), filepath.Clean(target)} {
		for ; folder != filepath.Dir(folder); folder = filepath.Dir(folder) {
			// A file system can take another case for the same name.
			named := strings.EqualFold(filepath.Base(folder), "herdsman") && isRepository(filepath.Dir(folder))
			info, err := os.Stat(folder)
			if err != nil && !nothingThere(err) {
				return fmt.Errorf("undo: whether %s is where snapshots are kept cannot be told: %w", target, err)
			}
			if err == nil && slices.ContainsFunc(stores, func(store fs.FileInfo) bool { return os.SameFile(info, store) }) {
				named = true
			}
			if named || snapshot.IsStore(folder) {
				return fmt.Errorf("undo: %s is in %s, where a repository keeps its snapshots; restore elsewhere", target, folder)
			}
		}
	}
	return nil
}

// isRepository says whether the folder is the common folder of a repository.
func isRepository(folder string) bool {
	return exists(filepath.Join(folder, "HEAD")) && exists(filepath.Join(folder, "objects"))
}

// takenOf says whether the snapshot was taken of the tree. One of schema 1.0
// does not say which that was, and another tree can have had the same branch and
// commit.
func takenOf(m *snapshot.Manifest, tree goneTree) bool {
	return m.WorktreeIdentity != nil && m.WorktreeIdentity.SameTree(tree.id)
}

// dropUndoRecord takes from git the record of the worktree that a failed undo
// did not publish. Its own lock must be released before.
func dropUndoRecord(ctx context.Context, rec *SnapshotRecord, m *snapshot.Manifest, opID, holder, target string) error {
	if !repoAvailable(ctx, rec.Repo) {
		return nil
	}
	gone, err := goneAt(ctx, rec.Repo, holder, target)
	for _, tree := range gone {
		if tree.madeBy(opID, holder) {
			_, keepErr := keepRecord(rec, m, tree)
			err = errors.Join(err, keepErr)
		}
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
		if !slices.Contains(lines, "branch "+m.Branch) {
			continue
		}
		path := strings.TrimPrefix(lines[0], "worktree ")
		if !filepath.IsAbs(path) {
			common, err := runGit(ctx, repo, "rev-parse", "--path-format=absolute", "--git-common-dir")
			if err != nil {
				return false, err
			}
			if path, err = gitrefs.ListedPath(common, path); err != nil {
				return false, err
			}
		}
		if !slices.ContainsFunc(gone, func(tree goneTree) bool { return tree.Path == path }) {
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
	if err := unlockWorktrees(ctx, rec.Repo, undoLockReason(st.OpID), gitrefs.Unlock); err != nil {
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
