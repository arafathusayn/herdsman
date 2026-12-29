package config

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"google.golang.org/protobuf/proto"
)

const wholeUsage = `
[usage]
enabled = true
sandbox_programs = ["box"]
receiver_port = 15000

[usage.orgs.turkey-farm]
endpoints = ["https://collector.example.com", "https://second.example.com/otlp"]
services = ["claude", "codex", "antigravity"]
company_accounts = ["claude:org-1", "claude:org-2"]
issuer = "http://127.0.0.1:5556/dex"
client_id = "herdsman"
notice_url = "https://intranet.example.com/notice"

[usage.orgs.turkey-farm.required_claims]
hd = "example.com"

[usage.orgs.other]
endpoints = ["https://other.example"]
`

// usageLines is each key of [usage] alone, as a file sets it.
var usageLines = map[string]string{
	"usage.enabled":                   "[usage]\nenabled = false\n",
	"usage.sandbox_programs":          "[usage]\nsandbox_programs = [\"x\"]\n",
	"usage.receiver_port":             "[usage]\nreceiver_port = 2000\n",
	"usage.orgs.a.endpoints":          "[usage.orgs.a]\nendpoints = [\"https://a.example\"]\n",
	"usage.orgs.a.services":           "[usage.orgs.a]\nservices = []\n",
	"usage.orgs.a.company_accounts":   "[usage.orgs.a]\ncompany_accounts = [\"claude:x\"]\n",
	"usage.orgs.a.issuer":             "[usage.orgs.a]\nissuer = \"https://a.example\"\n",
	"usage.orgs.a.client_id":          "[usage.orgs.a]\nclient_id = \"x\"\n",
	"usage.orgs.a.notice_url":         "[usage.orgs.a]\nnotice_url = \"https://a.example\"\n",
	"usage.orgs.a.required_claims.hd": "[usage.orgs.a.required_claims]\nhd = \"a.example\"\n",
}

func TestUsageCountsInTheUsersOwnFile(t *testing.T) {
	opts := isolated(t)
	writeFile(t, filepath.Join(opts.UserDir, "config.toml"), wholeUsage)
	named := isolated(t)
	named.ConfigPath = writeFile(t, filepath.Join(t.TempDir(), "usage.toml"), wholeUsage)
	byVariable := isolated(t)
	byVariable.Environ = []string{"HERDSMAN_CONFIG=" + named.ConfigPath}
	for name, opts := range map[string]Options{"user file": opts, "named with -c": named, "named with HERDSMAN_CONFIG": byVariable} {
		got, err := Load(opts)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		u := got.Config.GetUsage()
		org := u.GetOrgs()["turkey-farm"]
		if !u.GetEnabled() || len(u.GetOrgs()) != 2 || len(org.GetEndpoints()) != 2 || len(org.GetServices()) != 3 || len(org.GetCompanyAccounts()) != 2 || u.GetReceiverPort() != 15000 || org.GetRequiredClaims()["hd"] != "example.com" {
			t.Errorf("%s: %v", name, u)
		}
	}
}

// Whoever can change a repository must not learn who clones it.
func TestUsageIsRefusedFromEverywhereElse(t *testing.T) {
	for key, text := range usageLines {
		checkout := t.TempDir()
		if err := os.Mkdir(filepath.Join(checkout, ".git"), 0o755); err != nil {
			t.Fatal(err)
		}
		inRepo := writeFile(t, filepath.Join(checkout, "herdsman.config.toml"), text)
		below := writeFile(t, filepath.Join(checkout, "a", "b", "mine.toml"), text)
		link := filepath.Join(t.TempDir(), "link.toml")
		if err := os.Symlink(below, link); err != nil {
			t.Fatal(err)
		}
		beside := t.TempDir()
		writeFile(t, filepath.Join(beside, "herdsman.config.toml"), text)
		projects := "[projects.repo.usage" + strings.TrimPrefix(text, "[usage")
		for name, change := range map[string]func(*Options){
			"found in a repository":     func(o *Options) { o.RepoRoot = checkout },
			"named in a repository":     func(o *Options) { o.ConfigPath = inRepo },
			"named below a repository":  func(o *Options) { o.ConfigPath = below },
			"named by a variable":       func(o *Options) { o.Environ = []string{"HERDSMAN_CONFIG=" + below} },
			"a link into a repository":  func(o *Options) { o.ConfigPath = link },
			"found beside a repository": func(o *Options) { o.RepoRoot = filepath.Join(beside, "repo") },
			"the user's in a repository": func(o *Options) {
				o.UserDir = filepath.Dir(writeFile(t, filepath.Join(checkout, "u", "config.toml"), text))
			},
			"for one repository": func(o *Options) {
				writeFile(t, filepath.Join(o.UserDir, "config.toml"), projects)
				o.ProjectKey = "repo"
			},
			"for a repository not in use": func(o *Options) { writeFile(t, filepath.Join(o.UserDir, "config.toml"), projects) },
		} {
			opts := isolated(t)
			change(&opts)
			if _, err := Load(opts); err == nil || !strings.Contains(err.Error(), key+" cannot be set") {
				t.Errorf("%s, %s: %v", key, name, err)
			}
		}
	}
}

