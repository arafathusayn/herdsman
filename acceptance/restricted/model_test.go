//go:build acceptance

package restricted

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/arafathusayn/herdsman/acceptance/internal/modelcheck"
	"github.com/arafathusayn/herdsman/internal/profile"
	"github.com/arafathusayn/herdsman/internal/snapshot"
)

func restrictedInitialVars() modelcheck.Vars {
	return modelcheck.Vars{
		"dest":                "absent",
		"alternates":          "none",
		"sourceControlObject": "present",
		"cloneObjects":        "absent",
		"fsck":                "unchecked",
		"head":                "unchecked",
		"branchFile":          "absent",
		"snapshot":            "none",
		"target":              "none",
		"targetTouched":       "no",
		"targetBytes":         "none",
	}
}

func restrictedCloneVars(in modelcheck.Vars) modelcheck.Vars {
	out := make(modelcheck.Vars, len(in))
	for key, value := range in {
		out[key] = value
	}
	return out
}

func restrictedUpdate(overrides map[string]string) modelcheck.Update {
	return func(in modelcheck.Vars) modelcheck.Vars {
		out := restrictedCloneVars(in)
		for key, value := range overrides {
			out[key] = value
		}
		return out
	}
}

func restrictedTransition(name string, from, to modelcheck.State, effect string, overrides map[string]string) modelcheck.Transition {
	return modelcheck.Transition{
		Name: name, From: from, To: to, On: modelcheck.Event(name),
		Effect: effect, Update: restrictedUpdate(overrides),
	}
}

func restrictedIgnored() map[modelcheck.State]map[modelcheck.Event]bool {
	// Terminal states need no entries because Explore skips their events.
	return map[modelcheck.State]map[modelcheck.Event]bool{
		// sourceHealthy: only the four clone outcomes leave the healthy source.
		"sourceHealthy": {
			"Purge": true, "PurgeControlFail": true, "TaskAlive": true, "Work": true,
			"Snapshot": true, "RemoveSource": true, "RestoreOK": true,
			"RestoreOccupied": true, "RestoreCorrupt": true,
		},
		// cloned: purge is next; clone and later task actions need a successful purge first.
		"cloned": {
			"CloneTaken": true, "CloneMissingSource": true, "CloneBorrowed": true,
			"CloneSuccess": true, "TaskAlive": true, "Work": true, "Snapshot": true,
			"RemoveSource": true, "RestoreOK": true, "RestoreOccupied": true,
			"RestoreCorrupt": true,
		},
		// sourcePurged: only the source-free task check follows; clone and purge already ran.
		"sourcePurged": {
			"CloneTaken": true, "CloneMissingSource": true, "CloneBorrowed": true,
			"CloneSuccess": true, "Purge": true, "PurgeControlFail": true, "Work": true,
			"Snapshot": true, "RemoveSource": true, "RestoreOK": true,
			"RestoreOccupied": true, "RestoreCorrupt": true,
		},
		// alive: work is the next step; clone and purge cannot restart after verification.
		"alive": {
			"CloneTaken": true, "CloneMissingSource": true, "CloneBorrowed": true,
			"CloneSuccess": true, "Purge": true, "PurgeControlFail": true, "TaskAlive": true,
			"Snapshot": true, "RemoveSource": true, "RestoreOK": true,
			"RestoreOccupied": true, "RestoreCorrupt": true,
		},
		// worked: snapshot is next; clone, purge, work, and restore are out of order.
		"worked": {
			"CloneTaken": true, "CloneMissingSource": true, "CloneBorrowed": true,
			"CloneSuccess": true, "Purge": true, "PurgeControlFail": true, "TaskAlive": true,
			"Work": true, "RemoveSource": true, "RestoreOK": true,
			"RestoreOccupied": true, "RestoreCorrupt": true,
		},
		// snapshotSaved: removing the source is next; earlier phases and restore are out of order.
		"snapshotSaved": {
			"CloneTaken": true, "CloneMissingSource": true, "CloneBorrowed": true,
			"CloneSuccess": true, "Purge": true, "PurgeControlFail": true, "TaskAlive": true,
			"Work": true, "Snapshot": true, "RestoreOK": true,
			"RestoreOccupied": true, "RestoreCorrupt": true,
		},
		// sourceAndTaskGone: only restore outcomes remain; all build and snapshot steps are done.
		"sourceAndTaskGone": {
			"CloneTaken": true, "CloneMissingSource": true, "CloneBorrowed": true,
			"CloneSuccess": true, "Purge": true, "PurgeControlFail": true, "TaskAlive": true,
			"Work": true, "Snapshot": true, "RemoveSource": true,
		},
	}
}

