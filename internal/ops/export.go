package ops

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/arafathusayn/herdsman/internal/daemon/store"
	"github.com/arafathusayn/herdsman/internal/snapshot"
)

const (
	// ExportManifestName is the file that makes a folder an export.
	ExportManifestName = "export.json"
	exportSchema       = "1.2.0"
	exportStateDir     = "state"
	exportSnapshotDir  = "snapshots"
	accountDatabase    = "daemon/account.db"
)

// ErrDestinationExists means an export would replace something.
var ErrDestinationExists = errors.New("the export destination already exists")

// exportManifest is written last inside the export.
type exportManifest struct {
	Schema    string   `json:"schema"`
	Created   int64    `json:"created"`
	Op        string   `json:"op"`
	Digest    string   `json:"digest"`
	StateRoot string   `json:"state_root"`
	Snapshots []string `json:"snapshots"`
	// Lost are the snapshots that were recorded and left out on request, because
	// their folders were missing. It is absent when there are none, and from a
	// manifest older than 1.1.0.
	Lost []LostSnapshot `json:"lost_snapshots,omitempty"`
	// NotExported are the repositories that are set aside with the snapshots and
	// stay where they are. It is absent when there are none, and from a manifest
	// older than 1.2.0.
	NotExported []NotExported `json:"repositories_not_exported,omitempty"`
}

// Export copies the whole account to dest under the account lock. Mutating
// operations and the retention sweep wait until it ends, and dest appears by
// one rename, so an export exists whole or not at all. A snapshot whose folder
// is missing stops it, unless its id is in without: only a person can tell one
// that is lost from one on a volume that is not connected. Those left out are
// named in the export (ExportLost), and so are the repositories that it does not
// have (ExportNotExported).
func (r *Recovery) Export(ctx context.Context, dest string, without ...string) (*Operation, error) {
	return r.ExportFor(ctx, ctx, dest, without...)
}

// ExportFor is Export for a caller that can go away. Until the export is
// journaled the caller's end ends it, and it holds nobody back any more. From
// then on only the end of ctx does.
func (r *Recovery) ExportFor(caller, ctx context.Context, dest string, without ...string) (*Operation, error) {
	if !filepath.IsAbs(dest) {
		return nil, fmt.Errorf("export: destination %q must be absolute", dest)
	}
	dest = filepath.Clean(dest)
	inside, err := insideFolder(r.opt.StateDir, dest)
	if err != nil {
		return nil, fmt.Errorf("export: destination %s: %w", dest, err)
	}
	if inside {
		return nil, fmt.Errorf("export: destination %s is inside the state directory", dest)
	}
	if _, err := os.Lstat(dest); !errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("%w: %s", ErrDestinationExists, dest)
	}
	spec, err := exportSpec{Dest: dest, LeaveOut: without}.text()
	if err != nil {
		return nil, err
	}
	op, err := r.eng.submitBarrier(caller, Spec{Kind: "export", Plan: "export the account to " + dest, Locks: []string{AccountLock},
		Steps: []StepSpec{{Name: "export", Effect: effectExport, Key: "export:" + dest, Spec: spec}}})
	if err != nil {
		return nil, err
	}
	return finished(r.eng.DriveWaiting(ctx, op.ID))
}

// insideFolder reports whether path is folder or below it, by name or through
// a link. path and the folders above it may not exist yet.
func insideFolder(folder, path string) (bool, error) {
	if rel, err := filepath.Rel(folder, path); err != nil || filepath.IsLocal(rel) {
		return true, err
	}
	folder, err := filepath.EvalSymlinks(folder)
	if err != nil {
		return false, err
	}
	for above := path; above != filepath.Dir(above); above = filepath.Dir(above) {
		real, err := filepath.EvalSymlinks(above)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return false, err
		}
		rel, err := filepath.Rel(folder, real)
		return err == nil && filepath.IsLocal(rel), err
	}
	return false, nil
}

// exportSpec is the text of an export's step. That of an export which leaves
// nothing out is the destination alone, as it was before one could.
type exportSpec struct {
	Dest     string   `json:"dest"`
	LeaveOut []string `json:"leave_out"`
}

func (s exportSpec) text() (string, error) {
	if len(s.LeaveOut) == 0 {
		return s.Dest, nil
	}
	raw, err := json.Marshal(s)
	return string(raw), err
}

func readExportSpec(text string) (s exportSpec, err error) {
	if filepath.IsAbs(text) {
		return exportSpec{Dest: text}, nil
	}
	return s, json.Unmarshal([]byte(text), &s)
}

type exportEffect struct{ r *Recovery }

func stagingPath(dest, op string) string { return dest + ".tmp-" + op }

