// Package filearchive keeps the receipts in a file on another volume than the data, and
// their last number on a third one. The package receiptfile says what the two prove.
package filearchive

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"

	"github.com/arafathusayn/herdsman/internal/cloud/internal/receiptfile"
)

// ErrPlace reports folders that could be lost, or put back, together.
var ErrPlace = errors.New("receipts, witness and data each need a volume of their own")

// Archive is a receipt.Archive in a file.
type Archive = receiptfile.Archive

// Places are three folders on three volumes.
type Places struct{ Receipts, Witness, Data string }

// Create makes an empty archive for an installation.
func Create(p Places, installation string, key []byte) (*Archive, error) {
	receipts, witness, err := p.check()
	if err != nil {
		return nil, err
	}
	return receiptfile.Create(receipts, witness, installation, key)
}

// Open uses an archive that Create made.
func Open(p Places, installation string, key []byte) (*Archive, error) {
	receipts, witness, err := p.check()
	if err != nil {
		return nil, err
	}
	return receiptfile.Open(receipts, witness, installation, key)
}

type place struct {
	name, path string
	info       os.FileInfo
}

func (p Places) check() (receipts, witness string, err error) {
	var places []place
	for _, one := range [][2]string{{"receipts", p.Receipts}, {"witness", p.Witness}, {"data", p.Data}} {
		found, err := find(one[0], one[1])
		if err != nil {
			return "", "", err
		}
		places = append(places, found)
	}
	if err := apart(places, volume); err != nil {
		return "", "", err
	}
	return places[0].path, places[1].path, nil
}

// find follows path to the folder that it names now.
func find(name, path string) (place, error) {
	if path == "" {
		return place{}, fmt.Errorf("no folder for the %s", name)
	}
	path, err := filepath.Abs(path)
	if err != nil {
		return place{}, err
	}
	if path, err = filepath.EvalSymlinks(path); err != nil {
		return place{}, err
	}
	info, err := os.Stat(path)
	if err != nil {
		return place{}, err
	}
	if !info.IsDir() {
		return place{}, fmt.Errorf("%s is not a folder", path)
	}
	return place{name, path, info}, nil
}

// apart refuses two places on one volume, and one that lies in another.
func apart(places []place, volume func(os.FileInfo) (uint64, error)) error {
	for _, p := range places {
		for _, q := range places {
			if p.name == q.name {
				continue
			}
			in, err := inside(p.path, q.info)
			if err != nil {
				return err
			}
			v, err := volume(p.info)
			if err != nil {
				return err
			}
			w, err := volume(q.info)
			if err != nil {
				return err
			}
			if in || v == w {
				return fmt.Errorf("%w: the %s in %s and the %s in %s", ErrPlace, p.name, p.path, q.name, q.path)
			}
		}
	}
	return nil
}

// inside reports whether path is folder or lies in it, whatever the names say.
func inside(path string, folder os.FileInfo) (bool, error) {
	for {
		st, err := os.Stat(path)
		if err != nil {
			return false, err
		}
		if os.SameFile(st, folder) {
			return true, nil
		}
		up := filepath.Dir(path)
		if up == path {
			return false, nil
		}
		path = up
	}
}

func volume(st os.FileInfo) (uint64, error) {
	s, ok := st.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, errors.New("this system does not say on which volume a folder lies")
	}
	return uint64(s.Dev), nil
}