func isPostClone(st modelcheck.State) bool {
	switch st {
	case "cloned", "sourcePurged", "alive", "worked", "snapshotSaved", "sourceAndTaskGone", "restored", "restoreFailed":
		return true
	}
	return false
}

func restrictedMachine() modelcheck.Machine {
	states := []modelcheck.State{
		"sourceHealthy", "cloneFailed", "purgeVoid", "cloned", "sourcePurged",
		"alive", "worked", "snapshotSaved", "sourceAndTaskGone", "restored", "restoreFailed",
	}
	events := []modelcheck.Event{
		"CloneTaken", "CloneMissingSource", "CloneBorrowed", "CloneSuccess",
		"Purge", "PurgeControlFail", "TaskAlive", "Work", "Snapshot",
		"RemoveSource", "RestoreOK", "RestoreOccupied", "RestoreCorrupt",
	}
	transitions := []modelcheck.Transition{
		restrictedTransition("CloneTaken", "sourceHealthy", "cloneFailed", "", map[string]string{"dest": "occupiedUntouched"}),
		restrictedTransition("CloneMissingSource", "sourceHealthy", "cloneFailed", "", map[string]string{"dest": "absent"}),
		restrictedTransition("CloneBorrowed", "sourceHealthy", "cloneFailed", "", map[string]string{"dest": "absent", "alternates": "present"}),
		restrictedTransition("CloneSuccess", "sourceHealthy", "cloned", "clone", map[string]string{
			"dest": "complete", "alternates": "none", "sourceControlObject": "present", "cloneObjects": "present",
		}),
		restrictedTransition("Purge", "cloned", "sourcePurged", "purge", map[string]string{"sourceControlObject": "gone"}),
		restrictedTransition("PurgeControlFail", "cloned", "purgeVoid", "", map[string]string{"sourceControlObject": "present"}),
		restrictedTransition("TaskAlive", "sourcePurged", "alive", "verify", map[string]string{
			"fsck": "ok", "head": "match", "branchFile": "present",
		}),
		restrictedTransition("Work", "alive", "worked", "work", nil),
		restrictedTransition("Snapshot", "worked", "snapshotSaved", "snapshot", map[string]string{"snapshot": "verified"}),
		restrictedTransition("RemoveSource", "snapshotSaved", "sourceAndTaskGone", "remove", map[string]string{"cloneObjects": "absent"}),
		restrictedTransition("RestoreOK", "sourceAndTaskGone", "restored", "restore", map[string]string{
			"target": "present", "targetTouched": "yes", "targetBytes": "ok",
			"fsck": "ok", "head": "match", "branchFile": "present", "alternates": "none",
		}),
		restrictedTransition("RestoreOccupied", "sourceAndTaskGone", "restoreFailed", "", map[string]string{
			"target": "occupied", "targetTouched": "no", "targetBytes": "none",
		}),
		restrictedTransition("RestoreCorrupt", "sourceAndTaskGone", "restoreFailed", "", map[string]string{
			"snapshot": "corrupt", "target": "none", "targetTouched": "no", "targetBytes": "none",
		}),
		{
			Name: "AssertNoAlternates", From: "cloned", To: "cloned", On: "Purge", Forbidden: true,
			Guard: func(v modelcheck.Vars) bool { return v["alternates"] != "none" },
		},
		{
			Name: "AssertCompleteDestination", From: "cloned", To: "cloned", On: "Purge", Forbidden: true,
			Guard: func(v modelcheck.Vars) bool { return v["dest"] != "complete" },
		},
		{
			Name: "AssertSourceControlGone", From: "sourcePurged", To: "sourcePurged", On: "TaskAlive", Forbidden: true,
			Guard: func(v modelcheck.Vars) bool { return v["sourceControlObject"] != "gone" },
		},
		{
			Name: "AssertCloneObjectsSurvive", From: "worked", To: "worked", On: "Snapshot", Forbidden: true,
			Guard: func(v modelcheck.Vars) bool { return v["cloneObjects"] != "present" },
		},
	}
	return modelcheck.Machine{
		Name:        "restricted-family",
		States:      states,
		Initial:     []modelcheck.Config{{State: "sourceHealthy", Vars: restrictedInitialVars()}},
		Events:      events,
		Transitions: transitions,
		Terminal: map[modelcheck.State]bool{
			"cloneFailed": true, "purgeVoid": true, "restored": true, "restoreFailed": true,
		},
		Ignored: restrictedIgnored(),
		ModelOnly: map[string]string{
			"CloneBorrowed":    "The only seam to inject alternates is unexported profile.afterClone (clone.go:27); profile package unit tests cover refuseBorrowed (clone.go:76,82); acceptance cannot force alternates after --dissociate",
			"PurgeControlFail": "Control assertion failure is a harness test failure, not induced; purge hard-fails if the source object survives; the successful purge path is replayed",
		},
		Invariants: []modelcheck.Invariant{
			{Name: "NoAlternateObjectsInClone", Check: func(st modelcheck.State, v modelcheck.Vars) error {
				if isPostClone(st) && v["alternates"] != "none" {
					return fmt.Errorf("%s has alternates %q", st, v["alternates"])
				}
				return nil
			}},
			{Name: "CloneNeverWritesFailedDestination", Check: func(st modelcheck.State, v modelcheck.Vars) error {
				if st == "cloneFailed" && v["dest"] != "absent" && v["dest"] != "occupiedUntouched" {
					return fmt.Errorf("failed clone changed dest to %q", v["dest"])
				}
				if isPostClone(st) && v["dest"] != "complete" {
					return fmt.Errorf("%s has dest %q", st, v["dest"])
				}
				return nil
			}},
			{Name: "ObjectSurvivalAcrossMaintenance", Check: func(st modelcheck.State, v modelcheck.Vars) error {
				switch st {
				case "cloned", "sourcePurged", "alive", "worked", "snapshotSaved":
					if v["cloneObjects"] != "present" {
						return fmt.Errorf("%s has cloneObjects %q", st, v["cloneObjects"])
					}
				}
				return nil
			}},
			{Name: "PurgeRemovesControlObject", Check: func(st modelcheck.State, v modelcheck.Vars) error {
				if st == "sourcePurged" && v["sourceControlObject"] != "gone" {
					return fmt.Errorf("source control object is %q", v["sourceControlObject"])
				}
				return nil
			}},
			{Name: "TaskCommitReachableAfterPurge", Check: func(st modelcheck.State, v modelcheck.Vars) error {
				if st == "alive" && (v["fsck"] != "ok" || v["head"] != "match" || v["branchFile"] != "present") {
					return fmt.Errorf("alive checks fsck=%s head=%s branchFile=%s", v["fsck"], v["head"], v["branchFile"])
				}
				return nil
			}},
			{Name: "RestoreByteEqualHead", Check: func(st modelcheck.State, v modelcheck.Vars) error {
				if st == "restored" && (v["fsck"] != "ok" || v["head"] != "match" || v["targetBytes"] != "ok") {
					return fmt.Errorf("restored checks fsck=%s head=%s targetBytes=%s", v["fsck"], v["head"], v["targetBytes"])
				}
				return nil
			}},
			{Name: "RestoreRefusesOccupiedTarget", Check: func(st modelcheck.State, v modelcheck.Vars) error {
				if st == "restoreFailed" && v["targetTouched"] != "no" {
					return fmt.Errorf("failed restore touched target: %s", v["targetTouched"])
				}
				return nil
			}},
		},
	}
}

