package daemon

import (
	"context"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/herdr"
	"github.com/arafathusayn/herdsman/internal/ops"
	"github.com/arafathusayn/herdsman/internal/route"
	"github.com/arafathusayn/herdsman/internal/runtime"
)

// The log and the events of the daemon go further than the person who wrote the settings.
// So an error of the settings has no text of a file there, whichever file it is.

// hiddenIn are files that cannot be used, for each kind of reason one.
var hiddenIn = map[string]string{
	"a version":     "[schema]\nversion = \"HIDDEN@example.org\"\n",
	"an unknown":    "[policy]\n\"HIDDEN@example.org\" = 1\n",
	"a choice":      "[merge]\nstrategy = \"HIDDEN\"\n",
	"no TOML":       "HIDDEN\n",
	"a claim's key": "[usage.orgs.acme.required_claims]\n\"HIDDEN@example.org\" = 1\n",
}

// logLines is a log that a test reads while the daemon writes it.
type logLines struct {
	mu   sync.Mutex
	text strings.Builder
}

func (l *logLines) add(line string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.text.WriteString(line + "\n")
}

func (l *logLines) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.text.String()
}

func TestTheSweepLogsNoTextOfTheSettings(t *testing.T) {
	h := newHarness(t)
	h.stop()
	home := t.TempDir()
	environ := []string{"HOME=" + home, "XDG_CONFIG_HOME=" + filepath.Join(home, ".config")}
	h.cfg.RetentionPolicy = configuredRetention("", environ)
	log := &logLines{}
	h.cfg.Log = log.add
	h.start()
	files := maps.Clone(hiddenIn)
	files["an age"], files["a size"] = "[retention]\nundo = \"HIDDEN\"\n", "[retention]\ncap = \"HIDDEN\"\n"
	wants := map[string]string{"an age": "retention.undo: want a positive duration", "a size": "retention.cap: want a positive size"}
	for name, text := range files {
		writeUserConfig(t, environ, text)
		before := len(log.String())
		h.d.sweep(context.Background())
		got := log.String()[before:]
		if !strings.Contains(got, "retention: ") || !strings.Contains(got, wants[name]) || strings.Contains(got, "HIDDEN") {
			t.Errorf("%s: %q", name, got)
		}
	}
}

func TestAnAutomationThatCannotReadTheSettingsLogsNoTextOfThem(t *testing.T) {
	for name, text := range hiddenIn {
		for _, whose := range []string{"the user's", "a repository's"} {
			home, state, project := t.TempDir(), t.TempDir(), filepath.Join(t.TempDir(), "proj")
			environ := []string{"HOME=" + home, "XDG_CONFIG_HOME=" + filepath.Join(home, ".config"), "PATH=" + os.Getenv("PATH")}
			if err := os.Mkdir(project, 0o700); err != nil {
				t.Fatal(err)
			}
			if whose == "the user's" {
				writeUserConfig(t, environ, text)
			} else {
				mustWrite(t, filepath.Join(project, "herdsman.config.toml"), text)
			}
			log := &logLines{}
			sink := newAutomationSink(state, environ, herdr.New(filepath.Join(state, "no-herdr")), &strings.Builder{}, log.add)
			if err := sink.Deliver(context.Background(), ops.OutboxEvent{Key: "k", Topic: route.TopicStarted, Payload: fmt.Sprintf(startedPayloadFormat, project)}); err != nil {
				t.Fatal(err)
			}
			got, err := os.ReadFile(filepath.Join(state, "automations", "log.jsonl"))
			if err != nil || !strings.Contains(string(got), "herdsman daemon automations list") || strings.Contains(string(got)+log.String(), "HIDDEN") {
				t.Errorf("%s, %s: %s %v", name, whose, got, err)
			}
		}
	}
}

