package ops

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/arafathusayn/herdsman/internal/daemon/store"
	"github.com/arafathusayn/herdsman/internal/gitrefs"
	"github.com/arafathusayn/herdsman/internal/snapshot"
)

// The effect names of the recovery steps.
const (
	EffectSnapshot = "snapshot.take"
	effectPrune    = "snapshot.prune"
	effectRehome   = "snapshot.rehome"
	effectUndo     = "undo.restore"
	effectExport   = "account.export"
)

// The retention defaults.
const (
	DefaultUndoRetention       = 30 * 24 * time.Hour
	DefaultSnapshotCap   int64 = 20 << 30
)

// ErrCapFull means a snapshot would not fit under the cap. Older snapshots
// are never dropped to make room: the operation asking for one refuses.
var ErrCapFull = errors.New("snapshot cap full")

// Retention bounds the snapshots an account keeps.
type Retention struct {
	Undo time.Duration
	Cap  int64
}

// WithDefaults fills every unset field.
func (r Retention) WithDefaults() Retention {
	if r.Undo == 0 {
		r.Undo = DefaultUndoRetention
	}
	if r.Cap == 0 {
		r.Cap = DefaultSnapshotCap
	}
	return r
}

// SnapshotRecord is one row of the snapshot table.
type SnapshotRecord struct {
	ID      string `json:"id"`
	Task    string `json:"task"`
	Dir     string `json:"dir"`
	Repo    string `json:"repo,omitempty"`
	Size    int64  `json:"size"`
	Created int64  `json:"created"`
}

// place says in which repository, by its common folder, and by which name the
// tree of the snapshot and its git directories are kept. An imported snapshot
// has another name than the one it was copied from, because that one's are not
// its own. It has no repository when it is of a clone.
func (s *SnapshotRecord) place() (common, name string) {
	common = filepath.Dir(filepath.Dir(filepath.Dir(s.Dir)))
	if s.Dir == snapshot.Folder(common, s.ID) && isRepository(common) {
		return common, s.ID
	}
	sum := sha256.Sum256([]byte(s.Dir))
	return s.Repo, s.ID + "-" + hex.EncodeToString(sum[:4])
}

// TaskRepository returns the common folder of the repository whose task the
// snapshot is of, or "". A clone is a task of the repository that keeps its
// snapshot, and not of itself.
func (s *SnapshotRecord) TaskRepository() string {
	if s.Repo != "" {
		return s.Repo
	}
	common, _ := s.place()
	return common
}

// errNotItsOwn is the error of kept when the folder has no owner, or another one.
var errNotItsOwn = errors.New("it does not say that it is")

// kept returns the folder with what is kept for this snapshot, and whose it says
// it is. There is no owner when nothing is kept, and an error when the folder is
// not this snapshot's or cannot be read.
func (s *SnapshotRecord) kept() (string, *snapshot.Owner, error) {
	common, name := s.place()
	if common == "" {
		return "", nil, nil
	}
	dir := snapshot.KeptGitDirs(common, s.Task, name)
	if !exists(dir) {
		return dir, nil, nil
	}
	owner, err := snapshot.ReadOwner(dir)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		err = errNotItsOwn
	case err == nil && (owner.Snapshot != s.ID || !gitrefs.SamePlace(owner.Folder, s.Dir)):
		err = fmt.Errorf("%w, but that it is of the one in %s", errNotItsOwn, owner.Folder)
	}
	if err != nil {
		return dir, nil, fmt.Errorf("%s is not known to be of the snapshot %s: %w", dir, s.ID, err)
	}
	return dir, owner, nil
}

// trashedTree is where the tree is when a clean took it, until it is deleted.
func (s *SnapshotRecord) trashedTree() string {
	common, name := s.place()
	if common == "" {
		return ""
	}
	return snapshot.TrashedTree(common, s.Task, name)
}

// tookTree says whether the folder is the tree that the clean took.
func tookTree(owner *snapshot.Owner, folder string) bool {
	return owner != nil && gitrefs.Identity{RootID: owner.RootID}.IsRoot(folder)
}

// RetentionError is a value of [retention] that cannot be used. Only Value is from the
// settings.
type RetentionError struct{ Key, Value, Want string }

func (e *RetentionError) Error() string {
	return fmt.Sprintf("retention %s %q: want %s", e.Key, e.Value, e.Want)
}

