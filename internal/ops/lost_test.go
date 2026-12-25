package ops_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/arafathusayn/herdsman/internal/ops"
	"github.com/arafathusayn/herdsman/internal/snapshot"
)

func mustNot(t *testing.T, errs ...error) {
	t.Helper()
	if err := errors.Join(errs...); err != nil {
		t.Fatal(err)
	}
}

// Every missing snapshot is named at once, and only those that a person names
// are left out.
func TestExportLeavesOutOnlyTheMissingSnapshotsThatAreNamed(t *testing.T) {
	r := newRig(t, rigOptions{})
	ctx := context.Background()
	_, tree := dirtyWorktree(t)
	kept, one, two := snapshotOf(t, r, "t1", tree), snapshotOf(t, r, "t2", tree), snapshotOf(t, r, "t3", tree)
	want := []ops.LostSnapshot{{ID: one, Task: "t2", Folder: snapshotRecord(t, r, one).Dir}, {ID: two, Task: "t3", Folder: snapshotRecord(t, r, two).Dir}}
	mustNot(t, os.RemoveAll(want[0].Folder), os.RemoveAll(want[1].Folder))
	parent := t.TempDir()
	dest := filepath.Join(parent, "export")
	for name, c := range map[string]struct{ without, says []string }{
		"none is named":        {nil, []string{one, "t2", want[0].Folder, two, "t3", want[1].Folder, "onnect the volume", "--leave-out " + one + " --leave-out " + two}},
		"one is not named":     {[]string{one}, []string{two, want[1].Folder, "--leave-out " + two}},
		"one that is there":    {[]string{one, two, kept}, []string{kept, "is there"}},
		"one that is unknown":  {[]string{one, two, "nobody"}, []string{`"nobody"`}},
		"one with an empty id": {[]string{one, two, ""}, []string{`""`}},
	} {
		_, err := r.rec.Export(ctx, dest, c.without...)
		if err == nil {
			t.Fatalf("%s: exported", name)
		}
		for _, text := range c.says {
			if !strings.Contains(err.Error(), text) {
				t.Errorf("%s: %q is not in: %v", name, text, err)
			}
		}
		if left, _ := os.ReadDir(parent); len(left) != 0 {
			t.Fatalf("%s: left %v", name, left)
		}
	}

	if _, err := r.rec.Export(ctx, dest, two, one); err != nil {
		t.Fatal(err)
	}
	if got, err := ops.ExportLost(dest); err != nil || !slices.Equal(got, want) {
		t.Fatalf("lost %+v, %v; want %+v", got, err, want)
	}
	var manifest struct {
		Snapshots []string           `json:"snapshots"`
		Lost      []ops.LostSnapshot `json:"lost_snapshots"`
	}
	mustNot(t, json.Unmarshal([]byte(read(t, filepath.Join(dest, ops.ExportManifestName))), &manifest))
	if !slices.Equal(manifest.Snapshots, []string{kept}) || !slices.Equal(manifest.Lost, want) {
		t.Errorf("manifest %+v", manifest)
	}
	// The account itself still knows what it lost.
	snapshotRecord(t, r, one)

	state := filepath.Join(t.TempDir(), "imported")
	mustNot(t, ops.Import(ctx, dest, state))
	imported := openRig(t, state, rigOptions{})
	list, err := imported.rec.Snapshots()
	if err != nil || len(list) != 1 || list[0].ID != kept {
		t.Fatalf("imported %+v, %v", list, err)
	}
	again := filepath.Join(t.TempDir(), "again")
	if _, err := imported.rec.Export(ctx, again); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(read(t, filepath.Join(again, ops.ExportManifestName)), "lost_snapshots") {
		t.Error("an export that left nothing out names the field")
	}
}

// Nothing in the folders that are there tells a volume that is not connected
// from one that is lost.
func TestExportStopsAtASnapshotOnAVolumeThatIsNotConnected(t *testing.T) {
	for name, shows := range map[string]func(t *testing.T, snapshots string){
		"an empty mount point":  func(t *testing.T, snapshots string) { mustNot(t, os.MkdirAll(snapshots, 0o700)) },
		"another file is there": func(t *testing.T, snapshots string) { write(t, filepath.Join(snapshots, ".DS_Store"), "") },
		"the folder above has some": func(t *testing.T, snapshots string) {
			write(t, filepath.Join(filepath.Dir(snapshots), ".DS_Store"), "")
		},
		"a link that leads nowhere": func(t *testing.T, snapshots string) { mustNot(t, os.Symlink(snapshots+"-gone", snapshots)) },
		"a file is in its place":    func(t *testing.T, snapshots string) { write(t, snapshots, "") },
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t, rigOptions{})
			_, tree := dirtyWorktree(t)
			id := snapshotOf(t, r, "t1", tree)
			snapshots := filepath.Dir(snapshotRecord(t, r, id).Dir)
			volume := filepath.Join(t.TempDir(), "volume")
			mustNot(t, os.Rename(snapshots, volume))
			shows(t, snapshots)
			dest := filepath.Join(t.TempDir(), "export")
			if _, err := r.rec.Export(context.Background(), dest); err == nil || !strings.Contains(err.Error(), "--leave-out "+id) {
				t.Fatalf("%v", err)
			}
			// A person can still say that it is gone.
			without := filepath.Join(t.TempDir(), "without")
			if _, err := r.rec.Export(context.Background(), without, id); err != nil {
				t.Error(err)
			}
			_, err := r.rec.Undo(context.Background(), ops.UndoRequest{Snapshot: id})
			if !errors.Is(err, ops.ErrSnapshotMissing) {
				t.Fatalf("undo: %v", err)
			}
			for _, text := range []string{id, "t1", filepath.Join(snapshots, id), "not connected", "lost", "clone"} {
				if !strings.Contains(err.Error(), text) {
					t.Errorf("%q is not in: %v", text, err)
				}
			}
			mustNot(t, os.RemoveAll(snapshots), os.Rename(volume, snapshots))
			if _, err := r.rec.Export(context.Background(), dest); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// A folder that cannot be read is there, for all that anybody knows.
func TestExportLeavesOutNoUnreadableSnapshot(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root reads it")
	}
	r := newRig(t, rigOptions{})
	_, tree := dirtyWorktree(t)
	id := snapshotOf(t, r, "t1", tree)
	snapshots := filepath.Dir(snapshotRecord(t, r, id).Dir)
	mustNot(t, os.Chmod(snapshots, 0))
	t.Cleanup(func() { _ = os.Chmod(snapshots, 0o700) })
	if _, err := r.rec.Export(context.Background(), filepath.Join(t.TempDir(), "export"), id); err == nil || !strings.Contains(err.Error(), id) || !strings.Contains(err.Error(), "cannot be read") {
		t.Errorf("%v", err)
	}
}

