package installation

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/cloud/adapter/kinds"
	"github.com/arafathusayn/herdsman/internal/cloud/adapter/peoplechange"
	"github.com/arafathusayn/herdsman/internal/cloud/ontology"
	"github.com/arafathusayn/herdsman/internal/cloud/origin"
	"github.com/arafathusayn/herdsman/internal/cloud/privatefile"
	"github.com/arafathusayn/herdsman/internal/cloud/sqlite"
)

var good = Settings{Address: "https://cloud.example.org", ClientID: "123-abc.apps.googleusercontent.com", Domain: "example.org", FirstAdmin: "Ada@example.org"}

type nothing struct{}

func (nothing) Now() time.Time { return time.Now() }

// options are small, because the store fills its reserve with bytes.
var options = sqlite.Options{Kinds: kinds.Of(ontology.Builtin()), Actions: peoplechange.Actions(), Clock: nothing{}, Program: "test", Reserve: 4 << 20, Limit: 32 << 20, Wait: 10 * time.Second}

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

func fresh(t *testing.T) (Folder, Key) {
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
	if st.Installation == "" || !strings.Contains(st.Recovery, "herdsman cloud backup") {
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

func TestAnInstallationHasItsOrganisation(t *testing.T) {
	f, key := fresh(t)
	make1(t, f, key)
	_, store, err := f.Open(t.Context(), key, options)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if id, err := store.Organisation(t.Context()); err != nil || id == "" {
		t.Errorf("%q %v", id, err)
	}
}

func TestAnInstallationOpensAgainWithItsSettings(t *testing.T) {
	f, key := fresh(t)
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
	f, key := fresh(t)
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
		"an empty data folder": func(f Folder, _ Key) error { return os.MkdirAll(place(f).data(), 0o700) },
		"inside the store's init": func(f Folder, _ Key) error {
			return errors.Join(os.MkdirAll(filepath.Join(place(f).data(), "db"), 0o700), os.WriteFile(filepath.Join(place(f).data(), "unfinished"), nil, 0o600), os.WriteFile(filepath.Join(place(f).data(), "db", "cloud.db"), []byte("half"), 0o600))
		},
		"before the settings": func(f Folder, key Key) error {
			_, err := f.Make(t.Context(), good, key, options)
			return errors.Join(err, os.Remove(place(f).settings()))
		},
		"in the settings": func(f Folder, key Key) error {
			st, err := f.Make(t.Context(), good, key, options)
			return errors.Join(err, os.Remove(place(f).settings()), os.WriteFile(place(f).part(st.Installation), []byte(`{"sch`), 0o600))
		},
	} {
		f, key := fresh(t)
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
	f, key := fresh(t)
	make1(t, f, key)
	if err := os.Remove(place(f).settings()); err != nil {
		t.Fatal(err)
	}
	other := Key{File: write(t, key.File+"2", keyText(2), 0o600)}
	if _, err := f.Make(t.Context(), good, other, options); err == nil {
		t.Error("another key was taken")
	}
	if _, err := os.Lstat(place(f).settings()); !errors.Is(err, os.ErrNotExist) {
		t.Error("the settings were written with another key")
	}
}

func TestAStrangeFolderStaysAsItIs(t *testing.T) {
	for _, strange := range []string{"photo.jpg", "data/photo.jpg", "settings.json.part", "settings-cloud_other.part", "lost+found"} {
		f, key := fresh(t)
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
		if entries, err := os.ReadDir(string(f)); err != nil || len(entries) != 1 {
			t.Errorf("%s: something was made beside it: %v %v", strange, entries, err)
		}
	}
}

// A stopped Make has left data here, and still a part with another name is not ours.
func TestAPartOfAnotherInstallationStays(t *testing.T) {
	f, key := fresh(t)
	st, err := f.Make(t.Context(), good, key, options)
	if err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(string(f), "settings-cloud_other.part")
	if err := os.Rename(place(f).settings(), other); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Make(t.Context(), good, key, options); !errors.Is(err, ErrNotOurs) {
		t.Error("another name:", err)
	}
	if err := errors.Join(os.Rename(other, filepath.Join(filepath.Dir(key.File), "moved")), os.Mkdir(place(f).part(st.Installation), 0o700)); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Make(t.Context(), good, key, options); !errors.Is(err, ErrNotOurs) {
		t.Error("a folder of our name:", err)
	}
}

// The folder of a new volume on Linux has lost+found, which nobody but root can read.
func TestANewVolume(t *testing.T) {
	f, key := fresh(t)
	lost := filepath.Join(string(f), "lost+found")
	if err := errors.Join(os.MkdirAll(lost, 0o700), os.Chmod(lost, 0)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(lost, 0o700) })
	make1(t, f, key)
	opens(t, f, key)
}

func TestTheFoldersAreClosedToOthers(t *testing.T) {
	for _, name := range []string{"", "data"} {
		for _, mode := range []os.FileMode{0o755, 0o710, 0o701, 0o777 | os.ModeSticky} {
			f, key := fresh(t)
			path := filepath.Join(string(f), name)
			if err := errors.Join(os.MkdirAll(path, 0o700), os.Chmod(path, mode)); err != nil {
				t.Fatal(err)
			}
			_, err := f.Make(t.Context(), good, key, options)
			checkRefused(t, err, path)
			if info, err := os.Stat(path); err != nil || info.Mode()&(os.ModePerm|os.ModeSticky) != mode {
				t.Errorf("%q %v: the rights are %v now (%v)", name, mode, info.Mode(), err)
			}
			if entries, err := os.ReadDir(path); err != nil || len(entries) > 0 {
				t.Errorf("%q %v: something was made: %v %v", name, mode, entries, err)
			}

			f, key = fresh(t)
			make1(t, f, key)
			path = filepath.Join(string(f), name)
			if err := os.Chmod(path, mode); err != nil {
				t.Fatal(err)
			}
			_, store, err := f.Open(t.Context(), key, options)
			if checkRefused(t, err, path); store != nil {
				t.Error("the store is open")
			}
		}
	}
}

// checkRefused also runs the command that the error gives, and sees that it repairs.
func checkRefused(t *testing.T, err error, path string) {
	t.Helper()
	if !errors.Is(err, ErrOpenFolder) {
		t.Errorf("%s: %v", path, err)
		return
	}
	_, command, _ := strings.Cut(err.Error(), "run: ")
	before, errStat := os.Stat(path)
	if out, err := exec.Command("sh", "-c", command).CombinedOutput(); err != nil || errStat != nil {
		t.Errorf("%q: %v %s", command, err, out)
	}
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o700 {
		t.Errorf("%q does not repair %s: %v", command, path, err)
	}
	if err := os.Chmod(path, before.Mode()&(os.ModePerm|os.ModeSticky)); err != nil {
		t.Error(err)
	}
}

// Others can depend on a folder of somebody else, so nobody is told to take it over.
func TestAFolderOfSomebodyElse(t *testing.T) {
	refused := map[string]error{"not own": checkAccess("/it's here", 0o700, false)}
	if os.Geteuid() != 0 {
		refused["root's"] = checkFolder("/") // It is a real one of somebody else.
	}
	for name, err := range refused {
		if !errors.Is(err, ErrOpenFolder) || !strings.Contains(err.Error(), "name a new folder of your own") {
			t.Errorf("%s: %v", name, err)
			continue
		}
		for _, not := range []string{"chown", "chmod", "sudo", "root"} {
			if strings.Contains(err.Error(), not) {
				t.Errorf("%s: %q in %v", name, not, err)
			}
		}
	}
	// One's own can be shared as well.
	err := checkAccess("/it's here", 0o755, true)
	if before, command, _ := strings.Cut(err.Error(), "Only if nobody else does, run: "); command != `chmod 700 '/it'\''s here'` || !strings.Contains(before, "name a new folder") || strings.Contains(before, "chmod") {
		t.Error(err)
	}
}

func TestDataIsNoLink(t *testing.T) {
	elsewhere := t.TempDir()
	f, key := fresh(t)
	if err := errors.Join(os.Chmod(elsewhere, 0o700), os.Mkdir(string(f), 0o700), os.Symlink(elsewhere, place(f).data())); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Make(t.Context(), good, key, options); !errors.Is(err, ErrOpenFolder) {
		t.Error("init:", err)
	}
	if entries, err := os.ReadDir(elsewhere); err != nil || len(entries) > 0 {
		t.Error("init wrote through the link:", entries, err)
	}
	f, key = fresh(t)
	make1(t, f, key)
	moved := filepath.Join(filepath.Dir(string(f)), "moved")
	if err := errors.Join(os.Rename(place(f).data(), moved), os.Symlink(moved, place(f).data())); err != nil {
		t.Fatal(err)
	}
	if _, store, err := f.Open(t.Context(), key, options); !errors.Is(err, ErrOpenFolder) || store != nil {
		t.Error("serve:", err)
	}
}

// The system reads A/current/../site as B/site when A/current is a link to B/release.
func TestAllIsInTheFolderThatTheSystemMeans(t *testing.T) {
	dir := t.TempDir()
	key := Key{File: write(t, filepath.Join(dir, "key"), keyText(1), 0o600)}
	a, b := filepath.Join(dir, "A"), filepath.Join(dir, "B")
	if err := errors.Join(os.MkdirAll(filepath.Join(a, "site"), 0o700), os.MkdirAll(filepath.Join(b, "release"), 0o700), os.Symlink(filepath.Join(b, "release"), filepath.Join(a, "current"))); err != nil {
		t.Fatal(err)
	}
	f := Folder(a + "/current/../site")
	make1(t, f, key)
	opens(t, f, key)
	opens(t, Folder(filepath.Join(b, "site")), key)
	if entries, err := os.ReadDir(filepath.Join(a, "site")); err != nil || len(entries) > 0 {
		t.Error("it wrote to another folder:", entries, err)
	}
	// The same spelling must not hide that the key is inside.
	inside := write(t, filepath.Join(b, "site", "data", "key"), keyText(1), 0o600)
	if _, _, err := f.Open(t.Context(), Key{File: a + "/current/../site/data/key"}, options); !errors.Is(err, ErrKeyInside) {
		t.Error(inside, err)
	}
	// Here the folder above the name is a harmless one, and the one that the system opens is not.
	if err := os.Symlink(filepath.Join(b, "site", "data", "db"), filepath.Join(a, "link")); err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.Open(t.Context(), Key{File: a + "/link/../key"}, options); !errors.Is(err, ErrKeyInside) {
		t.Error("a key inside looks as if it were outside:", err)
	}
}

// A shell that went through a link names its folder by the link, and tells it in PWD.
func TestARelativeNameIsReadAsTheSystemReadsIt(t *testing.T) {
	dir := t.TempDir()
	a, b := filepath.Join(dir, "A"), filepath.Join(dir, "B")
	if err := errors.Join(os.MkdirAll(a, 0o700), os.MkdirAll(filepath.Join(b, "release"), 0o700), os.Symlink(filepath.Join(b, "release"), filepath.Join(a, "current"))); err != nil {
		t.Fatal(err)
	}
	key := Key{File: write(t, filepath.Join(dir, "key"), keyText(1), 0o600)}
	t.Chdir(filepath.Join(a, "current"))
	for i, pwd := range []string{filepath.Join(a, "current"), a + "/current/../release", filepath.Join(b, "release"), a, filepath.Join(dir, "none"), "current", ""} {
		t.Setenv("PWD", pwd)
		if i == 6 {
			if err := os.Unsetenv("PWD"); err != nil {
				t.Fatal(err)
			}
		}
		site := fmt.Sprint("site", i)
		// The folder that a cleaned name would mean is there and looks good.
		if err := os.Mkdir(filepath.Join(a, site), 0o700); err != nil {
			t.Fatal(err)
		}
		f := Folder("../" + site)
		make1(t, f, key)
		opens(t, f, key)
		opens(t, Folder(filepath.Join(b, site)), key)
		if entries, err := os.ReadDir(filepath.Join(a, site)); err != nil || len(entries) > 0 {
			t.Errorf("PWD=%q: it wrote to another folder: %v %v", pwd, entries, err)
		}
		write(t, filepath.Join(b, site, "data", "key"), keyText(1), 0o600)
		if _, _, err := f.Open(t.Context(), Key{File: "../" + site + "/data/key"}, options); !errors.Is(err, ErrKeyInside) {
			t.Errorf("PWD=%q: the key is inside: %v", pwd, err)
		}
	}
	if _, err := Folder("").find(); err == nil {
		t.Error("no name is the working directory")
	}
}

// Nothing is read through a link, or in a folder that has something of somebody else. The
// marker is a pipe here, and whoever reads it waits.
func TestTheMarkerIsReadLast(t *testing.T) {
	for name, c := range map[string]struct {
		beside string
		want   error
	}{"a strange file": {"photo.jpg", ErrNotOurs}, "a part, and data that is a link": {"settings-cloud_x.part", ErrOpenFolder}} {
		f, key := fresh(t)
		elsewhere := t.TempDir()
		if err := errors.Join(os.Chmod(elsewhere, 0o700), syscall.Mkfifo(filepath.Join(elsewhere, "installation"), 0o600), os.Mkdir(string(f), 0o700),
			os.Symlink(elsewhere, place(f).data())); err != nil {
			t.Fatal(err)
		}
		write(t, filepath.Join(string(f), c.beside), "x", 0o600)
		if _, err := sqlite.InstallationIn(t.TempDir()); err == nil {
			t.Fatal("the marker is not looked for")
		}
		done := make(chan error, 1)
		go func() { _, err := f.Make(context.Background(), good, key, options); done <- err }()
		select {
		case err := <-done:
			if !errors.Is(err, c.want) {
				t.Errorf("%s: %v", name, err)
			}
		case <-time.After(5 * time.Second):
			t.Errorf("%s: the marker is read", name)
		}
	}
}

// The data folder is real and private here, and only its marker is not a file.
func TestAMarkerThatIsNoFileHoldsNothingUp(t *testing.T) {
	for name, put := range map[string]func(marker string) error{
		"a named pipe": func(marker string) error { return syscall.Mkfifo(marker, 0o600) },
		"a link to a named pipe": func(marker string) error {
			return errors.Join(syscall.Mkfifo(marker+".pipe", 0o600), os.Symlink(marker+".pipe", marker))
		},
		"a link to the marker of another installation": func(marker string) error {
			return errors.Join(os.WriteFile(marker+".other", []byte("cloud_x"), 0o600), os.Symlink(marker+".other", marker))
		},
		"a named pipe that somebody holds open": func(marker string) error {
			err := syscall.Mkfifo(marker, 0o600)
			held, open := os.OpenFile(marker, os.O_RDWR, 0)
			t.Cleanup(func() { _ = held.Close() })
			return errors.Join(err, open)
		},
		"a folder": func(marker string) error { return os.Mkdir(marker, 0o700) },
	} {
		f, key := fresh(t)
		data := place(f).data()
		if err := errors.Join(os.Mkdir(string(f), 0o700), os.Mkdir(data, 0o700), put(filepath.Join(data, "installation"))); err != nil {
			t.Fatal(err)
		}
		part := filepath.Join(string(f), "settings-cloud_x.part")
		write(t, part, "x", 0o600)
		done := make(chan error, 1)
		go func() { _, err := f.Make(context.Background(), good, key, options); done <- err }()
		select {
		case err := <-done:
			if !errors.Is(err, ErrNotOurs) {
				t.Errorf("%s: %v", name, err)
			}
		case <-time.After(5 * time.Second):
			t.Errorf("%s: it waits", name)
		}
		if _, err := os.Lstat(part); err != nil {
			t.Errorf("%s: the part of somebody else: %v", name, err)
		}
	}
}

func TestOnlyOneOfTwoMakesIt(t *testing.T) {
	f, key := fresh(t)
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
	f, key := fresh(t)
	make1(t, f, key)
	other := good
	other.Domain = "example.net"
	if err := place(f).writeSettings("x", other); !errors.Is(err, ErrMade) {
		t.Error(err)
	}
	if s := opens(t, f, key); s != good {
		t.Errorf("%+v", s)
	}
}

func TestWhereTheKeyMayBe(t *testing.T) {
	f, key := fresh(t)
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
		"standard output": {Key{Descriptor: 1}, ErrNoKey},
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
		"too long":                   {change(func(s *Settings) { s.ClientID = strings.Repeat("a", maxSettings) + clientSuffix }), ErrLong},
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
	f, key := fresh(t)
	make1(t, f, key)
	text, err := os.ReadFile(place(f).settings())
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
		write(t, place(f).settings(), damaged, 0o600)
		if _, store, err := f.Open(t.Context(), key, options); !errors.Is(err, ErrSettings) || store != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	write(t, place(f).settings(), string(text), 0o644)
	if _, _, err := f.Open(t.Context(), key, options); !errors.Is(err, privatefile.ErrNotPrivate) {
		t.Error("others can read the settings:", err)
	}
}
