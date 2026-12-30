package doctor

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/arafathusayn/herdsman/internal/secrets"
	"github.com/arafathusayn/herdsman/sdk/config"
)

func level(t *testing.T, cs []Check, part string) string {
	t.Helper()
	for _, c := range find(cs, "enforcement") {
		if strings.Contains(c.Detail, part) {
			return c.Level
		}
	}
	t.Fatalf("no enforcement line with %q in %+v", part, find(cs, "enforcement"))
	return ""
}

func withPolicy(p Probes, profile string) Probes {
	p.Profile = func() (string, error) { return profile, nil }
	return p
}

func TestEnforcementUnknownWithoutAPolicySource(t *testing.T) {
	cs := run(t, fakes(t, nil))
	if got := level(t, cs, "profile unknown"); got != Warn {
		t.Errorf("level = %s", got)
	}
	if Failed(cs) {
		t.Error("an unknown profile failed the report")
	}
}

func TestEnforcementPolicyUnreadableFails(t *testing.T) {
	p := fakes(t, nil)
	p.Profile = func() (string, error) { return "", errors.New("broken file") }
	cs := run(t, p)
	if got := level(t, cs, "broken file"); got != Fail || !Failed(cs) {
		t.Errorf("level = %s", got)
	}
}

func TestEnforcementTrustedLocalPromisesNoSandbox(t *testing.T) {
	cs := run(t, withPolicy(fakes(t, nil), ""))
	if got := level(t, cs, "trusted-local"); got != OK {
		t.Errorf("level = %s", got)
	}
	if got := level(t, cs, "no sandbox"); got != OK {
		t.Errorf("level = %s", got)
	}
	if len(find(cs, "enforcement")) != 2 {
		t.Errorf("lines = %+v", find(cs, "enforcement"))
	}
}

func TestEnforcementRestrictedListsEachGuarantee(t *testing.T) {
	p := withPolicy(fakes(t, nil), profileRestricted)
	p.GOOS = "linux"
	cs := run(t, p)
	for part, want := range map[string]string{"folder sandbox": OK, "own clone": OK, "--pair manual": OK, "Landlock": Warn} {
		if got := level(t, cs, part); got != want {
			t.Errorf("%s = %s, want %s", part, got, want)
		}
	}
	if Failed(cs) {
		t.Error("failed")
	}
}

func TestEnforcementRestrictedSaysSoOnMacOS(t *testing.T) {
	p := withPolicy(fakes(t, nil), profileRestricted)
	p.GOOS = "darwin"
	if got := level(t, run(t, p), "macOS"); got != Warn {
		t.Errorf("level = %s", got)
	}
}

func TestEnforcementRestrictedFailsWithoutItsTools(t *testing.T) {
	for _, tool := range []string{"codex", "git"} {
		p := withPolicy(fakes(t, nil), profileRestricted)
		found := p.LookPath
		p.LookPath = func(name string) (string, error) {
			if name == tool {
				return "", exec.ErrNotFound
			}
			return found(name)
		}
		cs := run(t, p)
		if got := level(t, cs, tool); got != Fail || !Failed(cs) {
			t.Errorf("%s: level = %s", tool, got)
		}
	}
}

// A confined coordinator holds the values without the references, so the
// report promises no more than the profile keeps.
func TestEnforcementSaysWhereSecretsAreHidden(t *testing.T) {
	refs := map[string]string{secrets.RefsVariable: "A=s/a,B=s/b"}
	unreadable := fakes(t, refs)
	unreadable.Profile = func() (string, error) { return "", errors.New("broken file") }
	for name, c := range map[string]struct {
		p           Probes
		level, says string
	}{
		"default":       {withPolicy(fakes(t, refs), ""), OK, "run hide them"},
		"trusted-local": {withPolicy(fakes(t, refs), "trusted-local"), OK, "run hide them"},
		"restricted":    {withPolicy(fakes(t, refs), "restricted"), Warn, "run do not hide them under this profile"},
		"no source":     {fakes(t, refs), OK, "run hide them, except under profile restricted"},
		"unreadable":    {unreadable, OK, "run hide them, except under profile restricted"},
		"no such one":   {withPolicy(fakes(t, refs), "other"), OK, "run hide them, except under profile restricted"},
	} {
		var lines []Check
		for _, l := range find(run(t, c.p), "enforcement") {
			if strings.Contains(l.Detail, "secrets") {
				lines = append(lines, l)
			}
		}
		if len(lines) != 1 || lines[0].Level != c.level || !strings.HasSuffix(lines[0].Detail, c.says) {
			t.Errorf("%s: %+v, want %s %q", name, lines, c.level, c.says)
		}
	}
}