// The export that a new daemon takes up leaves out what the first was told to.
func TestAnInterruptedExportStillLeavesOutWhatWasNamed(t *testing.T) {
	r := newRig(t, rigOptions{fault: func(point string) {
		if point == "export:barrier" {
			panic("killed")
		}
	}})
	_, tree := dirtyWorktree(t)
	id := snapshotOf(t, r, "t1", tree)
	mustNot(t, os.RemoveAll(snapshotRecord(t, r, id).Dir))
	dest := filepath.Join(t.TempDir(), "export")
	func() {
		defer func() { _ = recover() }()
		_, _ = r.rec.Export(context.Background(), dest, id)
	}()
	r = openRig(t, r.state, rigOptions{})
	mustNot(t, r.eng.Recover(context.Background()))
	if lost, err := ops.ExportLost(dest); err != nil || len(lost) != 1 || lost[0].ID != id {
		t.Errorf("%+v, %v", lost, err)
	}
}

// The files of an export are its own, wherever the account has them.
func TestAnExportStandsAlone(t *testing.T) {
	setUp := func(t *testing.T) (r *rig, folder, disk, dest string) {
		r = newRig(t, rigOptions{})
		_, tree := dirtyWorktree(t)
		folder = snapshotRecord(t, r, snapshotOf(t, r, "t1", tree)).Dir
		return r, folder, filepath.Join(t.TempDir(), "disk"), filepath.Join(t.TempDir(), "export")
	}
	t.Run("the snapshot is a link", func(t *testing.T) {
		r, folder, disk, dest := setUp(t)
		mustNot(t, os.Rename(folder, disk), os.Symlink(disk, folder))
		if _, err := r.rec.Export(context.Background(), dest); err != nil {
			t.Fatal(err)
		}
		state := filepath.Join(t.TempDir(), "imported")
		mustNot(t, os.Rename(disk, disk+"-gone"), ops.Import(context.Background(), dest, state))
		if _, err := snapshot.Verify(context.Background(), filepath.Join(state, "snapshots", filepath.Base(folder))); err != nil {
			t.Error(err)
		}
	})
	t.Run("a file of the snapshot is a link", func(t *testing.T) {
		r, folder, disk, dest := setUp(t)
		bundle := filepath.Join(folder, snapshot.BundleName)
		mustNot(t, os.Rename(bundle, disk), os.Symlink(disk, bundle))
		if _, err := r.rec.Export(context.Background(), dest); err == nil || !strings.Contains(err.Error(), "is a link") {
			t.Errorf("%v", err)
		}
	})
	for name, part := range map[string]func(id string) string{
		"import of a snapshot that is a link": func(id string) string { return filepath.Join("snapshots", id) },
		"import of a state that is a link":    func(string) string { return "state" },
	} {
		t.Run(name, func(t *testing.T) {
			r, folder, disk, dest := setUp(t)
			if _, err := r.rec.Export(context.Background(), dest); err != nil {
				t.Fatal(err)
			}
			at := filepath.Join(dest, part(filepath.Base(folder)))
			mustNot(t, os.Rename(at, disk), os.Symlink(disk, at))
			// Not even the time or the mode of a file there may change.
			before := listing(t, disk)
			parent := t.TempDir()
			if err := ops.Import(context.Background(), dest, filepath.Join(parent, "home", "imported")); err == nil || !strings.Contains(err.Error(), at) {
				t.Errorf("%v", err)
			}
			if after := listing(t, disk); after != before {
				t.Errorf("the export changed from\n%s\nto\n%s", before, after)
			}
			if left, _ := os.ReadDir(filepath.Join(parent, "home")); len(left) != 0 {
				t.Errorf("left %v", left)
			}
		})
	}
}

// listing has the mode, the size and the time of everything in a folder.
func listing(t *testing.T, folder string) string {
	t.Helper()
	var out strings.Builder
	mustNot(t, filepath.WalkDir(folder, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err == nil {
			out.WriteString(strings.Join([]string{path, info.Mode().String(), info.ModTime().String()}, " ") + "\n")
		}
		return err
	}))
	return out.String()
}
