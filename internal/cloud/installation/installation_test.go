package installation

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/cloud/graph"
	"github.com/arafathusayn/herdsman/internal/cloud/origin"
	"github.com/arafathusayn/herdsman/internal/cloud/privatefile"
	"github.com/arafathusayn/herdsman/internal/cloud/sqlite"
)

var good = Settings{Address: "https://cloud.example.org", ClientID: "123-abc.apps.googleusercontent.com", Domain: "example.org", FirstAdmin: "Ada@example.org"}

type nothing struct{}

func (nothing) Node(string) bool               { return false }
func (nothing) Link(string) (graph.Ends, bool) { return graph.Ends{}, false }
func (nothing) Now() time.Time                 { return time.Now() }

// options are small, because the store fills its reserve with bytes.
var options = sqlite.Options{Kinds: nothing{}, Clock: nothing{}, Program: "test", Reserve: 4 << 20, Limit: 32 << 20, Wait: 10 * time.Second}

func keyText(b byte) string {
	return base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{b}, 32)) + "\n"
}

func write(t *testing.T, path, text string, mode os.FileMode) string {
	t.Helper()
	if err := errors.Join(os.WriteFile(path, []byte(text), 0o600), os.Chmod(path, mode)); err != nil {
		t.Fatal(err)
	}
	return path
}

func place(t *testing.T) (Folder, Key) {
	t.Helper()
	dir := t.TempDir()
	return Folder(filepath.Join(dir, "cloud")), Key{File: write(t, filepath.Join(dir, "key"), keyText(1), 0o600)}
}

func make1(t *testing.T, f Folder, key Key) {
	t.Helper()
	st, err := f.Make(t.Context(), good, key, options)
	if err != nil {
		t.Fatal(err)
	}
	if st.Installation == "" || !strings.Contains(st.Recovery, "no backup") {
		t.Fatalf("%+v", st)
	}
}

func opens(t *testing.T, f Folder, key Key) Settings {
	t.Helper()
	s, store, err := f.Open(t.Context(), key, options)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	return s
}

func TestAnInstallationOpensAgainWithItsSettings(t *testing.T) {
	f, key := place(t)
	make1(t, f, key)
	for range 2 {
		if s := opens(t, f, key); s != good {
			t.Errorf("%+v", s)
		}
	}
	if _, err := f.Make(t.Context(), good, key, options); !errors.Is(err, ErrMade) {
		t.Error("made twice:", err)
	}
}

// The key and what it is made of are in no file, and nobody else can read a file.
func TestTheFolderIsPrivateAndHasNoKey(t *testing.T) {
	f, key := place(t)
	make1(t, f, key)
	files := 0
	err := filepath.WalkDir(string(f), func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if info.Mode().Perm()&0o077 != 0 {
			t.Errorf("%s has mode %v", path, info.Mode())
		}
		if d.IsDir() {
			return nil
		}
		files++
		text, err := os.ReadFile(path)
		if bytes.Contains(text, bytes.Repeat([]byte{1}, 32)) || bytes.Contains(text, []byte(strings.TrimSpace(keyText(1)))) {
			t.Errorf("%s has the key", path)
		}
		return err
	})
	if err != nil || files < 3 {
		t.Error(files, err)
	}
}

// Make can be stopped before each of its steps. The next one ends the work.
func TestMakeAgainAfterAStop(t *testing.T) {
	for name, stopped := range map[string]func(Folder, Key) error{
		"an empty folder":      func(f Folder, _ Key) error { return os.Mkdir(string(f), 0o700) },
		"an empty data folder": func(f Folder, _ Key) error { return os.MkdirAll(f.data(), 0o700) },
		"inside the store's init": func(f Folder, _ Key) error {
			return errors.Join(os.MkdirAll(filepath.Join(f.data(), "db"), 0o700), os.WriteFile(filepath.Join(f.data(), "unfinished"), nil, 0o600), os.WriteFile(filepath.Join(f.data(), "db", "cloud.db"), []byte("half"), 0o600))
		},
		"before the settings": func(f Folder, key Key) error {
			_, err := f.Make(t.Context(), good, key, options)
			return errors.Join(err, os.Remove(f.settings()))
		},
		"in the settings": func(f Folder, key Key) error {
			_, err := f.Make(t.Context(), good, key, options)
			return errors.Join(err, os.Remove(f.settings()), os.WriteFile(f.part(), []byte(`{"sch`), 0o600))
		},
	} {
		f, key := place(t)
		if err := stopped(f, key); err != nil {
			t.Fatal(name, err)
		}
		if _, _, err := f.Open(t.Context(), key, options); !errors.Is(err, ErrNotMade) {
			t.Errorf("%s: it opens unfinished: %v", name, err)
		}
		other := good
		other.Domain = "example.net"
		if _, err := f.Make(t.Context(), other, key, options); err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if s := opens(t, f, key); s != other {
			t.Errorf("%s: %+v", name, s)
		}
	}
}

