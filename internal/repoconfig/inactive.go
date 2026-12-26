package repoconfig

import (
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/arafathusayn/herdsman/sdk/config"
	configv1 "github.com/arafathusayn/herdsman/sdk/config/v1"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// inactiveSettings are the keys that a file may set and nothing acts on yet. A
// limit that does not hold must be said, or a person would rely on it. The
// change that makes a key hold takes it out of here and rewrites its
// description in the contract.
var inactiveSettings = []string{
	"aliases", "branch.types",
	"commit.convention", "commit.generation.summary",
	"list.columns",
	"merge.clean", "merge.land", "merge.strategy", "merge.verify",
	"policy.budget.cost", "policy.budget.machine", "policy.budget.tokens", "policy.budget.wall",
	"policy.landing", "policy.max_agents", "policy.protected", "policy.required_checks", "policy.review",
	"teardown.containers", "teardown.grace", "teardown.volumes",
}

// Inactive returns one line for each file in use, and one for the environment,
// that sets a key nothing enforces yet. The keys stay valid, so this is for a
// person to read and never a reason to stop.
func Inactive(result *config.Result) []string {
	var lines []string
	for _, path := range slices.Compact([]string{result.UserPath, result.ProjectPath}) {
		if line := InactiveIn(path); line != "" {
			lines = append(lines, line)
		}
	}
	var keys, bad []string
	for _, key := range inactiveSettings {
		if !fromEnvironment(result, key) {
			continue
		}
		keys = append(keys, key)
		if problem := badValue(result.Config.GetPolicy(), key); problem != "" {
			bad = append(bad, key+" "+problem)
		}
	}
	if len(keys) > 0 {
		lines = append(lines, inactiveLine("the environment", keys, bad))
	}
	return lines
}

// fromEnvironment reports whether a variable set the key, or an entry of it
// when it is a table.
func fromEnvironment(result *config.Result, key string) bool {
	for set, source := range result.Sources {
		if source == config.SourceEnv && (set == key || strings.HasPrefix(set, key+".")) {
			return true
		}
	}
	return false
}

// InactiveIn is the line for one file, its settings for single repositories
// included. It is empty when the file sets no such key, or cannot be read: what
// loads the file reports that.
func InactiveIn(path string) string {
	if path == "" {
		return ""
	}
	file, err := config.ReadFile(path)
	if err != nil {
		return ""
	}
	keys, bad := inactiveKeys("", file.Config)
	keys = slices.DeleteFunc(keys, func(key string) bool { return writtenByInit(file.Config, key) })
	projects := file.Config.GetProjects()
	names := make([]string, 0, len(projects))
	for name := range projects {
		names = append(names, name)
	}
	slices.Sort(names)
	var common []string
	for _, name := range names {
		more, moreBad := inactiveKeys("projects."+name+".", projects[name])
		keys, bad = append(keys, more...), append(bad, moreBad...)
		if projects[name].GetRetention() != nil {
			common = append(common, "projects."+name+".retention")
		}
	}
	var lines []string
	if len(keys) > 0 {
		lines = append(lines, inactiveLine(path, keys, bad))
	}
	if len(common) > 0 {
		lines = append(lines, path+" sets "+strings.Join(common, ", ")+", which has no effect: the limits hold for all repositories together")
	}
	return strings.Join(lines, "; ")
}

// inactiveKeys lists the inactive keys that settings hold, and what is wrong
// with the values that could not work.
func inactiveKeys(prefix string, settings *configv1.Config) (set, bad []string) {
	for _, key := range inactiveSettings {
		if !holds(settings.ProtoReflect(), key) {
			continue
		}
		set = append(set, prefix+key)
		if problem := badValue(settings.GetPolicy(), key); problem != "" {
			bad = append(bad, prefix+key+" "+problem)
		}
	}
	return set, bad
}

// writtenByInit reports whether a key has the value that config init puts, or
// once put, into every new file. Nobody chose it, so there is no one to warn.
// Init never wrote a policy key.
func writtenByInit(settings *configv1.Config, key string) bool {
	initial, found := valueAt(config.Defaults().ProtoReflect(), key)
	if !found {
		return false
	}
	value, found := valueAt(settings.ProtoReflect(), key)
	return found && value.Equal(initial)
}

// holds reports whether a message sets the key at a dotted path.
func holds(message protoreflect.Message, key string) bool {
	_, found := valueAt(message, key)
	return found
}

// valueAt is the value at a dotted path, when the message sets it.
func valueAt(message protoreflect.Message, key string) (protoreflect.Value, bool) {
	name, rest, nested := strings.Cut(key, ".")
	field := message.Descriptor().Fields().ByName(protoreflect.Name(name))
	if !message.Has(field) {
		return protoreflect.Value{}, false
	}
	if nested {
		return valueAt(message.Get(field).Message(), rest)
	}
	return message.Get(field), true
}

var costAmount = regexp.MustCompile(`^\$?[0-9]+(\.[0-9]{1,6})?$`)

// badValue says why the value of an inactive policy key could not work, or is
// empty. Nothing else reads these values, so nothing else would tell. The policy
// engine has the same rules; it is spelled again here because a command that
// only talks to the daemon may not import it. The values of the other sections
// are checked when a file is read.
func badValue(section *configv1.Policy, key string) string {
	budget := section.GetBudget()
	switch key {
	case "policy.landing":
		return notOneOf(section.GetLanding(), "exact", "delegated")
	case "policy.review":
		return notOneOf(section.GetReview(), "required", "optional")
	case "policy.budget.wall":
		return notALimit(budget.GetWall())
	case "policy.budget.machine":
		return notALimit(budget.GetMachine())
	case "policy.budget.cost":
		if cost := budget.GetCost(); cost != "" && !costAmount.MatchString(cost) {
			return fmt.Sprintf("%q is not an amount with at most six decimals", cost)
		}
	case "policy.budget.tokens":
		return negative(budget.GetTokens())
	case "policy.max_agents":
		return negative(int64(section.GetMaxAgents()))
	case "policy.protected":
		for _, pattern := range section.GetProtected() {
			if _, err := path.Match(pattern, ""); err != nil || pattern == "" {
				return fmt.Sprintf("%q is not a branch pattern", pattern)
			}
		}
	case "policy.required_checks":
		if slices.ContainsFunc(section.GetRequiredChecks(), func(name string) bool { return strings.TrimSpace(name) == "" }) {
			return "has an empty entry"
		}
	}
	return ""
}

func notOneOf(value, strict, relaxed string) string {
	if value == "" || value == strict || value == relaxed {
		return ""
	}
	return fmt.Sprintf("%q is not %s or %s", value, strict, relaxed)
}

func notALimit(value string) string {
	if limit, err := time.ParseDuration(value); value != "" && (err != nil || limit <= 0) {
		return fmt.Sprintf("%q is not a time such as 2h", value)
	}
	return ""
}

func negative(value int64) string {
	if value < 0 {
		return fmt.Sprintf("%d is negative", value)
	}
	return ""
}

func inactiveLine(where string, keys, bad []string) string {
	line := where + " sets " + strings.Join(keys, ", ") + ", which herdsman does not enforce yet"
	if len(bad) > 0 {
		line += "; these values are not valid: " + strings.Join(bad, ", ")
	}
	return line
}