// ParseRetention reads the two [retention] values. An empty value leaves that
// limit at its default.
func ParseRetention(undo, capacity string) (Retention, error) {
	var out Retention
	if undo != "" {
		age, err := parseAge(undo)
		if err != nil {
			return Retention{}, err
		}
		out.Undo = age
	}
	if capacity != "" {
		size, err := parseSize(capacity)
		if err != nil {
			return Retention{}, err
		}
		out.Cap = size
	}
	return out, nil
}

func parseAge(value string) (time.Duration, error) {
	age, err := time.Duration(0), error(nil)
	if days, ok := strings.CutSuffix(value, "d"); ok {
		var n int64
		if n, err = strconv.ParseInt(days, 10, 64); err == nil {
			if n <= 0 || n > math.MaxInt64/int64(24*time.Hour) {
				return 0, &RetentionError{Key: "undo", Value: value, Want: `a positive duration, as "720h" or "30d"`}
			}
			age = time.Duration(n) * 24 * time.Hour
		}
	} else {
		age, err = time.ParseDuration(value)
	}
	if err != nil || age <= 0 {
		return 0, &RetentionError{Key: "undo", Value: value, Want: `a positive duration, as "720h" or "30d"`}
	}
	return age, nil
}

func parseSize(value string) (int64, error) {
	number, shift := value, 0
	for suffix, bits := range map[string]int{"KiB": 10, "MiB": 20, "GiB": 30, "TiB": 40} {
		if n, ok := strings.CutSuffix(value, suffix); ok {
			number, shift = n, bits
		}
	}
	n, err := strconv.ParseInt(number, 10, 64)
	if err != nil || n <= 0 || n > math.MaxInt64>>shift {
		return 0, &RetentionError{Key: "cap", Value: value, Want: `a positive size, as "20GiB"`}
	}
	return n << shift, nil
}

// RecoveryOptions configures a Recovery.
type RecoveryOptions struct {
	StateDir  string
	Retention Retention
	// Policy, when set, replaces Retention and is read each time a limit is
	// applied. An error stops the work that needed the limit.
	Policy func() (Retention, error)
	// Volumes is the container runtime; nil refuses a snapshot with volumes.
	Volumes VolumeStore
	// Quiesce stops every writer the journal does not cover and returns the
	// call that lets them go. Export holds it for the whole copy. A writer
	// held back by it must not be waiting on a journal lock, or the two wait
	// for each other.
	Quiesce func() (release func())
	// Log, when set, is told what a sweep leaves alone.
	Log func(format string, args ...any)
}

func (r *Recovery) log(format string, args ...any) {
	if r.opt.Log != nil {
		r.opt.Log(format, args...)
	}
}

// Recovery is undo, retention, export and import over one engine.
type Recovery struct {
	// told has the snapshots that the log was told to be waiting.
	told sync.Map
	opt  RecoveryOptions
	eng  *Engine
}

// NewRecovery makes a Recovery; Attach gives it its engine.
func NewRecovery(o RecoveryOptions) *Recovery {
	o.Retention = o.Retention.WithDefaults()
	return &Recovery{opt: o}
}

// limits returns the retention settings in force now.
func (r *Recovery) limits() (Retention, error) {
	if r.opt.Policy == nil {
		return r.opt.Retention, nil
	}
	got, err := r.opt.Policy()
	if err != nil {
		return Retention{}, fmt.Errorf("the retention settings cannot be read: %w", err)
	}
	return got.WithDefaults(), nil
}

// Attach binds the engine that was built with Effects.
func (r *Recovery) Attach(e *Engine) { r.eng = e }

// Effects are the step kinds to register with the engine.
func (r *Recovery) Effects() map[string]Effect {
	return map[string]Effect{
		EffectSnapshot: snapshotEffect{r},
		effectPrune:    pruneEffect{r},
		effectRehome:   rehomeEffect{r},
		effectUndo:     undoEffect{r},
		effectExport:   exportEffect{r},
	}
}

// OperationError is an operation that ended without finishing its work.
type OperationError struct{ Op *Operation }

func (e *OperationError) Error() string {
	return fmt.Sprintf("operation %s %s: %s", e.Op.ID, e.Op.State, e.Op.Reason)
}

func finished(op *Operation, err error) (*Operation, error) {
	if err != nil {
		return op, err
	}
	if op.State != OpDone {
		return op, &OperationError{Op: op}
	}
	return op, nil
}

// run journals spec, waiting its turn, and drives it to its end.
func (r *Recovery) run(ctx context.Context, spec Spec) (*Operation, error) {
	return r.runFor(ctx, ctx, spec)
}

