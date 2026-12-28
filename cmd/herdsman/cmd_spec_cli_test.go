package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"strings"
	"testing"

	cliv1 "github.com/arafathusayn/herdsman/sdk/cli/v1"
	"google.golang.org/protobuf/encoding/protojson"
)

func TestSpecCLIMatchesGolden(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if code := runSpec([]string{"cli"}, nil, &stdout, &stderr); code != 0 {
		t.Fatalf("exit %d: %s", code, stderr.String())
	}
	golden, err := os.ReadFile("../../sdk/conformance/cli/testdata/spec.golden.json")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(stdout.Bytes(), golden) {
		t.Fatal("spec cli differs from sdk/conformance/cli/testdata/spec.golden.json: run make proto")
	}
}

func TestCommandSpecReadsTheHelpText(t *testing.T) {
	got := commandSpec(command{
		name:    "demo",
		summary: "One line.",
		help:    "usage: herdsman demo <path> [--plain] --limit <n>\n\nSee --limit.\n\nexit codes:\n  0  done\n  N   the child's code\n  2  usage error\n    continued\n\nmore text\n",
		subHelp: map[string]string{"zeta": "usage: herdsman demo zeta\n", "alpha": "usage: herdsman demo alpha <id>\n\nexit codes:\n  3  absent\n"},
	})
	if got.GetName() != "demo" || got.GetSummary() != "One line." {
		t.Fatalf("spec %v", got)
	}
	if len(got.GetUsage()) != 1 || got.GetUsage()[0] != "herdsman demo <path> [--plain] --limit <n>" {
		t.Errorf("usage %q", got.GetUsage())
	}
	if len(got.GetPositionals()) != 1 || got.GetPositionals()[0].GetName() != "path" {
		t.Errorf("positionals %v", got.GetPositionals())
	}
	flags := got.GetFlags()
	if len(flags) != 2 || flags[0].GetName() != "--limit" || flags[0].GetValueName() != "n" || flags[1].GetName() != "--plain" || flags[1].GetValueName() != "" {
		t.Errorf("flags %v", flags)
	}
	codes := got.GetExitCodes()
	if len(codes) != 3 || codes[0].GetCode() != "0" || codes[1].GetCode() != "N" || codes[2].GetCode() != "2" || codes[2].GetMeaning() != "usage error continued" {
		t.Errorf("exit codes %v", codes)
	}
	subs := got.GetSubcommands()
	if len(subs) != 2 || subs[0].GetName() != "alpha" || subs[1].GetName() != "zeta" {
		t.Fatalf("subcommands %v", subs)
	}
	if len(subs[0].GetExitCodes()) != 1 || subs[0].GetPositionals()[0].GetName() != "id" {
		t.Errorf("subcommand %v", subs[0])
	}
}

func TestCommandSpecWithoutHelpKeepsTheSummary(t *testing.T) {
	got := commandSpec(command{name: "bare", summary: "Only this."})
	if got.GetHelp() != "" || len(got.GetUsage()) != 0 || len(got.GetFlags()) != 0 {
		t.Fatalf("spec %v", got)
	}
}

func TestCommandSpecReadsShortFlagsAndChoices(t *testing.T) {
	got := specFromHelp("demo", "usage: herdsman demo [-m <message>] [--format text|json-lines] [-v]\n\nThen pipe it to jq -r for scripts.\n\nExit codes:\n  0  done\n")
	if len(got.GetPositionals()) != 0 {
		t.Errorf("positionals %v", got.GetPositionals())
	}
	flags := got.GetFlags()
	if len(flags) != 3 {
		t.Fatalf("flags %v", flags)
	}
	if flags[0].GetName() != "--format" || flags[0].GetValueName() != "text|json-lines" {
		t.Errorf("choice flag %v", flags[0])
	}
	if flags[1].GetName() != "-m" || flags[1].GetShort() != "-m" || flags[1].GetValueName() != "message" {
		t.Errorf("short flag with a value %v", flags[1])
	}
	if flags[2].GetName() != "-v" || flags[2].GetShort() != "-v" || flags[2].GetValueName() != "" {
		t.Errorf("short switch %v", flags[2])
	}
	if len(got.GetExitCodes()) != 1 || got.GetExitCodes()[0].GetMeaning() != "done" {
		t.Errorf("capitalized table %v", got.GetExitCodes())
	}
}

