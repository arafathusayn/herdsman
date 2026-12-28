package sqlitefile

import (
	"errors"
	"io"
	"os"
)

// IsDatabase reports whether the file at path is a SQLite database. A caller
// must not find out by opening the file: closing any descriptor of a database
// this process has open drops its locks (see kept), so the header of such a
// file is read through a descriptor that stays open.
func IsDatabase(path string) (bool, error) {
	openMu.Lock()
	defer openMu.Unlock()
	st, err := os.Lstat(path)
	if err != nil {
		return false, err
	}
	if !st.Mode().IsRegular() {
		return false, nil
	}
	var f *os.File
	if k := kept[inodeOf(st)]; k != nil {
		f = k.files[0]
	} else {
		if f, err = os.Open(path); err != nil {
			return false, err
		}
		defer f.Close()
	}
	head := make([]byte, len(sqliteMagic))
	if _, err := f.ReadAt(head, 0); err != nil {
		if errors.Is(err, io.EOF) {
			return false, nil
		}
		return false, err
	}
	return string(head) == string(sqliteMagic), nil
}
