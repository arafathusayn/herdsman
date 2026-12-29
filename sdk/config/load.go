// Package config loads the herdsman configuration: it finds the files, decodes
// any of the four formats into one generic tree, layers them, and binds the
// result to the generated message through its descriptor.
package config

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"

	configv1 "github.com/arafathusayn/herdsman/sdk/config/v1"
	"github.com/arafathusayn/herdsman/sdk/internal/encoding/toml"
	"github.com/arafathusayn/herdsman/sdk/internal/encoding/tree"
	"github.com/arafathusayn/herdsman/sdk/internal/encoding/yaml"
	"google.golang.org/protobuf/reflect/protoreflect"
)

const envConfigPath = "HERDSMAN_CONFIG"

// projectFormats are the extensions a discovered project file can have.
var projectFormats = []string{"toml", "json", "yaml", "yml", "bin"}

// userFormats are the extensions of the user file, which is always text.
var userFormats = []string{"toml", "json", "yaml"}

// Options says where to look. The zero value reads the real machine.
type Options struct {
	// ConfigPath is a file named by the caller, the strongest choice.
	ConfigPath string
	// RepoRoot enables discovery next to and inside a repository.
	RepoRoot string
	// UserDir holds the user file; empty means the standard folder.
	UserDir string
	// ProjectKey selects the user file's overrides for one repository.
	ProjectKey string
	// Flags are command-line values by dotted key.
	Flags map[string]string
	// Environ replaces the process environment when not nil.
	Environ []string
	// Strict turns every warning into an error.
	Strict bool
}

// Result is a loaded configuration.
type Result struct {
	Config *configv1.Config
	// Sources maps each dotted key to where its value came from.
	Sources map[string]string
	// Warnings lists unknown keys, in the order they were found.
	Warnings []Warning
	// ProjectPath is the project file used, or empty.
	ProjectPath string
	// UserPath is the user file used, or empty.
	UserPath string
	// ProjectKey is the name of the user file's overrides that apply, as the
	// file writes it. It is empty when none do.
	ProjectKey string

	tree       *tree.Node
	overrides  *tree.Node      // The overrides that apply, or nil.
	overridden map[string]bool // The keys they set.
}

// Overridden reports whether a key's value in force comes from the user file's
// overrides for this repository. Its source is SourceUser either way.
func (r *Result) Overridden(key string) bool {
	return r.Sources[key] == SourceUser && r.overridden[key]
}

// Overrides are the user file's settings for this repository alone, or nil when
// it has none.
func (r *Result) Overrides() (*configv1.Config, error) {
	if r.overrides == nil {
		return nil, nil
	}
	msg := &configv1.Config{}
	if err := bindMessage(r.overrides, msg.ProtoReflect(), ""); err != nil {
		return nil, err
	}
	return msg, nil
}

// Get returns the effective value of a dotted key as text.
func (r *Result) Get(key string) (string, error) {
	resolved, err := resolveKey(key, configDescriptor())
	if err != nil {
		return "", err
	}
	node, ok := r.tree.Lookup(resolved.segments...)
	if !ok {
		return "", fmt.Errorf("%s: not set", key)
	}
	return renderNode(node), nil
}

func configDescriptor() protoreflect.MessageDescriptor {
	return (&configv1.Config{}).ProtoReflect().Descriptor()
}

