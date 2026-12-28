package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/arafathusayn/herdsman/internal/approvals"
	"github.com/arafathusayn/herdsman/internal/repoconfig"
	contracts "github.com/arafathusayn/herdsman/proto"
	"github.com/arafathusayn/herdsman/sdk/config"
)

const configUsage = `usage: herdsman config get [<key>] [--source] [--json] [-c <path>]
       herdsman config set <key> <value> [--append] [--project|--user|-c <path>]
       herdsman config unset <key> [-c <path>]
       herdsman config show [--strict] [-c <path>]
       herdsman config export --format toml|yaml|json|bin [-c <path>]
       herdsman config update [-c <path>]
       herdsman config init [--format toml|yaml|json|bin] [-c <path>]
       herdsman config schema --format jsonschema|descriptor|proto
       herdsman config approvals list
       herdsman config approvals clear [<project>]
       herdsman config shell install|uninstall [bash|zsh|fish] [--json]
`

const configHelp = configUsage + `
Keys are dotted paths such as runtime.backend; a kebab-case spelling is the same
key. -c names a file; otherwise HERDSMAN_CONFIG, then the repository's parent
folder, then the repository root.

get with no key prints the whole effective configuration. --source adds where
a value came from; --json prints typed JSON. set prints the old and new value
and the file changed; --user writes the user file, --append adds one item to a
list.

show prints the file in use and then one "key = value (source)" line each.
A warning goes to stderr; --strict makes it an error. An unknown key in the
policy or launch section always stops the command. A key that herdsman does not
enforce yet is only warned of, also with --strict, and so is a value of it that
is not valid; the configuration reference marks these keys. Values that init
puts into every new file are not warned of.

approvals list prints what was approved for each repository: hook commands and,
after a "#", values of a configuration file inside it. clear takes the approvals
of one repository back, or all of them.

shell adds or removes the wrapper that lets herdsman go change the shell's
folder, with static completions. The shell defaults to $SHELL.

exit codes:
  0  done
  1  the configuration is invalid, or the file cannot be read or written
  2  usage error
`

func init() {
	register(command{name: "config", summary: "Read and change the configuration; install the shell integration.", help: configHelp, run: runConfig})
}

// configArgs is a config command line; flags may come in any position.
type configArgs struct {
	path, format string
	strict       bool
	source, json bool
	user         bool
	project      bool
	appendItem   bool
	words        []string
}

func parseConfigArgs(args []string) (*configArgs, error) {
	out := &configArgs{}
	for i := 0; i < len(args); i++ {
		switch arg := args[i]; arg {
		case "-c", "--format":
			if i+1 == len(args) {
				return nil, fmt.Errorf("%s needs a value", arg)
			}
			i++
			if arg == "-c" {
				out.path = args[i]
			} else {
				out.format = args[i]
			}
		case "--strict":
			out.strict = true
		case "--source":
			out.source = true
		case "--json":
			out.json = true
		case "--user":
			out.user = true
		case "--project":
			out.project = true
		case "--append":
			out.appendItem = true
		default:
			out.words = append(out.words, arg)
		}
	}
	return out, nil
}

// flagsFitVerb refuses a flag the verb has no use for, and a choice of target
// made twice.
func (a *configArgs) flagsFitVerb(verb string) bool {
	if (a.source || a.json) && verb != "get" {
		return false
	}
	if (a.user || a.project || a.appendItem) && verb != "set" {
		return false
	}
	targets := 0
	for _, chosen := range []bool{a.user, a.project, a.path != ""} {
		if chosen {
			targets++
		}
	}
	return (verb != "set" || targets <= 1) && !(a.source && len(a.words) == 0)
}

// configVerbs maps each verb to its handler and how many words it takes.
var configVerbs = map[string]struct {
	minWords, maxWords int
	run                func(*configArgs, io.Writer, io.Writer) error
}{
	"get":       {0, 1, configGet},
	"set":       {2, 2, configSet},
	"unset":     {1, 1, configUnset},
	"show":      {0, 0, configShow},
	"export":    {0, 0, configExport},
	"update":    {0, 0, configUpdate},
	"init":      {0, 0, configInit},
	"schema":    {0, 0, configSchema},
	"approvals": {1, 2, configApprovals},
}