// runFor is run for a caller that can go away: until spec is journaled the
// caller's end ends the work, and from then on only that of ctx does.
func (r *Recovery) runFor(caller, ctx context.Context, spec Spec) (*Operation, error) {
	op, err := r.eng.SubmitWaiting(caller, spec)
	if err != nil {
		return nil, err
	}
	return finished(r.eng.DriveWaiting(ctx, op.ID))
}

// SnapshotRequest says what to capture.
type SnapshotRequest struct {
	Task        string   `json:"task"`
	Worktree    string   `json:"worktree"`
	Rebuildable []string `json:"rebuildable,omitempty"`
	FileCap     int64    `json:"file_cap,omitempty"`
	// Store is the common git folder that keeps the snapshot, when that is not
	// the worktree's own. A clone's own goes with the clone.
	Store string `json:"store,omitempty"`
}

// SnapshotStep is the step a destructive operation puts before the steps that
// need the snapshot: when it refuses, they do not run.
func SnapshotStep(q SnapshotRequest) StepSpec {
	spec, err := json.Marshal(q)
	if err != nil {
		panic(err) // strings and integers always marshal
	}
	return StepSpec{Name: "snapshot " + q.Task, Effect: EffectSnapshot, Key: "snapshot:" + q.Task, Spec: string(spec), Retry: RetryIdempotent}
}

// Snapshot takes one snapshot as an operation of its own.
func (r *Recovery) Snapshot(ctx context.Context, q SnapshotRequest) (*Operation, error) {
	return r.run(ctx, Spec{Kind: "snapshot", Plan: "snapshot " + q.Task, Locks: []string{TaskLock(q.Task)}, Steps: []StepSpec{SnapshotStep(q)}})
}

// Snapshots lists every snapshot, oldest first.
func (r *Recovery) Snapshots() ([]SnapshotRecord, error) {
	var out []SnapshotRecord
	err := r.eng.Read(func(c store.Conn) error {
		var err error
		out, err = loadSnapshots(c)
		return err
	})
	return out, err
}

func loadSnapshots(c store.Conn) ([]SnapshotRecord, error) {
	out := []SnapshotRecord{}
	err := c.Query("SELECT id, task, dir, repo, size, created FROM snapshots ORDER BY created, id", nil, func(row store.Row) error {
		out = append(out, SnapshotRecord{ID: row.Text(0), Task: row.Text(1), Dir: row.Text(2), Repo: row.Text(3), Size: row.Int64(4), Created: row.Int64(5)})
		return nil
	})
	return out, err
}

func (r *Recovery) snapshotByID(id string) (*SnapshotRecord, error) {
	list, err := r.Snapshots()
	if err != nil {
		return nil, err
	}
	for i := range list {
		if list[i].ID == id {
			return &list[i], nil
		}
	}
	return nil, fmt.Errorf("%w: snapshot %s", ErrNotFound, id)
}

// capError says why a snapshot does not fit and what could be pruned.
func capError(limit, used, need int64, oldest []SnapshotRecord) error {
	names := make([]string, 0, len(oldest))
	for _, s := range oldest {
		names = append(names, s.ID)
	}
	return fmt.Errorf("%w: the cap is %d bytes, %d are used and %d more are needed; nothing was dropped, prune one of (oldest first): %s",
		ErrCapFull, limit, used, need, strings.Join(names, ", "))
}

// admit refuses when the snapshots already held plus need exceed the cap, or
// when the cap is already reached and a snapshot of any size could not fit. An
// expired one that is missing and waits does not count: nothing can be removed for
// it to make room.
func (r *Recovery) admit(c store.Conn, limits Retention, need int64) error {
	list, err := loadSnapshots(c)
	if err != nil {
		return err
	}
	var used int64
	for _, s := range list {
		used += s.Size
	}
	full := func() bool { return used+need > limits.Cap || used >= limits.Cap }
	if !full() {
		return nil
	}
	cutoff := r.cutoff(limits)
	list = slices.DeleteFunc(list, func(s SnapshotRecord) bool {
		if gone, err := s.missing(); err != nil || !gone || s.Created >= cutoff || r.outOfReach(&s) == nil {
			return false
		}
		used -= s.Size
		return true
	})
	if full() {
		return capError(limits.Cap, used, need, list)
	}
	return nil
}