// Load layers defaults, the user file, the project file, the environment and
// flags, weakest first. In the policy section the project file can only tighten
// what the user file sets.
func Load(opts Options) (*Result, error) {
	environ := opts.Environ
	if environ == nil {
		environ = os.Environ()
	}
	md := configDescriptor()
	rep := &report{strict: opts.Strict}
	sources := map[string]string{}
	merged := tree.NewTable()
	merge(merged, messageTree(Defaults().ProtoReflect()), "", SourceDefault, sources)
	result := &Result{Sources: sources}

	projectPath, err := findProjectFile(opts, environ)
	if err != nil {
		return nil, err
	}
	if projectPath == "" {
		implied, _, err := detected(opts.RepoRoot)
		if err != nil {
			return nil, err
		}
		merge(merged, messageTree(implied.ProtoReflect()), "", SourceDefault, sources)
	}
	userPath, err := findUserFile(opts, environ)
	if err != nil {
		return nil, err
	}
	if userPath != "" {
		layer, err := readLayer(userPath, rep)
		if err != nil {
			return nil, err
		}
		if err := checkUsageSource(userPath, layer, true); err != nil {
			return nil, err
		}
		result.UserPath = userPath
		if result.overrides, result.overridden = applyUserLayer(merged, layer, opts.ProjectKey, sources); result.overrides != nil {
			result.ProjectKey = opts.ProjectKey
		}
	}
	if projectPath != "" {
		named := opts.ConfigPath != "" || lookupEnv(environ, envConfigPath) != ""
		layer, err := readLayer(projectPath, rep)
		if err != nil {
			if file, ok := errors.AsType[*fileError](err); ok {
				file.found = !named
			}
			return nil, err
		}
		if err := checkUsageSource(projectPath, layer, named); err != nil {
			return nil, err
		}
		result.ProjectPath = projectPath
		if err := mergeProject(merged, layer, sources); err != nil {
			file := &fileError{path: projectPath, err: err}
			var side *sideError
			if errors.As(err, &side) && side.source == SourceUser {
				file.path = userPath
			}
			return nil, file
		}
	}
	if err := applyEnvironment(merged, environ, md, rep, sources); err != nil {
		return nil, err
	}
	if err := applyFlags(merged, opts.Flags, md, sources); err != nil {
		return nil, err
	}
	if node, ok := merged.Lookup("schema", "version"); ok {
		if err := checkSchemaVersion(node); err != nil {
			return nil, err
		}
	}
	// Each file was checked by itself, and two of them can still disagree.
	if err := checkUsage(merged); err != nil {
		return nil, err
	}
	msg := &configv1.Config{}
	if err := bindMessage(merged, msg.ProtoReflect(), ""); err != nil {
		return nil, err
	}
	result.Config, result.tree, result.Warnings = msg, merged, rep.warnings
	return result, nil
}

// applyUserLayer lays down the general settings, then the chosen repository's
// overrides, which it returns with the keys they set. The overrides table itself
// is not a setting of the result.
func applyUserLayer(merged, layer *tree.Node, projectKey string, sources map[string]string) (*tree.Node, map[string]bool) {
	projects, _ := layer.Get("projects")
	general := clone(layer)
	general.Delete("projects")
	merge(merged, general, "", SourceUser, sources)
	if projects == nil || projectKey == "" {
		return nil, nil
	}
	override, ok := projects.Get(projectKey)
	if !ok {
		return nil, nil
	}
	merge(merged, override, "", SourceUser, sources)
	set := map[string]string{}
	recordSources(override, "", SourceUser, set)
	overridden := make(map[string]bool, len(set))
	for key := range set {
		overridden[key] = true
	}
	return override, overridden
}

// ProjectKeys lists the names of the repositories a file has overrides for. It
// does not look at the values, so a mistake in the settings for one repository
// stays that repository's.
func ProjectKeys(path string) ([]string, error) {
	layer, err := readLayer(path, &report{})
	if err != nil {
		return nil, err
	}
	projects, ok := layer.Get("projects")
	if !ok || projects.Kind != tree.Table {
		return nil, nil
	}
	return slices.Clone(projects.Keys()), nil
}

// ProjectSettings lists, for each repository a file has overrides for, the
// dotted keys they set, the tables among them and keys this build does not
// define included. Like ProjectKeys it does not look at the values.
func ProjectSettings(path string) (map[string][]string, error) {
	names, err := ProjectKeys(path)
	if err != nil {
		return nil, err
	}
	rep := &report{}
	layer, err := readLayer(path, rep)
	if err != nil {
		return nil, err
	}
	out := make(map[string][]string, len(names))
	for _, name := range names {
		node, _ := layer.Lookup("projects", name)
		out[name] = dottedKeys(node, "")
		for _, warning := range rep.warnings {
			if key, found := strings.CutPrefix(warning.Key, joinKey(joinKey("projects", name), "")); found {
				out[name] = append(out[name], key)
			}
		}
	}
	return out, nil
}

