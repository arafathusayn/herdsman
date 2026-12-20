// Package apischema validates herdr socket API lines against herdr's bundled
// JSON schema using the draft 2020-12 keyword subset that schema uses.
package apischema

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
)

// Schema is a loaded herdr API schema document.
type Schema struct {
	root          map[string]any
	schemas       map[string]any
	protocol      int
	schemaVersion int
	patterns      map[string]*regexp.Regexp
}

var rootKeywords = map[string]bool{
	"$schema": true, "title": true, "protocol": true, "schema_version": true, "schemas": true,
}

var schemaKeywords = map[string]bool{
	"$schema": true, "title": true, "description": true, "default": true, "format": true,
	"$ref": true, "type": true, "properties": true, "$defs": true, "required": true,
	"additionalProperties": true, "propertyNames": true, "items": true,
	"oneOf": true, "anyOf": true, "const": true, "enum": true,
	"minimum": true, "maximum": true, "maxProperties": true, "pattern": true,
}

var validTypes = map[string]bool{
	"object": true, "array": true, "string": true, "integer": true, "number": true, "boolean": true, "null": true,
}

// Load parses a schema document and checks that every node uses only the
// supported keyword subset and that every local $ref resolves.
func Load(data []byte) (*Schema, error) {
	v, err := decodeOne(data)
	if err != nil {
		return nil, fmt.Errorf("apischema: %w", err)
	}
	root, ok := v.(map[string]any)
	if !ok {
		return nil, errors.New("apischema: document is not an object")
	}
	for k := range root {
		if !rootKeywords[k] {
			return nil, fmt.Errorf("apischema: unsupported root keyword %q", k)
		}
	}
	s := &Schema{root: root, patterns: map[string]*regexp.Regexp{}}
	if raw, ok := root["protocol"]; ok {
		n, err := intValue(raw)
		if err != nil || n < 0 {
			return nil, fmt.Errorf("apischema: protocol %v: want non-negative integer", raw)
		}
		s.protocol = n
	}
	if raw, ok := root["schema_version"]; ok {
		n, err := intValue(raw)
		if err != nil || n < 0 {
			return nil, fmt.Errorf("apischema: schema_version %v: want non-negative integer", raw)
		}
		s.schemaVersion = n
	}
	schemas, ok := root["schemas"].(map[string]any)
	if !ok || len(schemas) == 0 {
		return nil, errors.New("apischema: schemas must be a non-empty object")
	}
	s.schemas = schemas
	visited := map[string]bool{}
	for _, name := range s.names() {
		node := schemas[name]
		if err := s.checkSchema("#/schemas/"+escapePointer(name), node, visited); err != nil {
			return nil, err
		}
	}
	return s, nil
}

// Protocol is the protocol field declared by the schema document.
func (s *Schema) Protocol() int { return s.protocol }

// SchemaVersion is the schema_version field declared by the document.
func (s *Schema) SchemaVersion() int { return s.schemaVersion }

// Has reports whether a top-level schema with the given name exists.
func (s *Schema) Has(name string) bool {
	_, ok := s.schemas[name]
	return ok
}