// cutoff is when the oldest snapshot was taken that has not expired.
func (r *Recovery) cutoff(limits Retention) int64 {
	return r.eng.opt.Now().Add(-limits.Undo).Unix()
}

type snapshotEffect struct{ r *Recovery }

func (fx snapshotEffect) has(id string) (bool, error) {
	_, err := fx.r.snapshotByID(id)
	if errors.Is(err, ErrNotFound) {
		return false, nil
	}
	return err == nil, err
}

// Apply starts by clearing what an interrupted attempt left: the folder is
// named after this operation, so nothing else can own it. When its ref is there
// too, that attempt had read the whole tree, and can have the only copy of what
// was in it then. That is a person's to save.
func (fx snapshotEffect) Apply(ctx context.Context, st Step) error {
	var q SnapshotRequest
	if err := json.Unmarshal([]byte(st.Spec), &q); err != nil {
		return err
	}
	if done, err := fx.has(st.OpID); done || err != nil {
		return err
	}
	r := fx.r
	limits, err := r.limits()
	if err != nil {
		return err
	}
	if err := r.eng.tx(func(c store.Conn) error { return r.admit(c, limits, 0) }); err != nil {
		return err
	}
	common, err := runGit(ctx, q.Worktree, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return err
	}
	// A clone is restored as a repository of its own, because another one can
	// stand at its path by then. So the snapshot names none.
	repo, keeper := common, common
	if q.Store != "" && !gitrefs.SamePlace(q.Store, common) {
		repo, keeper = "", q.Store
	}
	dest := snapshot.Folder(keeper, st.OpID)
	ref := snapshot.Ref(q.Task, st.OpID)
	if there, err := RefExists(ctx, common, ref); err != nil {
		return err
	} else if there {
		return fmt.Errorf("an interrupted attempt already saved the files of %s, except those that git ignores, at %s in %s; what else it saved is in %s, and nothing was removed; keep the files with git branch <name> %s there, then start the operation anew", q.Task, ref, common, dest, ref)
	}
	if err := os.RemoveAll(dest); err != nil {
		return err
	}
	m, err := snapshot.Take(ctx, snapshot.Options{Worktree: q.Worktree, Dest: dest, Task: q.Task, Op: st.OpID, Rebuildable: q.Rebuildable, FileCap: q.FileCap, Store: q.Store})
	if err != nil {
		return err
	}
	size, err := treeSize(dest)
	if err != nil {
		return err
	}
	err = r.eng.tx(func(c store.Conn) error {
		if err := r.admit(c, limits, size); err != nil {
			return err
		}
		_, err := c.Exec("INSERT INTO snapshots(id, task, dir, repo, size, created) VALUES (?,?,?,?,?,?)", st.OpID, q.Task, dest, repo, size, r.eng.now())
		return err
	})
	if err != nil {
		refErr := DeleteRef(ctx, common, m.SnapshotRef, m.SnapshotCommit)
		return errors.Join(err, refErr, os.RemoveAll(dest))
	}
	if repo == "" {
		// Pruning cannot find the ref, and the bundle does without it.
		_ = DeleteRef(ctx, common, m.SnapshotRef, m.SnapshotCommit)
	}
	return nil
}

// Register records a snapshot taken outside a snapshot step, so that undo and
// retention know it. content is its folder as it is now, for the cap's sake.
// Registering the same id again changes nothing.
func (r *Recovery) Register(rec SnapshotRecord, content string) error {
	if _, err := r.snapshotByID(rec.ID); err == nil || !errors.Is(err, ErrNotFound) {
		return err
	}
	limits, err := r.limits()
	if err != nil {
		return err
	}
	size, err := treeSize(content)
	if err != nil {
		return err
	}
	return r.eng.tx(func(c store.Conn) error {
		if err := r.admit(c, limits, size); err != nil {
			return err
		}
		_, err := c.Exec("INSERT INTO snapshots(id, task, dir, repo, size, created) VALUES (?,?,?,?,?,?)", rec.ID, rec.Task, rec.Dir, rec.Repo, size, r.eng.now())
		return err
	})
}

// Probe trusts the row alone: it is written after the folder is complete, and
// a folder without one is a partial attempt that Apply clears.
func (fx snapshotEffect) Probe(_ context.Context, st Step) (Verdict, string, error) {
	done, err := fx.has(st.OpID)
	if err != nil {
		return Unknown, "", err
	}
	if done {
		return Matches, "the snapshot is recorded", nil
	}
	return Absent, "no snapshot is recorded", nil
}

