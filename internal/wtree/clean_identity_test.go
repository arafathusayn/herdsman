package wtree

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/arafathusayn/herdsman/internal/snapshot"
)

// The snapshot of another tree can be at the place after a hook ran. It holds
// nothing of this one.
func TestCleanRefusesAnotherSnapshotAtThePlaceOfItsOwn(t *testing.T) {
	r, other := newCleanRig(t), newCleanRig(t)
	r.land()
	from, place := snapshot.Folder(other.common, "s2"), snapshot.Folder(r.common, "s1")
	if _, err := snapshot.Take(t.Context(), snapshot.Options{Worktree: other.tree, Dest: from, Task: "a", Op: "s2"}); err != nil {
		t.Fatal(err)
	}
	r.deps.PreClean = func(context.Context) error {
		return errors.Join(os.Rename(place, place+"-away"), os.Rename(from, place))
	}
	_, err := Clean(t.Context(), r.deps, r.req)
	r.assertKept(err)
	if !strings.Contains(err.Error(), "s1") || !strings.Contains(err.Error(), `"s2"`) {
		t.Errorf("%v does not name both snapshots", err)
	}
}