func runRestrictedConformance(t *testing.T) {
	t.Helper()
	modelcheck.Conform(t, restrictedMachine(), &restrictedDriver{})
}

type restrictedDriver struct {
	root         string
	repo         string
	task         string
	snap         string
	featureHead  string
	snapshotHead string
	state        modelcheck.State
	vars         modelcheck.Vars
	effects      []string
}

func restrictedExists(path string) bool {
	if path == "" {
		return false
	}
	_, err := os.Lstat(path)
	return err == nil
}

func restrictedObjectPresent(t *testing.T, dir, oid string) bool {
	t.Helper()
	if !restrictedExists(dir) {
		return false
	}
	_, err := gitTry(dir, "cat-file", "-e", oid)
	return err == nil
}

func restrictedAlternates(t *testing.T, repo string) string {
	t.Helper()
	if !restrictedExists(repo) {
		return "none"
	}
	_, err := os.Stat(filepath.Join(repo, ".git", "objects", "info", "alternates"))
	if errors.Is(err, os.ErrNotExist) {
		return "none"
	}
	if err == nil {
		return "present"
	}
	t.Fatalf("stat alternates in %s: %v", repo, err)
	return ""
}

func (d *restrictedDriver) sources(t *testing.T) (string, string) {
	t.Helper()
	source := "gone"
	if restrictedExists(d.repo) && restrictedObjectPresent(t, d.repo, d.featureHead) {
		source = "present"
	}
	clone := "absent"
	if restrictedExists(d.task) && restrictedObjectPresent(t, d.task, d.featureHead) {
		clone = "present"
	}
	return source, clone
}

