package main

import (
	"bytes"
	"encoding/base64"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// waitingRestore is a restore of the real program that waits for its receipt key. By then it
// has made its folder.
type waitingRestore struct {
	*exec.Cmd
	out, log bytes.Buffer
	key      *os.File
	folder   string
}

func startRestore(t *testing.T, program, parent string, args ...string) *waitingRestore {
	t.Helper()
	folders := func() []string {
		all, err := filepath.Glob(filepath.Join(parent, ".herdsman-cloud-restore-*"))
		if err != nil {
			t.Fatal(err)
		}
		return all
	}
	before := folders()
	read, give, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	r := &waitingRestore{Cmd: exec.Command(program, append(append([]string{"cloud", "restore"}, args...), "--receipt-key-fd", "3")...), key: give}
	r.Stdout, r.Stderr, r.ExtraFiles = &r.out, &r.log, []*os.File{read}
	if err := r.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Process.Kill(); _ = r.Wait(); _ = give.Close() })
	_ = read.Close()
	for end := time.Now().Add(20 * time.Second); time.Now().Before(end); time.Sleep(time.Millisecond) {
		for _, path := range folders() {
			if !slices.Contains(before, path) {
				r.folder = path
				return r
			}
		}
	}
	t.Fatalf("it makes no folder\n%s", &r.log)
	return nil
}

func TestARestoreNamesWhatOthersLeft(t *testing.T) {
	g := newPretendGoogle(t)
	program := g.program()
	t.Setenv("HERDSMAN_CLOUD_TEST", g.folder)
	t.Setenv("HOME", t.TempDir())
	t.Setenv("TMPDIR", t.TempDir())
	key, keyText := receiptKey(t)
	backupKey := filepath.Join(t.TempDir(), "backup.key")
	if err := os.WriteFile(backupKey, []byte(base64.StdEncoding.EncodeToString([]byte("0123456789abcdef0123456789abcdef"))+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	folder, listen, backup := filepath.Join(t.TempDir(), "cloud"), freePort(t), filepath.Join(t.TempDir(), "cloud.backup")
	address := "http://" + listen
	do := func(args ...string) {
		t.Helper()
		if text, err := exec.Command(program, append([]string{"cloud"}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("%v: %v\n%s", args[0], err, text)
		}
	}
	do(append(append(append([]string{"init"}, cloudOptions(folder, key)...), cloudSettings...), "--url", address)...)
	run := startCloud(t, program, append(cloudOptions(folder, key), "--listen", listen)...)
	g.computer(address, "ada@example.org").enter()
	if err := run.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	if err := run.Wait(); err != nil {
		t.Fatalf("%v\n%s", err, run.log)
	}
	do("backup", "--folder", folder, "--backup-key-file", backupKey, "--out", backup)

	parent, err := filepath.EvalSymlinks(t.TempDir()) // The program names the real folder.
	if err != nil {
		t.Fatal(err)
	}
	at := func(name string) string { return filepath.Join(parent, name) }
	make1 := func(name string) string {
		t.Helper()
		if err := os.MkdirAll(filepath.Join(at(name), "db"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(at(name), "db", "all.db"), []byte("of "+name), 0o600); err != nil {
			t.Fatal(err)
		}
		return at(name)
	}
	args := func(to string) []string {
		return []string{"--from", backup, "--backup-key-file", backupKey, "--admin", "ada@example.org", "--folder", at(to)}
	}
	names := func(log, path string) int {
		return strings.Count(log, strconv.Quote(path)+" may contain unencrypted Cloud data. Remove it only after confirming that it belongs to an abandoned restore and is no longer in use.\n")
	}

	first := startRestore(t, program, parent, args("first")...)
	killed := first.folder
	if err := first.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = first.Wait()
	if _, err := os.Lstat(killed); err != nil {
		t.Fatal("the killed one leaves nothing, so this shows nothing", err)
	}
	if first.log.Len() > 0 && strings.Contains(first.log.String(), "may contain") {
		t.Errorf("it names something where nothing is:\n%s", &first.log)
	}
	others := []string{make1(".herdsman-cloud-restore-unrelated"), make1(".herdsman-cloud-restore-\x1b[31m\nred")}
	if err := os.WriteFile(at(".herdsman-cloud-restore-file"), []byte("mine"), 0o600); err != nil {
		t.Fatal(err)
	}
	make1("deeper/.herdsman-cloud-restore-inside")
	elsewhere := make1("elsewhere")
	if err := os.Symlink(elsewhere, at(".herdsman-cloud-restore-link")); err != nil {
		t.Fatal(err)
	}
	working := startRestore(t, program, parent, args("second")...)

	// One that is killed in the middle has named the others already.
	cut := startRestore(t, program, parent, args("third")...)
	if err := cut.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = cut.Wait()
	if log := cut.log.String(); names(log, killed) != 1 || names(log, cut.folder) != 0 {
		t.Errorf("one that was killed says:\n%q", log)
	}

	// Its own destination has such a name too, and one more folder comes while it works.
	mine := startRestore(t, program, parent, args(".herdsman-cloud-restore-mine")...)
	late := make1(".herdsman-cloud-restore-late")
	end := func(r *waitingRestore) {
		t.Helper()
		if _, err := io.WriteString(r.key, keyText+"\n"); err != nil {
			t.Fatal(err)
		}
		_ = r.key.Close()
		if err := r.Wait(); err != nil {
			t.Fatalf("%v\n%s", err, &r.log)
		}
	}
	end(mine)
	log := mine.log.String()
	for _, path := range append(others, killed, cut.folder, working.folder, late) {
		if n := names(log, path); n != 1 {
			t.Errorf("%q is named %d times", path, n)
		}
	}
	if n := strings.Count(log, "may contain"); n != 6 || strings.Contains(log, "\x1b") {
		t.Errorf("%d folders are named:\n%q", n, log)
	}
	if out := mine.out.String(); strings.Contains(out, "may contain") || !strings.Contains(out, "Nothing runs yet") {
		t.Errorf("it says %q", out)
	}
	end(working)
	if _, err := os.Lstat(filepath.Join(at("second"), "data")); err != nil {
		t.Errorf("the other restore: %v", err)
	}
	if n := names(working.log.String(), killed); n != 1 {
		t.Errorf("the other restore names the killed one %d times", n)
	}
	for _, path := range append(others, late, elsewhere, at("deeper/.herdsman-cloud-restore-inside")) {
		if text, err := os.ReadFile(filepath.Join(path, "db", "all.db")); err != nil || !strings.HasPrefix(string(text), "of ") {
			t.Errorf("%q: %q %v", path, text, err)
		}
	}
	for _, path := range []string{killed, at(".herdsman-cloud-restore-file"), at(".herdsman-cloud-restore-link")} {
		if _, err := os.Lstat(path); err != nil {
			t.Errorf("%q: %v", path, err)
		}
	}

	// One that is refused says why, and names them too.
	again := exec.Command(program, append(append([]string{"cloud", "restore"}, args(".herdsman-cloud-restore-mine")...), "--receipt-key-file", key)...)
	text, _ := again.CombinedOutput()
	if again.ProcessState.ExitCode() != 1 || !strings.Contains(string(text), "makes a new folder") || names(string(text), killed) != 1 || names(string(text), at(".herdsman-cloud-restore-mine")) != 0 {
		t.Errorf("a refused one: %v\n%s", again.ProcessState, text)
	}
}