// Apply starts by removing what an interrupted attempt of this operation
// left, then builds the export beside the destination.
func (fx exportEffect) Apply(ctx context.Context, st Step) error {
	spec, err := readExportSpec(st.Spec)
	if err != nil {
		return err
	}
	dest := spec.Dest
	if quiesce := fx.r.opt.Quiesce; quiesce != nil {
		defer quiesce()()
	}
	fx.r.eng.fault("export:barrier")
	if err := os.MkdirAll(filepath.Dir(dest), 0o700); err != nil {
		return err
	}
	tmp := stagingPath(dest, st.OpID)
	if err := os.RemoveAll(tmp); err != nil {
		return err
	}
	if err := os.Mkdir(tmp, 0o700); err != nil {
		return err
	}
	if err := fx.build(ctx, st.OpID, tmp, spec.LeaveOut); err != nil {
		return errors.Join(err, os.RemoveAll(tmp))
	}
	fx.r.eng.fault("export:staged")
	if err := os.Rename(tmp, dest); err != nil {
		return errors.Join(err, os.RemoveAll(tmp))
	}
	return syncPath(filepath.Dir(dest))
}

func (fx exportEffect) build(ctx context.Context, op, tmp string, without []string) error {
	r := fx.r
	var digest string
	var snapshots []SnapshotRecord
	err := r.eng.Read(func(c store.Conn) error {
		recs, err := store.AccountRecords(c)
		if err != nil {
			return err
		}
		digest = store.Digest(recs)
		snapshots, err = loadSnapshots(c)
		return err
	})
	if err != nil {
		return err
	}
	recorded := snapshots // One that is lost can still have repositories set aside.
	snapshots, lost, err := leaveOut(recorded, without)
	if err != nil {
		return fmt.Errorf("export: %w", err)
	}
	if err := r.copyState(r.opt.StateDir, filepath.Join(tmp, exportStateDir)); err != nil {
		return err
	}
	ids := make([]string, 0, len(snapshots))
	for _, s := range snapshots {
		copied := filepath.Join(tmp, exportSnapshotDir, s.ID)
		// The folder can be a link to where somebody moved it. Its files count.
		from, err := filepath.EvalSymlinks(s.Dir)
		if err == nil {
			err = copySnapshot(ctx, s.ID, from, copied)
		}
		if err != nil {
			return fmt.Errorf("export: snapshot %s: %w", s.ID, err)
		}
		ids = append(ids, s.ID)
	}
	if err := forgetLost(filepath.Join(tmp, exportStateDir, filepath.FromSlash(accountDatabase)), lost); err != nil {
		return fmt.Errorf("export: %w", err)
	}
	raw, err := json.MarshalIndent(exportManifest{Schema: exportSchema, Created: r.eng.now(), Op: op, Digest: digest, StateRoot: r.opt.StateDir, Snapshots: ids, Lost: lost, NotExported: notExported(ctx, recorded)}, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(tmp, ExportManifestName), append(raw, '\n'), 0o600); err != nil {
		return err
	}
	return syncTree(tmp)
}

// copySnapshot makes a copy that stands alone, of the snapshot with the id and of
// no other. A link in it, or in its place, would lead to files that are not the
// copy's.
func copySnapshot(ctx context.Context, id, from, to string) error {
	if err := os.MkdirAll(filepath.Dir(to), 0o700); err != nil {
		return err
	}
	if err := copyTree(from, to, nil); err != nil {
		return err
	}
	err := filepath.WalkDir(to, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.Type()&fs.ModeSymlink == 0 {
			return err
		}
		rel, _ := filepath.Rel(to, path)
		return fmt.Errorf("%s is a link, and a snapshot is copied only with its own files; put what it leads to in its place", filepath.Join(from, rel))
	})
	if err != nil {
		return err
	}
	m, err := snapshot.Verify(ctx, to)
	if err != nil {
		return err
	}
	return m.CheckOp(from, id)
}

// Probe reads the export's own manifest: a folder at dest from anyone else is
// a conflict.
func (fx exportEffect) Probe(_ context.Context, st Step) (Verdict, string, error) {
	spec, err := readExportSpec(st.Spec)
	if err != nil {
		return Unknown, "", err
	}
	raw, err := os.ReadFile(filepath.Join(spec.Dest, ExportManifestName))
	if errors.Is(err, fs.ErrNotExist) {
		if _, serr := os.Lstat(spec.Dest); errors.Is(serr, fs.ErrNotExist) {
			return Absent, "no export at the destination", nil
		}
		return Different, spec.Dest + " exists and is not an export", nil
	}
	if err != nil {
		return Unknown, "", err
	}
	var m exportManifest
	if err := json.Unmarshal(raw, &m); err != nil {
		return Different, "unreadable export manifest", nil
	}
	if m.Op != st.OpID {
		return Different, "an export of operation " + m.Op, nil
	}
	return Matches, "the export is in place", nil
}

