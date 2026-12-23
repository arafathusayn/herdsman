package repoconfig

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/arafathusayn/herdsman/sdk/config"
)

func write(t *testing.T, path, text string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

// home gives the test a user folder of its own and returns the user's file.
func home(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(dir, "xdg"))
	return filepath.Join(config.UserDir(os.Environ()), "config.toml")
}

func TestAdmitNamesTheStricterKeys(t *testing.T) {
	restricted := Limits{Profile: "restricted"}
	for name, c := range map[string]struct {
		stated, governing Limits
		keys              []string
	}{
		"nothing stated":               {Limits{}, restricted, nil},
		"the same":                     {Limits{Profile: "restricted", Deny: []string{"rm"}}, Limits{Profile: "restricted", Deny: []string{"rm", "git"}}, nil},
		"looser":                       {Limits{Profile: "trusted-local"}, restricted, nil},
		"restricted over none":         {restricted, Limits{}, []string{"policy.profile"}},
		"restricted over trusted":      {restricted, Limits{Profile: "trusted-local"}, []string{"policy.profile"}},
		"a command more denied":        {Limits{Deny: []string{"rm", "curl"}}, Limits{Deny: []string{"rm"}}, []string{"policy.deny"}},
		"no root named":                {Limits{}, Limits{Roots: []string{"/a"}}, nil},
		"fewer roots":                  {Limits{Roots: []string{"/a"}, NamesRoots: true}, Limits{Roots: []string{"/a", "/b"}, NamesRoots: true}, []string{"policy.roots"}},
		"no root granted":              {Limits{NamesRoots: true}, Limits{Roots: []string{"/a"}, NamesRoots: true}, []string{"policy.roots"}},
		"more roots":                   {Limits{Roots: []string{"/a", "/b"}, NamesRoots: true}, Limits{Roots: []string{"/a"}, NamesRoots: true}, nil},
		"a root where none is granted": {Limits{Roots: []string{"/a"}, NamesRoots: true}, Limits{}, nil},
		"several":                      {Limits{Profile: "restricted", Deny: []string{"rm"}}, Limits{}, []string{"policy.profile", "policy.deny"}},
	} {
		err := c.stated.Admit("strict.toml", c.governing)
		var stricter *StricterError
		if errors.As(err, &stricter) != (c.keys != nil) || (stricter != nil && !slices.Equal(stricter.Keys, c.keys)) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestAdmitFileReadsWhatTheFileStates(t *testing.T) {
	user := home(t)
	repo := filepath.Join(t.TempDir(), "app")
	for _, args := range [][]string{{"init", "-q", repo}, {"-C", repo, "remote", "add", "origin", "https://github.com/acme/app.git"}} {
		if out, err := exec.CommandContext(context.Background(), "git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	file := filepath.Join(t.TempDir(), "route.toml")
	for text, want := range map[string]string{
		"[launch]\ncommand = [\"codex\"]\n":                                     "",
		"[policy]\nlanding = \"exact\"\nmax_agents = 2\n":                       "",
		"[policy]\nprofile = \"trusted-local\"\n":                               "",
		"[policy]\nprofile = \"restricted\"\n":                                  "sets a stricter policy.profile",
		"[policy]\nroots = []\n":                                                "sets a stricter policy.roots",
		"[policy]\nprofile = \"restrictd\"\n":                                   `"restrictd"`,
		"[policy]\ndeny = [\" \"]\n":                                            "empty entry",
		"[projects.\"github.com/acme/app\".policy]\nprofile = \"restricted\"\n": "sets a stricter policy.profile",
		"[projects.\"github.com/acme/app\".policy]\nroots = []\n":               "sets a stricter policy.roots",
		"[projects.\"github.com/acme/app\".policy]\nprofile = \"restrictd\"\n":  `"restrictd"`,
		"[projects.\"github.com/acme/web\".policy]\nprofile = \"restricted\"\n": "",
		"[projects.\"GitHub.com/Acme/App\".policy]\nprofile = \"restricted\"\n": "sets a stricter policy.profile",
		"[projects.\"GitHub.com/Acme/App\".policy]\nroots = []\n":               "sets a stricter policy.roots",
		"[projects.\"GitHub.com/acme/app\".policy]\nprofile = \"trusted-local\"\n[projects.\"github.com/Acme/App\".policy]\nprofile = \"restricted\"\n": "names that differ only in case",
	} {
		err := AdmitFile(repo, write(t, file, text), Limits{Roots: []string{"/a"}, NamesRoots: true})
		if want == "" && err != nil || want != "" && (err == nil || !strings.Contains(err.Error(), want) || !strings.Contains(err.Error(), file)) {
			t.Errorf("%q: %v", text, err)
		}
	}
	if err := AdmitFile(repo, file+".gone", Limits{}); err == nil {
		t.Error("a file that is not there was admitted")
	}
	// The user's own file already governs the repository, override included.
	write(t, user, "[policy]\nprofile = \"restricted\"\n[projects.\"github.com/acme/app\".policy]\nprofile = \"trusted-local\"\n")
	if err := AdmitFile(repo, user, Limits{Profile: "trusted-local"}); err != nil {
		t.Errorf("the user's own file: %v", err)
	}
}

func TestAdmitEnvironmentReadsThePolicyLaidOverTheFiles(t *testing.T) {
	user := home(t)
	repo := t.TempDir()
	strict := write(t, filepath.Join(t.TempDir(), "strict.toml"), "[policy]\nprofile = \"restricted\"\n")
	base := []string{"HOME=" + os.Getenv("HOME"), "XDG_CONFIG_HOME=" + os.Getenv("XDG_CONFIG_HOME")}
	for name, c := range map[string]struct {
		entry, configPath string
		governing         Limits
		asked             bool
		want              string
	}{
		"nothing":            {entry: "HERDSMAN_CONFIG="},
		"another section":    {entry: "HERDSMAN_BRANCH__NAME=x"},
		"a profile":          {entry: "HERDSMAN_POLICY__PROFILE=restricted", asked: true, want: "policy.profile"},
		"the same profile":   {entry: "HERDSMAN_POLICY__PROFILE=restricted", governing: Limits{Profile: "restricted"}, asked: true},
		"a looser profile":   {entry: "HERDSMAN_POLICY__PROFILE=trusted-local", governing: Limits{Profile: "restricted"}, asked: true},
		"a bad profile":      {entry: "HERDSMAN_POLICY__PROFILE=restrictd", want: `"restrictd"`},
		"an inactive key":    {entry: "HERDSMAN_POLICY__LANDING=exact", asked: true},
		"another file":       {entry: "HERDSMAN_CONFIG=" + strict, asked: true, want: "policy.profile"},
		"a file named by -c": {entry: "HERDSMAN_CONFIG=" + strict, configPath: write(t, filepath.Join(t.TempDir(), "route.toml"), "")},
	} {
		asked := false
		err := AdmitEnvironment(config.Options{RepoRoot: repo, ConfigPath: c.configPath, Environ: append(slices.Clone(base), c.entry)}, func() (Limits, error) {
			asked = true
			return c.governing, nil
		})
		if asked != c.asked || c.want == "" && err != nil || c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)) {
			t.Errorf("%s: asked %v, %v", name, asked, err)
		}
	}
	// What the user's file states is governing already.
	write(t, user, "[policy]\ndeny = [\"rm\"]\n")
	err := AdmitEnvironment(config.Options{RepoRoot: repo, Environ: append(slices.Clone(base), "HERDSMAN_POLICY__MAX_AGENTS=2")}, func() (Limits, error) {
		return Limits{Deny: []string{"rm"}}, nil
	})
	if err != nil {
		t.Error(err)
	}
}
