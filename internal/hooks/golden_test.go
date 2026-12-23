package hooks

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/arafathusayn/herdsman/internal/wtree"
)

var goldenVariables = []string{
	"args", "base", "branch", "commit", "compose", "default_branch", "hook_name", "hook_type", "owner", "pr_number", "pr_url",
	"remote", "repo", "repo_path", "route", "short_commit", "target", "task", "type", "worktree_name", "worktree_path",
}

// Rendering is a contract with every configuration already written, so each
// hook point and variable is pinned.
func TestEveryHookRendersEveryVariable(t *testing.T) {
	values := map[string]string{}
	var template strings.Builder
	for _, name := range goldenVariables {
		if name != "hook_name" && name != "hook_type" && name != "compose" {
			values[name] = "<" + name + ">"
		}
		if slices.Contains(remoteValues, name) {
			values[name] = "the-" + name // These refuse a value a shell reads as code.
		}
		fmt.Fprintf(&template, "%s={{ %s }}\n", name, name)
	}
	template.WriteString("port={{ port }}\nnamed_port={{ port \"db\" }}\ncustom={{ vars.key }}\n")
	input := wtree.Vars{Values: values, Custom: map[string]string{"key": "<custom>"}, Port: 4100, Ports: map[string]int{"db": 4101}}
	var got strings.Builder
	for _, hook := range Types {
		config, err := Parse(map[string]any{hook: map[string]any{"all": template.String()}})
		if err != nil {
			t.Fatal(err)
		}
		plan, err := config.Plan(hook, input)
		if err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(&got, "# %s\n%s", hook, plan[0][0].Rendered)
	}
	path := filepath.Join("testdata", "render.golden")
	if os.Getenv("HERDSMAN_WRITE_GOLDEN") != "" {
		if err := os.WriteFile(path, []byte(got.String()), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if got.String() != string(want) {
		t.Fatalf("rendering changed:\n%s", got.String())
	}
}