// stateSkip names what is not the account's data: the
// runtime's sockets and pid files, and snapshots, which are copied by record.
// The note of the sign-in at a Cloud belongs to this computer: it has the id
// of the computer, and the session itself is in the keychain here.
// The settings that usage reports give to a tool belong to one run of it. They
// can have the secret of that run and values of the person's own settings.
var stateSkip = map[string]bool{
	"run":                                     true,
	exportSnapshotDir:                         true,
	filepath.Join("daemon", "cloud.json"):     true,
	filepath.Join("daemon", "usage-app"):      true,
	filepath.Join("daemon", "usage-settings"): true,
}

// sidecar reports whether a file is one SQLite keeps beside a database. The
// copy of the database already holds what is in it.
func sidecar(name string) bool {
	return slices.ContainsFunc(sidecars, func(suffix string) bool { return strings.HasSuffix(name, suffix) })
}

var sidecars = []string{"-wal", "-shm", "-journal"}

// hasSidecar reports whether a database is open or was not closed, so that part
// of it is in a file beside it.
func hasSidecar(database string) bool {
	return slices.ContainsFunc(sidecars, func(suffix string) bool {
		_, err := os.Lstat(database + suffix)
		return !errors.Is(err, fs.ErrNotExist)
	})
}

func (r *Recovery) copyState(from, to string) error {
	return copyTree(from, to, func(rel, source string, isDir bool) (bool, error) {
		if stateSkip[rel] {
			return true, nil
		}
		if isDir {
			return false, nil
		}
		if sidecar(rel) {
			return true, nil
		}
		if store.IsBackup(rel) && !hasSidecar(source) {
			return false, nil // finished and never opened again: an ordinary file
		}
		isDB, err := store.IsDatabase(source)
		if err != nil || !isDB {
			return false, err
		}
		return true, r.vacuumInto(source, filepath.Join(to, rel))
	})
}

// vacuumInto copies a live database consistently. The target is created
// first, private, because SQLite's checked open will not create files; the
// connection must be a writer because VACUUM INTO attaches its output with the
// flags of the connection, and it writes nothing to the source. The account
// database goes through the engine's own connection; a route's has its writer
// in another actor, so it gets a short-lived one.
func (r *Recovery) vacuumInto(source, target string) error {
	f, err := os.OpenFile(target, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if rel, err := filepath.Rel(r.opt.StateDir, source); err == nil && filepath.ToSlash(rel) == accountDatabase {
		err := r.eng.Read(func(c store.Conn) error {
			_, err := c.Exec("VACUUM INTO ?", target)
			return err
		})
		if err != nil {
			return fmt.Errorf("export: %s: %w", source, err)
		}
		return nil
	}
	c, err := store.Open(source, store.Writer, store.KindRoute)
	if err != nil {
		return fmt.Errorf("export: %s: %w", source, err)
	}
	defer c.Close()
	if _, err := c.Exec("VACUUM INTO ?", target); err != nil {
		return fmt.Errorf("export: %s: %w", source, err)
	}
	return nil
}

// copyTree copies a folder, keeping modes and links. handled, given a path
// relative to the root, may claim an entry; a file that vanishes while the
// copy runs is left out, because only mutating operations wait for the lock.
func copyTree(from, to string, handled func(rel, source string, isDir bool) (bool, error)) error {
	return filepath.WalkDir(from, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) && p != from {
				return nil
			}
			return err
		}
		rel, err := filepath.Rel(from, p)
		if err != nil {
			return err
		}
		if rel != "." && handled != nil && (d.IsDir() || d.Type().IsRegular()) {
			done, err := handled(rel, p, d.IsDir())
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			if err != nil {
				return err
			}
			if done {
				if d.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}
		}
		return copyEntry(p, filepath.Join(to, rel), d)
	})
}

func copyEntry(source, target string, d fs.DirEntry) error {
	info, err := d.Info()
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	switch {
	case d.IsDir():
		if err := os.Mkdir(target, 0o700); err != nil {
			return err
		}
		return os.Chmod(target, info.Mode().Perm())
	case d.Type()&fs.ModeSymlink != 0:
		link, err := os.Readlink(source)
		if err != nil {
			return ignoreGone(err)
		}
		return os.Symlink(link, target)
	case d.Type().IsRegular():
		return ignoreGone(copyFile(source, target, info.Mode().Perm()))
	}
	return nil // sockets, pipes and devices are the runtime's, not data
}

func ignoreGone(err error) error {
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}

func copyFile(source, target string, mode fs.FileMode) error {
	in, err := os.Open(source)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(target, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, mode)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	if err := errors.Join(err, out.Close()); err != nil {
		return err
	}
	return os.Chmod(target, mode)
}

func syncPath(p string) error {
	f, err := os.Open(p)
	if err != nil {
		return err
	}
	defer f.Close()
	return f.Sync()
}

// syncTree makes the staged copy durable before the rename publishes it.
func syncTree(root string) error {
	return filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || d.Type().IsRegular() {
			return syncPath(p)
		}
		return nil
	})
}