func TestTheViewLoopPublishesNoTextOfTheSettings(t *testing.T) {
	log := &logLines{}
	h, w := newCoreHarnessWith(t, func(cfg *Config) { cfg.Log = log.add })
	w.OpenApp()
	h.setDefaultBackend(runtime.BackendCore)
	repo := coreRepo(t, h)
	write := userSettings(t, repo)
	started, err := h.d.coreTask(t.Context(), route.TaskLaunch{Repo: repo, Path: repo, Task: "fix", Branch: "fix", Command: []string{"claude"}})
	if err != nil {
		t.Fatal(err)
	}
	c := h.d.coreRT()
	e, ok := c.viewExecution(t.Context(), started.Execution.ID)
	if !ok {
		t.Fatal("no execution")
	}
	inRepo := filepath.Join(repo, "..", "herdsman.config.toml")
	quotes := func(text string) bool {
		return strings.Contains(text, "HIDDEN") || strings.Contains(strings.ToLower(text), "github.com/acme")
	}
	// The loop looks every few seconds, so it gets one mistake of each file.
	for _, f := range []struct{ name, user, repository, want string }{
		{"the user's", hiddenIn["a version"], "", "config.toml: there is a mistake"},
		{"a repository's", "", hiddenIn["a version"], "herdsman.config.toml: there is a mistake"},
	} {
		write(f.user)
		mustWrite(t, inRepo, f.repository)
		before := len(log.String())
		ctx, stop := context.WithTimeout(t.Context(), 20*time.Second)
		ended := make(chan struct{})
		go func() { defer close(ended); c.runViews(ctx) }()
		got := ""
		for ctx.Err() == nil && !strings.Contains(got, f.want) && !quotes(got) {
			time.Sleep(20 * time.Millisecond)
			got = log.String()[before:]
		}
		stop()
		<-ended
		if !strings.Contains(got, "tui_view") || !strings.Contains(got, f.want) || quotes(got) {
			t.Errorf("%s: %q", f.name, got)
		}
	}
	mustWrite(t, inRepo, "")
	for text, want := range map[string]string{
		"[runtime.core]\nready_timeout = \"HIDDEN\"\n": "herdsman runtime doctor",
		"[runtime.tui_view]\nenabled = true\n":         "requires an explicit absolute socket path",
		hiddenIn["a choice"]:                           "there is a mistake; herdsman config show",
		overriding("ready_timeout = \"7s\"") + "[projects.\"github.com/ACME/App\".runtime.core]\nready_timeout = \"7s\"\n": "settings for single repositories",
	} {
		write(text)
		if err := c.ensureView(t.Context(), e, true); err == nil || !strings.Contains(viewProblem(err), want) || quotes(viewProblem(err)) {
			t.Errorf("%q: %v", text, err)
		}
	}
	if got := viewProblem(errors.New("the socket does not answer")); got != "the socket does not answer" {
		t.Error(got)
	}
	for _, ev := range h.d.hub.read("runtime", eventPosition{}, 1000, 1<<20, 0, 0, 0).events {
		if strings.Contains(string(ev.Payload), "HIDDEN") {
			t.Errorf("%s", ev.Payload)
		}
	}
}

// A hang is not a mistake in the settings.
func TestASweepSaysThatTheSettingsHang(t *testing.T) {
	if err := settingsProblem(errSettingsHang); !errors.Is(err, errSettingsHang) {
		t.Error(err)
	}
}

// settingsReaders are the functions of this package that read the settings, and where an
// error of theirs goes. The text of such an error can quote a file. An answer to the person
// who asked may do that, and a log or an event may not.
var settingsReaders = map[string]string{
	"configuredUsage":     "log and status: config.SafeError",
	"configuredRetention": "log: settingsProblem, in readRetention; a command gets it as it is",
	"newAutomationSink":   "log of the automations: a fixed sentence",
	"ensureView":          "log and event: viewProblem, in runViews; whoever asks for the view gets it as it is",

	"loadNamed":             "answer to config show, up and the like; for the view see ensureView",
	"existingRuntimeConfig": "answer to up and runtime doctor",
	"loadWithoutView":       "answer, or left out by executionEndpoint and appFor",
	"Doctor":                "answer to runtime doctor",
	"loadPolicy":            "answer, or the reason of an operation, which only whoever asks for it gets; restricted takes any error as a yes",
	"upOnce":                "answer to up",
	"request":               "answer to up",
	"projectFile":           "answer to config",
	"Export":                "answer to config export",
	"shapeOf":               "answer to a command about worktrees",
	"chosenBy":              "answer to a command about worktrees, or the reason of an operation",
	"markedContextRepo":     "left out: a folder that cannot be read is not the one",
	"automationsDryRun":     "answer to daemon automations",
	"planAgain":             "answer to up",
	"loadSettings":          "answer to a command about worktrees, or the reason of an operation",
	"automationsOpen":       "answer to daemon automations",
	"pins":                  "answer to suggest",
	"userFile":              "answer to suggest",
	"readUserConfig":        "answer to suggest",
}

// Whoever adds a reader says here where its errors go.
func TestEveryReaderOfTheSettingsIsKnown(t *testing.T) {
	readers := map[string][]string{
		"config":      {"Load", "ReadFile", "UserFile", "ProjectFile", "FileIn", "ProjectKeys", "ProjectSettings"},
		"repoconfig":  {"Load", "LoadNamed", "AdmitFile", "AdmitEnvironment"},
		"automations": {"LoadProject"},
	}
	names, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	found := map[string]bool{}
	for _, name := range names {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(token.NewFileSet(), name, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		for _, decl := range file.Decls {
			ast.Inspect(decl, func(n ast.Node) bool {
				use, ok := n.(*ast.SelectorExpr)
				if !ok {
					return true
				}
				if of, ok := use.X.(*ast.Ident); !ok || !slices.Contains(readers[of.Name], use.Sel.Name) {
					return true
				}
				who := ""
				switch d := decl.(type) {
				case *ast.FuncDecl:
					who = d.Name.Name
				case *ast.GenDecl:
					if spec, ok := d.Specs[0].(*ast.ValueSpec); ok {
						who = spec.Names[0].Name
					}
				}
				found[who] = true
				if settingsReaders[who] == "" {
					t.Errorf("%s: %s reads the settings: say in settingsReaders where its error goes, and show no text of a file in a log or an event", name, who)
				}
				return true
			})
		}
	}
	for who := range settingsReaders {
		if !found[who] && who != "ensureView" {
			t.Errorf("%s reads no settings any more", who)
		}
	}
}
