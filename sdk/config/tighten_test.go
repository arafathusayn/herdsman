package config

import (
	"path/filepath"
	"strings"
	"testing"

	configv1 "github.com/arafathusayn/herdsman/sdk/config/v1"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// layered loads a user file and a project file with nothing else around them.
func layered(t *testing.T, user, project string, more func(*Options)) (*Result, error) {
	t.Helper()
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "config.toml"), user)
	opts := Options{ConfigPath: writeFile(t, filepath.Join(dir, "project.toml"), project), UserDir: dir, Environ: []string{}}
	if more != nil {
		more(&opts)
	}
	return Load(opts)
}

func TestAProjectFileOnlyTightensPolicy(t *testing.T) {
	for name, tc := range map[string]struct{ key, user, project, want, source string }{
		"looser profile":        {"policy.profile", `profile = "restricted"`, `profile = "trusted-local"`, "restricted", SourceUser},
		"emptied profile":       {"policy.profile", `profile = "restricted"`, `profile = ""`, "restricted", SourceUser},
		"stricter profile":      {"policy.profile", `profile = "trusted-local"`, `profile = "restricted"`, "restricted", SourceProject},
		"same profile":          {"policy.profile", `profile = "restricted"`, `profile = "restricted"`, "restricted", SourceUser},
		"only the project":      {"policy.profile", ``, `profile = "trusted-local"`, "trusted-local", SourceProject},
		"over an empty one":     {"policy.profile", `profile = ""`, `profile = "trusted-local"`, "trusted-local", SourceProject},
		"looser landing":        {"policy.landing", `landing = "exact"`, `landing = "delegated"`, "exact", SourceUser},
		"looser review":         {"policy.review", `review = "required"`, `review = "optional"`, "required", SourceUser},
		"more agents":           {"policy.max_agents", `max_agents = 2`, `max_agents = 9`, "2", SourceUser},
		"no agent limit":        {"policy.max_agents", `max_agents = 2`, `max_agents = 0`, "2", SourceUser},
		"fewer agents":          {"policy.max_agents", `max_agents = 9`, `max_agents = 2`, "2", SourceProject},
		"longer wall":           {"policy.budget.wall", `budget = { wall = "90m" }`, `budget = { wall = "2h" }`, "90m", SourceUser},
		"shorter wall":          {"policy.budget.wall", `budget = { wall = "2h" }`, `budget = { wall = "90m" }`, "90m", SourceProject},
		"higher cost":           {"policy.budget.cost", `budget = { cost = "$9.50" }`, `budget = { cost = "10" }`, "$9.50", SourceUser},
		"more tokens":           {"policy.budget.tokens", `budget = { tokens = 5 }`, `budget = { tokens = 6 }`, "5", SourceUser},
		"another limit":         {"policy.budget.tokens", `budget = { wall = "1h" }`, `budget = { tokens = 6 }`, "6", SourceProject},
		"a longer deny list":    {"policy.deny", `deny = ["rm"]`, `deny = ["dd", "rm"]`, `["rm","dd"]`, SourceProject},
		"nothing new to deny":   {"policy.deny", `deny = ["rm", "dd"]`, `deny = ["rm"]`, `["rm","dd"]`, SourceUser},
		"an emptied deny list":  {"policy.deny", `deny = ["rm"]`, `deny = []`, `["rm"]`, SourceUser},
		"more roots":            {"policy.roots", `roots = ["/a"]`, `roots = ["/a", "/"]`, `["/a"]`, SourceUser},
		"fewer roots":           {"policy.roots", `roots = ["/a", "/b"]`, `roots = ["/b"]`, `["/b"]`, SourceProject},
		"other roots":           {"policy.roots", `roots = ["/a"]`, `roots = ["/b"]`, `[]`, SourceProject},
		"roots refused":         {"policy.roots", `roots = []`, `roots = ["/b"]`, `[]`, SourceUser},
		"the first root stated": {"policy.roots", ``, `roots = ["/b"]`, `["/b"]`, SourceProject},
	} {
		t.Run(name, func(t *testing.T) {
			result, err := layered(t, "[policy]\n"+tc.user+"\n", "[policy]\n"+tc.project+"\n", nil)
			if err != nil {
				t.Fatal(err)
			}
			value, err := result.Get(tc.key)
			if err != nil {
				t.Fatal(err)
			}
			_, source, err := result.Typed(tc.key)
			if err != nil {
				t.Fatal(err)
			}
			if value != tc.want || source != tc.source {
				t.Errorf("get: %s from %s, want %s from %s", value, source, tc.want, tc.source)
			}
			for _, shown := range result.Show() {
				if shown.Key == tc.key && (shown.Value != tc.want || shown.Source != tc.source) {
					t.Errorf("show: %+v", shown)
				}
			}
		})
	}
}

