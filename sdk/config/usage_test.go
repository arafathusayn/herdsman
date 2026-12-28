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

const wholeUsage = `[usage]
enabled = true
endpoint = "https://collector.example.com"
services = ["claude", "codex", "antigravity"]
company_accounts = ["claude:0a1b"]
sandbox_programs = ["my-claude-sandbox"]
receiver_port = 15000
issuer = "http://127.0.0.1:5556/dex"
client_id = "herdsman"
notice_url = "https://intranet.example.com/notice"

[usage.required_claims]
hd = "example.com"
`

// usageLines is each key of [usage] alone, as a file sets it.
var usageLines = map[string]string{
	"usage.enabled":            "[usage]\nenabled = false\n",
	"usage.endpoint":           "[usage]\nendpoint = \"https://a.example\"\n",
	"usage.services":           "[usage]\nservices = []\n",
	"usage.company_accounts":   "[usage]\ncompany_accounts = [\"claude:x\"]\n",
	"usage.sandbox_programs":   "[usage]\nsandbox_programs = [\"x\"]\n",
	"usage.receiver_port":      "[usage]\nreceiver_port = 2000\n",
	"usage.issuer":             "[usage]\nissuer = \"https://a.example\"\n",
	"usage.client_id":          "[usage]\nclient_id = \"x\"\n",
	"usage.notice_url":         "[usage]\nnotice_url = \"https://a.example\"\n",
	"usage.required_claims.hd": "[usage.required_claims]\nhd = \"a.example\"\n",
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
		if !u.GetEnabled() || u.GetEndpoint() != "https://collector.example.com" || len(u.GetServices()) != 3 || u.GetReceiverPort() != 15000 || u.GetRequiredClaims()["hd"] != "example.com" {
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
	withVariable.Environ = []string{"HERDSMAN_USAGE__ENDPOINT=https://other.example"}
	withFlag.Flags = map[string]string{"usage.endpoint": "https://other.example"}
	for name, opts := range map[string]Options{"variable": withVariable, "flag": withFlag} {
		if _, err := Load(opts); err == nil || !strings.Contains(err.Error(), "usage.endpoint") {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestUsageRefusesWhatCannotWork(t *testing.T) {
	const planted = "hunter2"
	for text, want := range map[string]string{
		"endpont = \"https://a.example\"":                  "did you mean",
		"client_secret = \"hunter2\"":                      "herdsman auth login",
		"API-Key = \"hunter2\"":                            "herdsman auth login",
		"password = \"hunter2\"":                           "herdsman auth login",
		"required_claims = { access_token = \"hunter2\" }": "herdsman auth login",
		"required_claims = { hd = \"\" }":                  "usage.required_claims.hd",
		"endpoint = \"https://me:hunter2@a.example\"":      "herdsman auth login",
		"endpoint = \"https://hunter2@a.example\"":         "herdsman auth login",
		"endpoint = \"https://a.example/?k=hunter2\"":      "usage.endpoint",
		"endpoint = \"https://a.example/#hunter2\"":        "usage.endpoint",
		"endpoint = \"http://a.example/hunter2\"":          "usage.endpoint",
		"endpoint = \"hunter2\"":                           "usage.endpoint",
		"endpoint = \"https://[hunter2\"":                  "usage.endpoint",
		"issuer = \"http://localhost.a.example\"":          "usage.issuer",
		"notice_url = \"http://127.0.0.1/hunter2\"":        "usage.notice_url",
		"client_id = \"a hunter2\"":                        "usage.client_id",
		"receiver_port = 1023":                             "usage.receiver_port",
		"receiver_port = 65536":                            "usage.receiver_port",
		"receiver_port = \"hunter2\"":                      "usage.receiver_port",
		"services = [\"claude\", \"hunter2\"]":             "entry 2 is not one of",
		"company_accounts = [\"codex:hunter2\"]":           "entry 1 is not claude:",
		"company_accounts = [\"claude:\"]":                 "no organisation id",
		"sandbox_programs = [\" \"]":                       "usage.sandbox_programs",
	} {
		opts := isolated(t)
		writeFile(t, filepath.Join(opts.UserDir, "config.toml"), "[usage]\n"+text+"\n")
		_, err := Load(opts)
		if err == nil || !strings.Contains(err.Error(), want) || !strings.Contains(err.Error(), "usage.") {
			t.Errorf("%s: %v", text, err)
		} else if strings.Contains(err.Error(), planted) {
			t.Errorf("%s: the message shows the value: %v", text, err)
		}
	}
	// The way a person would try it on the command line.
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := SetFile(path, "usage.client_secret", planted); err == nil || !strings.Contains(err.Error(), "herdsman auth login") || strings.Contains(err.Error(), planted) {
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
		writeFile(t, filepath.Join(opts.UserDir, "config.toml"), "[usage]\nendpoint = \""+address+"\"\n")
		_, err := Load(opts)
		if want == "" && err != nil || want != "" && (err == nil || !strings.Contains(err.Error(), want)) {
			t.Errorf("%s: %v", address, err)
		}
	}
}