func TestDataWithoutSettingsNeedsItsKey(t *testing.T) {
	f, key := place(t)
	make1(t, f, key)
	if err := os.Remove(f.settings()); err != nil {
		t.Fatal(err)
	}
	other := Key{File: write(t, key.File+"2", keyText(2), 0o600)}
	if _, err := f.Make(t.Context(), good, other, options); err == nil {
		t.Error("another key was taken")
	}
	if _, err := os.Lstat(f.settings()); !errors.Is(err, os.ErrNotExist) {
		t.Error("the settings were written with another key")
	}
}

func TestAStrangeFolderStaysAsItIs(t *testing.T) {
	for _, strange := range []string{"photo.jpg", "data/photo.jpg"} {
		f, key := place(t)
		path := filepath.Join(string(f), strange)
		if err := errors.Join(os.MkdirAll(filepath.Dir(path), 0o700), os.WriteFile(path, []byte("x"), 0o600)); err != nil {
			t.Fatal(err)
		}
		if _, err := f.Make(t.Context(), good, key, options); !errors.Is(err, ErrNotOurs) && !errors.Is(err, sqlite.ErrNotEmpty) {
			t.Errorf("%s: %v", strange, err)
		}
		if b, err := os.ReadFile(path); err != nil || string(b) != "x" {
			t.Errorf("%s: %q %v", strange, b, err)
		}
	}
}

func TestOnlyOneOfTwoMakesIt(t *testing.T) {
	f, key := place(t)
	var wg sync.WaitGroup
	made := make([]error, 4)
	for i := range made {
		wg.Go(func() { _, made[i] = f.Make(context.Background(), good, key, options) })
	}
	wg.Wait()
	n := 0
	for _, err := range made {
		if err == nil {
			n++
		}
	}
	if n != 1 {
		t.Errorf("%d made it: %v", n, made)
	}
	opens(t, f, key)
}

func TestSettingsAreNeverWrittenOver(t *testing.T) {
	f, key := place(t)
	make1(t, f, key)
	other := good
	other.Domain = "example.net"
	if err := f.writeSettings(other); !errors.Is(err, ErrMade) {
		t.Error(err)
	}
	if s := opens(t, f, key); s != good {
		t.Errorf("%+v", s)
	}
}

func TestWhereTheKeyMayBe(t *testing.T) {
	f, key := place(t)
	make1(t, f, key)
	dir := filepath.Dir(key.File)
	for name, c := range map[string]struct {
		key  Key
		want error
	}{
		"nowhere":         {Key{}, ErrNoKey},
		"two places":      {Key{File: key.File, Descriptor: 3}, ErrNoKey},
		"inside":          {Key{File: write(t, filepath.Join(string(f), "data", "key"), keyText(1), 0o600)}, ErrKeyInside},
		"open to a group": {Key{File: write(t, filepath.Join(dir, "group"), keyText(1), 0o640)}, privatefile.ErrNotPrivate},
		"not there":       {Key{File: filepath.Join(dir, "none")}, privatefile.ErrUnread},
		"too short":       {Key{File: write(t, filepath.Join(dir, "short"), "c2hvcnQ=\n", 0o600)}, ErrKey},
		"no base64":       {Key{File: write(t, filepath.Join(dir, "plain"), "my password", 0o600)}, ErrKey},
		"two lines":       {Key{File: write(t, filepath.Join(dir, "lines"), keyText(1)[:20]+"\n"+keyText(1)[20:], 0o600)}, ErrKey},
		"too long":        {Key{File: write(t, filepath.Join(dir, "long"), keyText(1)+strings.Repeat("\n", 300), 0o600)}, ErrKey},
		"standard output": {Key{Descriptor: 1}, privatefile.ErrUnread},
	} {
		_, store, err := f.Open(t.Context(), c.key, options)
		if !errors.Is(err, c.want) || store != nil {
			t.Errorf("%s: %v", name, err)
		} else if strings.Contains(err.Error(), dir) || strings.Contains(err.Error(), "password") {
			t.Errorf("%s: the error says too much: %v", name, err)
		}
	}
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	_, _ = w.WriteString(keyText(1))
	w.Close()
	fd, err := syscall.Dup(int(r.Fd()))
	if err != nil {
		t.Fatal(err)
	}
	opens(t, f, Key{Descriptor: fd})
	if _, _, err := f.Open(t.Context(), Key{File: write(t, filepath.Join(dir, "other"), keyText(2), 0o600)}, options); err == nil {
		t.Error("another key opens it")
	}
}

