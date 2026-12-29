package main

import (
	"encoding/base64"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/sdk/cloud"
	cloudv1beta1 "github.com/arafathusayn/herdsman/sdk/cloud/v1beta1"
)

// The whole way with the real program: a backup beside the server, a removal behind it, the
// disk is lost, and a new server starts from the backup.
func TestABackupBringsTheRealProgramBack(t *testing.T) {
	g := newPretendGoogle(t)
	program := g.program()
	t.Setenv("HERDSMAN_CLOUD_TEST", g.folder)
	t.Setenv("HOME", t.TempDir())
	temporary := t.TempDir()
	t.Setenv("TMPDIR", temporary)
	key, _ := receiptKey(t)
	secret := base64.StdEncoding.EncodeToString([]byte("0123456789abcdef0123456789abcdef"))
	backupKey := filepath.Join(t.TempDir(), "backup.key")
	if err := os.WriteFile(backupKey, []byte(secret+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	folder, listen, out := filepath.Join(t.TempDir(), "cloud"), freePort(t), filepath.Join(t.TempDir(), "cloud.backup")
	address := "http://" + listen
	do := func(code int, says []string, args ...string) {
		t.Helper()
		c := exec.Command(program, append([]string{"cloud"}, args...)...)
		text, _ := c.CombinedOutput()
		if c.ProcessState.ExitCode() != code || strings.Contains(string(text), secret) {
			t.Fatalf("%v: %v\n%s", args[0], c.ProcessState, text)
		}
		for _, want := range says {
			if !strings.Contains(string(text), want) {
				t.Errorf("%s does not say %q:\n%s", args[0], want, text)
			}
		}
	}
	do(0, nil, append(append(append([]string{"init"}, cloudOptions(folder, key)...), cloudSettings...), "--url", address)...)
	web := webClientFile(t, webClientID, address)
	run := startCloud(t, program, append(cloudOptions(folder, key), "--listen", listen, "--web-client-file", web)...)
	stop := func() {
		t.Helper()
		if err := run.Process.Signal(syscall.SIGTERM); err != nil {
			t.Fatal(err)
		}
		if err := run.Wait(); err != nil {
			t.Errorf("%v\n%s", err, run.log)
		}
	}
	ada, bob := g.computer(address, "ada@example.org"), g.computer(address, "bob@example.org")
	ada.enter()
	id := bob.enter().GetId()
	old := []*computer{ada, bob}
	windows := 0
	// browse signs somebody in with a new browser, or sees that they are refused.
	browse := func(who string, in bool) *browserWindow {
		t.Helper()
		windows++
		w := &browserWindow{t: t, google: g, address: address, cookies: map[string]string{}}
		status, _ := w.signIn(webClientID, who+"@example.org", fmt.Sprintf("window%d", windows))
		if want := map[bool]int{true: http.StatusSeeOther, false: http.StatusForbidden}[in]; status != want {
			t.Errorf("%s with a browser: %d, want %d", who, status, want)
		}
		if in {
			w.isIn(who, who+"@example.org")
		} else {
			w.isIn(who, "")
		}
		return w
	}
	oldWindow := browse("ada", true)

	early := filepath.Join(t.TempDir(), "early")
	do(0, nil, append(append(append([]string{"init"}, cloudOptions(early, key)...), cloudSettings...), "--url", address)...)
	backup := []string{"backup", "--folder", folder, "--backup-key-file", backupKey, "--out", out}
	do(1, []string{"the first admin has to sign in once"}, "backup", "--folder", early, "--backup-key-file", backupKey, "--out", out)
	do(0, []string{"beta", out + ", encrypted", "backup key and the receipt key"}, backup...)
	do(1, []string{"there already"}, backup...)
	remove := func(who *computer) {
		t.Helper()
		if _, err := who.People.RemovePerson(t.Context(), &cloudv1beta1.RemovePersonRequest{OperationId: cloud.NewOperation(), PersonId: id}); err != nil {
			t.Fatal(err)
		}
	}
	remove(ada)
	ada.isIn("beside a backup", true)
	bob.isIn("after the removal", false)
	stop()
	isNowhere(t, filepath.Dir(folder), []string{secret})
	if left, err := os.ReadDir(temporary); err != nil || len(left) > 0 {
		t.Errorf("in plain text there stays %v %v", left, err)
	}
	if err := os.RemoveAll(folder); err != nil {
		t.Fatal(err)
	}

	restore := append([]string{"restore", "--from", out, "--backup-key-file", backupKey, "--admin"}, "bob@example.org")
	do(1, []string{"nobody with this email is an admin"}, append(restore, cloudOptions(folder, key)...)...)
	restore = append(append(restore[:len(restore)-1:len(restore)-1], "ADA@example.org"), cloudOptions(folder, key)...)
	do(0, []string{"Nothing runs yet", "IT IS CLOSED", "WHOEVER WAS REMOVED LATER IS BACK, and can sign in as soon as it is open", "serve --folder " + folder, "THE JOB THAT MAKES BACKUPS", "Write this date down", "try it with herdsman cloud restore", "cannot tell", "herdsman cloud open", "Everybody has to sign in again"}, restore...)
	do(1, []string{"there already", "makes a new folder"}, restore...)

	// It is closed, also after another start.
	usage := func(who string) int {
		t.Helper()
		status, _ := sendRecorded(t, address, g.token(googleClient, who, "", g.key), "tokens")
		return status
	}
	start := func() {
		t.Helper()
		run = startCloud(t, program, append(cloudOptions(folder, key), "--listen", listen, "--web-client-file", web)...)
	}
	g.pass(time.Second) // Google's times are whole seconds, and the epoch is not.
	for range 2 {
		start()
		for _, c := range old {
			c.isIn("a sign-in from before", false)
		}
		oldWindow.isIn("a browser from before", "")
		browse("ada", true)
		browse("bob", false)
		browse("eve", false)
		for _, who := range []string{"bob@example.org", "eve@example.org"} {
			if _, err := g.computer(address, who).signIn(g.key); cloud.CodeOf(err) != cloud.ProofRefused {
				t.Errorf("%s comes in while it is closed: %v", who, err)
			}
			if status := usage(who); status != http.StatusServiceUnavailable {
				t.Errorf("usage of %s while it is closed: %d", who, status)
			}
		}
		ada = g.computer(address, "ada@example.org")
		if p := ada.enter(); !p.GetPlatformAdmin() {
			t.Errorf("ada is %v", p)
		}
		do(1, []string{"stop it first"}, append([]string{"open"}, cloudOptions(folder, key)...)...)
		stop()
		if !strings.Contains(run.log.String(), "closed after a restore") || strings.Contains(run.log.String(), "@") {
			t.Errorf("the log does not say that it is closed, or names somebody:\n%s", run.log)
		}
	}
	// Bob is back, as the command says, and ada does what it tells her to.
	start()
	remove(ada)
	stop()
	do(0, []string{"is open. Start the server"}, append([]string{"open"}, cloudOptions(folder, key)...)...)
	do(0, []string{"was open already"}, append([]string{"open"}, cloudOptions(folder, key)...)...)
	start()
	defer stop()
	ada.isIn("after the opening", true)
	if _, err := g.computer(address, "bob@example.org").signIn(g.key); cloud.CodeOf(err) != cloud.ProofRefused {
		t.Errorf("bob comes in again: %v", err)
	}
	browse("bob", false)
	browse("eve", true)
	g.computer(address, "eve@example.org").enter()
	g.pass(2 * time.Minute)
	if status := usage("eve@example.org"); status != http.StatusOK {
		t.Errorf("usage after the opening: %d", status)
	}
}