func runConfig(args []string, _ io.Reader, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(stderr, configUsage)
		return 2
	}
	if args[0] == "shell" {
		return runConfigShell(args, stdout, stderr)
	}
	verb, ok := configVerbs[args[0]]
	parsed, err := parseConfigArgs(args[1:])
	if !ok || err != nil || len(parsed.words) < verb.minWords || len(parsed.words) > verb.maxWords || !parsed.flagsFitVerb(args[0]) {
		fmt.Fprint(stderr, configUsage)
		return 2
	}
	if err := verb.run(parsed, stdout, stderr); err != nil {
		var usage configUsageError
		if errors.As(err, &usage) {
			fmt.Fprintf(stderr, "herdsman config %s: %v\n%s", args[0], err, configUsage)
			return 2
		}
		fmt.Fprintf(stderr, "herdsman config %s: %v\n", args[0], err)
		return 1
	}
	return 0
}

// configUsageError is a command line that cannot be acted on.
type configUsageError string

func (e configUsageError) Error() string { return string(e) }

// repoRoot walks up from the working folder to the nearest repository.
func repoRoot() string {
	dir, err := os.Getwd()
	if err != nil {
		return ""
	}
	return repoRootAbove(dir)
}

// repoRootAbove walks up from dir to the nearest repository, "" when there is
// none.
func repoRootAbove(dir string) string {
	for {
		if _, err := os.Stat(filepath.Join(dir, ".git")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return ""
		}
		dir = parent
	}
}

func (a *configArgs) options() config.Options {
	return config.Options{ConfigPath: a.path, RepoRoot: repoRoot(), Strict: a.strict}
}

// load reads what is in force the way the code that enforces it does, so show
// never leaves out a limit that holds. A key that nothing enforces yet is named
// on stderr.
func (a *configArgs) load(stderr io.Writer) (*config.Result, error) {
	result, err := repoconfig.Load(a.options())
	if err != nil {
		return nil, err
	}
	for _, warning := range result.Warnings {
		fmt.Fprintln(stderr, "warning:", warning)
	}
	warnInactive(stderr, repoconfig.Inactive(result)...)
	return result, nil
}

// warnInactive prints a line for each file that sets policy keys nothing
// enforces yet. It never changes a command's exit code.
func warnInactive(stderr io.Writer, lines ...string) {
	for _, line := range lines {
		if line != "" {
			fmt.Fprintln(stderr, "warning:", line)
		}
	}
}

// target is the project file an edit acts on.
func (a *configArgs) target() (string, error) {
	path, err := config.ProjectFile(a.options())
	if err != nil {
		return "", err
	}
	if path == "" {
		return "", errors.New("no configuration file; create one with herdsman config init")
	}
	return path, nil
}

func configGet(a *configArgs, stdout, stderr io.Writer) error {
	result, err := a.load(stderr)
	if err != nil {
		return err
	}
	if len(a.words) == 0 {
		format := config.FormatTOML
		if a.json {
			format = config.FormatJSON
		}
		data, err := result.Encode(format)
		if err != nil {
			return err
		}
		_, err = stdout.Write(data)
		return err
	}
	if a.json {
		return writeTypedValue(result, a, stdout)
	}
	value, err := result.Get(a.words[0])
	if err != nil {
		return err
	}
	if a.source {
		_, source, err := result.Typed(a.words[0])
		if err != nil {
			return err
		}
		fmt.Fprintf(stdout, "%s (%s)\n", value, source)
		return nil
	}
	fmt.Fprintln(stdout, value)
	return nil
}

func writeTypedValue(result *config.Result, a *configArgs, stdout io.Writer) error {
	value, source, err := result.Typed(a.words[0])
	if err != nil {
		return err
	}
	var document any = value
	if a.source {
		document = map[string]any{"value": value, "source": source}
	}
	data, err := json.Marshal(document)
	if err != nil {
		return err
	}
	fmt.Fprintf(stdout, "%s\n", data)
	return nil
}

// setTarget is the file a set writes. A user file that does not exist yet is
// created empty, and removed again if the edit fails.
func (a *configArgs) setTarget() (path string, created bool, err error) {
	if !a.user {
		path, err = a.target()
		return path, false, err
	}
	path, exists, err := config.UserFile(a.options())
	if err != nil || exists {
		return path, false, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return "", false, err
	}
	return path, true, os.WriteFile(path, nil, 0o644)
}

func configSet(a *configArgs, stdout, stderr io.Writer) error {
	path, created, err := a.setTarget()
	if err != nil {
		return err
	}
	edit, err := config.EditFile(path, a.words[0], a.words[1], a.appendItem)
	if err != nil {
		if created {
			os.Remove(path)
		}
		return err
	}
	old := "(unset)"
	if edit.HadOld {
		old = edit.Old
	}
	fmt.Fprintf(stdout, "%s: %s -> %s (%s)\n", edit.Key, old, edit.New, edit.Path)
	warnInactive(stderr, repoconfig.InactiveIn(path))
	return nil
}

