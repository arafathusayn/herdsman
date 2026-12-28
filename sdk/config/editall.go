package config

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// KeyValue is one setting in the text form of SetFile.
type KeyValue struct{ Key, Value string }

// EditAll removes some keys of a file and sets others, all or nothing. A file
// that is not there is made. Comments stay, as for SetFile.
func EditAll(path string, unset []string, set []KeyValue) error {
	data, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	// The draft is beside the file, so that the rules for the place are the same.
	draft, err := os.CreateTemp(filepath.Dir(path), ".draft-*"+filepath.Ext(path))
	if err != nil {
		return err
	}
	defer os.Remove(draft.Name())
	_, err = draft.Write(data)
	if err := errors.Join(err, draft.Close()); err != nil {
		return err
	}
	named := func(err error) error { // The draft's name says nothing to the reader.
		return errors.New(strings.ReplaceAll(err.Error(), draft.Name(), path))
	}
	for _, key := range unset {
		if _, err := UnsetFile(draft.Name(), key); err != nil {
			return named(err)
		}
	}
	for _, s := range set {
		if err := SetFile(draft.Name(), s.Key, s.Value); err != nil {
			return named(err)
		}
	}
	out, err := os.ReadFile(draft.Name())
	if err != nil {
		return err
	}
	return writeAtomic(path, out)
}
