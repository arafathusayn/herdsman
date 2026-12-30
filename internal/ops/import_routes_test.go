package ops_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/arafathusayn/herdsman/internal/ops"
	"github.com/arafathusayn/herdsman/internal/routesfile"
)

// importedFrom exports an account whose routes.json is text, and gives the
// export and a target whose path is longer by more bytes than the account's.
func importedFrom(t *testing.T, text func(state string) []byte) (dest string, target func(more int) string) {
	t.Helper()
	r := newRig(t, rigOptions{})
	mustNot(t, os.WriteFile(filepath.Join(r.state, "daemon", "routes.json"), text(r.state), 0o600))
	dest = filepath.Join(t.TempDir(), "export")
	_, err := r.rec.Export(context.Background(), dest)
	mustNot(t, err)
	parent := filepath.Dir(r.state)
	return dest, func(more int) string {
		return filepath.Join(parent, strings.Repeat("n", len(filepath.Base(r.state))+more))
	}
}

// routesOf are n routes with an inbox in state, and pad bytes more in one of them.
func routesOf(state string, n, pad int) map[string]any {
	routes := map[string]any{}
	for i := range n {
		routes[fmt.Sprintf("route-%04d", i)] = map[string]any{"inbox": filepath.Join(state, fmt.Sprintf("repo-%04d", i)), "repo": "a<b>&c", "herdr_socket": "", "created": 9007199254740993}
	}
	routes["route-0000"].(map[string]any)["herdr_socket"] = strings.Repeat("s", pad)
	return map[string]any{"version": 1, "routes": routes}
}

func compact(t *testing.T, v any) []byte {
	t.Helper()
	b, err := routesfile.Encode(v, routesfile.MaxRead)
	mustNot(t, err)
	return b
}

// An imported routes.json has at most 1 MiB, with the paths of the new state in
// it. One byte more is refused before anything is at the target.
func TestAnImportThatWouldMakeTheRoutesTooLongLeavesTheTargetAsItWas(t *testing.T) {
	const n = 100
	dest, target := importedFrom(t, func(state string) []byte {
		size := len(compact(t, routesOf(state, n, 0)))
		return compact(t, routesOf(state, n, routesfile.MaxWrite-size-n)) // room for one byte more in each path
	})
	tooLong := target(2)
	mustNot(t, os.Mkdir(tooLong, 0o755))
	err := ops.Import(context.Background(), dest, tooLong)
	if err == nil || !strings.Contains(err.Error(), "routes.json") || !strings.Contains(err.Error(), "shorter path") {
		t.Fatalf("got %v", err)
	}
	if ents, err := os.ReadDir(tooLong); err != nil || len(ents) != 0 {
		t.Fatalf("the target changed: %v %v", ents, err)
	}
	if left, _ := filepath.Glob(filepath.Join(filepath.Dir(tooLong), ".herdsman-import-*")); len(left) != 0 {
		t.Fatalf("left behind: %v", left)
	}
	fits := target(1)
	mustNot(t, ops.Import(context.Background(), dest, fits))
	if b := read(t, filepath.Join(fits, "daemon", "routes.json")); len(b) != routesfile.MaxWrite {
		t.Fatalf("%d bytes", len(b))
	}
}

// An indented file over 1 MiB, as an earlier import wrote it, is imported
// compact, with every number and character as it was.
func TestAnImportWritesTheRoutesCompact(t *testing.T) {
	var n, long int
	dest, target := importedFrom(t, func(state string) []byte {
		n = routesfile.MaxWrite * 9 / 10 / (len(compact(t, routesOf(state, 100, 0))) / 100)
		b, err := json.MarshalIndent(routesOf(state, n, 0), "", "  ")
		mustNot(t, err)
		long = len(b)
		return b
	})
	if long <= routesfile.MaxWrite {
		t.Fatalf("only %d bytes", long)
	}
	state := target(0)
	mustNot(t, ops.Import(context.Background(), dest, state))
	if got, want := read(t, filepath.Join(state, "daemon", "routes.json")), string(compact(t, routesOf(state, n, 0))); got != want {
		t.Fatalf("%d bytes, want %d:\n%.300s\n%.300s", len(got), len(want), got, want)
	}
}

func TestAnImportReadsABoundedRoutesFile(t *testing.T) {
	dest, target := importedFrom(t, func(string) []byte {
		return []byte(`{"version":1,"routes":{}` + strings.Repeat(" ", routesfile.MaxRead) + `}`)
	})
	state := target(0)
	if err := ops.Import(context.Background(), dest, state); err == nil || !strings.Contains(err.Error(), "more than 4194304 bytes") {
		t.Fatalf("got %v", err)
	}
	if _, err := os.Lstat(state); !os.IsNotExist(err) {
		t.Fatalf("the target is there: %v", err)
	}
}