func (s *Schema) names() []string {
	names := make([]string, 0, len(s.schemas))
	for name := range s.schemas {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

func (s *Schema) checkSchema(path string, node any, visited map[string]bool) error {
	if _, ok := node.(bool); ok {
		return nil
	}
	n, ok := node.(map[string]any)
	if !ok {
		return fmt.Errorf("%s: schema must be an object or boolean", path)
	}
	if visited[path] {
		return nil
	}
	visited[path] = true
	for k, v := range n {
		if !schemaKeywords[k] {
			return fmt.Errorf("%s: unsupported keyword %q", path, k)
		}
		switch k {
		case "$schema", "title", "description", "format":
			if _, ok := v.(string); !ok {
				return fmt.Errorf("%s: %s must be a string", path, k)
			}
		case "default", "const":
		case "$ref":
			ref, ok := v.(string)
			if !ok {
				return fmt.Errorf("%s: $ref must be a string", path)
			}
			if !strings.HasPrefix(ref, "#/") {
				return fmt.Errorf("%s: remote or non-local $ref %q", path, ref)
			}
			target, err := s.resolvePointer(ref)
			if err != nil {
				return fmt.Errorf("%s: $ref %q: %w", path, ref, err)
			}
			if err := s.checkSchema(ref, target, visited); err != nil {
				return err
			}
		case "type":
			switch tv := v.(type) {
			case string:
				if !validTypes[tv] {
					return fmt.Errorf("%s: unknown type %q", path, tv)
				}
			case []any:
				if len(tv) == 0 {
					return fmt.Errorf("%s: type array is empty", path)
				}
				for _, item := range tv {
					t, ok := item.(string)
					if !ok || !validTypes[t] {
						return fmt.Errorf("%s: unknown type %v", path, item)
					}
				}
			default:
				return fmt.Errorf("%s: type must be a string or array", path)
			}
		case "properties", "$defs":
			m, ok := v.(map[string]any)
			if !ok {
				return fmt.Errorf("%s: %s must be an object", path, k)
			}
			for _, name := range sortedKeys(m) {
				subPath := path + "/" + k + "/" + escapePointer(name)
				if err := s.checkSchema(subPath, m[name], visited); err != nil {
					return err
				}
			}
		case "required":
			arr, ok := v.([]any)
			if !ok {
				return fmt.Errorf("%s: required must be an array", path)
			}
			for _, item := range arr {
				if _, ok := item.(string); !ok {
					return fmt.Errorf("%s: required entries must be strings", path)
				}
			}
		case "additionalProperties", "propertyNames", "items":
			if _, isList := v.([]any); isList {
				return fmt.Errorf("%s: %s must be a schema, not an array", path, k)
			}
			if err := s.checkSchema(path+"/"+k, v, visited); err != nil {
				return err
			}
		case "oneOf", "anyOf":
			arr, ok := v.([]any)
			if !ok || len(arr) == 0 {
				return fmt.Errorf("%s: %s must be a non-empty array", path, k)
			}
			for i, sub := range arr {
				if err := s.checkSchema(fmt.Sprintf("%s/%s/%d", path, k, i), sub, visited); err != nil {
					return err
				}
			}
		case "enum":
			arr, ok := v.([]any)
			if !ok || len(arr) == 0 {
				return fmt.Errorf("%s: enum must be a non-empty array", path)
			}
		case "minimum", "maximum":
			if _, err := toRat(v); err != nil {
				return fmt.Errorf("%s: %s %v: %w", path, k, v, err)
			}
		case "maxProperties":
			n, err := intValue(v)
			if err != nil || n < 0 {
				return fmt.Errorf("%s: maxProperties %v: want non-negative integer", path, v)
			}
		case "pattern":
			pat, ok := v.(string)
			if !ok {
				return fmt.Errorf("%s: pattern must be a string", path)
			}
			re, err := regexp.Compile(pat)
			if err != nil {
				return fmt.Errorf("%s: pattern %q: %w", path, pat, err)
			}
			s.patterns[pat] = re
		}
	}
	return nil
}

func (s *Schema) resolvePointer(ref string) (any, error) {
	if !strings.HasPrefix(ref, "#/") {
		return nil, fmt.Errorf("not a local pointer")
	}
	var cur any = s.root
	for _, raw := range strings.Split(ref[2:], "/") {
		tok := unescapePointer(raw)
		m, ok := cur.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("cannot resolve %q", ref)
		}
		cur, ok = m[tok]
		if !ok {
			return nil, fmt.Errorf("cannot resolve %q", ref)
		}
	}
	return cur, nil
}

// Validate checks one JSON value against the named top-level schema.
func (s *Schema) Validate(name string, data []byte) error {
	node, ok := s.schemas[name]
	if !ok {
		return fmt.Errorf("apischema: unknown schema %q", name)
	}
	v, err := decodeOne(data)
	if err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	if err := s.validate(node, name, v, "", 0); err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	return nil
}

func (s *Schema) validate(node any, schemaName string, value any, path string, depth int) error {
	if depth > 512 {
		return fmt.Errorf("%s: schema recursion limit exceeded", displayPath(path))
	}
	switch n := node.(type) {
	case bool:
		if n {
			return nil
		}
		return fmt.Errorf("%s: value rejected by false schema", displayPath(path))
	case map[string]any:
		return s.validateObjectSchema(n, schemaName, value, path, depth)
	default:
		return fmt.Errorf("%s: invalid schema node %T", displayPath(path), node)
	}
}

func (s *Schema) validateObjectSchema(n map[string]any, schemaName string, value any, path string, depth int) error {
	if ref, ok := n["$ref"].(string); ok {
		target, err := s.resolvePointer(ref)
		if err != nil {
			return fmt.Errorf("%s: $ref %q: %w", displayPath(path), ref, err)
		}
		if err := s.validate(target, schemaName, value, path, depth+1); err != nil {
			return err
		}
	}
	if c, ok := n["const"]; ok && !jsonEqual(c, value) {
		return fmt.Errorf("%s: value %s does not equal const %s", displayPath(path), compact(value), compact(c))
	}
	if e, ok := n["enum"].([]any); ok {
		found := false
		for _, item := range e {
			if jsonEqual(item, value) {
				found = true
				break
			}
		}
		if !found {
			return fmt.Errorf("%s: value %s is not in enum", displayPath(path), compact(value))
		}
	}
	if tv, ok := n["type"]; ok && !typeAllowed(tv, value) {
		return fmt.Errorf("%s: %s has wrong type, want %v", displayPath(path), valueKind(value), tv)
	}
	if branches, ok := n["oneOf"].([]any); ok {
		matches := 0
		var errs []error
		for _, branch := range branches {
			err := s.validate(branch, schemaName, value, path, depth+1)
			if err == nil {
				matches++
			} else {
				errs = append(errs, err)
			}
		}
		if matches == 0 {
			return fmt.Errorf("%s: matches 0 of %d oneOf branches: %w", displayPath(path), len(branches), bestBranchError(errs))
		}
		if matches > 1 {
			return fmt.Errorf("%s: matches %d of %d oneOf branches, want exactly 1", displayPath(path), matches, len(branches))
		}
	}
	if branches, ok := n["anyOf"].([]any); ok {
		matches := 0
		var errs []error
		for _, branch := range branches {
			err := s.validate(branch, schemaName, value, path, depth+1)
			if err == nil {
				matches++
			} else {
				errs = append(errs, err)
			}
		}
		if matches == 0 {
			return fmt.Errorf("%s: does not match any of %d anyOf branches: %w", displayPath(path), len(branches), bestBranchError(errs))
		}
	}
	if num, ok := value.(json.Number); ok {
		rat, err := toRat(num)
		if err != nil {
			return fmt.Errorf("%s: %w", displayPath(path), err)
		}
		if minv, ok := n["minimum"]; ok {
			minRat, err := toRat(minv)
			if err == nil && rat.Cmp(minRat) < 0 {
				return fmt.Errorf("%s: %s is below minimum %s", displayPath(path), num, minv)
			}
		}
		if maxv, ok := n["maximum"]; ok {
			maxRat, err := toRat(maxv)
			if err == nil && rat.Cmp(maxRat) > 0 {
				return fmt.Errorf("%s: %s is above maximum %s", displayPath(path), num, maxv)
			}
		}
	}
	if str, ok := value.(string); ok {
		if pat, ok := n["pattern"].(string); ok {
			if re := s.patterns[pat]; re != nil && !re.MatchString(str) {
				return fmt.Errorf("%s: %q does not match pattern %q", displayPath(path), str, pat)
			}
		}
	}
	if obj, ok := value.(map[string]any); ok {
		if req, ok := n["required"].([]any); ok {
			for _, item := range req {
				name, _ := item.(string)
				if _, present := obj[name]; !present {
					return fmt.Errorf("%s: missing required property %q", displayPath(path), name)
				}
			}
		}
		if maxv, ok := n["maxProperties"]; ok {
			max, err := intValue(maxv)
			if err != nil {
				return fmt.Errorf("%s: maxProperties: %w", displayPath(path), err)
			}
			if len(obj) > max {
				return fmt.Errorf("%s: maxProperties %d exceeded by %d", displayPath(path), max, len(obj))
			}
		}
		props, _ := n["properties"].(map[string]any)
		for _, name := range sortedKeys(obj) {
			keyPath := joinPath(path, name)
			if propSchema, ok := props[name]; ok {
				if err := s.validate(propSchema, schemaName, obj[name], keyPath, depth+1); err != nil {
					return err
				}
				continue
			}
			if pn, ok := n["propertyNames"]; ok {
				if err := s.validate(pn, schemaName, name, keyPath, depth+1); err != nil {
					return fmt.Errorf("%s: propertyName: %w", keyPath, err)
				}
			}
			if ap, ok := n["additionalProperties"]; ok {
				if err := s.validate(ap, schemaName, obj[name], keyPath, depth+1); err != nil {
					return fmt.Errorf("%s: additionalProperties: %w", keyPath, err)
				}
			}
		}
	}
	if arr, ok := value.([]any); ok {
		if items, ok := n["items"]; ok {
			for i, item := range arr {
				if err := s.validate(items, schemaName, item, joinArrayPath(path, i), depth+1); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func typeAllowed(spec any, value any) bool {
	switch t := spec.(type) {
	case string:
		return matchesType(t, value)
	case []any:
		for _, item := range t {
			if name, ok := item.(string); ok && matchesType(name, value) {
				return true
			}
		}
	}
	return false
}

func matchesType(name string, value any) bool {
	switch name {
	case "null":
		return value == nil
	case "boolean":
		_, ok := value.(bool)
		return ok
	case "string":
		_, ok := value.(string)
		return ok
	case "number":
		_, ok := value.(json.Number)
		return ok
	case "integer":
		n, ok := value.(json.Number)
		if !ok {
			return false
		}
		rat, err := toRat(n)
		return err == nil && rat.IsInt()
	case "array":
		_, ok := value.([]any)
		return ok
	case "object":
		_, ok := value.(map[string]any)
		return ok
	}
	return false
}

func valueKind(value any) string {
	switch value.(type) {
	case nil:
		return "null"
	case bool:
		return "boolean"
	case string:
		return "string"
	case json.Number:
		return "number"
	case []any:
		return "array"
	case map[string]any:
		return "object"
	default:
		return fmt.Sprintf("%T", value)
	}
}

func jsonEqual(a, b any) bool {
	if an, ok := a.(json.Number); ok {
		bn, ok := b.(json.Number)
		if !ok {
			return false
		}
		ar, err := toRat(an)
		if err != nil {
			return false
		}
		br, err := toRat(bn)
		return err == nil && ar.Cmp(br) == 0
	}
	switch av := a.(type) {
	case nil:
		return b == nil
	case bool:
		bv, ok := b.(bool)
		return ok && av == bv
	case string:
		bv, ok := b.(string)
		return ok && av == bv
	case []any:
		bv, ok := b.([]any)
		if !ok || len(av) != len(bv) {
			return false
		}
		for i := range av {
			if !jsonEqual(av[i], bv[i]) {
				return false
			}
		}
		return true
	case map[string]any:
		bv, ok := b.(map[string]any)
		if !ok || len(av) != len(bv) {
			return false
		}
		for k, v := range av {
			other, present := bv[k]
			if !present || !jsonEqual(v, other) {
				return false
			}
		}
		return true
	}
	return false
}

func toRat(v any) (*big.Rat, error) {
	n, ok := v.(json.Number)
	if !ok {
		return nil, fmt.Errorf("%v is not a number", v)
	}
	rat := new(big.Rat)
	if _, ok := rat.SetString(n.String()); !ok {
		return nil, fmt.Errorf("bad number %q", n)
	}
	return rat, nil
}

func intValue(v any) (int, error) {
	n, ok := v.(json.Number)
	if !ok {
		return 0, fmt.Errorf("%v is not an integer", v)
	}
	i, err := strconv.ParseInt(n.String(), 10, 64)
	if err != nil {
		return 0, fmt.Errorf("%q is not an integer", n)
	}
	return int(i), nil
}

func decodeOne(data []byte) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	var extra any
	err := dec.Decode(&extra)
	if err == io.EOF {
		return v, nil
	}
	if err == nil {
		return nil, errors.New("trailing data after JSON value")
	}
	return nil, fmt.Errorf("trailing data after JSON value: %w", err)
}

func joinPath(path, key string) string {
	if path == "" {
		return "/" + key
	}
	return path + "/" + key
}

func joinArrayPath(path string, i int) string {
	if path == "" {
		return "/" + strconv.Itoa(i)
	}
	return path + "/" + strconv.Itoa(i)
}

func displayPath(path string) string {
	if path == "" {
		return "/"
	}
	return path
}

func bestBranchError(errs []error) error {
	var best error
	bestScore := -1
	for _, err := range errs {
		if err == nil {
			continue
		}
		score := branchScore(err)
		if score > bestScore {
			best, bestScore = err, score
		}
	}
	if best == nil {
		return errors.New("no branch error")
	}
	return best
}

func branchScore(err error) int {
	s := err.Error()
	if !strings.HasPrefix(s, "/") {
		return 0
	}
	idx := strings.Index(s, ": ")
	if idx <= 0 {
		return 0
	}
	score := strings.Count(s[:idx], "/") * 10
	if strings.Contains(s[idx+2:], "const") {
		score -= 5
	}
	return score
}

func compact(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return fmt.Sprint(v)
	}
	return string(b)
}

func sortedKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

func escapePointer(s string) string {
	s = strings.ReplaceAll(s, "~", "~0")
	return strings.ReplaceAll(s, "/", "~1")
}

func unescapePointer(s string) string {
	s = strings.ReplaceAll(s, "~1", "/")
	return strings.ReplaceAll(s, "~0", "~")
}
