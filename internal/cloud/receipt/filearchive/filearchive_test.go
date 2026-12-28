package filearchive

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/arafathusayn/herdsman/internal/cloud/receipt"
)

var key = bytes.Repeat([]byte{3}, receipt.KeySize)

// The folders of this test lie on one volume, as somebody's could.
func TestOneVolumeIsRefused(t *testing.T) {
	p := Places{t.TempDir(), t.TempDir(), t.TempDir()}
	if _, err := Create(p, "cloud_1", key); !errors.Is(err, ErrPlace) {
		t.Errorf("Create: %v", err)
	}
	if _, err := Open(p, "cloud_1", key); !errors.Is(err, ErrPlace) {
		t.Errorf("Open: %v", err)
	}
	for _, folder := range []string{p.Receipts, p.Witness} {
		if left, _ := os.ReadDir(folder); len(left) != 0 {
			t.Errorf("a refused place got %v", left)
		}
	}
}

func TestAPlaceIsAFolderThatIsThere(t *testing.T) {
	d := t.TempDir()
	file := filepath.Join(d, "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"", file, filepath.Join(d, "none")} {
		if _, err := find("data", path); err == nil {
			t.Errorf("%q was taken", path)
		}
	}
}

// Here every folder has a volume of its own, so only the names and the links count.
func TestPlacesLieApart(t *testing.T) {
	disk, witness, data := t.TempDir(), t.TempDir(), t.TempDir()
	below := filepath.Join(data, "archive")
	if err := os.Mkdir(below, 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(disk, "link")
	if err := os.Symlink(below, link); err != nil {
		t.Fatal(err)
	}
	t.Chdir(data)
	next := uint64(0)
	own := func(os.FileInfo) (uint64, error) { next++; return next, nil }
	look := func(volume func(os.FileInfo) (uint64, error), paths ...string) error {
		var places []place
		for i, path := range paths {
			p, err := find([]string{"receipts", "witness", "data"}[i], path)
			if err != nil {
				t.Fatal(err)
			}
			places = append(places, p)
		}
		return apart(places, volume)
	}
	if err := look(own, disk, witness, data); err != nil {
		t.Errorf("three places: %v", err)
	}
	for _, paths := range [][3]string{
		{".", witness, data}, {"archive", witness, data}, {disk, ".", data}, {data, witness, "."},
		{disk, disk, data}, {below, witness, data}, {link, witness, data}, {disk, data, data},
	} {
		if err := look(own, paths[0], paths[1], paths[2]); !errors.Is(err, ErrPlace) {
			t.Errorf("%v: %v", paths, err)
		}
	}
	moved := t.TempDir()
	p, err := find("receipts", moved)
	if err != nil {
		t.Fatal(err)
	}
	q, err := find("data", data)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(moved); err != nil {
		t.Fatal(err)
	}
	if err := apart([]place{p, q}, own); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a place that is away: %v", err)
	}
	gone := errors.New("no answer")
	if err := look(func(os.FileInfo) (uint64, error) { return 0, gone }, disk, witness, data); !errors.Is(err, gone) {
		t.Errorf("an unknown volume: %v", err)
	}
}

// HERDSMAN_TWO_DISKS names folders on two other volumes, with a colon between.
func TestThreeVolumesAreTaken(t *testing.T) {
	receipts, witness, ok := strings.Cut(os.Getenv("HERDSMAN_TWO_DISKS"), ":")
	if !ok {
		t.Skip("HERDSMAN_TWO_DISKS names no two disks")
	}
	var p Places
	for name, on := range map[*string]string{&p.Receipts: receipts, &p.Witness: witness, &p.Data: t.TempDir()} {
		folder, err := os.MkdirTemp(on, "cloud")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.RemoveAll(folder) })
		*name = folder
	}
	a, err := Create(p, "cloud_1", key)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.Head(t.Context()); err != nil {
		t.Error(err)
	}
	for _, bad := range []Places{{p.Receipts, p.Receipts, p.Data}, {p.Data, p.Witness, p.Data}, {p.Witness, p.Witness, p.Data}} {
		if _, err := Open(bad, "cloud_1", key); !errors.Is(err, ErrPlace) {
			t.Errorf("%+v: %v", bad, err)
		}
	}
}
