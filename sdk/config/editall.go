package config

import (
	"bytes"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	configv1 "github.com/arafathusayn/herdsman/sdk/config/v1"
)

// KeyValue is one setting in the text form of SetFile.
type KeyValue struct{ Key, Value string }

// EditAll removes some keys of a file and sets others, all or nothing. A file
// that is not there is made. Comments stay, as for SetFile. allow can refuse the
// edit after a look at the settings that are there; nobody changes them between
// its look and the edit.
func EditAll(path string, allow func(now *configv1.Config) error, unset []string, set []KeyValue) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return locked(path, func() error { return editAll(path, allow, unset, set) })
}

// editAll also does the edit again when the file changes meanwhile, because a
// text editor knows nothing of the lock.
func editAll(path string, allow func(now *configv1.Config) error, unset []string, set []KeyValue) error {
	for range 5 {
		before, err := readOrNothing(path)
		if err != nil {
			return err
		}
		if allow != nil && before != nil {
			now, err := ReadFile(path)
			if err != nil {
				return err
			}
			if err := allow(now.Config); err != nil {
				return err
			}
		}
		out, err := edited(path, before, unset, set)
		if err != nil {
			return err
		}
		now, err := readOrNothing(path)
		if err != nil {
			return err
		}
		if bytes.Equal(before, now) {
			return writeAtomic(path, out)
		}
	}
	return errors.New(path + ": something else keeps changing it; nothing was written")
}

func readOrNothing(path string) ([]byte, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	return data, err
}

func edited(path string, data []byte, unset []string, set []KeyValue) ([]byte, error) {
	if len(data) == 0 && filepath.Ext(path) == ".json" {
		data = []byte("{}\n")
	}
	// The draft is beside the file, so that the rules for the place are the same.
	draft, err := os.CreateTemp(filepath.Dir(path), ".draft-*"+filepath.Ext(path))
	if err != nil {
		return nil, err
	}
	defer os.Remove(draft.Name())
	_, err = draft.Write(data)
	if err := errors.Join(err, draft.Close()); err != nil {
		return nil, err
	}
	named := func(err error) error { // The draft's name says nothing to the reader.
		return errors.New(strings.ReplaceAll(err.Error(), draft.Name(), path))
	}
	for _, key := range unset {
		if _, err := unsetFile(draft.Name(), key); err != nil {
			return nil, named(err)
		}
	}
	for _, s := range set {
		if _, err := editFile(draft.Name(), s.Key, s.Value, false); err != nil {
			return nil, named(err)
		}
	}
	return os.ReadFile(draft.Name())
}
