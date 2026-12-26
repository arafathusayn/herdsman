package main

import (
	"bytes"
	"encoding/json"
	"io"
	"regexp"
	"slices"
	"sort"
	"strings"

	cliv1 "github.com/arafathusayn/herdsman/sdk/cli/v1"
	sdkversion "github.com/arafathusayn/herdsman/sdk/version"
	"google.golang.org/protobuf/encoding/protojson"
)

// The commands declare their interface only as help text, so that text is the
// source this spec is read from: what a person is told is what a tool is told.
var (
	helpFlag = regexp.MustCompile(`(^|[\s\[(|])(--[a-z0-9][a-z0-9-]*)`)
	// helpValue is what stands for a flag's value in a usage line: <name>,
	// a|b, or a mix such as pr:<n>. A bare word counts only where a bracket
	// closes right after it, since anywhere else it could be a verb.
	helpValue = regexp.MustCompile(`^[ =]((?:<[^>]+>|[a-z0-9:=.-]|\|[a-z0-9<])+)(\])?`)
	// helpFlagRow is a line of its own for one flag, below the usage lines.
	helpFlagRow    = regexp.MustCompile(`(?m)^[ \t]+(?:-[a-zA-Z], )?(--[a-z0-9][a-z0-9-]*)(?: <([^>]+)>)?`)
	helpVerbRow    = regexp.MustCompile(`(?m)^  ([a-z].*)$`)
	helpShortFlag  = regexp.MustCompile(`(^|[\s\[(|])(-[a-zA-Z])\b(?:[ =]<([^>]+)>)?`)
	helpPositional = regexp.MustCompile(`<([^>]+)>`)
	helpExitRow    = regexp.MustCompile(`^  (\d+|N)\s+(.*)$`)
	// helpDefault is a flag's own row ending in one literal value. A row that
	// says where a default comes from, "(default: ...)", declares no value.
	helpDefault = regexp.MustCompile(`(?m)^[ \t]+(--[a-z0-9][a-z0-9-]*)\b.*\(default ([^\s():]+)\)[ \t]*$`)
)

// builtinCommands are answered by the dispatcher in run, not registered.
var builtinCommands = []command{
	{name: "help", summary: "Print the commands.", help: helpHelp},
	{name: "version", summary: "Print the version, commit and platform.", help: versionHelp},
	{name: "web", summary: "Serve the web app and print its URL, with a one-run token, and a QR code.", help: webHelp},
}

// writeSpecCLI prints every command as indented JSON. Indenting also removes
// the whitespace protojson varies between builds, so the bytes are stable.
func writeSpecCLI(w io.Writer) error {
	all := append([]command{}, builtinCommands...)
	for _, c := range commands {
		all = append(all, c)
	}
	sort.Slice(all, func(i, j int) bool { return all[i].name < all[j].name })
	document := &cliv1.CliSpec{Contract: sdkversion.Version}
	for _, c := range all {
		document.Commands = append(document.Commands, commandSpec(c))
	}
	data, err := protojson.Marshal(document)
	if err != nil {
		return err
	}
	var out bytes.Buffer
	// What protojson just wrote is valid JSON, so this cannot fail.
	_ = json.Indent(&out, data, "", "  ")
	out.WriteByte('\n')
	_, err = w.Write(out.Bytes())
	return err
}

func commandSpec(c command) *cliv1.CommandSpec {
	spec := specFromHelp(c.name, c.help)
	spec.Summary = c.summary
	names := make([]string, 0, len(c.subHelp))
	for name := range c.subHelp {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		spec.Subcommands = append(spec.Subcommands, specFromUsage(name, c.subHelp[name], ownForms(name, usageLines(c.subHelp[name]))))
	}
	return spec
}

func specFromHelp(name, help string) *cliv1.CommandSpec {
	return specFromUsage(name, help, usageLines(help))
}

// ownForms are the usage lines that name the subcommand, or all of them when
// none does. Several subcommands can share one help text.
func ownForms(name string, usage []string) []string {
	own := slices.DeleteFunc(slices.Clone(usage), func(line string) bool { return !slices.Contains(strings.Fields(line), name) })
	if len(own) == 0 {
		return usage
	}
	return own
}

func specFromUsage(name, help string, usage []string) *cliv1.CommandSpec {
	spec := &cliv1.CommandSpec{Name: name, Help: help}
	if help == "" {
		return spec
	}
	spec.Usage = usage
	spec.Flags = flagsIn(help, spec.Usage)
	spec.ExitCodes = exitCodesIn(help)
	seen := map[string]bool{}
	for _, usage := range spec.Usage {
		for _, match := range helpPositional.FindAllStringSubmatch(withoutFlags(usage), -1) {
			if !seen[match[1]] {
				seen[match[1]] = true
				spec.Positionals = append(spec.Positionals, &cliv1.PositionalSpec{Name: match[1]})
			}
		}
	}
	return spec
}

// usageFlag is a flag at one place of a usage line.
type usageFlag struct {
	name, value string
	start, end  int
}

