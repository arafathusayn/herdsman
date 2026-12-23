package policy

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/arafathusayn/herdsman/sdk/config"
)

// sectionOf is the policy section of a loaded configuration. The generated
// message cannot say that a list was written as empty, so the sources do.
func sectionOf(result *config.Result) Section {
	p := result.Config.GetPolicy()
	roots := p.GetRoots()
	if len(roots) == 0 && result.Sources["policy.roots"] != "" {
		roots = []string{}
	}
	return Section{
		Budget: BudgetSection{
			Wall: p.GetBudget().GetWall(), Machine: p.GetBudget().GetMachine(),
			Tokens: p.GetBudget().GetTokens(), Cost: p.GetBudget().GetCost(),
		},
		Protected: p.GetProtected(), RequiredChecks: p.GetRequiredChecks(), Deny: p.GetDeny(), Roots: roots,
		Landing: p.GetLanding(), Review: p.GetReview(), MaxAgents: int(p.GetMaxAgents()), Profile: p.GetProfile(),
	}
}

// The configuration loader layers the policy section with its own code, since
// the SDK may not import this package. It must reach what Compose does from
// the same two files, whichever way round they are.
func TestTheLoaderComposesPolicyAsComposeDoes(t *testing.T) {
	files := map[string]string{
		"nothing":          "",
		"limits":           "max_agents = 4\n[policy.budget]\nwall = \"1h\"\nmachine = \"5m\"\ntokens = 900\ncost = \"0.00001\"\n",
		"other limits":     "max_agents = 8\n[policy.budget]\nwall = \"2h\"\nmachine = \"1m\"\ntokens = 1000\ncost = \"$0.000005\"\n",
		"one limit":        "[policy.budget]\nwall = \"90m\"\n",
		"unset limits":     "max_agents = 0\nprofile = \"\"\nlanding = \"\"\nreview = \"\"\n[policy.budget]\nwall = \"\"\nmachine = \"\"\ntokens = 0\ncost = \"\"\n",
		"lists":            "protected = [\"z\", \"a\"]\ndeny = [\"rm\"]\nrequired_checks = [\"unit\"]\n",
		"other lists":      "protected = [\"a\", \"m\"]\ndeny = [\"dd\"]\nrequired_checks = [\"lint\", \"unit\"]\n",
		"empty lists":      "protected = []\ndeny = []\nrequired_checks = []\n",
		"strict":           "landing = \"exact\"\nreview = \"required\"\nprofile = \"restricted\"\nroots = [\"/a\", \"/b\"]\n",
		"relaxed":          "landing = \"delegated\"\nreview = \"optional\"\nprofile = \"trusted-local\"\nroots = [\"/b\", \"/c\"]\n",
		"one root":         "roots = [\"/a\"]\n",
		"a disjoint root":  "roots = [\"/x\"]\n",
		"no roots allowed": "roots = []\n",
	}
	for first, user := range files {
		for second, project := range files {
			t.Run(first+" then "+second, func(t *testing.T) {
				dir := t.TempDir()
				write := func(name, body string) string {
					path := filepath.Join(dir, name)
					if err := os.WriteFile(path, []byte("[policy]\n"+body), 0o600); err != nil {
						t.Fatal(err)
					}
					return path
				}
				userPath, projectPath := write("config.toml", user), write("project.toml", project)
				alone := func(path string) Policy {
					read, err := config.ReadFile(path)
					if err != nil {
						t.Fatal(err)
					}
					parsed, err := Parse(sectionOf(read))
					if err != nil {
						t.Fatal(err)
					}
					return parsed
				}
				want := Compose(alone(userPath), alone(projectPath))
				loaded, err := config.Load(config.Options{ConfigPath: projectPath, UserDir: dir, Environ: []string{}})
				if err != nil {
					t.Fatal(err)
				}
				parsed, err := Parse(sectionOf(loaded))
				if err != nil {
					t.Fatal(err)
				}
				// Compose also sorts the lists, which the loader leaves in the
				// order they were written.
				if got := Compose(parsed); !reflect.DeepEqual(got, want) {
					t.Fatalf("loaded %+v\ncomposed %+v", got, want)
				}
			})
		}
	}
}

func TestParseTellsAnEmptyGrantFromNone(t *testing.T) {
	unset, err := Parse(Section{})
	if err != nil || unset.NoRoots {
		t.Fatalf("no roots stated: %+v, %v", unset, err)
	}
	empty, err := Parse(Section{Roots: []string{}})
	if err != nil || !empty.NoRoots {
		t.Fatalf("an empty list: %+v, %v", empty, err)
	}
	if got := Compose(empty, Policy{Roots: []string{"/a"}}); !got.NoRoots || len(got.Roots) != 0 {
		t.Fatalf("a later file widened an empty grant: %+v", got)
	}
}
