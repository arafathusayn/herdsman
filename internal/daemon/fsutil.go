package daemon

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"syscall"

	"github.com/arafathusayn/herdsman/internal/inbox"
)

// writeDurable writes data to path atomically and durably: a temporary file
// in the same folder, fsync, rename over path, fsync of the folder (design
// 4.2 steps 2 and 4). The folder must exist and be a real folder.
func writeDurable(path string, data []byte, perm os.FileMode) error {
	return writeDurableUnless(func() error { return nil }, path, data, perm)
}

// writeDurableUnless is writeDurable with a last look at whether it is still wanted. That
// comes when the new file is ready, directly before it takes the place of the old one.
func writeDurableUnless(unwanted func() error, path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	if st, err := os.Lstat(dir); err != nil || !st.IsDir() {
		return fmt.Errorf("write %s: folder missing or not a folder", path)
	}
	if st, err := os.Lstat(path); err == nil && !st.Mode().IsRegular() {
		return fmt.Errorf("write %s: not a regular file", path)
	}
	tmp, err := writeTemp(dir, data, perm)
	if err != nil {
		return err
	}
	if err := unwanted(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return syncDir(dir)
}

// leftoverError is a write that failed, and whose unfinished file could not be removed.
type leftoverError struct{ err, left error }

func (e *leftoverError) Error() string {
	return fmt.Sprintf("%v; its unfinished file was not removed: %v", e.err, e.left)
}

func (e *leftoverError) Unwrap() error { return e.err }

// writeTemp writes data to a new, synced file in dir. After an error there is none, unless
// the error is a *leftoverError.
func writeTemp(dir string, data []byte, perm os.FileMode) (string, error) {
	f, err := os.CreateTemp(dir, ".daemon.")
	if err != nil {
		return "", err
	}
	_, werr := f.Write(data)
	if werr == nil {
		werr = f.Chmod(perm)
	}
	if werr == nil {
		werr = fsync(f)
	}
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	if werr != nil {
		if err := os.Remove(f.Name()); err != nil && !errors.Is(err, os.ErrNotExist) {
			werr = &leftoverError{err: werr, left: err}
		}
		return "", werr
	}
	return f.Name(), nil
}

// linkDurable gives the finished file tmp, in the same folder, the name path too. That has to
// be free: whatever is there stays, also when it came a moment ago, and the error is then
// os.ErrExist. The new name can be there after another error: linked says so.
func linkDurable(tmp, path string) (linked bool, err error) {
	if err := link(tmp, path); err != nil {
		return false, err
	}
	return true, syncDir(filepath.Dir(path))
}

// fsync makes a file's or a folder's data durable. The package's tests run
// it as plain fsync(2) (main_test.go); fault tests make it fail, and the
// memory and goroutine loop tests (A24.3), which measure neither, skip it.
var fsync = (*os.File).Sync

// syncDir fsyncs a folder, so a rename or a new entry in it is durable. A
// failed folder fsync stays owed: no later record or checkpoint is made
// durable until it succeeds (flushOwed), whatever later call skips it.
func syncDir(dir string) error {
	err := syncOnce(dir)
	if err != nil {
		owed.Lock()
		owed.dirs[dir] = true
		owed.Unlock()
	}
	return err
}

func syncOnce(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	err = fsync(d)
	if cerr := d.Close(); err == nil {
		err = cerr
	}
	return err
}

// owed are the folders whose fsync failed and is not yet done.
var owed = struct {
	sync.Mutex
	dirs map[string]bool
}{dirs: map[string]bool{}}

// flushOwed retries every owed folder fsync; a folder that no longer
// exists owes nothing. The first failure stays owed and is returned.
func flushOwed() error {
	owed.Lock()
	defer owed.Unlock()
	for dir := range owed.dirs {
		err := syncOnce(dir)
		if errors.Is(err, os.ErrNotExist) {
			err = nil
		}
		if err != nil {
			return fmt.Errorf("an earlier folder fsync of %s is still owed: %w", dir, err)
		}
		delete(owed.dirs, dir)
	}
	return nil
}

// mkdirs creates folders with mode 700, refusing a link on the way below
// root.
func mkdirs(root string, rel ...string) error {
	for _, r := range rel {
		p := root
		for part := range strings.SplitSeq(r, "/") {
			p = filepath.Join(p, part)
			st, err := os.Lstat(p)
			if err == nil {
				if !st.IsDir() {
					return fmt.Errorf("%s: not a real folder", p)
				}
				continue
			}
			if !errors.Is(err, os.ErrNotExist) {
				return err
			}
			if err := os.Mkdir(p, 0o700); err != nil {
				if errors.Is(err, os.ErrExist) {
					continue
				}
				return err
			}
			// The new folder's entry is durable in its parent.
			if err := syncDir(filepath.Dir(p)); err != nil {
				return err
			}
		}
	}
	return nil
}

// rename is os.Rename; tests replace it to inject a failure or a crash.
var rename = os.Rename

// link is os.Link; tests replace it to let something happen just before it.
var link = os.Link

// renameDurable renames and fsyncs the folders of both sides, so the move
// survives a power loss once it returns.
func renameDurable(src, dst string) error {
	if err := rename(src, dst); err != nil {
		return err
	}
	if err := syncDir(filepath.Dir(dst)); err != nil {
		return err
	}
	if filepath.Dir(src) != filepath.Dir(dst) {
		return syncDir(filepath.Dir(src))
	}
	return nil
}

// mkdirDurable creates one folder, failing if it exists, and fsyncs its
// parent.
func mkdirDurable(p string) error {
	if err := os.Mkdir(p, 0o700); err != nil {
		return err
	}
	return syncDir(filepath.Dir(p))
}

// exists reports whether p is present (a link included).
func exists(p string) bool {
	_, err := os.Lstat(p)
	return err == nil
}

// regular reports whether p is a regular file, not a link.
func regular(p string) bool {
	st, err := os.Lstat(p)
	return err == nil && st.Mode().IsRegular()
}

// readSmall reads a regular file of at most max bytes.
func readSmall(p string, max int64) ([]byte, error) {
	st, err := os.Lstat(p)
	if err != nil {
		return nil, err
	}
	if !st.Mode().IsRegular() {
		return nil, fmt.Errorf("%s: not a regular file", p)
	}
	if st.Size() > max {
		return nil, fmt.Errorf("%s: larger than %d bytes", p, max)
	}
	return os.ReadFile(p)
}

// randomHex is n random bytes as hex.
func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// sha256Hex is the SHA-256 of b in hex.
func sha256Hex(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

// encode is compact JSON without HTML escaping and without a newline.
func encode(v any) ([]byte, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimRight(b.Bytes(), "\n"), nil
}

// prettyJSON is jq's default output, as the file-mode commands write the
// queue files: two-space indent and a final newline.
func prettyJSON(v any) []byte {
	c, _ := encode(v)
	var b bytes.Buffer
	_ = json.Indent(&b, c, "", "  ")
	b.WriteByte('\n')
	return b.Bytes()
}

// ordered is a JSON object that keeps its key order.
type ordered []kvPair

type kvPair struct {
	K string
	V any
}

func obj(pairs ...any) ordered {
	o := make(ordered, 0, len(pairs)/2)
	for i := 0; i+1 < len(pairs); i += 2 {
		o = append(o, kvPair{pairs[i].(string), pairs[i+1]})
	}
	return o
}

func (o ordered) MarshalJSON() ([]byte, error) {
	var b bytes.Buffer
	b.WriteByte('{')
	for i, p := range o {
		if i > 0 {
			b.WriteByte(',')
		}
		k, _ := encode(p.K)
		b.Write(k)
		b.WriteByte(':')
		v, err := encode(p.V)
		if err != nil {
			return nil, err
		}
		b.Write(v)
	}
	b.WriteByte('}')
	return b.Bytes(), nil
}

// strictDecode decodes strict JSON (duplicate keys and trailing data
// refused, as inbox.StrictJSON) into v, refusing unknown fields and any
// key that names a field only in another case.
func strictDecode(b []byte, v any) error {
	if err := inbox.StrictJSON(b); err != nil {
		return err
	}
	tree, err := inbox.Decode(b)
	if err != nil {
		return err
	}
	if err := exactKeys(tree, reflect.TypeOf(v)); err != nil {
		return err
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	return dec.Decode(v)
}

var unmarshalerType = reflect.TypeFor[json.Unmarshaler]()

// exactKeys checks that every object key of the decoded value v that
// falls on a struct of type t is that struct's JSON field name exactly:
// encoding/json matches names without case, so {"pid":0,"PID":42} would
// read as pid 42. Maps, slices and pointers are followed; interface and
// custom-decoded types are left to the decoder.
func exactKeys(v any, t reflect.Type) error {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if t.Implements(unmarshalerType) || reflect.PointerTo(t).Implements(unmarshalerType) {
		return nil
	}
	switch x := v.(type) {
	case map[string]any:
		switch t.Kind() {
		case reflect.Struct:
			fields := jsonFields(t)
			for k, e := range x {
				ft, ok := fields[k]
				if !ok {
					return fmt.Errorf("json: unknown field %q", k)
				}
				if err := exactKeys(e, ft); err != nil {
					return err
				}
			}
		case reflect.Map:
			for _, e := range x {
				if err := exactKeys(e, t.Elem()); err != nil {
					return err
				}
			}
		}
	case []any:
		if t.Kind() == reflect.Slice || t.Kind() == reflect.Array {
			for _, e := range x {
				if err := exactKeys(e, t.Elem()); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// jsonFields maps a struct's JSON field names, as encoding/json spells
// them, to their types; embedded structs without a name add their fields.
func jsonFields(t reflect.Type) map[string]reflect.Type {
	m := map[string]reflect.Type{}
	var embedded []reflect.Type
	for i := range t.NumField() {
		f := t.Field(i)
		tag := f.Tag.Get("json")
		if tag == "-" {
			continue
		}
		name, _, _ := strings.Cut(tag, ",")
		if f.Anonymous && name == "" {
			et := f.Type
			if et.Kind() == reflect.Pointer {
				et = et.Elem()
			}
			if et.Kind() == reflect.Struct {
				embedded = append(embedded, et)
				continue
			}
		}
		if !f.IsExported() {
			continue
		}
		if name == "" {
			name = f.Name
		}
		m[name] = f.Type
	}
	for _, et := range embedded {
		for k, ft := range jsonFields(et) {
			if _, ok := m[k]; !ok {
				m[k] = ft
			}
		}
	}
	return m
}

// inode is a file's inode number (0 when the system gives none).
func inode(st os.FileInfo) uint64 {
	if s, ok := st.Sys().(*syscall.Stat_t); ok {
		return uint64(s.Ino)
	}
	return 0
}