func dottedKeys(node *tree.Node, prefix string) []string {
	if node == nil || node.Kind != tree.Table {
		return nil
	}
	var out []string
	for _, key := range node.Keys() {
		child, _ := node.Get(key)
		out = append(append(out, prefix+key), dottedKeys(child, prefix+key+".")...)
	}
	return out
}

// ReadFile reads one file on its own, with no defaults and no other layer.
func ReadFile(path string) (*Result, error) {
	rep := &report{}
	layer, err := readLayer(path, rep)
	if err != nil {
		return nil, err
	}
	msg := &configv1.Config{}
	if err := bindMessage(layer, msg.ProtoReflect(), ""); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if rep.wire != nil {
		carryUnknown(rep.wire.ProtoReflect(), msg.ProtoReflect())
	}
	sources := map[string]string{}
	recordSources(layer, "", SourceProject, sources)
	return &Result{Config: msg, tree: layer, Sources: sources, Warnings: rep.warnings, ProjectPath: path}, nil
}

// readLayer decodes a file into a checked, canonical tree.
func readLayer(path string, rep *report) (*tree.Node, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	format, err := formatOf(path)
	if err != nil {
		return nil, err
	}
	layer, err := decodeLayer(format, data, rep)
	if err != nil {
		return nil, &fileError{path: path, err: err}
	}
	return layer, nil
}

func decodeLayer(format string, data []byte, rep *report) (*tree.Node, error) {
	var root *tree.Node
	var err error
	if format == FormatBin {
		root, err = decodeBin(data, rep)
	} else {
		root, err = decodeText(format, data)
	}
	if err != nil {
		return nil, err
	}
	layer, err := normalize(root, configDescriptor(), "", false, rep)
	if err != nil {
		return nil, err
	}
	if err := checkLayer(layer); err != nil {
		return nil, err
	}
	return layer, nil
}

func checkLayer(layer *tree.Node) error {
	if node, ok := layer.Lookup("schema", "version"); ok {
		if err := checkSchemaVersion(node); err != nil {
			return err
		}
	}
	if err := checkUsage(layer); err != nil {
		return err
	}
	projects, ok := layer.Get("projects")
	if !ok {
		return nil
	}
	for _, name := range projects.Keys() {
		override, _ := projects.Get(name)
		for _, forbidden := range []string{"projects", "aliases"} {
			if _, found := override.Get(forbidden); found {
				return fmt.Errorf("projects.%s: %s cannot be overridden per repository", name, forbidden)
			}
		}
		if keys := usageKeys(override); len(keys) > 0 {
			return fmt.Errorf("projects.%s: %s cannot be set for one repository; [usage] counts only in the general settings of your own file", name, strings.Join(keys, ", "))
		}
	}
	return nil
}

// parseVersion reads a SemVer core; ok is false for anything else.
func parseVersion(text string) (numbers [3]int, ok bool) {
	parts := strings.Split(text, ".")
	if len(parts) != 3 {
		return numbers, false
	}
	for i, part := range parts {
		number, err := strconv.Atoi(part)
		if err != nil || number < 0 {
			return numbers, false
		}
		numbers[i] = number
	}
	return numbers, true
}

func checkSchemaVersion(node *tree.Node) error {
	if node.Kind != tree.String {
		return fmt.Errorf("schema.version: expected a string, found %s", node.Kind)
	}
	numbers, ok := parseVersion(node.Str)
	if !ok {
		return fmt.Errorf("schema.version: %q is not SemVer", node.Str)
	}
	if known, _ := parseVersion(SchemaVersion); numbers[0] > known[0] {
		return &mistake{key: "schema.version", reason: fmt.Sprintf("the file needs %s, this binary knows %s; upgrade herdsman", node.Str, SchemaVersion)}
	}
	return nil
}