func TestEnforcementSecretReferences(t *testing.T) {
	p := fakes(t, map[string]string{secrets.RefsVariable: "A=s/a,B=s/b"})
	cs := run(t, p)
	if got := level(t, cs, "2 secrets"); got != OK {
		t.Errorf("level = %s", got)
	}

	cs = run(t, fakes(t, map[string]string{secrets.RefsVariable: "broken"}))
	if got := level(t, cs, "not NAME"); got != Fail {
		t.Errorf("level = %s", got)
	}

	p = fakes(t, map[string]string{secrets.RefsVariable: "A=s/a"})
	found := p.LookPath
	p.LookPath = func(name string) (string, error) {
		if name == secrets.ToolName {
			return "", exec.ErrNotFound
		}
		return found(name)
	}
	if got := level(t, run(t, p), secrets.ToolName); got != Fail {
		t.Errorf("level = %s", got)
	}
}

// People paste this report into issues.
func TestEnforcementDoesNotShowAKeyInPlaceOfAReference(t *testing.T) {
	for _, refs := range []string{"API_KEY=sk-made-up", "API_KEY=sk-made/up", "sk-made-up", "API-KEY=sk-made-up"} {
		for _, c := range run(t, fakes(t, map[string]string{secrets.RefsVariable: refs})) {
			if strings.Contains(fmt.Sprintf("%+v", c), "made") {
				t.Errorf("%s: %+v", refs, c)
			}
		}
	}
}

// The report looks for the program that is asked for the secrets, not for another one
// with its name.
func TestEnforcementLooksForTheToolThatIsUsed(t *testing.T) {
	want := map[string]string{"darwin": "/usr/bin/security", "linux": "secret-tool"}[runtime.GOOS]
	p := fakes(t, map[string]string{secrets.RefsVariable: "A=s/a"})
	p.LookPath = func(name string) (string, error) {
		if name == want {
			return "", exec.ErrNotFound
		}
		return "/elsewhere/" + filepath.Base(name), nil
	}
	if got := level(t, run(t, p), want+" not found"); got != Fail {
		t.Errorf("level = %s", got)
	}
}

func TestEnforcementRefusesAnUnknownProfile(t *testing.T) {
	cs := run(t, withPolicy(fakes(t, nil), "open"))
	if got := level(t, cs, `unknown profile "open"`); got != Fail || !Failed(cs) {
		t.Errorf("level = %s", got)
	}
}

func TestConfiguredProfileReadsTheProjectFile(t *testing.T) {
	repo := t.TempDir()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	if err := os.WriteFile(filepath.Join(repo, "herdsman.config.toml"), []byte("[schema]\nversion = \"1.0.0\"\n[policy]\nprofile = \"restricted\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	got, err := ConfiguredProfile(repo)()
	if err != nil || got != "restricted" {
		t.Fatalf("%q %v", got, err)
	}
	if err := os.WriteFile(filepath.Join(repo, "herdsman.config.toml"), []byte("[broken"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := ConfiguredProfile(repo)(); err == nil {
		t.Fatal("a broken file was accepted")
	}
}

func TestInactivePolicyKeysAreWarnedOf(t *testing.T) {
	repo := t.TempDir()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	path := filepath.Join(repo, "herdsman.config.toml")
	for text, want := range map[string]int{
		"[policy]\nprotected = [\"main\"]\n":      1,
		"[policy]\nprofile = \"trusted-local\"\n": 0,
		"[broken": 0,
		"[policy.budget]\ntokens = 5\nwall = \"1h\"": 1,
	} {
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
		p := fakes(t, nil)
		p.Inactive = ConfiguredInactive(repo)
		cs := run(t, p)
		got := find(cs, "inactive")
		if len(got) != want || Failed(cs) {
			t.Errorf("%q: want %d, got %+v", text, want, got)
		}
		if len(got) == 1 && (got[0].Level != Warn || !strings.HasPrefix(got[0].Detail, path+" sets policy.")) {
			t.Errorf("%q: %+v", text, got[0])
		}
	}
}

func TestConfiguredProfileReadsTheUsersOverrideForTheRepository(t *testing.T) {
	repo, home := t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "xdg"))
	for _, args := range [][]string{{"init", "-q"}, {"remote", "add", "origin", "https://github.com/acme/app.git"}} {
		cmd := exec.Command("git", args...)
		cmd.Dir = repo
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	user := config.UserDir(os.Environ())
	if err := os.MkdirAll(user, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(user, "config.toml"), []byte("[projects.\"github.com/acme/app\".policy]\nprofile = \"restricted\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := ConfiguredProfile(repo)(); err != nil || got != "restricted" {
		t.Fatalf("%q %v", got, err)
	}
}
