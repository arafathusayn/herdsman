package main

import (
	"bytes"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/web"
	daemonv1 "github.com/arafathusayn/herdsman/sdk/daemon/v1"
)

var tuiTarget = webTarget{"herdr-tui", "/t.sock"}

// webSays is what herdsman web prints first.
func webSays(target webTarget, url string) string {
	var out bytes.Buffer
	printLinks(&out, &out, fmt.Sprintf("herdsman web 1 on %s 2 (%s)", target.backend, target.socket), links{direct: url}, false)
	return out.String()
}

// webStandIn is an executable that counts its starts, prints body and exits with code.
func webStandIn(t *testing.T, dir, body string, code int) (exe, count string) {
	t.Helper()
	exe, count = filepath.Join(dir, "web-stand-in"), filepath.Join(dir, "starts")
	script := fmt.Sprintf("#!/bin/sh\necho x >> %q\nprintf '%%b\\n' %q\nexit %d\n", count, body, code)
	if err := os.WriteFile(exe, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return exe, count
}

func webStarts(t *testing.T, count string) int {
	t.Helper()
	b, err := os.ReadFile(count)
	if os.IsNotExist(err) {
		return 0
	}
	if err != nil {
		t.Fatal(err)
	}
	return strings.Count(string(b), "x")
}

// listening answers as the web app does to a browser that is not paired.
func listening(t *testing.T) (string, net.Listener) {
	t.Helper()
	return listeningWith(t, web.NewServer(nil, nil, nil, web.Config{Token: "abc"}).Handler())
}

func listeningWith(t *testing.T, handler http.Handler) (string, net.Listener) {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: handler}
	go func() { _ = srv.Serve(l) }()
	t.Cleanup(func() { srv.Close() })
	return "http://" + l.Addr().String() + "/#t=abc", l
}

func TestUpWebPrintsTheNewAddress(t *testing.T) {
	dir := t.TempDir()
	url, _ := listening(t)
	exe, count := webStandIn(t, dir, webSays(tuiTarget, url), 0)
	var out bytes.Buffer
	if err := upWebProcess(exe, dir, "inbox", tuiTarget, 5*time.Second, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), url) || webStarts(t, count) != 1 {
		t.Fatalf("out %q, starts %d", out.String(), webStarts(t, count))
	}
}

func TestUpWebDoesNotStartASecondProcess(t *testing.T) {
	dir := t.TempDir()
	url, _ := listening(t)
	if err := os.WriteFile(filepath.Join(dir, "web.log"), []byte(webSays(tuiTarget, url)), 0o600); err != nil {
		t.Fatal(err)
	}
	exe, count := webStandIn(t, dir, "should not run", 0)
	var out bytes.Buffer
	if err := upWebProcess(exe, dir, "inbox", tuiTarget, 5*time.Second, &out); err != nil {
		t.Fatal(err)
	}
	if webStarts(t, count) != 0 || !strings.Contains(out.String(), url) {
		t.Fatalf("out %q, starts %d", out.String(), webStarts(t, count))
	}
}

// An address in the log from an earlier run proves nothing about this one.
func TestUpWebReportsAProcessThatExits(t *testing.T) {
	dir := t.TempDir()
	url, l := listening(t)
	l.Close()
	if err := os.WriteFile(filepath.Join(dir, "web.log"), []byte(webSays(tuiTarget, url)), 0o600); err != nil {
		t.Fatal(err)
	}
	exe, count := webStandIn(t, dir, "address already in use", 1)
	var out bytes.Buffer
	err := upWebProcess(exe, dir, "inbox", tuiTarget, 5*time.Second, &out)
	if err == nil || !strings.Contains(err.Error(), "address already in use") {
		t.Fatalf("err = %v, out %q", err, out.String())
	}
	if webStarts(t, count) != 1 || strings.Contains(out.String(), url) {
		t.Fatalf("out %q, starts %d", out.String(), webStarts(t, count))
	}
}

func TestUpWebStartsAfterAnAddressThatIsGone(t *testing.T) {
	dir := t.TempDir()
	stale, l := listening(t)
	l.Close()
	if err := os.WriteFile(filepath.Join(dir, "web.log"), []byte(webSays(tuiTarget, stale)), 0o600); err != nil {
		t.Fatal(err)
	}
	fresh, _ := listening(t)
	exe, count := webStandIn(t, dir, webSays(tuiTarget, fresh), 0)
	var out bytes.Buffer
	if err := upWebProcess(exe, dir, "inbox", tuiTarget, 5*time.Second, &out); err != nil {
		t.Fatal(err)
	}
	if webStarts(t, count) != 1 || !strings.Contains(out.String(), fresh) || strings.Contains(out.String(), stale) {
		t.Fatalf("out %q, starts %d", out.String(), webStarts(t, count))
	}
}