func lookupEnv(environ []string, name string) string {
	for _, pair := range environ {
		if key, value, ok := strings.Cut(pair, "="); ok && key == name {
			return value
		}
	}
	return ""
}

// UserDir is the folder of the user file for an environment. It follows
// os.UserConfigDir, computed from environ so that a caller can supply one.
func UserDir(environ []string) string {
	home := lookupEnv(environ, "HOME")
	if runtime.GOOS == "darwin" {
		if home == "" {
			return ""
		}
		return filepath.Join(home, "Library", "Application Support", "herdsman")
	}
	if base := lookupEnv(environ, "XDG_CONFIG_HOME"); base != "" {
		return filepath.Join(base, "herdsman")
	}
	if home == "" {
		return ""
	}
	return filepath.Join(home, ".config", "herdsman")
}

func userDir(opts Options, environ []string) string {
	if opts.UserDir != "" {
		return opts.UserDir
	}
	return UserDir(environ)
}

func findUserFile(opts Options, environ []string) (string, error) {
	dir := userDir(opts, environ)
	if dir == "" {
		return "", nil
	}
	return findOne(dir, "config", userFormats)
}

// FileIn returns the project file directly in dir, or "" when there is none.
func FileIn(dir string) (string, error) { return findOne(dir, "herdsman.config", projectFormats) }

// UserFile returns the user file's path and whether it exists yet. A new file
// would be TOML.
func UserFile(opts Options) (string, bool, error) {
	environ := opts.Environ
	if environ == nil {
		environ = os.Environ()
	}
	dir := userDir(opts, environ)
	if dir == "" {
		return "", false, errors.New("no user configuration folder: HOME is unset")
	}
	found, err := findOne(dir, "config", userFormats)
	if err != nil || found != "" {
		return found, found != "", err
	}
	return filepath.Join(dir, "config.toml"), false, nil
}

// ProjectFile returns the project file discovery chooses, or "" when there
// is none.
func ProjectFile(opts Options) (string, error) {
	environ := opts.Environ
	if environ == nil {
		environ = os.Environ()
	}
	return findProjectFile(opts, environ)
}

func findProjectFile(opts Options, environ []string) (string, error) {
	named := opts.ConfigPath
	if named == "" {
		named = lookupEnv(environ, envConfigPath)
	}
	if named != "" {
		abs, err := filepath.Abs(named)
		if err != nil {
			return "", err
		}
		if _, err := os.Stat(abs); err != nil {
			return "", err
		}
		return abs, nil
	}
	if opts.RepoRoot == "" {
		return "", nil
	}
	for _, dir := range []string{filepath.Dir(filepath.Clean(opts.RepoRoot)), opts.RepoRoot} {
		found, err := findOne(dir, "herdsman.config", projectFormats)
		if err != nil || found != "" {
			return found, err
		}
	}
	return "", nil
}

// findOne returns the file of that stem in dir. Two of them is an error,
// because neither could be said to win.
func findOne(dir, stem string, formats []string) (string, error) {
	var found []string
	for _, format := range formats {
		path := filepath.Join(dir, stem+"."+format)
		if _, err := os.Stat(path); err == nil {
			found = append(found, path)
		} else if !errors.Is(err, fs.ErrNotExist) {
			return "", err
		}
	}
	switch len(found) {
	case 0:
		return "", nil
	case 1:
		return found[0], nil
	default:
		return "", fmt.Errorf("two configuration files side by side, keep one: %s", strings.Join(found, " and "))
	}
}