func TestSpecCLIListsEveryExecutableCommand(t *testing.T) {
	var out bytes.Buffer
	if err := writeSpecCLI(&out); err != nil {
		t.Fatal(err)
	}
	var document struct {
		Commands []struct {
			Name    string `json:"name"`
			Summary string `json:"summary"`
		} `json:"commands"`
	}
	if err := json.Unmarshal(out.Bytes(), &document); err != nil {
		t.Fatal(err)
	}
	listed := map[string]int{}
	for _, c := range document.Commands {
		listed[c.Name]++
		if c.Summary == "" {
			t.Errorf("%s has no summary", c.Name)
		}
	}
	want := []string{"help", "version", "web"}
	for name := range commands {
		want = append(want, name)
	}
	for _, name := range want {
		if listed[name] != 1 {
			t.Errorf("%s is listed %d times", name, listed[name])
		}
	}
	// The dispatcher answers these before it looks at the registered commands.
	for _, name := range []string{"help", "version"} {
		if err := run([]string{name}, io.Discard, io.Discard); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

type brokenWriter struct{}

func (brokenWriter) Write([]byte) (int, error) { return 0, errors.New("broken") }

func TestWriteSpecCLIReportsAWriteFailure(t *testing.T) {
	if err := writeSpecCLI(brokenWriter{}); err == nil {
		t.Fatal("no error")
	}
}

func TestWriteSpecCLIReportsAnUnencodableCommand(t *testing.T) {
	commands["bad-text"] = command{name: "bad-text", summary: "\xff"}
	defer delete(commands, "bad-text")
	if err := writeSpecCLI(&bytes.Buffer{}); err == nil {
		t.Fatal("no error")
	}
}

func TestSpecCLIDescribesEveryCommandsInterface(t *testing.T) {
	all := append([]command{}, builtinCommands...)
	for _, c := range commands {
		all = append(all, c)
	}
	for _, c := range all {
		spec := commandSpec(c)
		if len(spec.GetUsage()) == 0 {
			t.Errorf("%s has no usage in the spec", c.name)
		}
	}
}

// docs/sdk.md promises every exit code.
func TestSpecCLIListsExitCodesForEveryCommand(t *testing.T) {
	var out bytes.Buffer
	if err := writeSpecCLI(&out); err != nil {
		t.Fatal(err)
	}
	var document cliv1.CliSpec
	if err := protojson.Unmarshal(out.Bytes(), &document); err != nil {
		t.Fatal(err)
	}
	codes := map[string]string{}
	var walk func(prefix string, all []*cliv1.CommandSpec)
	walk = func(prefix string, all []*cliv1.CommandSpec) {
		for _, c := range all {
			name := strings.TrimSpace(prefix + " " + c.GetName())
			var list []string
			for _, row := range c.GetExitCodes() {
				if row.GetMeaning() == "" {
					t.Errorf("%s: exit code %s has no meaning", name, row.GetCode())
				}
				list = append(list, row.GetCode())
			}
			codes[name] = strings.Join(list, " ")
			if len(list) == 0 {
				t.Errorf("%s lists no exit codes", name)
			}
			walk(name, c.GetSubcommands())
		}
	}
	walk("", document.GetCommands())
	// Codes that a table once left out.
	for name, want := range map[string]string{
		"help": "0", "up": "0 1 2", "pause": "0 1 2", "resume": "0 1 2", "stop": "0 1 2", "delete": "0 1 2",
		"message": "0 1 2 3 75 76 129 130 143", "message send": "0 1 2 75 129 130 143", "message authority": "0 1 2 3 75 129 130 143",
		"message register": "0 1 2 129 130 143", "message leak-gate": "0 1 2 129 130 143",
		"status": "0 1 2", "web": "0 1 2 76", "wait": "0 1 2 76", "launch": "0 64 70 71 72 73 74 76",
		"approval-gate": "0 1 2 3 4 5 129 130 143", "checkpointer": "0 1 2 76 129 130 143",
	} {
		if codes[name] != want {
			t.Errorf("%s lists the exit codes %q, want %q", name, codes[name], want)
		}
	}
}

func TestSpecDeclaresTheWebFlags(t *testing.T) {
	flags := map[string][2]string{}
	spec := specFromHelp("web", webHelp)
	for _, f := range spec.GetFlags() {
		flags[f.GetName()] = [2]string{f.GetValueName(), f.GetDefaultValue()}
	}
	want := map[string][2]string{
		"--port": {"n", "7878"}, "--host": {"address", "127.0.0.1"}, "--no-qr": {}, "--session": {"name"}, "--backend": {"name"}, "--open": {},
		"--inbox": {"folder"}, "--client": {"url"}, "--public-url": {"url"}, "--route": {"folder"}, "--allow-host": {"host"},
	}
	if len(flags) != len(want) {
		t.Errorf("flags %v", flags)
	}
	for name, values := range want {
		if flags[name] != values {
			t.Errorf("%s: %q, want %q", name, flags[name], values)
		}
	}
	if len(spec.GetExitCodes()) == 0 {
		t.Error("no exit codes")
	}
}

func TestSpecReadsADeclaredDefault(t *testing.T) {
	flags := specFromHelp("demo", "usage: herdsman demo [--limit <n>] [--mode <m>] [--socket <p>]\n\n  --limit <n>  how many (default 10)\n  --mode <m>   which (default: from MODE)\n  --socket <p> where (default found by search)\n\nSee --limit (default 99).\n").GetFlags()
	got := map[string]string{}
	for _, f := range flags {
		got[f.GetName()] = f.GetDefaultValue()
	}
	if got["--limit"] != "10" || got["--mode"] != "" || got["--socket"] != "" {
		t.Fatalf("defaults %v", got)
	}
}

func TestWebHelpIsTheDeclaredText(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if err := runWeb([]string{"--help"}, &stdout, &stderr); err != nil {
		t.Fatal(err)
	}
	if stdout.String() != webHelp {
		t.Fatalf("help %q", stdout.String())
	}
}

func TestCommandSpecReadsWhatAUsageLineSays(t *testing.T) {
	flags := func(spec *cliv1.CommandSpec) string {
		var out []string
		for _, flag := range spec.GetFlags() {
			out = append(out, strings.TrimSpace(flag.GetName()+" "+flag.GetValueName()))
		}
		return strings.Join(out, ", ")
	}
	positionals := func(spec *cliv1.CommandSpec) string {
		var out []string
		for _, positional := range spec.GetPositionals() {
			out = append(out, positional.GetName())
		}
		return strings.Join(out, ", ")
	}
	for _, tc := range []struct{ name, help, usage, flags, positionals string }{
		{"a wrapped line continues its form", "usage: herdsman demo <a> [--one]\n                [--two <n>] [-- <prompt>]\n       herdsman demo b\n\nText.\n",
			"herdsman demo <a> [--one] [--two <n>] [-- <prompt>]; herdsman demo b", "--one, --two n", "a, prompt"},
		{"a value that is more than one name", "usage: herdsman demo [--from pr:<n>] [--step <n>=done|rerun]... [--include all]\n",
			"herdsman demo [--from pr:<n>] [--step <n>=done|rerun]... [--include all]", "--from pr:<n>, --include all, --step <n>=done|rerun", ""},
		{"every choice of two forms", "usage: herdsman demo --format a|b\n       herdsman demo c --format b|c\n",
			"herdsman demo --format a|b; herdsman demo c --format b|c", "--format a|b|c", ""},
		{"a list of choices before a name", "usage: herdsman demo [--kind <kind>]\n       herdsman demo c [--kind a|b]\n",
			"herdsman demo [--kind <kind>]; herdsman demo c [--kind a|b]", "--kind a|b", ""},
		{"an experimental switch", "usage: herdsman demo --experimental-demo <folder> [--json]\n",
			"herdsman demo --experimental-demo <folder> [--json]", "--experimental-demo, --json", "folder"},
		{"a verb after a switch", "usage: herdsman demo --all list\n", "herdsman demo --all list", "--all", ""},
		{"another program's flag in the text", "usage: herdsman demo -o <command>\n\nSuch as \"claude --model opus\".\n",
			"herdsman demo -o <command>", "-o command", ""},
		{"a flag with a line of its own", "usage: herdsman demo [flags]\n\n  --port <n>  The port.\n  -q, --quiet  Say less.\n",
			"herdsman demo [flags]", "--port n, --quiet", ""},
		{"verbs in rows", "usage: herdsman demo <command> [args]\n  add <x> --to <y>   puts it there; see --help\n  list\n",
			"herdsman demo <command> [args]", "--to y", "command"},
	} {
		got := specFromHelp("demo", tc.help)
		if usage := strings.Join(got.GetUsage(), "; "); usage != tc.usage {
			t.Errorf("%s: usage %q", tc.name, usage)
		}
		if flags(got) != tc.flags {
			t.Errorf("%s: flags %q, want %q", tc.name, flags(got), tc.flags)
		}
		if positionals(got) != tc.positionals {
			t.Errorf("%s: positionals %q, want %q", tc.name, positionals(got), tc.positionals)
		}
	}
}

func TestASubcommandKeepsToItsOwnForms(t *testing.T) {
	shared := "usage: herdsman demo <folder> [--rank]\n       herdsman demo run <suite> [--local]\n       herdsman demo find <id> --title <text>\n"
	got := commandSpec(command{name: "demo", summary: "One line.", help: shared, subHelp: map[string]string{"run": shared, "find": shared, "other": shared}})
	if len(got.GetFlags()) != 3 || len(got.GetPositionals()) != 3 {
		t.Errorf("the command: %v", got)
	}
	for _, sub := range got.GetSubcommands() {
		want := map[string][3]string{"run": {"--local", "suite", "1"}, "find": {"--title", "id", "1"}}[sub.GetName()]
		if want[0] == "" {
			if len(sub.GetUsage()) != 3 {
				t.Errorf("a subcommand that no form names: %v", sub.GetUsage())
			}
			continue
		}
		if len(sub.GetUsage()) != 1 || len(sub.GetFlags()) != 1 || sub.GetFlags()[0].GetName() != want[0] || len(sub.GetPositionals()) != 1 || sub.GetPositionals()[0].GetName() != want[1] {
			t.Errorf("%s: %v", sub.GetName(), sub)
		}
		if sub.GetHelp() != shared {
			t.Errorf("%s: the help text changed", sub.GetName())
		}
	}
}
