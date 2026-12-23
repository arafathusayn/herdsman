package config

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/arafathusayn/herdsman/sdk/internal/encoding/tree"
)

// policyRules says how a project file's value meets the user's in the policy
// section. A repository can come from anyone, so its file may only tighten
// what the user set. internal/policy states the same rules for parsed files,
// and a test there holds the two together.
var policyRules = map[string]func(user, project *tree.Node) (*tree.Node, error){
	"policy.budget.wall":     lowerOf(durationLimit),
	"policy.budget.machine":  lowerOf(durationLimit),
	"policy.budget.cost":     lowerOf(costLimit),
	"policy.budget.tokens":   lowerOf(countLimit),
	"policy.max_agents":      lowerOf(countLimit),
	"policy.landing":         stricterOf("exact", "delegated"),
	"policy.review":          stricterOf("required", "optional"),
	"policy.profile":         stricterOf("restricted", "trusted-local"),
	"policy.deny":            listUnion,
	"policy.protected":       listUnion,
	"policy.required_checks": listUnion,
	"policy.roots":           listCommon,
}

// sideError is a value that cannot be compared, and whose file holds it.
type sideError struct {
	source string
	err    error
}

func (e *sideError) Error() string { return e.err.Error() }

// mergeProject lays the project file over the user's settings. It is merge,
// except that a policy value the user set can only be tightened.
func mergeProject(merged, layer *tree.Node, sources map[string]string) error {
	rest := clone(layer)
	held, stated := merged.Get("policy")
	section, ok := rest.Get("policy")
	if stated && ok && held.Kind == tree.Table && section.Kind == tree.Table {
		if err := tighten(held, section, "policy", sources); err != nil {
			return err
		}
	}
	merge(merged, rest, "", SourceProject, sources)
	return nil
}

// tighten settles every key both files hold and takes it out of over, so that
// what remains is stated by the project alone. Values of a wrong kind remain
// too, for binding to report.
func tighten(held, over *tree.Node, prefix string, sources map[string]string) error {
	for _, key := range slices.Clone(over.Keys()) {
		user, stated := held.Get(key)
		if !stated {
			continue
		}
		project, _ := over.Get(key)
		path := joinKey(prefix, key)
		if user.Kind != project.Kind {
			// Replacing instead of joining keeps the wrong kind visible.
			continue
		}
		if user.Kind == tree.Table {
			if err := tighten(user, project, path, sources); err != nil {
				return err
			}
			continue
		}
		rule, known := policyRules[path]
		if !known {
			return fmt.Errorf("%s: no rule says how a project file may change it", path)
		}
		chosen, err := rule(user, project)
		if err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
		if chosen != user {
			held.Set(key, chosen)
			sources[path] = SourceProject
		}
		over.Delete(key)
	}
	return nil
}

// lowerOf picks the smaller limit. limit reads a value; zero means none was
// stated.
func lowerOf(limit func(*tree.Node) (int64, error)) func(user, project *tree.Node) (*tree.Node, error) {
	return func(user, project *tree.Node) (*tree.Node, error) {
		mine, err := limit(user)
		if err != nil {
			return nil, &sideError{SourceUser, err}
		}
		theirs, err := limit(project)
		if err != nil {
			return nil, &sideError{SourceProject, err}
		}
		if theirs != 0 && (mine == 0 || theirs < mine) {
			return project, nil
		}
		return user, nil
	}
}

// stricterOf picks the strict value when either file states it. Empty means
// nothing was stated.
func stricterOf(strict, relaxed string) func(user, project *tree.Node) (*tree.Node, error) {
	check := func(node *tree.Node, source string) error {
		if node.Kind == tree.String && slices.Contains([]string{"", strict, relaxed}, node.Str) {
			return nil
		}
		return &sideError{source, fmt.Errorf("%q is not %s or %s", renderNode(node), strict, relaxed)}
	}
	return func(user, project *tree.Node) (*tree.Node, error) {
		if err := check(user, SourceUser); err != nil {
			return nil, err
		}
		if err := check(project, SourceProject); err != nil {
			return nil, err
		}
		if project.Str == strict && user.Str != strict || user.Str == "" {
			return project, nil
		}
		return user, nil
	}
}

// listUnion adds the project's new entries after the user's.
func listUnion(user, project *tree.Node) (*tree.Node, error) {
	out := clone(user)
	for _, item := range project.Items {
		if !holdsItem(out, item) {
			out.Items = append(out.Items, clone(item))
		}
	}
	if len(out.Items) == len(user.Items) {
		return user, nil
	}
	return out, nil
}

// listCommon keeps the entries both files grant. An empty list grants nothing,
// which differs from a file that states no list.
func listCommon(user, project *tree.Node) (*tree.Node, error) {
	for _, item := range project.Items {
		if item.Kind != tree.String {
			return nil, &sideError{SourceProject, fmt.Errorf("expected a string, found %s", item.Kind)}
		}
	}
	out := tree.NewArray()
	for _, item := range user.Items {
		if holdsItem(project, item) {
			out.Items = append(out.Items, clone(item))
		}
	}
	if len(out.Items) == len(user.Items) {
		return user, nil
	}
	return out, nil
}

func holdsItem(list, item *tree.Node) bool {
	return slices.ContainsFunc(list.Items, func(held *tree.Node) bool {
		return held.Kind == tree.String && item.Kind == tree.String && held.Str == item.Str
	})
}

func durationLimit(node *tree.Node) (int64, error) {
	if node.Kind == tree.String && node.Str == "" {
		return 0, nil
	}
	limit, err := time.ParseDuration(node.Str)
	if err != nil || limit <= 0 {
		return 0, fmt.Errorf("%q is not a positive duration", renderNode(node))
	}
	return int64(limit), nil
}

func countLimit(node *tree.Node) (int64, error) {
	if node.Kind != tree.Integer || node.Int < 0 {
		return 0, fmt.Errorf("%s is not zero or a positive whole number", renderNode(node))
	}
	return node.Int, nil
}

var costPattern = regexp.MustCompile(`^([0-9]+)(?:\.([0-9]{1,6}))?$`)

// costLimit reads an amount in millionths.
func costLimit(node *tree.Node) (int64, error) {
	if node.Kind == tree.String && node.Str == "" {
		return 0, nil
	}
	match := costPattern.FindStringSubmatch(strings.TrimPrefix(node.Str, "$"))
	if match == nil {
		return 0, fmt.Errorf("%q is not an amount with at most six decimals", renderNode(node))
	}
	micros, err := strconv.ParseInt(match[1]+(match[2] + "000000")[:6], 10, 64)
	if err != nil {
		return 0, fmt.Errorf("%q is too large", node.Str)
	}
	if micros == 0 {
		return 0, fmt.Errorf("%q must be positive", node.Str)
	}
	return micros, nil
}