// applyEnvironment reads HERDSMAN_<SECTION>__<KEY> variables. Other
// HERDSMAN_ variables have no double underscore and are not settings.
func applyEnvironment(merged *tree.Node, environ []string, md protoreflect.MessageDescriptor, rep *report, sources map[string]string) error {
	for _, pair := range environ {
		name, value, ok := strings.Cut(pair, "=")
		rest, prefixed := strings.CutPrefix(name, "HERDSMAN_")
		if !ok || !prefixed || !strings.Contains(rest, "__") {
			continue
		}
		parts := strings.Split(rest, "__")
		resolved, err := resolveParts(rest, parts, md, envFieldName)
		if err != nil {
			if rep.strict || inSafetySection(parts, md, envFieldName) {
				err = fmt.Errorf("%s: %w", name, err)
				if envFieldName(parts[0]) == usageSection {
					err = &usageVariable{err}
				}
				return err
			}
			rep.warnings = append(rep.warnings, Warning{Key: name})
			continue
		}
		if err := applyText(merged, resolved, value, SourceEnv, sources); err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
	}
	return nil
}

func applyFlags(merged *tree.Node, flags map[string]string, md protoreflect.MessageDescriptor, sources map[string]string) error {
	for key, value := range flags {
		resolved, err := resolveKey(key, md)
		if err != nil {
			return err
		}
		if err := applyText(merged, resolved, value, SourceFlag, sources); err != nil {
			return err
		}
	}
	return nil
}

func applyText(merged *tree.Node, resolved *resolved, value, source string, sources map[string]string) error {
	if resolved.segments[0] == usageSection { // Before the value is read, or an error could quote it.
		return &mistake{key: strings.Join(resolved.segments, "."), reason: notFromHere}
	}
	node, err := textNode(resolved, value)
	if err != nil {
		return err
	}
	layer := tree.NewTable()
	if err := setPath(layer, resolved.segments, node); err != nil {
		return err
	}
	merge(merged, layer, "", source, sources)
	return nil
}

// writeAtomic replaces a file so that a reader never sees half of it.
func writeAtomic(path string, data []byte) error {
	temp, err := createTemp(filepath.Dir(path), ".herdsman-config-*")
	if err != nil {
		return err
	}
	defer os.Remove(temp.Name())
	if info, err := os.Stat(path); err == nil {
		if err := temp.Chmod(info.Mode().Perm()); err != nil {
			temp.Close()
			return err
		}
	}
	if _, err := temp.Write(data); err != nil {
		temp.Close()
		return err
	}
	if err := temp.Close(); err != nil {
		return err
	}
	return os.Rename(temp.Name(), path)
}

// writtenPath finds the spelling a key already has in a file, so that an edit
// changes it where it is instead of adding a second spelling. Only field names
// have other spellings: a map key or a hook's own name is matched exactly.
func writtenPath(root *tree.Node, segments []string, md protoreflect.MessageDescriptor) []string {
	out := make([]string, 0, len(segments))
	node := root
	literal := false
	for _, segment := range segments {
		chosen := segment
		if node != nil && !literal {
			for _, key := range node.Keys() {
				if canonicalKey(key) == segment {
					chosen = key
					break
				}
			}
		}
		if node != nil {
			node, _ = node.Get(chosen)
		}
		out = append(out, chosen)
		if literal {
			literal = false
			continue
		}
		fd := md.Fields().ByName(protoreflect.Name(segment))
		switch {
		case isMessageMap(fd):
			literal, md = true, fd.MapValue().Message()
		case fd.IsMap():
			literal = true
		case isSingularMessage(fd) && string(fd.Message().FullName()) == hookSpecName:
			literal = true
		case isSingularMessage(fd):
			md = fd.Message()
		}
	}
	return out
}

// checkEdit proves an edited file still loads before it is written.
func checkEdit(format string, data []byte) error {
	layer, err := decodeLayer(format, data, &report{})
	if err != nil {
		return err
	}
	return bindMessage(layer, (&configv1.Config{}).ProtoReflect(), "")
}