func TestPolicyLoosensWithinTheUserFileAndAboveTheProject(t *testing.T) {
	user := "[policy]\nprofile = \"restricted\"\nroots = [\"/a\"]\n[projects.\"h/o/r\".policy]\nprofile = \"trusted-local\"\n"
	profile := func(project string, more func(*Options)) string {
		t.Helper()
		result, err := layered(t, user, project, more)
		if err != nil {
			t.Fatal(err)
		}
		return result.Config.GetPolicy().GetProfile()
	}
	loose := "[policy]\nprofile = \"trusted-local\"\n"
	if got := profile("", func(o *Options) { o.ProjectKey = "h/o/r" }); got != "trusted-local" {
		t.Errorf("the user's own override: %q", got)
	}
	if got := profile("[policy]\nprofile = \"restricted\"\n", func(o *Options) { o.ProjectKey = "h/o/r" }); got != "restricted" {
		t.Errorf("a project file under the override: %q", got)
	}
	if got := profile(loose, func(o *Options) { o.Environ = []string{"HERDSMAN_POLICY__PROFILE=trusted-local"} }); got != "trusted-local" {
		t.Errorf("the environment: %q", got)
	}
	if got := profile(loose, func(o *Options) { o.Flags = map[string]string{"policy.profile": "trusted-local"} }); got != "trusted-local" {
		t.Errorf("a flag: %q", got)
	}
}

// A limit that cannot be compared stops the load: choosing either side would
// drop the other without a word.
func TestALimitThatCannotBeComparedStops(t *testing.T) {
	for name, tc := range map[string]struct{ user, project, key, file string }{
		"the project's profile": {`profile = "restricted"`, `profile = "restrictd"`, "policy.profile", "project.toml"},
		"the user's profile":    {`profile = "restrictd"`, `profile = "restricted"`, "policy.profile", "config.toml"},
		"a wall budget":         {`budget = { wall = "1h" }`, `budget = { wall = "soon" }`, "policy.budget.wall", "project.toml"},
		"no time at all":        {`budget = { machine = "1h" }`, `budget = { machine = "0s" }`, "policy.budget.machine", "project.toml"},
		"a cost":                {`budget = { cost = "1" }`, `budget = { cost = "1.0000001" }`, "policy.budget.cost", "project.toml"},
		"a free budget":         {`budget = { cost = "1" }`, `budget = { cost = "0" }`, "policy.budget.cost", "project.toml"},
		"tokens":                {`budget = { tokens = 1 }`, `budget = { tokens = -1 }`, "policy.budget.tokens", "project.toml"},
		"agents":                {`max_agents = -2`, `max_agents = 1`, "policy.max_agents", "config.toml"},
		"a kind":                {`profile = "restricted"`, `profile = 5`, "policy.profile", ""},
		"a list's kind":         {`deny = ["rm"]`, `deny = "dd"`, "policy.deny", ""},
		"an entry's kind":       {`roots = ["/a"]`, `roots = [5]`, "policy.roots", ""},
		"a table's kind":        {`budget = { wall = "1h" }`, `budget = "1h"`, "policy.budget", ""},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := layered(t, "[policy]\n"+tc.user+"\n", "[policy]\n"+tc.project+"\n", nil)
			if err == nil || !strings.Contains(err.Error(), tc.key) || !strings.Contains(err.Error(), tc.file) {
				t.Fatalf("err = %v", err)
			}
		})
	}
}

// A policy key without a rule would stop every load that states it twice.
func TestEveryPolicyKeyHasARule(t *testing.T) {
	var walk func(md protoreflect.MessageDescriptor, prefix string)
	walk = func(md protoreflect.MessageDescriptor, prefix string) {
		fields := md.Fields()
		for i := range fields.Len() {
			fd := fields.Get(i)
			path := joinKey(prefix, string(fd.Name()))
			if isSingularMessage(fd) {
				walk(fd.Message(), path)
			} else if policyRules[path] == nil {
				t.Errorf("%s has no rule", path)
			}
		}
	}
	walk((&configv1.Policy{}).ProtoReflect().Descriptor(), "policy")
}
