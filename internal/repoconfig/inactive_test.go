package repoconfig

import (
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/arafathusayn/herdsman/internal/policy"
	contracts "github.com/arafathusayn/herdsman/proto"
	"github.com/arafathusayn/herdsman/sdk/config"
	configv1 "github.com/arafathusayn/herdsman/sdk/config/v1"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// everyInactiveKey sets each key that nothing enforces.
const everyInactiveKey = `[aliases]
co = "wt go"
[branch]
types = ["docs"]
[commit]
convention = "gitmoji"
[commit.generation]
summary = false
[teardown]
containers = "none"
grace = 1
volumes = "never"
[list.columns]
size = "{{ size }}"
[merge]
clean = false
land = "local"
strategy = "rebase"
verify = false
[policy]
landing = "exact"
max_agents = 3
protected = ["release/*"]
required_checks = ["test"]
review = "required"
[policy.budget]
cost = "5.00"
machine = "2h"
tokens = 1000
wall = "1h"
`

// activeKeys sets each key that something acts on.
const activeKeys = "[policy]\ndeny = [\"git push\"]\nprofile = \"trusted-local\"\nroots = [\"docs\"]\n"

func inactive(t *testing.T, root, user string, environ ...string) []string {
	t.Helper()
	opts := options(t, root, user)
	opts.Environ = append(opts.Environ, environ...)
	result, err := Load(opts)
	if err != nil {
		t.Fatal(err)
	}
	return Inactive(result)
}

func writeProject(t *testing.T, root, text string) string {
	t.Helper()
	path := filepath.Join(root, "herdsman.config.toml")
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestInactiveNamesTheFileAndEachKey(t *testing.T) {
	root := t.TempDir()
	path := writeProject(t, root, everyInactiveKey)
	got := inactive(t, root, "")
	if len(got) != 1 || !strings.HasPrefix(got[0], path+" sets ") {
		t.Fatalf("want one line for %s, got %q", path, got)
	}
	if want := path + " sets " + strings.Join(inactiveSettings, ", ") + ", which herdsman does not enforce yet"; got[0] != want {
		t.Errorf("got  %q\nwant %q", got[0], want)
	}
}

// The limits of the snapshots are one repository's in no file.
func TestRetentionForOneRepositoryIsWarnedOf(t *testing.T) {
	path := writeProject(t, t.TempDir(), "[retention]\nundo = \"30d\"\n")
	if got := InactiveIn(path); got != "" {
		t.Errorf("the general limits: %q", got)
	}
	path = writeProject(t, t.TempDir(), "[projects.\"github.com/a/one\".retention]\nundo = \"30d\"\n")
	want := path + " sets projects.github.com/a/one.retention, which has no effect: the limits hold for all repositories together"
	if got := InactiveIn(path); got != want {
		t.Errorf("got  %q\nwant %q", got, want)
	}
}

// The values that the policy engine would refuse are named, and no others.
func TestInactiveNamesABadValue(t *testing.T) {
	for key, values := range map[string]map[string]bool{
		"landing":         {`"exact"`: true, `"delegated"`: true, `"foo"`: false},
		"review":          {`"required"`: true, `"optional"`: true, `"Required"`: false},
		"max_agents":      {"3": true, "-1": false},
		"protected":       {`["release/*"]`: true, `["[a"]`: false, `[""]`: false},
		"required_checks": {`["test"]`: true, `["test", " "]`: false},
		"budget.cost":     {`"5.00"`: true, `"$5"`: true, `"5 euros"`: false, `"-1"`: false},
		"budget.machine":  {`"2h"`: true, `"2 hours"`: false},
		"budget.tokens":   {"1000": true, "-1": false},
		"budget.wall":     {`"8h"`: true, `"0s"`: false},
	} {
		for value, valid := range values {
			root := t.TempDir()
			path := writeProject(t, root, "policy."+key+" = "+value+"\n")
			file, err := config.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			section := file.Config.GetPolicy()
			budget := section.GetBudget()
			_, refused := policy.Parse(policy.Section{Landing: section.GetLanding(), Review: section.GetReview(), MaxAgents: int(section.GetMaxAgents()),
				Protected: section.GetProtected(), RequiredChecks: section.GetRequiredChecks(),
				Budget: policy.BudgetSection{Wall: budget.GetWall(), Machine: budget.GetMachine(), Tokens: budget.GetTokens(), Cost: budget.GetCost()}})
			if (refused == nil) != valid {
				t.Errorf("the policy engine reads %s = %s as %v", key, value, refused)
			}
			got := inactive(t, root, "")
			if len(got) != 1 || strings.Contains(got[0], "not valid: policy."+key+" ") == valid {
				t.Errorf("%s = %s: %q", key, value, got)
			}
		}
	}
}

func TestInactiveSaysNothingOfKeysThatWork(t *testing.T) {
	root := t.TempDir()
	writeProject(t, root, activeKeys+"[commit]\nstage = \"tracked\"\n")
	if got := inactive(t, root, activeKeys); len(got) != 0 {
		t.Fatalf("got %q", got)
	}
}

// writtenByOldInit is what config init wrote for the keys that nothing enforces
// while it still wrote all of them.
const writtenByOldInit = `[branch]
types = ["build", "chore", "ci", "docs", "feat", "fix", "perf", "refactor", "test"]
[commit]
convention = "conventional"
[commit.generation]
summary = true
[merge]
clean = true
land = "pr"
strategy = "squash"
verify = true
[teardown]
containers = "compose"
grace = 10
volumes = "on-clean"
`

// The owner of a file did not choose what init put there. A value that differs
// from it was chosen, and so was one in a place that init does not write.
func TestInactiveSaysNothingOfWhatInitWrote(t *testing.T) {
	root := t.TempDir()
	path := writeProject(t, root, writtenByOldInit)
	if got := inactive(t, root, writtenByOldInit); len(got) != 0 {
		t.Errorf("got %q", got)
	}
	for key, change := range map[string][2]string{
		"branch.types":              {`"build", `, ""},
		"commit.convention":         {`"conventional"`, `"gitmoji"`},
		"commit.generation.summary": {"summary = true", "summary = false"},
		"merge.clean":               {"clean = true", "clean = false"},
		"merge.land":                {`"pr"`, `"local"`},
		"merge.strategy":            {`"squash"`, `"rebase"`},
		"merge.verify":              {"verify = true", "verify = false"},
		"teardown.containers":       {`"compose"`, `"none"`},
		"teardown.grace":            {"grace = 10", "grace = 1"},
		"teardown.volumes":          {`"on-clean"`, `"never"`},
		// Init never wrote a limit, so each one is named, whatever its value.
		"policy.review": {"[merge]\n", "[policy]\nreview = \"required\"\n[merge]\n"},
	} {
		writeProject(t, root, strings.Replace(writtenByOldInit, change[0], change[1], 1))
		if got, want := inactive(t, root, ""), path+" sets "+key+", which herdsman does not enforce yet"; len(got) != 1 || got[0] != want {
			t.Errorf("got %q, want %q", got, want)
		}
	}
	got := inactive(t, t.TempDir(), "[projects.\"github.com/acme/app\".merge]\nverify = true\n", "HERDSMAN_MERGE__VERIFY=true")
	if len(got) != 2 || !strings.Contains(got[0], "projects.github.com/acme/app.merge.verify") || !strings.HasPrefix(got[1], "the environment sets merge.verify") {
		t.Errorf("got %q", got)
	}
}

// Each file is named, also when the other one's value is the one that holds.
func TestInactiveNamesBothFiles(t *testing.T) {
	root := t.TempDir()
	project := writeProject(t, root, "[policy]\nmax_agents = 9\n")
	got := inactive(t, root, "[policy]\nmax_agents = 2\n")
	if len(got) != 2 || !strings.Contains(got[0], "config.toml sets policy.max_agents") || !strings.HasPrefix(got[1], project+" sets policy.max_agents") {
		t.Fatalf("got %q", got)
	}
}

func TestInactiveNamesARepositorysOverrides(t *testing.T) {
	got := inactive(t, t.TempDir(), "[projects.\"github.com/acme/app\".policy.budget]\nwall = \"1h\"\n")
	if len(got) != 1 || !strings.Contains(got[0], "projects.github.com/acme/app.policy.budget.wall") {
		t.Fatalf("got %q", got)
	}
}

func TestInactiveNamesTheEnvironment(t *testing.T) {
	got := inactive(t, t.TempDir(), "", "HERDSMAN_POLICY__MAX_AGENTS=-2", "HERDSMAN_POLICY__PROFILE=trusted-local", "HERDSMAN_LIST__COLUMNS__SIZE=x")
	if len(got) != 1 || got[0] != "the environment sets list.columns, policy.max_agents, which herdsman does not enforce yet; these values are not valid: policy.max_agents -2 is negative" {
		t.Fatalf("got %q", got)
	}
}

func TestInactiveInAFileThatCannotBeRead(t *testing.T) {
	if got := InactiveIn(filepath.Join(t.TempDir(), "gone.toml")); got != "" {
		t.Fatalf("got %q", got)
	}
}

// contractKeys lists the keys of a section from the contract, with each key of a
// nested table under its path.
func contractKeys(prefix string, section protoreflect.MessageDescriptor) map[string]protoreflect.FullName {
	keys := map[string]protoreflect.FullName{}
	fields := section.Fields()
	for i := range fields.Len() {
		field := fields.Get(i)
		key := prefix + string(field.Name())
		if field.Kind() == protoreflect.MessageKind && !field.IsMap() {
			maps.Copy(keys, contractKeys(key+".", field.Message()))
			continue
		}
		keys[key] = field.FullName()
	}
	return keys
}

// Every key of the sections with inactive keys is either acted on or listed as
// inactive, and its description in the contract says which.
func TestEachKeyIsDescribedAsItWorks(t *testing.T) {
	source, err := contracts.Files.ReadFile("herdsman/config/v1/config.proto")
	if err != nil {
		t.Fatal(err)
	}
	active := []string{
		"branch.name", "commit.generation.command", "commit.generation.enabled", "commit.generation.template_append", "commit.stage",
		"policy.deny", "policy.profile", "policy.roots",
	}
	top := (&configv1.Config{}).ProtoReflect().Descriptor().Fields()
	keys := map[string]protoreflect.FullName{"aliases": top.ByName("aliases").FullName()}
	for _, section := range []protoreflect.Name{"branch", "commit", "list", "merge", "policy", "teardown"} {
		maps.Copy(keys, contractKeys(string(section)+".", top.ByName(section).Message()))
	}
	for _, key := range slices.Concat(active, inactiveSettings) {
		if _, known := keys[key]; !known {
			t.Errorf("the contract has no %s", key)
		}
	}
	for key, name := range keys {
		listed := slices.Contains(inactiveSettings, key)
		if listed == slices.Contains(active, key) {
			t.Errorf("%s must be either active or inactive", key)
		}
		text := describedAs(t, string(source), name)
		if text == "" {
			t.Errorf("%s has no description", key)
		}
		if strings.Contains(text, "Not enforced yet") != listed {
			t.Errorf("%s is inactive=%t and is described as %q", key, listed, text)
		}
	}
}

// describedAs is the comment above a field in the contract's source.
func describedAs(t *testing.T, source string, name protoreflect.FullName) string {
	t.Helper()
	_, body, found := strings.Cut(source, "\nmessage "+string(name.Parent().Name())+" {\n")
	if !found {
		t.Fatalf("no message for %s", name)
	}
	body, _, _ = strings.Cut(body, "\n}")
	field := regexp.MustCompile(`(?m)((?:^  //.*\n)*)^  [\w<>, ]+ ` + string(name.Name()) + ` = \d+;`)
	match := field.FindStringSubmatch(body)
	if match == nil {
		t.Fatalf("no field %s", name)
	}
	return strings.Join(strings.Fields(strings.ReplaceAll(match[1], "//", "")), " ")
}