// encodeFile writes a whole tree in a file's format. For the binary form,
// original is the file being replaced, whose unknown fields are carried over.
func encodeFile(format string, root *tree.Node, original []byte) ([]byte, error) {
	if format != FormatBin {
		return encodeText(format, root)
	}
	msg := &configv1.Config{}
	layer, err := normalize(root, configDescriptor(), "", false, &report{})
	if err != nil {
		return nil, err
	}
	if err := bindMessage(layer, msg.ProtoReflect(), ""); err != nil {
		return nil, err
	}
	prior, _, err := unmarshalBin(original)
	if err != nil {
		return nil, err
	}
	carryUnknown(prior.ProtoReflect(), msg.ProtoReflect())
	return encodeBinLists(msg, emptyLists(layer, configDescriptor(), nil))
}

func decodeRaw(format string, data []byte) (*tree.Node, error) {
	if format == FormatBin {
		return decodeBin(data, &report{})
	}
	return decodeText(format, data)
}

func readForEdit(path string) (string, []byte, *tree.Node, error) {
	format, err := formatOf(path)
	if err != nil {
		return "", nil, nil, err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return "", nil, nil, err
	}
	root, err := decodeRaw(format, data)
	if err != nil {
		return "", nil, nil, fmt.Errorf("%s: %w", path, err)
	}
	return format, data, root, nil
}

// SetFile writes one value into a file, keeping the comments of a format that
// has them. The file is not touched unless the result is valid.
func SetFile(path, key, value string) error {
	_, err := EditFile(path, key, value, false)
	return err
}

// Edit says what a change to a file did. Old is meaningful when HadOld is true.
type Edit struct {
	Path, Key, Old, New string
	HadOld              bool
}

// EditFile sets a key and reports the old and new value. With appendItem the
// value is added, as one item, to the end of a list held in the file.
func EditFile(path, key, value string, appendItem bool) (edit Edit, err error) {
	err = locked(path, func() error {
		edit, err = editFile(path, key, value, appendItem)
		return err
	})
	return edit, err
}

// editFile is EditFile for a caller that has the lock.
func editFile(path, key, value string, appendItem bool) (Edit, error) {
	resolved, err := resolveKey(key, configDescriptor())
	if err != nil {
		return Edit{}, err
	}
	var node *tree.Node
	if !appendItem {
		if node, err = textNode(resolved, value); err != nil {
			return Edit{}, err
		}
	} else if !resolved.field.IsList() || resolved.field.Kind() != protoreflect.StringKind || resolved.hookEntry || resolved.mapEntry {
		return Edit{}, fmt.Errorf("%s: not a list of strings, so nothing can be appended", key)
	}
	format, data, root, err := readForEdit(path)
	if err != nil {
		return Edit{}, err
	}
	written := writtenPath(root, resolved.segments, configDescriptor())
	edit := Edit{Path: path, Key: strings.Join(resolved.segments, ".")}
	current, had := root.Lookup(written...)
	if had {
		edit.HadOld, edit.Old = true, renderNode(current)
	}
	if appendItem {
		node = tree.NewArray()
		if had {
			if current.Kind != tree.Array {
				return Edit{}, fmt.Errorf("%s: not a list of strings, so nothing can be appended", key)
			}
			node.Items = append(node.Items, current.Items...)
		}
		node.Items = append(node.Items, tree.NewString(value))
	}
	edit.New = renderNode(node)
	if err := writeSet(path, format, data, root, written, node); err != nil {
		return Edit{}, err
	}
	return edit, nil
}

// writeSet stores node at written, in the file's own format.
func writeSet(path, format string, data []byte, root *tree.Node, written []string, node *tree.Node) error {
	var err error
	whole := func() ([]byte, error) {
		if err := setPath(root, written, node); err != nil {
			return nil, err
		}
		return encodeFile(format, root, data)
	}
	var out []byte
	switch format {
	case FormatTOML:
		doc, err := toml.Parse(data)
		if err != nil {
			return err
		}
		if current, ok := root.Lookup(written...); ok && current.Kind == tree.Table {
			if _, err := doc.UnsetTable(written); err != nil {
				return err
			}
		}
		if err := doc.Set(written, node); err != nil {
			return err
		}
		out = doc.Encode()
	case FormatYAML:
		if out, err = editYAML(data, func(doc *yaml.Document) error { return doc.Set(written, node) }, whole); err != nil {
			return err
		}
	default:
		if out, err = whole(); err != nil {
			return err
		}
	}
	if err := checkEdit(format, out); err != nil {
		return err
	}
	if written[0] == usageSection {
		layer := tree.NewTable()
		if err := setPath(layer, written, node); err != nil {
			return err
		}
		if err := checkUsageSource(path, layer, true); err != nil {
			return err
		}
	}
	return writeAtomic(path, out)
}