func (d *restrictedDriver) Reset(t *testing.T, c modelcheck.Config) {
	t.Helper()
	if c.State != "sourceHealthy" {
		t.Fatalf("restricted driver initial state %q", c.State)
	}
	d.root = tempDir(t)
	d.repo = repoWithFeature(t)
	d.featureHead = git(t, d.repo, "rev-parse", "feature")
	d.task = ""
	d.snap = ""
	d.snapshotHead = ""
	d.state = "sourceHealthy"
	d.vars = restrictedInitialVars()
	if !restrictedObjectPresent(t, d.repo, d.featureHead) {
		d.vars["sourceControlObject"] = "gone"
	}
	d.effects = []string{}
}

func (d *restrictedDriver) Supports(ev modelcheck.Event) bool {
	switch ev {
	case "CloneTaken", "CloneMissingSource", "CloneSuccess", "Purge", "TaskAlive",
		"Work", "Snapshot", "RemoveSource", "RestoreOK", "RestoreOccupied", "RestoreCorrupt":
		return true
	}
	return false
}

func (d *restrictedDriver) Apply(t *testing.T, ev modelcheck.Event, effect string) {
	t.Helper()
	ctx := context.Background()
	switch ev {
	case "CloneTaken":
		taken := filepath.Join(d.root, "taken")
		if err := os.MkdirAll(taken, 0o755); err != nil {
			t.Fatal(err)
		}
		write(t, filepath.Join(taken, "marker"), "occupied")
		err := profile.Clone(ctx, profile.CloneOptions{Source: d.repo, Dest: taken, Base: "feature", Branch: "task-a"})
		if err == nil {
			t.Fatal("clone accepted an occupied destination")
		}
		dest := "absent"
		if restrictedExists(taken) {
			body, readErr := os.ReadFile(filepath.Join(taken, "marker"))
			if readErr == nil && string(body) == "occupied" {
				dest = "occupiedUntouched"
			} else {
				dest = "complete"
			}
		}
		source, _ := d.sources(t)
		d.vars = restrictedInitialVars()
		d.vars["dest"] = dest
		d.vars["sourceControlObject"] = source
		d.state = "cloneFailed"
	case "CloneMissingSource":
		missing := filepath.Join(d.root, "missing-source")
		destPath := filepath.Join(d.root, "missing-dest")
		err := profile.Clone(ctx, profile.CloneOptions{Source: missing, Dest: destPath, Base: "feature", Branch: "task-a"})
		if err == nil {
			t.Fatal("clone accepted a missing source")
		}
		dest := "absent"
		if restrictedExists(destPath) {
			if restrictedExists(filepath.Join(destPath, ".git")) {
				dest = "complete"
			} else {
				dest = "occupiedUntouched"
			}
		}
		source, _ := d.sources(t)
		d.vars = restrictedInitialVars()
		d.vars["dest"] = dest
		d.vars["sourceControlObject"] = source
		d.state = "cloneFailed"
	case "CloneSuccess":
		d.task = filepath.Join(d.root, "task")
		if err := profile.Clone(ctx, profile.CloneOptions{Source: d.repo, Dest: d.task, Base: "feature", Branch: "task-a"}); err != nil {
			t.Fatal(err)
		}
		source, clone := d.sources(t)
		d.vars = restrictedInitialVars()
		d.vars["dest"] = "complete"
		d.vars["alternates"] = restrictedAlternates(t, d.task)
		d.vars["sourceControlObject"] = source
		d.vars["cloneObjects"] = clone
		d.state = "cloned"
		d.effects = append(d.effects, "clone")
	case "Purge":
		if d.task == "" {
			t.Fatal("purge without a clone")
		}
		purge(t, d.repo)
		source, clone := d.sources(t)
		d.vars["sourceControlObject"] = source
		d.vars["cloneObjects"] = clone
		d.vars["alternates"] = restrictedAlternates(t, d.task)
		d.state = "sourcePurged"
		d.effects = append(d.effects, "purge")
	case "TaskAlive":
		if !restrictedExists(d.task) {
			t.Fatal("task worktree is gone before TaskAlive")
		}
		fsck := "failed"
		if _, err := gitTry(d.task, "fsck", "--full", "--strict"); err == nil {
			fsck = "ok"
		}
		head := "mismatch"
		if got, err := gitTry(d.task, "rev-parse", "HEAD"); err == nil && got == d.featureHead {
			head = "match"
		}
		branchFile := "absent"
		if got, err := gitTry(d.task, "show", "HEAD:b.txt"); err == nil && got == "only on the branch" {
			branchFile = "present"
		}
		source, clone := d.sources(t)
		d.vars["fsck"] = fsck
		d.vars["head"] = head
		d.vars["branchFile"] = branchFile
		d.vars["alternates"] = restrictedAlternates(t, d.task)
		d.vars["sourceControlObject"] = source
		d.vars["cloneObjects"] = clone
		d.state = "alive"
		d.effects = append(d.effects, "verify")
	case "Work":
		write(t, filepath.Join(d.task, "c.txt"), "work\n")
		git(t, d.task, "add", ".")
		git(t, d.task, "commit", "-q", "-m", "task work")
		write(t, filepath.Join(d.task, "note.txt"), "note bytes\n")
		fsck := "failed"
		if _, err := gitTry(d.task, "fsck", "--full", "--strict"); err == nil {
			fsck = "ok"
		}
		branchFile := "absent"
		if got, err := gitTry(d.task, "show", "HEAD~1:b.txt"); err == nil && got == "only on the branch" {
			branchFile = "present"
		}
		source, clone := d.sources(t)
		d.vars["fsck"] = fsck
		d.vars["branchFile"] = branchFile
		d.vars["alternates"] = restrictedAlternates(t, d.task)
		d.vars["sourceControlObject"] = source
		d.vars["cloneObjects"] = clone
		d.state = "worked"
		d.effects = append(d.effects, "work")
	case "Snapshot":
		d.snap = filepath.Join(d.root, "export", "snap")
		manifest, err := snapshot.Take(ctx, snapshot.Options{Worktree: d.task, Dest: d.snap, Task: "task", Op: "op1"})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := snapshot.Verify(ctx, d.snap); err != nil {
			t.Fatal(err)
		}
		d.snapshotHead = manifest.Head
		d.vars["snapshot"] = "verified"
		d.state = "snapshotSaved"
		d.effects = append(d.effects, "snapshot")
	case "RemoveSource":
		if err := os.RemoveAll(d.repo); err != nil {
			t.Fatal(err)
		}
		if err := os.RemoveAll(d.task); err != nil {
			t.Fatal(err)
		}
		if restrictedExists(d.repo) || restrictedExists(d.task) {
			t.Fatal("RemoveSource left the source or task behind")
		}
		d.vars["cloneObjects"] = "absent"
		d.vars["sourceControlObject"] = "gone"
		if _, err := snapshot.Verify(ctx, d.snap); err == nil {
			d.vars["snapshot"] = "verified"
		} else {
			d.vars["snapshot"] = "corrupt"
		}
		d.state = "sourceAndTaskGone"
		d.effects = append(d.effects, "remove")
	case "RestoreOK":
		target := filepath.Join(d.root, "restored")
		if err := snapshot.Restore(ctx, d.snap, target); err != nil {
			t.Fatal(err)
		}
		fsck := "failed"
		if _, err := gitTry(target, "fsck", "--full", "--strict"); err == nil {
			fsck = "ok"
		}
		head := "mismatch"
		if got, err := gitTry(target, "rev-parse", "HEAD"); err == nil && got == d.snapshotHead {
			head = "match"
		}
		targetBytes := "mismatch"
		cBytes, cErr := os.ReadFile(filepath.Join(target, "c.txt"))
		noteBytes, noteErr := os.ReadFile(filepath.Join(target, "note.txt"))
		if cErr == nil && noteErr == nil && string(cBytes) == "work\n" && string(noteBytes) == "note bytes\n" {
			targetBytes = "ok"
		}
		branchFile := "absent"
		if got, err := gitTry(target, "show", "HEAD~1:b.txt"); err == nil && got == "only on the branch" {
			branchFile = "present"
		}
		d.vars["fsck"] = fsck
		d.vars["head"] = head
		d.vars["targetBytes"] = targetBytes
		d.vars["branchFile"] = branchFile
		d.vars["alternates"] = restrictedAlternates(t, target)
		d.vars["target"] = "present"
		d.vars["targetTouched"] = "yes"
		d.state = "restored"
		d.effects = append(d.effects, "restore")
	case "RestoreOccupied":
		target := filepath.Join(d.root, "occupied-target")
		if err := os.MkdirAll(target, 0o755); err != nil {
			t.Fatal(err)
		}
		write(t, filepath.Join(target, "marker"), "keep")
		err := snapshot.Restore(ctx, d.snap, target)
		if err == nil {
			t.Fatal("restore overwrote an occupied target")
		}
		if !errors.Is(err, snapshot.ErrTargetOccupied) {
			t.Fatalf("restore occupied error = %v", err)
		}
		body, readErr := os.ReadFile(filepath.Join(target, "marker"))
		intact := readErr == nil && string(body) == "keep"
		d.vars["target"] = "occupied"
		if !intact {
			d.vars["target"] = "present"
			d.vars["targetTouched"] = "yes"
		} else {
			d.vars["targetTouched"] = "no"
		}
		d.vars["targetBytes"] = "none"
		d.state = "restoreFailed"
	case "RestoreCorrupt":
		if err := os.WriteFile(filepath.Join(d.snap, snapshot.ManifestName), []byte("{corrupt"), 0o600); err != nil {
			t.Fatal(err)
		}
		target := filepath.Join(d.root, "restore-corrupt")
		if err := snapshot.Restore(ctx, d.snap, target); err == nil {
			t.Fatal("restore accepted a corrupt snapshot")
		}
		if _, err := snapshot.Verify(ctx, d.snap); err != nil {
			d.vars["snapshot"] = "corrupt"
		}
		d.vars["target"] = "none"
		d.vars["targetTouched"] = "no"
		if restrictedExists(target) {
			d.vars["target"] = "present"
			d.vars["targetTouched"] = "yes"
		}
		d.vars["targetBytes"] = "none"
		d.state = "restoreFailed"
	default:
		t.Fatalf("restricted driver has no scenario for %q", ev)
	}
}

func (d *restrictedDriver) Observe(t *testing.T) modelcheck.Observation {
	t.Helper()
	if d.vars == nil {
		t.Fatal("restricted driver observed before Reset")
	}
	return modelcheck.Observation{
		Config:  modelcheck.Config{State: d.state, Vars: restrictedCloneVars(d.vars)},
		Effects: append([]string{}, d.effects...),
	}
}
