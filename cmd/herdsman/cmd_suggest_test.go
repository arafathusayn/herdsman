package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func suggestHome(t *testing.T) (dir string) {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(root, "config"))
	t.Setenv("XDG_CACHE_HOME", filepath.Join(root, "cache"))
	t.Setenv("HOME", filepath.Join(root, "home"))
	dir = filepath.Join(root, "work")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Chdir(dir)
	return dir
}

func writeInstallable(t *testing.T) {
	t.Helper()
	folder := filepath.Join(os.Getenv("XDG_CONFIG_HOME"), "herdsman", "suggest")
	if err := os.MkdirAll(folder, 0o755); err != nil {
		t.Fatal(err)
	}
	text := "---\nid: installable\nkind: tip\ntitle: Installable thing\ntags: [one]\nsince: 1.0.0\ninstall:\n  command: \"echo ran > made.txt\"\n  touches: [made.txt]\n---\nBody.\n"
	if err := os.WriteFile(filepath.Join(folder, "installable.md"), []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

func runSuggest(t *testing.T, stdin string, args ...string) (string, string, int) {
	t.Helper()
	var out, errOut bytes.Buffer
	code := commands["suggest"].run(args, strings.NewReader(stdin), &out, &errOut)
	return out.String(), errOut.String(), code
}

func withTerminal(t *testing.T, value bool) {
	t.Helper()
	previous := suggestIsTerminal
	suggestIsTerminal = func(any) bool { return value }
	t.Cleanup(func() { suggestIsTerminal = previous })
}

func TestApplyRunRefusesWithoutATerminal(t *testing.T) {
	dir := suggestHome(t)
	writeInstallable(t)
	_, errOut, code := runSuggest(t, "yes\n", "apply", "installable", "--run")
	if code != 1 || !strings.Contains(errOut, "terminal") {
		t.Fatalf("code = %d, stderr = %s", code, errOut)
	}
	if _, err := os.Stat(filepath.Join(dir, "made.txt")); err == nil {
		t.Fatal("the recipe ran without a terminal")
	}
}

func TestApplyRunAsksOnATerminal(t *testing.T) {
	dir := suggestHome(t)
	writeInstallable(t)
	withTerminal(t, true)
	out, errOut, code := runSuggest(t, "yes\n", "apply", "installable", "--run")
	if code != 0 || !strings.Contains(out, "sha256:") {
		t.Fatalf("code = %d, out = %s, stderr = %s", code, out, errOut)
	}
	if _, err := os.Stat(filepath.Join(dir, "made.txt")); err != nil {
		t.Fatal(err)
	}
	if _, _, code := runSuggest(t, "no\n", "apply", "absent", "--run"); code != 1 {
		t.Fatalf("code = %d", code)
	}
}

func TestApplyPrintsTheRecipeForAnyone(t *testing.T) {
	suggestHome(t)
	writeInstallable(t)
	out, _, code := runSuggest(t, "", "apply", "installable")
	for _, want := range []string{"echo ran > made.txt", "made.txt", "sha256:", "needs approval"} {
		if code != 0 || !strings.Contains(out, want) {
			t.Fatalf("code = %d, want %q in %s", code, want, out)
		}
	}
	out, _, code = runSuggest(t, "", "apply", "installable", "--json")
	var plan struct {
		Recipe struct {
			Checksum string `json:"checksum"`
		} `json:"recipe"`
	}
	if code != 0 || json.Unmarshal([]byte(out), &plan) != nil || plan.Recipe.Checksum == "" {
		t.Fatalf("code = %d, out = %s", code, out)
	}
	if _, errOut, code := runSuggest(t, "", "apply", "installable", "--run", "--json"); code != 2 || errOut == "" {
		t.Fatalf("--run with --json: code = %d", code)
	}
	if _, _, code := runSuggest(t, "", "apply"); code != 2 {
		t.Fatalf("no id: code = %d", code)
	}
	if _, _, code := runSuggest(t, "", "apply", "absent"); code != 1 {
		t.Fatalf("unknown id: code = %d", code)
	}
}

func TestSuggestJSONCarriesTheReasons(t *testing.T) {
	suggestHome(t)
	out, _, code := runSuggest(t, "", "herdsman", "--json")
	var result struct {
		Items []struct {
			Reasons []struct {
				Code string `json:"code"`
			} `json:"reasons"`
		} `json:"items"`
	}
	if code != 0 {
		t.Fatalf("code = %d", code)
	}
	if err := json.Unmarshal([]byte(out), &result); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	if len(result.Items) == 0 || len(result.Items[0].Reasons) == 0 || result.Items[0].Reasons[0].Code == "" {
		t.Fatalf("no reasons: %s", out)
	}
}

func TestSuggestTextListsEntries(t *testing.T) {
	suggestHome(t)
	writeInstallable(t)
	out, _, code := runSuggest(t, "", "installable", "--kind", "tip", "--tag", "one", "--for", "claude")
	if code != 0 || !strings.Contains(out, "installable") || !strings.Contains(out, "Installable thing") || !strings.Contains(out, "user") {
		t.Fatalf("code = %d, out = %s", code, out)
	}
	out, _, code = runSuggest(t, "", "nothing-matches-this-text-at-all")
	if code != 0 || !strings.Contains(out, "no suggestions") {
		t.Fatalf("code = %d, out = %s", code, out)
	}
	if _, _, code := runSuggest(t, "", "--nope"); code != 2 {
		t.Fatalf("bad flag: code = %d", code)
	}
}

func TestRecommendIsTheSameCommand(t *testing.T) {
	suggestHome(t)
	var out, errOut bytes.Buffer
	code := commands["recommend"].run([]string{"herdsman", "--json"}, strings.NewReader(""), &out, &errOut)
	if code != 0 || !strings.Contains(out.String(), `"reasons"`) {
		t.Fatalf("code = %d, out = %s, stderr = %s", code, out.String(), errOut.String())
	}
}

func TestShowPrintsTheEntry(t *testing.T) {
	suggestHome(t)
	writeInstallable(t)
	out, _, code := runSuggest(t, "", "show", "installable")
	for _, want := range []string{"Installable thing", "Body.", "user"} {
		if code != 0 || !strings.Contains(out, want) {
			t.Fatalf("code = %d, want %q in %s", code, want, out)
		}
	}
	out, _, code = runSuggest(t, "", "show", "installable", "--json")
	if code != 0 || !strings.Contains(out, `"source"`) {
		t.Fatalf("code = %d, out = %s", code, out)
	}
	if _, _, code := runSuggest(t, "", "show"); code != 2 {
		t.Fatalf("no id: code = %d", code)
	}
	if _, _, code := runSuggest(t, "", "show", "absent"); code != 1 {
		t.Fatalf("unknown: code = %d", code)
	}
}

func TestAddWritesFromABodyFile(t *testing.T) {
	dir := suggestHome(t)
	body := filepath.Join(dir, "body.md")
	if err := os.WriteFile(body, []byte("Written body.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	out, errOut, code := runSuggest(t, "", "add", "--title", "Added thing", "--tag", "one", "--tag", "two", "--body-file", body)
	if code != 0 || !strings.Contains(out, "added-thing") {
		t.Fatalf("code = %d, out = %s, stderr = %s", code, out, errOut)
	}
	shown, _, _ := runSuggest(t, "", "show", "added-thing")
	if !strings.Contains(shown, "Written body.") {
		t.Fatalf("show: %s", shown)
	}
	out, _, code = runSuggest(t, "", "add", "--title", "Second", "--tag", "one", "--body-file", body, "--json")
	if code != 0 || !strings.Contains(out, `"path"`) {
		t.Fatalf("code = %d, out = %s", code, out)
	}
	if _, _, code := runSuggest(t, "", "add", "--title", "Third", "--tag", "one", "--body-file", filepath.Join(dir, "absent")); code != 1 {
		t.Fatalf("absent body: code = %d", code)
	}
	if _, _, code := runSuggest(t, "", "add", "extra", "--title", "t"); code != 2 {
		t.Fatalf("extra argument: code = %d", code)
	}
	if _, _, code := runSuggest(t, "", "add", "--title", "No context", "--tag", "one", "--body-file", body, "--project"); code != 1 {
		t.Fatalf("no context repo: code = %d", code)
	}
}

// The daemon leaves out the settings for a repository without a name, and the
// list says so.
func TestSourceListWarnsOfWhatWasLeftOut(t *testing.T) {
	suggestHome(t)
	const answer = `{"sources":[],"problems":[{"source":{"kind":"user","name":"user"},"file":"/u/config.toml","error":"git gives no name"}]}`
	withSuggestCall(t, func(string) ([]byte, error) { return []byte(answer), nil })
	out, errOut, code := runSuggest(t, "", "source", "list")
	if code != 0 || out != "no remote sources\n" || !strings.HasPrefix(errOut, "herdsman: warning: ") || !strings.HasSuffix(errOut, `"/u/config.toml": "git gives no name"`+"\n") {
		t.Fatalf("code = %d, out = %s, err = %s", code, out, errOut)
	}
	out, errOut, code = runSuggest(t, "", "source", "list", "--json")
	if code != 0 || out != answer+"\n" || errOut != "" {
		t.Fatalf("code = %d, out = %s, err = %s", code, out, errOut)
	}
}

func TestSourceCommandsCheckTheirArguments(t *testing.T) {
	suggestHome(t)
	out, _, code := runSuggest(t, "", "source", "list")
	if code != 0 || !strings.Contains(out, "no remote sources") {
		t.Fatalf("code = %d, out = %s", code, out)
	}
	out, _, code = runSuggest(t, "", "source", "list", "--json")
	if code != 0 || !strings.Contains(out, `"sources"`) {
		t.Fatalf("code = %d, out = %s", code, out)
	}
	for _, args := range [][]string{{"source"}, {"source", "nope"}, {"source", "add"}, {"source", "remove"}, {"source", "update"}, {"source", "list", "extra"}} {
		if _, _, code := runSuggest(t, "", args...); code != 2 {
			t.Errorf("%v: code = %d", args, code)
		}
	}
	for _, args := range [][]string{{"source", "remove", "https://example.com/none"}, {"source", "update", "https://example.com/none"}} {
		if _, _, code := runSuggest(t, "", args...); code != 1 {
			t.Errorf("%v: code = %d", args, code)
		}
	}
}

func remoteCatalog(t *testing.T) (url string, commit func(id string) string) {
	t.Helper()
	dir := t.TempDir()
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@t"}, args...)...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git("init", "-q", "-b", "main")
	return "file://" + dir, func(id string) string {
		folder := filepath.Join(dir, "herdsman-suggest")
		if err := os.MkdirAll(folder, 0o755); err != nil {
			t.Fatal(err)
		}
		text := "---\nid: " + id + "\nkind: tip\ntitle: Remote " + id + "\ntags: [one]\nsince: 1.0.0\n---\nFrom afar.\n"
		if err := os.WriteFile(filepath.Join(folder, id+".md"), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
		git("add", ".")
		git("commit", "-q", "-m", "entry")
		return git("rev-parse", "HEAD")
	}
}

func TestSourceUpdateShowsTheDiffBeforeMovingThePin(t *testing.T) {
	suggestHome(t)
	url, commit := remoteCatalog(t)
	first := commit("remote-one")
	out, errOut, code := runSuggest(t, "", "source", "add", url)
	if code != 0 || !strings.Contains(out, first) {
		t.Fatalf("add: code = %d, out = %s, stderr = %s", code, out, errOut)
	}
	listed := func() string {
		out, _, _ := runSuggest(t, "", "source", "list")
		return out
	}
	if !strings.Contains(listed(), first) {
		t.Fatalf("list: %s", listed())
	}

	second := commit("remote-two")
	out, errOut, code = runSuggest(t, "", "source", "update", url)
	if code != 0 || !strings.Contains(out, "added remote-two") || !strings.Contains(errOut, "did not move") || !strings.Contains(listed(), first) {
		t.Fatalf("update without a terminal: code = %d, out = %s, stderr = %s", code, out, errOut)
	}
	out, _, code = runSuggest(t, "", "source", "update", url, "--json")
	if code != 0 || !strings.Contains(out, `"changes"`) || !strings.Contains(listed(), first) {
		t.Fatalf("update --json: code = %d, out = %s", code, out)
	}
	withTerminal(t, true)
	if _, _, code = runSuggest(t, "no\n", "source", "update", url); code != 0 || !strings.Contains(listed(), first) {
		t.Fatalf("declined: code = %d, list = %s", code, listed())
	}
	out, _, code = runSuggest(t, "yes\n", "source", "update", url)
	if code != 0 || !strings.Contains(out, "moved to "+second) || !strings.Contains(listed(), second) {
		t.Fatalf("accepted: code = %d, out = %s", code, out)
	}
	out, _, code = runSuggest(t, "", "source", "update", url)
	if code != 0 || !strings.Contains(out, "already at") {
		t.Fatalf("current: code = %d, out = %s", code, out)
	}
	third := commit("remote-three")
	if _, _, code = runSuggest(t, "", "source", "update", url, "--yes"); code != 0 || !strings.Contains(listed(), third) {
		t.Fatalf("--yes: code = %d, list = %s", code, listed())
	}
	if out, _, code = runSuggest(t, "", "source", "remove", url); code != 0 || !strings.Contains(out, "removed") {
		t.Fatalf("remove: code = %d, out = %s", code, out)
	}
	if _, errOut, code = runSuggest(t, "", "source", "add", "file:///no/such/repo"); code != 1 || errOut == "" {
		t.Fatalf("bad add: code = %d", code)
	}
}

func TestSearchWarnsAboutABadEntry(t *testing.T) {
	suggestHome(t)
	folder := filepath.Join(os.Getenv("XDG_CONFIG_HOME"), "herdsman", "suggest")
	if err := os.MkdirAll(folder, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(folder, "broken.md"), []byte("no front matter"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, errOut, code := runSuggest(t, "", "herdsman")
	if code != 0 || !strings.Contains(errOut, "broken.md") {
		t.Fatalf("code = %d, stderr = %s", code, errOut)
	}
}

func TestShowPrintsTheLinks(t *testing.T) {
	dir := suggestHome(t)
	body := filepath.Join(dir, "body.md")
	if err := os.WriteFile(body, []byte("Text.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, errOut, code := runSuggest(t, "", "add", "--title", "Linked", "--tag", "one", "--url", "https://example.com/page", "--body-file", body); code != 0 {
		t.Fatalf("code = %d, stderr = %s", code, errOut)
	}
	out, _, code := runSuggest(t, "", "show", "linked")
	if code != 0 || !strings.Contains(out, "link: https://example.com/page") {
		t.Fatalf("code = %d, out = %s", code, out)
	}
}

func TestApplyRunRefusesACharacterDeviceThatIsNoTerminal(t *testing.T) {
	dir := suggestHome(t)
	writeInstallable(t)
	made := filepath.Join(dir, "made.txt")

	previous := suggestIsTerminal
	suggestIsTerminal = func(any) bool { return true }
	_, errOut, code := runSuggest(t, "yes\n", "apply", "installable", "--run")
	suggestIsTerminal = previous
	if code != 0 {
		t.Fatalf("approving: code = %d, stderr = %s", code, errOut)
	}
	if err := os.Remove(made); err != nil {
		t.Fatal(err)
	}

	zero, err := os.Open("/dev/zero")
	if err != nil {
		t.Fatal(err)
	}
	defer zero.Close()
	var out, stderr bytes.Buffer
	if code := commands["suggest"].run([]string{"apply", "installable", "--run"}, zero, &out, &stderr); code != 1 || !strings.Contains(stderr.String(), "terminal") {
		t.Fatalf("code = %d, stderr = %s", code, stderr.String())
	}
	if _, err := os.Stat(made); err == nil {
		t.Fatal("an approved recipe ran from a device that is not a terminal")
	}
}

// withSuggestCall replaces the service behind the verbs.
func withSuggestCall(t *testing.T, call func(method string) ([]byte, error)) {
	t.Helper()
	previous := suggestCall
	suggestCall = func(_ context.Context, method string, _ []byte) ([]byte, error) { return call(method) }
	t.Cleanup(func() { suggestCall = previous })
}

func TestCallSuggestReportsWhatItCannotEncodeOrDecode(t *testing.T) {
	if _, err := callSuggest("Search", make(chan int), nil); err == nil {
		t.Fatal("a request that cannot be encoded must fail")
	}
	withSuggestCall(t, func(string) ([]byte, error) { return []byte("not json"), nil })
	var result struct{}
	if _, err := callSuggest("Search", struct{}{}, &result); err == nil {
		t.Fatal("an answer that cannot be decoded must fail")
	}
}

func TestSuggestSourceNamesARemoteByCommit(t *testing.T) {
	got := suggestSource{Kind: "remote", Name: "https://example.com/a", Commit: "abc"}.String()
	if got != "remote https://example.com/a@abc" {
		t.Fatalf("got %q", got)
	}
}

func TestSuggestVerbsRefuseUnknownFlags(t *testing.T) {
	suggestHome(t)
	for _, args := range [][]string{{"--nope"}, {"show", "--nope"}, {"add", "--nope"}, {"apply", "--nope"}, {"source", "list", "--nope"}} {
		if _, _, code := runSuggest(t, "", args...); code != 2 {
			t.Errorf("%v: code = %d, want 2", args, code)
		}
	}
}

func TestSuggestVerbsReportAWorkingFolderThatIsGone(t *testing.T) {
	dir := suggestHome(t)
	body := filepath.Join(filepath.Dir(dir), "body.md")
	if err := os.WriteFile(body, []byte("Body.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(dir); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"anything"}, {"show", "x"}, {"add", "--title", "T", "--tag", "t", "--body-file", body}, {"apply", "x"}} {
		if _, _, code := runSuggest(t, "", args...); code != 1 {
			t.Errorf("%v: code = %d, want 1", args, code)
		}
	}
}

func TestSuggestVerbsReportARefusedCall(t *testing.T) {
	suggestHome(t)
	withSuggestCall(t, func(string) ([]byte, error) { return nil, errors.New("refused") })
	for _, args := range [][]string{{"anything"}, {"source", "list"}} {
		if _, errOut, code := runSuggest(t, "", args...); code != 1 || !strings.Contains(errOut, "refused") {
			t.Errorf("%v: code = %d, stderr = %s", args, code, errOut)
		}
	}
}

func TestApplyShowsAnApprovedRecipe(t *testing.T) {
	suggestHome(t)
	withSuggestCall(t, func(string) ([]byte, error) { return []byte(`{"recipe":{"id":"x"},"approved":true}`), nil })
	if out, _, code := runSuggest(t, "", "apply", "x"); code != 0 || !strings.Contains(out, "(approved)") {
		t.Fatalf("code = %d, out = %s", code, out)
	}
}

func TestSourceAddPrintsJSON(t *testing.T) {
	suggestHome(t)
	withSuggestCall(t, func(string) ([]byte, error) { return []byte(`{"pin":{}}`), nil })
	if out, _, code := runSuggest(t, "", "source", "add", "https://example.com/a", "--json"); code != 0 || strings.TrimSpace(out) != `{"pin":{}}` {
		t.Fatalf("code = %d, out = %s", code, out)
	}
}

func TestSourceUpdateJSONSaysWhetherThePinMoved(t *testing.T) {
	for name, test := range map[string]struct {
		to       string
		args     []string
		refusal  error
		code     int
		moved    bool
		warnings []string
	}{
		"not asked for": {"b", nil, nil, 0, false, []string{"the pin did not move; it stays at a"}},
		"moved":         {"b", []string{"--yes"}, nil, 0, true, []string{}},
		"refused":       {"b", []string{"--yes"}, errors.New("moved meanwhile"), 1, false, []string{"moved meanwhile"}},
		"already there": {"a", []string{"--yes"}, nil, 0, false, []string{}},
	} {
		t.Run(name, func(t *testing.T) {
			suggestHome(t)
			withSuggestCall(t, func(method string) ([]byte, error) {
				if method == "SourcePin" {
					return []byte(`{}`), test.refusal
				}
				return []byte(`{"from":{"commit":"a"},"to":{"commit":"` + test.to + `"},"changes":[{"id":"x","action":"added","diff":"<b>"}]}`), nil
			})
			out, errOut, code := runSuggest(t, "", append([]string{"source", "update", "https://example.com/a", "--json"}, test.args...)...)
			var got struct {
				To       suggestPin       `json:"to"`
				Changes  []map[string]any `json:"changes"`
				Moved    *bool            `json:"moved"`
				Warnings []string         `json:"warnings"`
			}
			if err := json.Unmarshal([]byte(out), &got); err != nil || code != test.code || got.Moved == nil || *got.Moved != test.moved || got.Warnings == nil || !slices.Equal(got.Warnings, test.warnings) {
				t.Fatalf("code = %d, out = %s, %v", code, out, err)
			}
			if got.To.Commit != test.to || len(got.Changes) != 1 || got.Changes[0]["diff"] != "<b>" {
				t.Errorf("the preview changed: %s", out)
			}
			for _, warning := range test.warnings {
				if strings.Count(errOut, "herdsman: "+warning+"\n") != 1 {
					t.Errorf("stderr = %s", errOut)
				}
			}
		})
	}
}

func TestSourceUpdateReportsARefusedMove(t *testing.T) {
	suggestHome(t)
	withSuggestCall(t, func(method string) ([]byte, error) {
		if method == "SourcePin" {
			return nil, errors.New("moved meanwhile")
		}
		return []byte(`{"from":{"commit":"a"},"to":{"commit":"b"}}`), nil
	})
	if _, errOut, code := runSuggest(t, "", "source", "update", "https://example.com/a", "--yes"); code != 1 || !strings.Contains(errOut, "moved meanwhile") {
		t.Fatalf("code = %d, stderr = %s", code, errOut)
	}
}
