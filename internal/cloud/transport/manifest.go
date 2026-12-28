package transport

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// Tool is what the manifest of a task tool says about its requests. An adapter chooses one
// of the operations and gives values for its variables. It has no other way to ask.
type Tool struct {
	Name string
	// Host is the only host that a request goes to, always by https on port 443.
	Host string
	// KeyHeader gets the key of the connection, after KeyPrefix.
	KeyHeader, KeyPrefix string
	Operations           map[string]Operation
	Limits               []Limit
}

// Operation is a request with places for values.
type Operation struct {
	// Changes says that it can change something in the tool.
	Changes bool
	Method  string
	// Path has a variable as {name}, for a whole part between two slashes. Its value is
	// an id: letters, digits, "_" and "-".
	Path string
	// Query and Body are fixed but for each Var in them. Body is a tree of
	// map[string]any, []any and plain values, for GraphQL with the whole document. A
	// variable without a value is left out together with its name.
	Query map[string]any
	Body  any
	Vars  map[string]Spec
	// Points is what it costs at most, in a tool that counts those too.
	Points int
}

// Var stands for the value of a variable.
type Var string

// Spec says what a variable takes.
type Spec struct {
	Kind Kind
	// Most is the most bytes of its value.
	Most     int
	Optional bool
}

// Kind is the form of a value.
type Kind int

const (
	// Text is a text.
	Text Kind = iota
	// TextOrNull is a text, and null for the empty one.
	TextOrNull
	// Whole is a whole number.
	Whole
	// Texts is a JSON list of texts.
	Texts
	// Wholes is a JSON list of whole numbers.
	Wholes
)

// Limit is how much a tool takes from one payer.
type Limit struct {
	// Most is what we send in any stretch of the length Per, whatever the tool says.
	Most int
	Per  time.Duration
	// Points says that it counts the points of an operation and not the requests.
	Points bool
	// The headers in which the tool says what is left, and when it begins again: in
	// seconds of Unix time, or in milliseconds. Each can be "". When nothing is left, we
	// pause until then.
	Left, Reset  string
	Milliseconds bool
}

func (l Limit) cost(o Operation) int64 {
	if l.Points {
		return int64(o.Points)
	}
	return 1
}

var (
	hostName   = regexp.MustCompile(`^([a-z0-9]([a-z0-9-]*[a-z0-9])?\.)+[a-z]([a-z0-9-]*[a-z0-9])$`)
	headerName = regexp.MustCompile(`^[A-Za-z0-9-]+$`)
	pathPart   = regexp.MustCompile(`^([A-Za-z0-9_.-]+|\{[a-z_]+\})$`)
	idValue    = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)
)

// clone copies a manifest, so that whoever built it cannot change what was checked.
func (t Tool) clone() Tool {
	t.Limits = slices.Clone(t.Limits)
	t.Operations = maps.Clone(t.Operations)
	for name, o := range t.Operations {
		o.Query, o.Vars, o.Body = maps.Clone(o.Query), maps.Clone(o.Vars), copyBody(o.Body)
		t.Operations[name] = o
	}
	return t
}

func copyBody(v any) any {
	switch v := v.(type) {
	case []any:
		items := make([]any, len(v))
		for i, e := range v {
			items[i] = copyBody(e)
		}
		return items
	case map[string]any:
		fields := make(map[string]any, len(v))
		for key, e := range v {
			fields[key] = copyBody(e)
		}
		return fields
	}
	return v // A plain value, or something that check refuses.
}

// check finds mistakes in a manifest at the start instead of at the first request.
func (t Tool) check() error {
	if t.Name == "" || !hostName.MatchString(t.Host) || !headerName.MatchString(t.KeyHeader) || strings.ContainsAny(t.KeyPrefix, "\r\n") {
		return fmt.Errorf("the manifest of %q has a wrong name, host or header", t.Name)
	}
	for _, l := range t.Limits {
		if l.Most <= 0 || l.Per <= 0 {
			return fmt.Errorf("the manifest of %q has a limit without a number or a time", t.Name)
		}
	}
	for name, o := range t.Operations {
		if err := o.check(t.Limits); err != nil {
			return fmt.Errorf("the operation %q of %q: %w", name, t.Name, err)
		}
	}
	return nil
}