func configUnset(a *configArgs, stdout, _ io.Writer) error {
	path, err := a.target()
	if err != nil {
		return err
	}
	removed, err := config.UnsetFile(path, a.words[0])
	if err != nil {
		return err
	}
	if !removed {
		fmt.Fprintf(stdout, "%s: not set in %s\n", a.words[0], path)
		return nil
	}
	fmt.Fprintln(stdout, path)
	return nil
}

func configShow(a *configArgs, stdout, stderr io.Writer) error {
	result, err := a.load(stderr)
	if err != nil {
		return err
	}
	if result.ProjectPath != "" {
		fmt.Fprintf(stdout, "file: %s\n", result.ProjectPath)
	} else {
		fmt.Fprintln(stdout, "file: none")
	}
	for _, value := range result.Show() {
		fmt.Fprintf(stdout, "%s = %s (%s)\n", value.Key, value.Value, value.Source)
	}
	return nil
}

func configExport(a *configArgs, stdout, stderr io.Writer) error {
	if a.format == "" {
		return configUsageError("--format is required")
	}
	path, err := a.target()
	if err != nil {
		return err
	}
	data, err := config.ExportFile(path, a.format)
	if err != nil {
		return err
	}
	read, err := config.ReadFile(path)
	if err != nil {
		return err
	}
	for _, warning := range read.Warnings {
		fmt.Fprintln(stderr, "warning:", warning)
	}
	warnInactive(stderr, repoconfig.InactiveIn(path))
	_, err = stdout.Write(data)
	return err
}

func configUpdate(a *configArgs, stdout, _ io.Writer) error {
	path, err := a.target()
	if err != nil {
		return err
	}
	if err := config.UpdateFile(path); err != nil {
		return err
	}
	fmt.Fprintln(stdout, path)
	return nil
}

func configInit(a *configArgs, stdout, _ io.Writer) error {
	format, path := a.format, a.path
	if format == "" && path != "" {
		format = strings.TrimPrefix(strings.ToLower(filepath.Ext(path)), ".")
		if format == "yml" {
			format = config.FormatYAML
		}
	}
	if format == "" {
		format = config.FormatTOML
	}
	if path == "" {
		root := repoRoot()
		if root == "" {
			return errors.New("not inside a repository; name a file with -c")
		}
		path = filepath.Join(filepath.Dir(root), "herdsman.config."+format)
	}
	found, err := config.InitDetected(path, format, repoRoot())
	if err != nil {
		return err
	}
	fmt.Fprintln(stdout, path)
	if format == config.FormatJSON || format == config.FormatBin {
		fmt.Fprintln(stdout, "this format has no comments; what each key means:")
		for _, line := range config.InitExplanations() {
			fmt.Fprintln(stdout, " ", line)
		}
	}
	if len(found.EnvFiles) > 0 {
		fmt.Fprintf(stdout, "found %s; list any to copy into worktrees under setup.env\n", strings.Join(found.EnvFiles, ", "))
	}
	return nil
}

func configSchema(a *configArgs, stdout, _ io.Writer) error {
	var data []byte
	var err error
	switch a.format {
	case "jsonschema":
		data, err = config.JSONSchema()
	case "descriptor":
		data, err = config.DescriptorSet()
	case "proto":
		data, err = contracts.Files.ReadFile("herdsman/config/v1/config.proto")
	default:
		return configUsageError("--format must be jsonschema, descriptor or proto")
	}
	if err != nil {
		return err
	}
	_, err = stdout.Write(data)
	return err
}

func configApprovals(a *configArgs, stdout, _ io.Writer) error {
	store, err := approvals.Default(os.Environ())
	if err != nil {
		return err
	}
	switch a.words[0] {
	case "list":
		if len(a.words) != 1 {
			return configUsageError("list takes no project")
		}
		held, err := store.List()
		if err != nil {
			return err
		}
		projects := make([]string, 0, len(held))
		for project := range held {
			projects = append(projects, project)
		}
		slices.Sort(projects)
		for _, project := range projects {
			for _, template := range held[project] {
				fmt.Fprintf(stdout, "%s\t%s\n", project, template)
			}
		}
		return nil
	case "clear":
		project := ""
		if len(a.words) == 2 {
			project = a.words[1]
		}
		removed, err := store.Clear(project)
		if err != nil {
			return err
		}
		fmt.Fprintf(stdout, "removed %d\n", removed)
		return nil
	default:
		return configUsageError("approvals takes list or clear")
	}
}