// editYAML applies an edit that keeps the file's comments. A file with no
// block mapping at its top is rewritten whole, unless that would drop a
// comment.
func editYAML(data []byte, edit func(*yaml.Document) error, whole func() ([]byte, error)) ([]byte, error) {
	doc, err := yaml.Parse(data)
	if errors.Is(err, yaml.ErrNotEditable) {
		if bytes.Contains(data, []byte("#")) {
			return nil, errors.New("this YAML file's layout cannot be edited without losing a comment; write the top level as a block mapping")
		}
		return whole()
	}
	if err != nil {
		return nil, err
	}
	if err := edit(doc); err != nil {
		return nil, err
	}
	return doc.Encode(), nil
}

// UnsetFile removes one key from a file and reports whether it was there.
func UnsetFile(path, key string) (removed bool, err error) {
	err = locked(path, func() error {
		removed, err = unsetFile(path, key)
		return err
	})
	return removed, err
}

// unsetFile is UnsetFile for a caller that has the lock.
func unsetFile(path, key string) (bool, error) {
	resolved, err := resolveKey(key, configDescriptor())
	if err != nil {
		return false, err
	}
	format, data, root, err := readForEdit(path)
	if err != nil {
		return false, err
	}
	written := writtenPath(root, resolved.segments, configDescriptor())
	if _, ok := root.Lookup(written...); !ok {
		return false, nil
	}
	whole := func() ([]byte, error) {
		parent, _ := root.Lookup(written[:len(written)-1]...)
		parent.Delete(written[len(written)-1])
		return encodeFile(format, root, data)
	}
	var out []byte
	switch format {
	case FormatTOML:
		doc, err := toml.Parse(data)
		if err != nil {
			return false, err
		}
		if current, _ := root.Lookup(written...); current.Kind == tree.Table {
			_, err = doc.UnsetTable(written)
		} else {
			_, err = doc.Unset(written)
		}
		if err != nil {
			return false, err
		}
		out = doc.Encode()
	case FormatYAML:
		if out, err = editYAML(data, func(doc *yaml.Document) error {
			_, err := doc.Unset(written)
			return err
		}, whole); err != nil {
			return false, err
		}
	default:
		if out, err = whole(); err != nil {
			return false, err
		}
	}
	if err := checkEdit(format, out); err != nil {
		return false, err
	}
	// Report a removal only once the bytes about to be written show one.
	if back, err := decodeRaw(format, out); err == nil {
		if _, there := back.Lookup(written...); there {
			return false, fmt.Errorf("%s: the key could not be removed from this file", key)
		}
	}
	return true, writeAtomic(path, out)
}

// ExportFile converts a file to another format. Keys the message does not
// define are dropped with a warning when the file is read. A conversion the
// target format cannot hold exactly is refused rather than made lossy.
func ExportFile(path, format string) ([]byte, error) {
	result, err := ReadFile(path)
	if err != nil {
		return nil, err
	}
	source, err := formatOf(path)
	if err != nil {
		return nil, err
	}
	var original []byte
	if source == FormatBin {
		if original, err = os.ReadFile(path); err != nil {
			return nil, err
		}
	}
	switch format {
	case FormatBin:
		return encodeFile(FormatBin, result.tree, original)
	case FormatTOML, FormatYAML, FormatJSON:
		if source == FormatBin {
			if err := refuseUnknownInText(original); err != nil {
				return nil, err
			}
		}
		return encodeText(format, result.tree)
	default:
		return nil, fmt.Errorf("unknown format %q; use toml, yaml, json or bin", format)
	}
}