func (o Operation) check(limits []Limit) error {
	switch o.Method {
	case http.MethodGet:
		if o.Changes || o.Body != nil {
			return errors.New("a GET changes nothing and has no body")
		}
	case http.MethodPost: // It can also be a question, as in GraphQL.
	case http.MethodPut, http.MethodPatch, http.MethodDelete:
		if !o.Changes {
			return errors.New("its method changes something, and it does not say so")
		}
	default:
		return errors.New("it has no known method")
	}
	for _, l := range limits {
		if c := l.cost(o); c <= 0 || c > int64(l.Most) {
			return errors.New("it costs nothing, or more than a limit ever allows")
		}
	}
	used := map[string]bool{}
	for part := range strings.SplitSeq(strings.TrimPrefix(o.Path, "/"), "/") {
		if !strings.HasPrefix(o.Path, "/") || !pathPart.MatchString(part) || part == "." || part == ".." {
			return errors.New("its path is wrong")
		}
		if name, ok := variable(part); ok {
			if s := o.Vars[name]; s.Optional || s.Kind != Text {
				return errors.New("a variable of its path is optional or no text")
			}
			used[name] = true
		}
	}
	for _, v := range o.Query {
		if name, ok := v.(Var); ok {
			if k := o.Vars[string(name)].Kind; k != Text && k != Whole {
				return errors.New("a variable of its query is a list or can be null")
			}
			used[string(name)] = true
		} else if _, ok := v.(string); !ok {
			return errors.New("its query has something that is no text")
		}
	}
	if err := walk(o.Body, used); err != nil {
		return err
	}
	for name, s := range o.Vars {
		if !used[name] || s.Most <= 0 || s.Kind < Text || s.Kind > Wholes {
			return fmt.Errorf("its variable %q is not used, or has no size or form", name)
		}
	}
	for name := range used {
		if _, ok := o.Vars[name]; !ok {
			return fmt.Errorf("it uses %q, which is no variable of it", name)
		}
	}
	return nil
}

func variable(part string) (string, bool) {
	name, ok := strings.CutPrefix(part, "{")
	return strings.TrimSuffix(name, "}"), ok
}

func walk(v any, used map[string]bool) error {
	switch v := v.(type) {
	case nil, string, bool, int:
	case Var:
		used[string(v)] = true
	case []any:
		for _, e := range v {
			if err := walk(e, used); err != nil {
				return err
			}
		}
	case map[string]any:
		for _, e := range v {
			if err := walk(e, used); err != nil {
				return err
			}
		}
	default:
		return fmt.Errorf("its body has a %T", v)
	}
	return nil
}

// values reads the values that an adapter gave. Its error names no value.
func (o Operation) values(vars map[string]string) (map[string]any, error) {
	for name := range vars {
		if _, ok := o.Vars[name]; !ok {
			return nil, errors.New("a value for a variable that it does not have")
		}
	}
	values := map[string]any{}
	for name, s := range o.Vars {
		text, ok := vars[name]
		if !ok {
			if !s.Optional {
				return nil, fmt.Errorf("no value for %s", name)
			}
			continue
		}
		v, ok := s.value(text)
		if !ok {
			return nil, fmt.Errorf("a wrong value for %s", name)
		}
		values[name] = v
	}
	return values, nil
}

func (s Spec) value(text string) (any, bool) {
	if len(text) > s.Most || !utf8.ValidString(text) {
		return nil, false
	}
	switch s.Kind {
	case TextOrNull:
		if text == "" {
			return nil, true
		}
		return text, true
	case Whole:
		n, err := strconv.ParseInt(text, 10, 64)
		return n, err == nil && strconv.FormatInt(n, 10) == text
	case Texts:
		return list[string](text)
	case Wholes:
		return list[int64](text)
	}
	return text, true
}

func list[T any](text string) (any, bool) {
	var items []*T
	if err := json.Unmarshal([]byte(text), &items); err != nil || items == nil || slices.Contains(items, nil) {
		return nil, false
	}
	return items, true
}

// render makes the address and the body of a request.
func (o Operation) render(host string, vars map[string]string) (*url.URL, []byte, error) {
	values, err := o.values(vars)
	if err != nil {
		return nil, nil, err
	}
	parts := strings.Split(o.Path, "/")
	for i, part := range parts {
		if name, ok := variable(part); ok {
			if !idValue.MatchString(vars[name]) {
				return nil, nil, fmt.Errorf("a wrong value for %s", name)
			}
			parts[i] = vars[name]
		}
	}
	query := url.Values{}
	for key, v := range o.Query {
		if name, ok := v.(Var); ok {
			if v, ok = values[string(name)]; !ok {
				continue
			}
		}
		query.Set(key, fmt.Sprint(v))
	}
	to := &url.URL{Scheme: "https", Host: host, Path: strings.Join(parts, "/"), RawQuery: query.Encode()}
	if o.Body == nil {
		return to, nil, nil
	}
	filled, _ := fill(o.Body, values)
	body, err := json.Marshal(filled)
	if err != nil {
		return nil, nil, errors.New("its body cannot be written")
	}
	return to, body, nil
}

// fill gives a copy of v with the values in it, and false for a variable without one.
func fill(v any, values map[string]any) (any, bool) {
	switch v := v.(type) {
	case Var:
		value, ok := values[string(v)]
		return value, ok
	case []any:
		filled := []any{}
		for _, e := range v {
			if e, ok := fill(e, values); ok {
				filled = append(filled, e)
			}
		}
		return filled, true
	case map[string]any:
		filled := maps.Clone(v)
		for key, e := range v {
			if e, ok := fill(e, values); ok {
				filled[key] = e
			} else {
				delete(filled, key)
			}
		}
		return filled, true
	}
	return v, true
}