func treeSize(root string) (int64, error) {
	var total int64
	err := filepath.WalkDir(root, func(_ string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.Type().IsRegular() {
			info, err := d.Info()
			if err != nil {
				return err
			}
			total += info.Size()
		}
		return nil
	})
	return total, err
}

// Sweep prunes every snapshot older than the retention period. The cap plays
// no part: only age removes a snapshot without someone asking. Each is an
// operation of its own, so that one that fails, or that another operation has,
// stays for the next sweep alone. One that can be on a volume that is not
// connected waits for that, and is neither a failure nor an operation. It returns
// those that are gone.
func (r *Recovery) Sweep(ctx context.Context) ([]string, error) {
	limits, err := r.limits()
	if err != nil {
		return nil, err
	}
	list, err := r.Snapshots()
	if err != nil {
		return nil, err
	}
	cutoff := r.cutoff(limits)
	var ids []string
	var failed error
	for _, s := range list {
		if s.Created >= cutoff {
			continue
		}
		if err := r.waits(&s); err != nil {
			if _, before := r.told.LoadOrStore(s.ID, true); !before {
				r.log("the expired snapshot %s of task %s waits to be removed: %v", s.ID, s.Task, err)
			}
			continue
		}
		r.told.Delete(s.ID)
		err := r.prune(ctx, s.ID)
		if ctx.Err() != nil {
			return ids, errors.Join(failed, ctx.Err())
		}
		if err != nil {
			failed = errors.Join(failed, fmt.Errorf("the expired snapshot %s stays until the next sweep: %w", s.ID, err))
			continue
		}
		ids = append(ids, s.ID)
	}
	return ids, failed
}

// prune removes one snapshot. It waits for an export, and for no other operation.
func (r *Recovery) prune(ctx context.Context, id string) error {
	spec := Spec{Kind: "retention.sweep", Plan: "prune the expired snapshot " + id, Locks: []string{SnapshotLock(id)},
		Steps: []StepSpec{{Name: "prune " + id, Effect: effectPrune, Key: "prune:" + id, Spec: id, Retry: RetryIdempotent}}}
	op, err := r.eng.Submit(ctx, spec)
	for err != nil {
		if err := r.eng.AwaitExport(ctx, err); err != nil {
			return err
		}
		op, err = r.eng.Submit(ctx, spec)
	}
	_, err = finished(r.eng.DriveWaiting(ctx, op.ID))
	return err
}

type pruneEffect struct{ r *Recovery }

