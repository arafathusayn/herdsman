package guard

import (
	"os/exec"
	"slices"
	"strings"
	"testing"
)

// internal/web owns the ports for the server whose terminals it shows, and an
// adapter imports it. herdr-core's client, or its adapter, in the imports of
// internal/web would turn that round.
func TestTheWebAppDoesNotKnowItsCoreAdapter(t *testing.T) {
	const module = "github.com/arafathusayn/herdsman/"
	cmd := exec.Command("go", "list", "-f", `{{join .Imports "\n"}}`, "./internal/web")
	cmd.Dir = "../.."
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	imports := strings.Fields(string(out))
	if !slices.Contains(imports, module+"internal/herdr") {
		t.Fatalf("read the wrong imports: %q", imports)
	}
	for _, name := range imports {
		if name == module+"internal/hc" || strings.HasPrefix(name, module+"internal/web/") {
			t.Errorf("internal/web imports %s: add a port to internal/web/backend.go and implement it in the adapter", name)
		}
	}
}