func encodeMessage(msg *configv1.Config, format string) ([]byte, error) {
	switch format {
	case FormatBin:
		return encodeBin(msg)
	case FormatTOML, FormatYAML, FormatJSON:
		return encodeText(format, messageTree(msg.ProtoReflect()))
	default:
		return nil, fmt.Errorf("unknown format %q; use toml, yaml, json or bin", format)
	}
}

// schemaOutdated reports a supported version below the one this build writes.
func schemaOutdated(root *tree.Node) bool {
	node, ok := root.Lookup("schema", "version")
	if !ok || node.Kind != tree.String {
		return false
	}
	found, valid := parseVersion(node.Str)
	known, _ := parseVersion(SchemaVersion)
	return valid && slices.Compare(found[:], known[:]) < 0
}

// UpdateFile rewrites a file to the current contract: canonical key spellings
// and the schema version this build writes. Comments survive in the formats
// that have them, and a key it does not recognize stays. Two spellings of one
// key are refused, since keeping either would lose the other.
func UpdateFile(path string) error {
	return locked(path, func() error { return updateFile(path) })
}

func updateFile(path string) error {
	format, data, root, err := readForEdit(path)
	if err != nil {
		return err
	}
	if _, err := normalize(root, configDescriptor(), "", false, &report{}); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	pending := renames(root, configDescriptor(), nil, nil)
	schemaPath := []string{"schema", "version"}
	outdated := schemaOutdated(root)
	if len(pending) == 0 && !outdated {
		return nil
	}
	whole := func() ([]byte, error) {
		for _, item := range pending {
			parent, _ := root.Lookup(item.from[:len(item.from)-1]...)
			parent.Delete(item.from[len(item.from)-1])
			if err := setPath(root, item.to, item.value); err != nil {
				return nil, err
			}
		}
		if outdated {
			if err := setPath(root, schemaPath, tree.NewString(SchemaVersion)); err != nil {
				return nil, err
			}
		}
		return encodeFile(format, root, data)
	}
	var out []byte
	switch format {
	case FormatTOML:
		doc, err := toml.Parse(data)
		if err != nil {
			return err
		}
		for _, item := range pending {
			if item.value.Kind == tree.Table {
				moved, err := doc.RenameTable(item.from, item.to)
				if err != nil {
					return err
				}
				if moved {
					continue
				}
			}
			moved, err := doc.RenameKey(item.from, item.to)
			if err != nil {
				return err
			}
			if moved {
				continue
			}
			if _, err := doc.Unset(item.from); err != nil {
				return err
			}
			if err := doc.Set(item.to, item.value); err != nil {
				return err
			}
		}
		if outdated {
			if err := doc.Set(schemaPath, tree.NewString(SchemaVersion)); err != nil {
				return err
			}
		}
		out = doc.Encode()
	case FormatYAML:
		edit := func(doc *yaml.Document) error {
			for _, item := range pending {
				if err := doc.Rename(item.from, item.to[len(item.to)-1]); err != nil {
					return err
				}
			}
			if outdated {
				return doc.Set(schemaPath, tree.NewString(SchemaVersion))
			}
			return nil
		}
		if out, err = editYAML(data, edit, whole); err != nil {
			return err
		}
	default:
		if out, err = whole(); err != nil {
			return err
		}
	}
	if err := checkEdit(format, out); err != nil {
		return err
	}
	return writeAtomic(path, out)
}

// InitFile writes the defaults and the execution backend (NewFile) to a new
// file. It never replaces one.
func InitFile(path, format string) error {
	data, err := encodeMessage(NewFile(), format)
	if err != nil {
		return err
	}
	return writeNew(path, data)
}

// writeNew makes a file, and never replaces one.
func writeNew(path string, data []byte) error {
	return locked(path, func() error {
		file, err := openNew(path)
		if err != nil {
			return err
		}
		if _, err := file.Write(data); err != nil {
			file.Close()
			return err
		}
		return file.Close()
	})
}
