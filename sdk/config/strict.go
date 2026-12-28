package config

import (
	"fmt"

	configv1 "github.com/arafathusayn/herdsman/sdk/config/v1"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// strictSections are the sections where a misspelling could quietly switch
// off a safety setting, so an unknown key stops the command. In [runtime] a
// misspelled backend would otherwise fall through to the installation default.
// In [usage] a misspelling could report more than the person meant.
var strictSections = map[string]bool{"policy": true, "launch": true, "runtime": true, "usage": true}

// Warning is one key the configuration does not define.
type Warning struct {
	Key        string
	Suggestion string
}

// String is the line shown to the user.
func (w Warning) String() string {
	if w.Suggestion != "" {
		return fmt.Sprintf("unknown key %s (did you mean %s?)", w.Key, w.Suggestion)
	}
	return "unknown key " + w.Key
}

// StrictError is an unknown key that stops the command.
type StrictError struct {
	Warning Warning
}

func (e *StrictError) Error() string {
	if parts, err := splitKey(e.Warning.Key); err == nil && namesUsageSecret(parts) {
		return noUsageSecret(e.Warning.Key)
	}
	return e.Warning.String()
}

// Is makes a key that is named like a secret in [usage] an ErrUsageSecret.
func (e *StrictError) Is(target error) bool {
	parts, err := splitKey(e.Warning.Key)
	return target == ErrUsageSecret && err == nil && namesUsageSecret(parts)
}

// isSafetySection reports a field whose whole subtree is strict, wherever the
// section sits: at the top of a file or inside one repository's overrides.
func isSafetySection(fd protoreflect.FieldDescriptor) bool {
	return isSingularMessage(fd) && strictSections[string(fd.Name())]
}

// report collects what normalization finds. strict turns every unknown key
// into an error, as the strict sections always do.
type report struct {
	strict   bool
	warnings []Warning
	// wire is the binary message read, when the source was binary.
	wire *configv1.Config
}

func (r *report) unknown(path, key string, md protoreflect.MessageDescriptor, safety bool) error {
	return r.add(Warning{Key: path, Suggestion: suggest(key, md)}, safety)
}

// unknownWire reports a binary field this build does not define; it has a
// number and no name, so nothing can be suggested.
func (r *report) unknownWire(path string, safety bool) error {
	return r.add(Warning{Key: path}, safety)
}

func (r *report) add(warning Warning, safety bool) error {
	if r.strict || safety {
		return &StrictError{Warning: warning}
	}
	r.warnings = append(r.warnings, warning)
	return nil
}

// longestTypo is the longest key that is compared with the field names. A file can
// hold a key of megabytes, and comparing takes a table many times its size.
const longestTypo = 128

// suggest returns the closest field name, when one is close enough to be a
// likely typo.
func suggest(key string, md protoreflect.MessageDescriptor) string {
	if len(key) > longestTypo {
		return ""
	}
	key = canonicalKey(key)
	best, bestDistance := "", len(key)/2+1
	fields := md.Fields()
	for i := range fields.Len() {
		name := string(fields.Get(i).Name())
		if d := editDistance(key, name); d < bestDistance {
			best, bestDistance = name, d
		}
	}
	return best
}

// editDistance is the Damerau-Levenshtein distance limited to adjacent
// transpositions, so that a swapped pair of letters counts as one edit.
func editDistance(a, b string) int {
	rows := make([][]int, len(a)+1)
	for i := range rows {
		rows[i] = make([]int, len(b)+1)
		rows[i][0] = i
	}
	for j := range rows[0] {
		rows[0][j] = j
	}
	for i := 1; i <= len(a); i++ {
		for j := 1; j <= len(b); j++ {
			cost := 1
			if a[i-1] == b[j-1] {
				cost = 0
			}
			rows[i][j] = min(rows[i-1][j]+1, rows[i][j-1]+1, rows[i-1][j-1]+cost)
			if i > 1 && j > 1 && a[i-1] == b[j-2] && a[i-2] == b[j-1] {
				rows[i][j] = min(rows[i][j], rows[i-2][j-2]+1)
			}
		}
	}
	return rows[len(a)][len(b)]
}