func TestSettings(t *testing.T) {
	change := func(fn func(*Settings)) Settings { s := good; fn(&s); return s }
	for name, c := range map[string]struct {
		s    Settings
		want error
	}{
		"good":                       {good, nil},
		"plain http elsewhere":       {change(func(s *Settings) { s.Address = "http://cloud.example.org" }), origin.ErrAddress},
		"no address":                 {change(func(s *Settings) { s.Address = "" }), origin.ErrAddress},
		"the secret as the client":   {change(func(s *Settings) { s.ClientID = "GOCSPX-verysecret" }), ErrClientID},
		"only the end of a client":   {change(func(s *Settings) { s.ClientID = clientSuffix }), ErrClientID},
		"no domain":                  {change(func(s *Settings) { s.Domain = "example" }), ErrDomain},
		"two domains":                {change(func(s *Settings) { s.Domain = "example.org,example.net" }), ErrDomain},
		"an empty label":             {change(func(s *Settings) { s.Domain = "example..org" }), ErrDomain},
		"no email":                   {change(func(s *Settings) { s.FirstAdmin = "ada" }), ErrFirstAdmin},
		"two emails":                 {change(func(s *Settings) { s.FirstAdmin = "a@example.org,b@example.org" }), ErrFirstAdmin},
		"a line end behind an email": {change(func(s *Settings) { s.FirstAdmin += "\n" }), ErrFirstAdmin},
	} {
		if _, err := c.s.Checked(); !errors.Is(err, c.want) {
			t.Errorf("%s: %v", name, err)
		} else if err != nil && strings.Contains(err.Error(), "verysecret") {
			t.Errorf("%s: the error repeats it", name)
		}
	}
	s, err := change(func(s *Settings) { s.Address, s.Domain = "HTTPS://Cloud.example.org:443/", "Example.ORG" }).Checked()
	if err != nil || s != good {
		t.Errorf("%+v %v", s, err)
	}
}

func TestDamagedSettingsStopTheStart(t *testing.T) {
	f, key := place(t)
	make1(t, f, key)
	text, err := os.ReadFile(f.settings())
	if err != nil {
		t.Fatal(err)
	}
	for name, damaged := range map[string]string{
		"empty":           "",
		"half":            string(text[:len(text)/2]),
		"another version": strings.Replace(string(text), settingsVersion, "9.0.0", 1),
		"an unknown name": strings.Replace(string(text), `"domain"`, `"domains"`, 1),
		"one too many":    strings.Replace(string(text), `"domain"`, `"backup": "no", "domain"`, 1),
		"two":             string(text) + string(text),
		"no domain":       strings.Replace(string(text), `"example.org"`, `""`, 1),
	} {
		write(t, f.settings(), damaged, 0o600)
		if _, store, err := f.Open(t.Context(), key, options); !errors.Is(err, ErrSettings) || store != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	write(t, f.settings(), string(text), 0o644)
	if _, _, err := f.Open(t.Context(), key, options); !errors.Is(err, privatefile.ErrNotPrivate) {
		t.Error("others can read the settings:", err)
	}
}