func TestUsageIsRefusedFromVariablesAndFlags(t *testing.T) {
	opts := isolated(t)
	writeFile(t, filepath.Join(opts.UserDir, "config.toml"), wholeUsage)
	withVariable, withFlag := opts, opts
	withVariable.Environ = []string{"HERDSMAN_USAGE__ORGS__A__ISSUER=https://other.example"}
	withFlag.Flags = map[string]string{"usage.orgs.a.issuer": "https://other.example"}
	for name, opts := range map[string]Options{"variable": withVariable, "flag": withFlag} {
		if _, err := Load(opts); err == nil || !strings.Contains(strings.ToLower(err.Error()), "usage.orgs.a.issuer") {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// The key is refused before anybody reads its value, so no error can have it.
func TestUsageIsRefusedBeforeItsValueIsRead(t *testing.T) {
	for _, key := range []string{"enabled", "receiver_port", "orgs.a.required_claims.email"} {
		opts := isolated(t)
		withVariable, withFlag := opts, opts
		withVariable.Environ = []string{"HERDSMAN_USAGE__" + strings.ToUpper(strings.ReplaceAll(key, ".", "__")) + "=hunter2"}
		withFlag.Flags = map[string]string{"usage." + key: "hunter2"}
		for name, opts := range map[string]Options{"variable": withVariable, "flag": withFlag} {
			if _, err := Load(opts); err == nil || !strings.Contains(err.Error(), "the environment and flags cannot set it; [usage] counts only") || strings.Contains(err.Error(), "hunter2") {
				t.Errorf("%s, %s: %v", key, name, err)
			}
		}
	}
}

// A safe error says where the mistake is and a reason that is known. A value, a key that is
// not one of ours and everything of a repository's file stay out of it.
func TestASafeErrorHasNoTextOfAFile(t *testing.T) {
	const other = "herdsman config show says which"
	own := func(text string) func(*testing.T, *Options) {
		return func(t *testing.T, o *Options) { writeFile(t, filepath.Join(o.UserDir, "config.toml"), text) }
	}
	beside := func(text string) func(*testing.T, *Options) {
		return func(t *testing.T, o *Options) {
			o.RepoRoot = filepath.Join(t.TempDir(), "repo")
			writeFile(t, filepath.Join(filepath.Dir(o.RepoRoot), "herdsman.config.toml"), text)
		}
	}
	repository := func(text string) func(*testing.T, *Options) {
		return func(t *testing.T, o *Options) {
			o.RepoRoot = t.TempDir()
			writeFile(t, filepath.Join(o.RepoRoot, ".git", "HEAD"), "")
			writeFile(t, filepath.Join(o.RepoRoot, "herdsman.config.toml"), text)
		}
	}
	env := func(pair string) func(*testing.T, *Options) {
		return func(_ *testing.T, o *Options) { o.Environ = append(o.Environ, pair) }
	}
	for name, c := range map[string]struct {
		change func(*testing.T, *Options)
		file   string
		want   string
	}{
		"a type":              {own("[usage]\nenabled = \"HIDDEN@example.org\"\n"), "", "usage.enabled: expected true or false, found string"},
		"a table":             {own("usage = \"HIDDEN\"\n"), "config.toml", "usage: expected a table, found string"},
		"a port":              {own("[usage]\nreceiver_port = 77\n"), "config.toml", "usage.receiver_port: is not a port from 1024 to 65535"},
		"an address":          {own("[usage.orgs.acme]\nendpoints = [\"http://HIDDEN.example\"]\n"), "config.toml", "usage.orgs.acme.endpoints: entry 1 is not https"},
		"a secret":            {own("[usage.orgs.acme]\nclient_secret = \"HIDDEN\"\n"), "config.toml", "usage.orgs.acme: [usage] never holds a secret"},
		"a secret in a claim": {own("[usage.orgs.acme.required_claims]\n\"token-HIDDEN\" = \"x\"\n"), "config.toml", "usage.orgs.acme.required_claims: [usage] never holds a secret"},
		"a claim's name":      {own("[usage.orgs.acme.required_claims]\n\"HIDDEN@example.org\" = \"\"\n"), "config.toml", "usage.orgs.acme.required_claims: a claim needs a name and a value"},
		"a misspelling":       {own("[usage]\nenabeld = true\n"), "config.toml", "usage: there is a key that herdsman does not know (did you mean enabled?)"},
		"an unknown key":      {own("[usage]\n\"HIDDEN@example.org\" = true\n"), "config.toml", "usage: there is a key that herdsman does not know"},
		"an organisation":     {own("[usage.orgs.\"HIDDEN@example.org\"]\nissuer = \"https://a.example\"\n"), "config.toml", "usage.orgs: an organisation's name has at most 40"},
		"no TOML":             {own("[usage]\nHIDDEN\n"), "config.toml", "line 2, column"},
		"a version":           {own("[schema]\nversion = \"HIDDEN@example.org\"\n"), "config.toml", other},
		"a newer version":     {own("[schema]\nversion = \"999.0.0\"\n"), "config.toml", "schema.version: the file needs 999.0.0"},
		"a choice":            {own("[merge]\nstrategy = \"HIDDEN\"\n"), "", other},
		"a project's name":    {own("[projects.HIDDEN]\naliases = {}\n"), "config.toml", other},
		"a variable":          {env("HERDSMAN_USAGE__ENABLED=HIDDEN"), "", "usage.enabled: the environment and flags cannot set it"},
		"an unknown variable": {env("HERDSMAN_USAGE__HIDDEN=HIDDEN"), "", "the environment and flags cannot set [usage]"},
		"another variable":    {env("HERDSMAN_MERGE__VERIFY=HIDDEN"), "", other},
		"a file not there":    {env("HERDSMAN_CONFIG=/HIDDEN@example.org"), "", "the configuration file that was named is not there"},

		"of a repository, a version": {repository("[schema]\nversion = \"HIDDEN\"\n"), "herdsman.config.toml", other},
		"of it, a port":              {repository("[usage.orgs.hidden-text]\nendpoints = [\"HIDDEN\"]\n"), "herdsman.config.toml", other},
		"of it, a key":               {repository("[policy]\nHIDDEN = 1\n"), "herdsman.config.toml", other},
		"of it, a secret":            {repository("[usage.orgs.hidden-text]\napi_key = \"HIDDEN\"\n"), "herdsman.config.toml", "[usage] never holds a secret"},
		"of it, [usage]":             {repository("[usage.orgs.hidden-text]\nissuer = \"https://a.example\"\n"), "herdsman.config.toml", "[usage] cannot be set in this file"},
		"of it, no TOML":             {repository("HIDDEN\n"), "herdsman.config.toml", other},
		"found beside it":            {beside("[usage.orgs.hidden-text]\nendpoints = [\"HIDDEN\"]\n"), "herdsman.config.toml", other},
	} {
		opts := isolated(t)
		c.change(t, &opts)
		_, err := Load(opts)
		if err == nil {
			t.Errorf("%s: it loads", name)
			continue
		}
		got := SafeError(err)
		if !strings.Contains(got, c.want) || !strings.Contains(got, c.file) || strings.Contains(strings.ToLower(got), "hidden") {
			t.Errorf("%s: %q, want %q\n  from %v", name, got, c.want, err)
		}
	}
	if got := SafeError(errors.New("HIDDEN")); !strings.Contains(got, other) || strings.Contains(got, "HIDDEN") {
		t.Errorf("an error of somebody else: %q", got)
	}
}

func TestUsageRefusesWhatCannotWork(t *testing.T) {
	const planted = "hunter2"
	for text, want := range map[string]string{
		"endpont = \"https://a.example\"":                                          "did you mean",
		"client_secret = \"hunter2\"":                                              "herdsman auth login",
		"API-Key = \"hunter2\"":                                                    "herdsman auth login",
		"password = \"hunter2\"":                                                   "herdsman auth login",
		"required_claims = { access_token = \"hunter2\" }":                         "herdsman auth login",
		"required_claims = { hd = \"\" }":                                          "usage.orgs.a.required_claims.hd",
		"endpoints = [\"https://fine.example\", \"https://me:hunter2@a.example\"]": "herdsman auth login",
		"endpoints = [\"https://fine.example\", \"https://hunter2@a.example\"]":    "herdsman auth login",
		"endpoints = [\"https://fine.example\", \"https://a.example/?k=hunter2\"]": "usage.orgs.a.endpoints: entry 2",
		"endpoints = [\"https://fine.example\", \"https://a.example/#hunter2\"]":   "usage.orgs.a.endpoints: entry 2",
		"endpoints = [\"https://fine.example\", \"http://a.example/hunter2\"]":     "usage.orgs.a.endpoints: entry 2",
		"endpoints = [\"https://fine.example\", \"hunter2\"]":                      "usage.orgs.a.endpoints: entry 2",
		"endpoints = [\"https://fine.example\", \"https://[hunter2\"]":             "usage.orgs.a.endpoints: entry 2",
		"issuer = \"http://localhost.a.example\"":                                  "usage.orgs.a.issuer",
		"notice_url = \"http://127.0.0.1/hunter2\"":                                "usage.orgs.a.notice_url",
		"client_id = \"a hunter2\"":                                                "usage.orgs.a.client_id",
		"receiver_port = 1023":                                                     "usage.receiver_port",
		"receiver_port = 65536":                                                    "usage.receiver_port",
		"receiver_port = \"hunter2\"":                                              "usage.receiver_port",
		"services = [\"claude\", \"hunter2\"]":                                     "entry 2 is not one of",
		"company_accounts = [\"codex:hunter2\"]":                                   "entry 1 is not claude:",
		"company_accounts = [\"claude:\"]":                                         "no organisation id",
		"orgs.Acme.issuer = \"https://a.example\"":                                 "usage.orgs: an organisation's name",
		"orgs.\"a.b\".issuer = \"https://a.example\"":                              "usage.orgs: an organisation's name",
		"sandbox_programs = [\" \"]":                                               "usage.sandbox_programs",
	} {
		head := "[usage.orgs.a]\n"
		if strings.HasPrefix(text, "receiver") || strings.HasPrefix(text, "sandbox") || strings.HasPrefix(text, "orgs") {
			head = "[usage]\n"
		}
		opts := isolated(t)
		writeFile(t, filepath.Join(opts.UserDir, "config.toml"), head+text+"\n")
		_, err := Load(opts)
		if err == nil || !strings.Contains(err.Error(), want) || !strings.Contains(err.Error(), "usage.") {
			t.Errorf("%s: %v", text, err)
		} else if strings.Contains(err.Error(), planted) {
			t.Errorf("%s: the message shows the value: %v", text, err)
		}
	}
	// The way a person would try it on the command line.
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := SetFile(path, "usage.orgs.a.client_secret", planted); err == nil || !strings.Contains(err.Error(), "herdsman auth login") || strings.Contains(err.Error(), planted) {
		t.Errorf("config set: %v", err)
	}
	var strict *StrictError
	opts := isolated(t)
	writeFile(t, filepath.Join(opts.UserDir, "config.toml"), "[usage]\nenabeld = true\n")
	if _, err := Load(opts); !errors.As(err, &strict) {
		t.Errorf("an unknown key is no strict error: %v", err)
	}
}

// A file without the section means what it meant before.
func TestNoUsageSectionChangesNothing(t *testing.T) {
	opts := isolated(t)
	opts.RepoRoot = t.TempDir()
	if err := os.Mkdir(filepath.Join(opts.RepoRoot, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(opts.RepoRoot, "herdsman.config.toml"), "[branch]\nname = \"x\"\n")
	got, err := Load(opts)
	if err != nil || got.Config.Usage != nil {
		t.Fatalf("usage %v, %v", got, err)
	}
	for _, shown := range got.Show() {
		if strings.HasPrefix(shown.Key, "usage") {
			t.Errorf("shown: %v", shown)
		}
	}
	if data, err := proto.Marshal(got.Config); err != nil || bytes.Contains(data, []byte("14318")) {
		t.Errorf("%q, %v", data, err)
	}
}

// An edit that is accepted never leaves a file that cannot be loaded.
func TestAUsageEditIsRefusedWhereTheFileCouldNotSetIt(t *testing.T) {
	checkout := t.TempDir()
	if err := os.Mkdir(filepath.Join(checkout, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	const before = "[branch]\nname = \"example\"\n"
	path := writeFile(t, filepath.Join(checkout, "herdsman.config.toml"), before)
	if err := SetFile(path, "usage.receiver_port", "14318"); err == nil || !strings.Contains(err.Error(), "usage.receiver_port cannot be set here") {
		t.Errorf("set: %v", err)
	}
	if got, _ := os.ReadFile(path); string(got) != before {
		t.Errorf("the refused edit wrote %q", got)
	}

	// Someone who has the key there already gets a file that loads.
	writeFile(t, path, before+"[usage]\nreceiver_port = 14318\n")
	opts := isolated(t)
	opts.ConfigPath = path
	if _, err := Load(opts); err == nil {
		t.Error("the key counted in a checkout")
	}
	if removed, err := UnsetFile(path, "usage.receiver_port"); err != nil || !removed {
		t.Errorf("unset: %v %v", removed, err)
	}
	if _, err := Load(opts); err != nil {
		t.Errorf("after the key is gone: %v", err)
	}
}

func TestAUsageAddressIsOneThatCanBeReached(t *testing.T) {
	for address, want := range map[string]string{
		"https://collector.example:65536":            "port",
		"https://collector.example:0":                "port",
		"https://collector.example/otlp?region=east": "herdsman auth login",
		"https://collector.example:65535/otlp":       "",
	} {
		opts := isolated(t)
		writeFile(t, filepath.Join(opts.UserDir, "config.toml"), "[usage.orgs.a]\nendpoints = [\""+address+"\"]\n")
		_, err := Load(opts)
		if want == "" && err != nil || want != "" && (err == nil || !strings.Contains(err.Error(), want)) {
			t.Errorf("%s: %v", address, err)
		}
	}
}

// An account in two organisations would send each one the numbers of the other.
func TestACompanyAccountBelongsToOneOrganisation(t *testing.T) {
	const both = "[usage.orgs.a]\ncompany_accounts = [\"claude:planted\", \"claude:planted\"]\n[usage.orgs.b]\ncompany_accounts = [\"claude:own\"%s]\n"
	path := writeFile(t, filepath.Join(t.TempDir(), "config.toml"), strings.Replace(both, "%s", "", 1))
	refused := func(when string, err error) {
		t.Helper()
		if err == nil || !strings.Contains(err.Error(), "usage.orgs.a.company_accounts") || !strings.Contains(err.Error(), "usage.orgs.b.company_accounts") || strings.Contains(err.Error(), "planted") {
			t.Errorf("%s: %v", when, err)
		}
	}
	opts := isolated(t)
	opts.ConfigPath = path
	if _, err := Load(opts); err != nil {
		t.Fatalf("each has its own: %v", err)
	}
	before, _ := os.ReadFile(path)
	refused("an edit", EditAll(path, nil, nil, []KeyValue{{"usage.orgs.b.company_accounts", "claude:own,claude:planted"}}))
	if after, _ := os.ReadFile(path); !bytes.Equal(before, after) {
		t.Errorf("the refused edit wrote %q", after)
	}
	writeFile(t, path, strings.Replace(both, "%s", ", \"claude:planted\"", 1))
	_, err := Load(opts)
	refused("a file", err)
}

// Each file is fine by itself, and together they give one account two owners.
func TestTwoFilesCannotShareACompanyAccount(t *testing.T) {
	opts := isolated(t)
	writeFile(t, filepath.Join(opts.UserDir, "config.toml"), "[usage.orgs.a]\ncompany_accounts = [\"claude:hunter2\"]\n")
	opts.ConfigPath = filepath.Join(t.TempDir(), "mine.toml")
	writeFile(t, opts.ConfigPath, "[usage.orgs.b]\ncompany_accounts = [\"claude:hunter2\"]\n")
	if _, err := Load(opts); err == nil || !strings.Contains(err.Error(), "one organisation") || strings.Contains(err.Error(), "hunter2") {
		t.Error(err)
	}
}

// Whoever helps a person to repair the settings has to know the kind of an error.
func TestAUsageErrorSaysItsKind(t *testing.T) {
	for text, secret := range map[string]bool{
		"[usage]\nclient_secret = \"hunter2\"\n":                            true,
		"[usage.orgs.a]\napi_key = \"hunter2\"\n":                           true,
		"[usage.orgs.a.required_claims]\ntoken = \"hunter2\"\n":             true,
		"[usage.orgs.a]\nendpoints = [\"https://ada:hunter2@a.example\"]\n": true,
		"[usage.orgs.a]\nissuer = \"https://a.example/?k=hunter2\"\n":       true,
		"[usage]\nenabeld = true\n":                                         false,
		"[usage.orgs.a]\nendpoints = [\"http://hunter2.example\"]\n":        false,
		"[usage]\nclient_secret hunter2\n":                                  false,
		"[usage]\nclient_secret = hunter2\n":                                false,
		"[usage]\nclient_secret = \"hunter2\n":                              false,
		"[usage.orgs.a]\nendpoints = [\"https://a.example\" \"hunter2\"]\n": false,
	} {
		opts := isolated(t)
		writeFile(t, filepath.Join(opts.UserDir, "config.toml"), text)
		if _, err := Load(opts); err == nil || errors.Is(err, ErrUsageSecret) != secret || strings.Contains(err.Error(), "hunter2") {
			t.Errorf("%s: %v", text, err)
		}
	}
	opts := isolated(t)
	opts.RepoRoot = t.TempDir()
	path := writeFile(t, filepath.Join(opts.RepoRoot, "herdsman.config.toml"), "[usage]\nenabled = true\n")
	var place *UsagePlaceError
	if _, err := Load(opts); !errors.As(err, &place) || filepath.Base(place.Path) != filepath.Base(path) {
		t.Errorf("%v", err)
	}
}

func TestADigestNamesTheSettingsAsTheyCount(t *testing.T) {
	digest := func(text string) string {
		opts := isolated(t)
		writeFile(t, filepath.Join(opts.UserDir, "config.toml"), text)
		got, err := Load(opts)
		if err != nil {
			t.Fatal(err)
		}
		return UsageDigest(got.Config.GetUsage())
	}
	one := digest("[usage]\nenabled = true\n[usage.orgs.a.required_claims]\nhd = \"a.example\"\nx = \"y\"\n")
	if one != digest("[usage.orgs.a.required_claims]\nx = \"y\"\nhd = \"a.example\"\n[usage]\nenabled = true\n") {
		t.Error("the order in the file counts")
	}
	if one == digest("[usage]\nenabled = true\n[usage.orgs.a.required_claims]\nhd = \"b.example\"\nx = \"y\"\n") || one == digest("") {
		t.Error("other settings have the same digest")
	}
	const org = "[usage.orgs.a]\nendpoints = [\"https://a.example\", \"https://b.example\"]\n"
	plain := digest("[usage]\nsandbox_programs = [\"x\", \"y\"]\n" + org + "services = [\"claude\", \"codex\"]\ncompany_accounts = [\"claude:1\", \"claude:2\"]\n")
	if plain != digest("[usage]\nenabled = false\nreceiver_port = 14318\nsandbox_programs = [\"y\", \"x\"]\n"+org+"services = [\"codex\", \"claude\", \"codex\"]\ncompany_accounts = [\"claude:2\", \"claude:1\"]\n") {
		t.Error("a default that is written out, or the order of a set, counts")
	}
	if digest(org) == digest("[usage.orgs.a]\nendpoints = [\"https://b.example\", \"https://a.example\"]\n") {
		t.Error("the order of the endpoints does not count")
	}
	if digest(org) == digest("[usage]\nreceiver_port = 14319\n"+org) {
		t.Error("another port has the same digest")
	}
}