// Apply removes what goes with the snapshot, then what is in its folder, then the
// row, and last the empty folder. So an interruption leaves a row that the retry
// finishes, or nothing that anybody needs, and a row whose folder is missing is
// never that of a finished removal. A clean that needs the snapshot is a failure,
// and so is a volume that went since the sweep looked.
func (fx pruneEffect) Apply(ctx context.Context, st Step) error {
	rec, err := fx.r.snapshotByID(st.Spec)
	if errors.Is(err, ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := fx.r.waits(rec); err != nil {
		return err
	}
	return snapshot.Remove(rec.Dir, rec.ID, func() error {
		// What cannot be removed stays whole, so both are looked at first.
		if _, _, err := rec.kept(); err != nil && !errors.Is(err, errNotItsOwn) {
			return err
		}
		if err := fx.dropRefs(ctx, rec); err != nil {
			return err
		}
		return fx.dropKept(ctx, rec)
	}, func() error {
		return fx.r.eng.tx(func(c store.Conn) error {
			_, err := c.Exec("DELETE FROM snapshots WHERE id = ?", st.Spec)
			return err
		})
	})
}

// dropRefs removes the refs of the snapshot. The repository may be gone; they
// are only reachable through it.
func (fx pruneEffect) dropRefs(ctx context.Context, rec *SnapshotRecord) error {
	m, err := snapshot.ReadManifest(rec.Dir)
	if err != nil || rec.Repo == "" || m.SnapshotRef != snapshot.Ref(rec.Task, rec.ID) {
		return nil
	}
	if _, err := os.Stat(rec.Repo); nothingThere(err) {
		return nil
	}
	// An imported snapshot can have made its ref there, or share it with the one
	// it was copied from.
	if from := snapshot.Folder(rec.Repo, rec.ID); gitrefs.SamePlace(from, rec.Dir) || !exists(from) {
		if err := DeleteRef(ctx, rec.Repo, m.SnapshotRef, m.SnapshotCommit); err != nil {
			return err
		}
	}
	// Each of these is named after the commit that it was made at.
	work := rec.workRef(m)
	refs, err := runGit(ctx, rec.Repo, "for-each-ref", "--format=%(refname)", work+"*")
	if err != nil {
		return err
	}
	for ref := range strings.FieldsSeq(refs) {
		if err := DeleteRef(ctx, rec.Repo, ref, strings.TrimPrefix(ref, work)); err != nil {
			return err
		}
	}
	return nil
}

// dropKept removes the git directories that are kept with the snapshot, and the
// tree in the trash when they could not all be moved out of it. What is in the
// place of either and is not known to be the snapshot's stays.
func (fx pruneEffect) dropKept(ctx context.Context, rec *SnapshotRecord) error {
	kept, owner, err := rec.kept()
	if errors.Is(err, errNotItsOwn) {
		fx.r.log("%v; it stays", err)
	} else if err != nil {
		return err
	}
	if trashed := rec.trashedTree(); trashed != "" && exists(trashed) {
		if _, err := os.Stat(trashed); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		if !tookTree(owner, trashed) {
			fx.r.log("%s is not known to be the tree of the snapshot %s; it stays", trashed, rec.ID)
		} else if err := os.RemoveAll(trashed); err != nil {
			return err
		}
	}
	if owner == nil {
		return nil
	}
	// A clean that was killed left git's record locked. Nothing needs it now.
	if owner.RootID != "" {
		common, _ := rec.place()
		if err := unlockWorktrees(ctx, common, gitrefs.CleanLock(rec.ID), gitrefs.UnlockLeft); err != nil {
			return err
		}
	}
	left, err := owner.Drop(kept)
	for _, path := range left {
		fx.r.log("%s was not put there for the snapshot %s; it stays", path, rec.ID)
	}
	return err
}

// Probe is Matches once the row is gone. Until then the snapshot is there, or a
// part of it, and Apply can start anew: a failure needs no person.
func (fx pruneEffect) Probe(_ context.Context, st Step) (Verdict, string, error) {
	_, err := fx.r.snapshotByID(st.Spec)
	if errors.Is(err, ErrNotFound) {
		return Matches, "the snapshot is gone", nil
	}
	if err != nil {
		return Unknown, "", err
	}
	return Absent, "the snapshot is still recorded", nil
}

// RefExists says whether a ref under refs/herdsman/ is there. Nothing here makes
// a symbolic one, so that is somebody else's and leads to somebody else's ref,
// which git would move or delete in its place. It is an error.
func RefExists(ctx context.Context, repo, ref string) (bool, error) {
	symbolic, err := gitSays(ctx, repo, "symbolic-ref", "-q", ref)
	if err != nil {
		return false, err
	}
	if symbolic {
		return false, fmt.Errorf("the ref %s in %s is a symbolic one, which herdsman never makes; it was left alone", ref, repo)
	}
	return gitSays(ctx, repo, "show-ref", "--verify", "--quiet", ref)
}

// gitSays runs a git command that answers no with exit code 1. Any other
// failure is no answer.
func gitSays(ctx context.Context, repo string, args ...string) (bool, error) {
	_, err := runGit(ctx, repo, args...)
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 1 && ctx.Err() == nil {
		return false, nil
	}
	return err == nil, err
}

// DeleteRef deletes such a ref while it still holds the commit. One that is gone
// needs nothing.
func DeleteRef(ctx context.Context, repo, ref, commit string) error {
	there, err := RefExists(ctx, repo, ref)
	if err != nil || !there {
		return err
	}
	_, err = runGit(ctx, repo, "update-ref", "--no-deref", "-d", ref, commit)
	return err
}

// runGit runs git in dir with hooks off and no inherited repository variables.
func runGit(ctx context.Context, dir string, args ...string) (string, error) {
	return runGitWith(ctx, dir, nil, args...)
}

// runGitWith also sets variables.
func runGitWith(ctx context.Context, dir string, env []string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", append([]string{"--no-replace-objects", "-c", "core.hooksPath=/dev/null"}, args...)...)
	cmd.Dir = dir
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "GIT_") {
			cmd.Env = append(cmd.Env, kv)
		}
	}
	cmd.Env = append(cmd.Env, env...)
	out, err := cmd.CombinedOutput()
	text := strings.TrimRight(string(out), "\n")
	if err != nil {
		return "", fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, text)
	}
	return text, nil
}