// Another program may hold the port of an address that an earlier run left.
func TestUpWebDoesNotTakeAnotherServerForTheApp(t *testing.T) {
	for name, handler := range map[string]http.Handler{
		"not found": http.NotFoundHandler(),
		"page":      http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, "<html>hello</html>") }),
		"json":      http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, `{"status":"ok"}`) }),
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			other, _ := listeningWith(t, handler)
			if err := os.WriteFile(filepath.Join(dir, "web.log"), []byte(webSays(tuiTarget, other)), 0o600); err != nil {
				t.Fatal(err)
			}
			fresh, _ := listening(t)
			exe, count := webStandIn(t, dir, webSays(tuiTarget, fresh), 0)
			var out bytes.Buffer
			if err := upWebProcess(exe, dir, "inbox", tuiTarget, 5*time.Second, &out); err != nil {
				t.Fatal(err)
			}
			if webStarts(t, count) != 1 || !strings.Contains(out.String(), fresh) || strings.Contains(out.String(), other) {
				t.Fatalf("out %q, starts %d", out.String(), webStarts(t, count))
			}
		})
	}
}

func TestUpWebAsksTheServerAndNotTheHostedApp(t *testing.T) {
	dir := t.TempDir()
	address, _ := listening(t)
	hosted, l := listening(t)
	l.Close()
	hosted = strings.Replace(hosted, "#t=abc", "#host=x&t=abc", 1)
	if err := os.WriteFile(filepath.Join(dir, "web.log"), []byte(webSays(tuiTarget, address)+"  Hosted app: "+hosted+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	exe, count := webStandIn(t, dir, "should not run", 0)
	var out bytes.Buffer
	if err := upWebProcess(exe, dir, "inbox", tuiTarget, 5*time.Second, &out); err != nil {
		t.Fatal(err)
	}
	if webStarts(t, count) != 0 || !strings.Contains(out.String(), address) {
		t.Fatalf("out %q, starts %d", out.String(), webStarts(t, count))
	}
}

func TestUpWebReportsAProcessThatExitsWithNothingServing(t *testing.T) {
	dir := t.TempDir()
	gone, l := listening(t)
	l.Close()
	exe, _ := webStandIn(t, dir, webSays(tuiTarget, gone), 0)
	var out bytes.Buffer
	if err := upWebProcess(exe, dir, "inbox", tuiTarget, 5*time.Second, &out); err == nil || !strings.Contains(err.Error(), "exited") {
		t.Fatalf("err = %v, out %q", err, out.String())
	}
}

// The web app has to show the route's own server, not the one that the
// caller's environment names.
func TestUpWebOpensTheRoutesOwnServer(t *testing.T) {
	t.Setenv("HC_SOCKET", "/other.sock")
	t.Setenv("HERDR_SOCKET_PATH", "/other-tui.sock")
	for _, target := range []webTarget{{"herdr-core", "/route/core.sock"}, {"herdr-tui", "/route/tui.sock"}} {
		dir := t.TempDir()
		url, _ := listening(t)
		exe, seen := filepath.Join(dir, "web"), filepath.Join(dir, "seen")
		// It serves what its environment names, on another port when told so.
		next, _ := listening(t)
		variable := "$HC_SOCKET"
		if target.backend == "herdr-tui" {
			variable = "$HERDR_SOCKET_PATH"
		}
		script := fmt.Sprintf("#!/bin/sh\necho \"$* core=$HC_SOCKET tui=$HERDR_SOCKET_PATH\" >> %q\nurl=%q\n[ \"$2\" = --port ] && url=%q\nprintf 'herdsman web 1 on %s 2 (%%s)\\n\\n  %%s\\n\\n' \"%s\" \"$url\"\n", seen, url, next, target.backend, variable)
		if err := os.WriteFile(exe, []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
		up := func(to webTarget) string {
			t.Helper()
			var out bytes.Buffer
			if err := upWebProcess(exe, dir, "inbox", to, 5*time.Second, &out); err != nil {
				t.Fatal(err)
			}
			return out.String()
		}
		up(target)
		want := "web --backend herdr-core --route " + dir + " core=/route/core.sock tui=/other-tui.sock\n"
		if target.backend == "herdr-tui" {
			want = "web --backend herdr-tui --route " + dir + " core=/other.sock tui=/route/tui.sock\n"
		}
		if got, _ := os.ReadFile(seen); string(got) != want {
			t.Errorf("started %q, want %q", got, want)
		}
		if out := up(target); !strings.Contains(out, "already serving") {
			t.Errorf("the same server again: %q", out)
		}
		// One that shows another server stays, and keeps its port.
		if out := up(webTarget{target.backend, "/another.sock"}); strings.Contains(out, "already serving") || !strings.Contains(out, next) {
			t.Errorf("another server: %q", out)
		}
		if out := up(target); !strings.Contains(out, "already serving: "+url) {
			t.Errorf("the first server, with two in the log: %q", out)
		}
		if got, _ := os.ReadFile(seen); strings.Count(string(got), "\n") != 2 || !strings.Contains(string(got), "web --port 0 --backend "+target.backend) {
			t.Errorf("starts: %q", got)
		}
	}
}

// Two web apps can write to one log. A link counts only for the server that was
// written with it.
func TestTheLogSaysWhichServerALinkShows(t *testing.T) {
	core := webTarget{"herdr-core", "/c.sock"}
	at := func(port, token string) string { return "http://127.0.0.1:" + port + "/#t=" + token }
	// The release before this one, word for word.
	const old = "herdsman web 0.8.0 on herdr 1.2 (/t.sock)\n\n  http://127.0.0.1:1/#t=a\n\n"
	for name, c := range map[string]struct {
		log  string
		want []webServing
	}{
		"two apps":                         {webSays(tuiTarget, at("1", "a")) + webSays(core, at("2", "b")), []webServing{{tuiTarget, "127.0.0.1:1", at("1", "a")}, {core, "127.0.0.1:2", at("2", "b")}}},
		"the first changes its link":       {webSays(tuiTarget, at("1", "a")) + webSays(core, at("2", "b")) + "\n  Too many wrong codes\n" + webSays(tuiTarget, at("1", "c")), []webServing{{core, "127.0.0.1:2", at("2", "b")}, {tuiTarget, "127.0.0.1:1", at("1", "c")}}},
		"an earlier release":               {old, []webServing{{tuiTarget, "127.0.0.1:1", at("1", "a")}}},
		"an earlier release's new link":    {old + webSays(core, at("2", "b")) + "\n  " + at("1", "c") + "\n\n", []webServing{{core, "127.0.0.1:2", at("2", "b")}, {tuiTarget, "127.0.0.1:1", at("1", "c")}}},
		"another app got the port":         {old + webSays(core, at("1", "b")), []webServing{{core, "127.0.0.1:1", at("1", "b")}}},
		"a server's line without its link": {webSays(tuiTarget, at("1", "a")) + "herdsman web 1 on herdr-core 2 (/c.sock)\n", []webServing{{tuiTarget, "127.0.0.1:1", at("1", "a")}}},
		"lines of two apps mixed":          {"herdsman web 1 on herdr 2 (/t.sock)\nherdsman web 1 on herdr-core 2 (/c.sock)\n\n  Warning\n\n  " + at("1", "a") + "\n", nil},
		"a public link is not its own":     {webSays(core, at("2", "b")) + "  Public: http://example.com/#t=b\n", []webServing{{core, "127.0.0.1:2", at("2", "b")}}},
	} {
		if got := webServings([]byte(c.log)); !slices.Equal(got, c.want) {
			t.Errorf("%s: %+v", name, got)
		}
	}
}

func TestUpWebNeedsTheServerOfTheStart(t *testing.T) {
	var out bytes.Buffer
	if err := upWeb(&daemonv1.RouteStart{Backend: "herdr-core", Folder: t.TempDir()}, &out); err == nil || !strings.Contains(err.Error(), "does not say on which server") {
		t.Errorf("%v", err)
	}
}

// The address of a link can belong to the app of another route by now, and that
// app does not open the link.
func TestUpWebDoesNotGiveOutADeadLink(t *testing.T) {
	dir := t.TempDir()
	old, l := listening(t)
	gone, second := listening(t)
	second.Close()
	other := webTarget{"herdr-core", "/other.sock"}
	dead := strings.Replace(old, "#t=abc", "#t=before", 1)
	if err := os.WriteFile(filepath.Join(dir, "web.log"), []byte(webSays(tuiTarget, dead)+webSays(tuiTarget, gone)), 0o600); err != nil {
		t.Fatal(err)
	}
	// The new app's lines come between those of another one.
	fresh, _ := listening(t)
	exe, count := webStandIn(t, dir, webSays(other, old)+webSays(tuiTarget, fresh)+webSays(other, old), 0)
	var out bytes.Buffer
	if err := upWebProcess(exe, dir, "inbox", tuiTarget, 5*time.Second, &out); err != nil {
		t.Fatal(err)
	}
	if webStarts(t, count) != 1 || out.String() != "the web app: "+fresh+"\n" {
		t.Fatalf("starts %d, out %q, port of %s", webStarts(t, count), out.String(), l.Addr())
	}
}
