package config

import (
	"errors"
	"fmt"
	"io/fs"
	"strings"

	"google.golang.org/protobuf/reflect/protoreflect"

	"github.com/arafathusayn/herdsman/sdk/internal/encoding/toml"
	"github.com/arafathusayn/herdsman/sdk/internal/encoding/yaml"
)

// mistake is something wrong at a key. The reason has no value of the settings in it. The
// key can have a name in it that somebody made up.
type mistake struct {
	key, reason string
	secret      bool // it is about a secret, or a place for one, in [usage]
}

func (e *mistake) Error() string        { return e.key + ": " + e.reason }
func (e *mistake) Is(target error) bool { return e.secret && target == ErrUsageSecret }

// fileError is an error of what is in one file. found says that nobody named the file: it
// was beside a repository.
type fileError struct {
	path  string
	found bool
	err   error
}

func (e *fileError) Error() string { return e.path + ": " + e.err.Error() }
func (e *fileError) Unwrap() error { return e.err }

// usageVariable is an error of a variable that stands for a key of [usage].
type usageVariable struct{ err error }

func (e *usageVariable) Error() string { return e.err.Error() }
func (e *usageVariable) Unwrap() error { return e.err }

const (
	unsaid      = "there is a mistake; herdsman config show says which"
	notFromHere = "the environment and flags cannot set it; [usage] counts only in your own configuration file"
	neverSecret = "[usage] never holds a secret; take it out of the file, and sign in with herdsman auth login instead"
)

// SafeError says what is wrong with settings in words that a log or a report can have. The
// text of an error of Load can quote a value. This one has the file, the names of our own
// keys and a reason that is known, or else one fixed sentence. Of a file that belongs to a
// repository it says nothing but the place.
func SafeError(err error) string {
	if place, ok := errors.AsType[*UsagePlaceError](err); ok {
		return place.Path + ": [usage] cannot be set in this file; it counts only in your own configuration file outside every checkout"
	}
	file, inFile := errors.AsType[*fileError](err)
	switch {
	case inFile && (file.found || inCheckout(file.path)) && errors.Is(err, ErrUsageSecret):
		return file.path + ": " + neverSecret
	case inFile && (file.found || inCheckout(file.path)):
		return file.path + ": " + unsaid
	case inFile:
		return file.path + ": " + safeReason(file.err)
	}
	return safeReason(err)
}

func safeReason(err error) string {
	if e, ok := errors.AsType[*mistake](err); ok {
		return at(e.key, e.reason)
	}
	if e, ok := errors.AsType[*StrictError](err); ok {
		if errors.Is(e, ErrUsageSecret) {
			return at(e.Warning.Key, neverSecret)
		}
		reason := "there is a key that herdsman does not know"
		if e.Warning.Suggestion != "" {
			reason += " (did you mean " + e.Warning.Suggestion + "?)"
		}
		return at(e.Warning.Key, reason)
	}
	if e, ok := errors.AsType[*toml.Error](err); ok {
		return fmt.Sprintf("line %d, column %d cannot be read as TOML", e.Line, e.Column)
	}
	if e, ok := errors.AsType[*yaml.Error](err); ok {
		return fmt.Sprintf("line %d, column %d cannot be read as YAML", e.Line, e.Column)
	}
	if _, ok := errors.AsType[*usageVariable](err); ok {
		return "the environment and flags cannot set [usage]; it counts only in your own configuration file"
	}
	if errors.Is(err, fs.ErrNotExist) {
		return "the configuration file that was named is not there"
	}
	if errors.Is(err, fs.ErrPermission) {
		return "there is no permission to read a configuration file"
	}
	return unsaid
}

// at puts the part of a key that is ours before a reason.
func at(key, reason string) string {
	if known := ownNames(key); known != "" {
		return known + ": " + reason
	}
	return reason
}

// ownNames is the beginning of a key as far as its names are ours, or are the name of an
// organisation, which is checked and cannot be just any text.
func ownNames(key string) string {
	parts, err := splitKey(key)
	if err != nil {
		return ""
	}
	out, md := "", configDescriptor()
	for i := 0; i < len(parts); i++ {
		name, _, _ := strings.Cut(parts[i], "[") // The place in a list.
		fd := md.Fields().ByName(protoreflect.Name(name))
		if fd == nil {
			break
		}
		out = joinKey(out, name)
		if isSingularMessage(fd) {
			md = fd.Message()
			continue
		}
		if i++; out != joinKey(usageSection, usageOrgs) || i == len(parts) || !usageOrgName.MatchString(parts[i]) {
			break
		}
		out, md = joinKey(out, parts[i]), fd.MapValue().Message()
	}
	return out
}