// usageFlagsIn finds the long flags of a usage line with their values. An
// --experimental- flag only switches a command on, so what follows it is the
// command's own argument.
func usageFlagsIn(usage string) []usageFlag {
	var flags []usageFlag
	for _, at := range helpFlag.FindAllStringSubmatchIndex(usage, -1) {
		flag := usageFlag{name: usage[at[4]:at[5]], start: at[4], end: at[5]}
		match := helpValue.FindStringSubmatch(usage[flag.end:])
		if match != nil && !strings.HasPrefix(match[1], "-") && !strings.HasPrefix(flag.name, "--experimental-") {
			value := strings.TrimSuffix(match[1], "...")
			if strings.ContainsAny(value, "<|") || match[2] != "" {
				flag.value, flag.end = value, flag.end+1+len(value)
			}
		}
		flags = append(flags, flag)
	}
	return flags
}

func withoutFlags(usage string) string {
	var out strings.Builder
	last := 0
	for _, flag := range usageFlagsIn(usage) {
		out.WriteString(usage[last:flag.start])
		last = flag.end
	}
	out.WriteString(usage[last:])
	return helpShortFlag.ReplaceAllString(out.String(), "$1")
}

// usageLines are the "usage:" line and the forms listed directly under it. A
// line there that does not start a form continues the one above it.
func usageLines(help string) []string {
	var usage []string
	inUsage := false
	for _, line := range strings.Split(help, "\n") {
		rest, found := strings.CutPrefix(line, "usage: ")
		trimmed := strings.TrimSpace(line)
		switch {
		case found:
			usage = append(usage, strings.TrimSpace(rest))
			inUsage = true
		case inUsage && strings.HasPrefix(trimmed, "herdsman "):
			usage = append(usage, trimmed)
		case inUsage && trimmed != "" && strings.HasPrefix(line, "       "):
			usage[len(usage)-1] += " " + trimmed
		default:
			inUsage = false
		}
	}
	return usage
}

// flagsIn finds the flags of the usage lines and the long flags that have a
// line of their own below them. Flags elsewhere in the text are not read, since
// prose also quotes other programs.
func flagsIn(help string, usage []string) []*cliv1.FlagSpec {
	values := map[string]string{}
	short := map[string]bool{}
	for _, line := range append(verbForms(help, usage), usage...) {
		for _, flag := range usageFlagsIn(line) {
			values[flag.name] = joinValues(values[flag.name], flag.value)
		}
		for _, match := range helpShortFlag.FindAllStringSubmatch(line, -1) {
			short[match[2]] = true
			values[match[2]] = match[3]
		}
	}
	for _, match := range helpFlagRow.FindAllStringSubmatch(help, -1) {
		if value, known := values[match[1]]; !known || value == "" {
			values[match[1]] = match[2]
		}
	}
	defaults := map[string]string{}
	for _, match := range helpDefault.FindAllStringSubmatch(help, -1) {
		defaults[match[1]] = match[2]
	}
	names := make([]string, 0, len(values))
	for name := range values {
		names = append(names, name)
	}
	sort.Strings(names)
	flags := make([]*cliv1.FlagSpec, 0, len(names))
	for _, name := range names {
		flag := &cliv1.FlagSpec{Name: name, ValueName: valueName(values[name]), DefaultValue: defaults[name]}
		if short[name] {
			flag.Short = name
		}
		flags = append(flags, flag)
	}
	return flags
}

// verbForms are the forms a command lists as indented rows when its usage line
// says only <command> or <verb>. What a row says after a gap is prose.
func verbForms(help string, usage []string) []string {
	if len(usage) == 0 || !strings.Contains(usage[0], " <command>") && !strings.Contains(usage[0], " <verb>") {
		return nil
	}
	var forms []string
	for _, match := range helpVerbRow.FindAllStringSubmatch(help, -1) {
		form, _, _ := strings.Cut(match[1], "   ")
		forms = append(forms, form)
	}
	return forms
}

// joinValues is what a flag takes when two forms of a command write it
// differently: every choice of two lists, or the list rather than a name.
func joinValues(a, b string) string {
	list := func(value string) bool { return value != "" && !strings.Contains(value, "<") }
	switch {
	case a == "" || (!list(a) && list(b)):
		return b
	case !list(a) || !list(b):
		return a
	}
	choices := strings.Split(a, "|")
	for _, choice := range strings.Split(b, "|") {
		if !slices.Contains(choices, choice) {
			choices = append(choices, choice)
		}
	}
	return strings.Join(choices, "|")
}

// valueName drops the brackets of a value that is one name and nothing else.
func valueName(value string) string {
	if strings.LastIndex(value, "<") == 0 && strings.HasSuffix(value, ">") {
		return value[1 : len(value)-1]
	}
	return value
}

// exitCodesIn reads the table under "exit codes:"; a more deeply indented line
// continues the row above it, and a blank line ends the table.
func exitCodesIn(help string) []*cliv1.ExitCodeSpec {
	var rows []*cliv1.ExitCodeSpec
	inTable := false
	for _, line := range strings.Split(help, "\n") {
		switch {
		case strings.EqualFold(line, "exit codes:"):
			inTable = true
		case !inTable:
		case strings.TrimSpace(line) == "":
			inTable = false
		default:
			if match := helpExitRow.FindStringSubmatch(line); match != nil {
				rows = append(rows, &cliv1.ExitCodeSpec{Code: match[1], Meaning: match[2]})
			} else if len(rows) > 0 {
				last := rows[len(rows)-1]
				last.Meaning += " " + strings.TrimSpace(line)
			}
		}
	}
	return rows
}
