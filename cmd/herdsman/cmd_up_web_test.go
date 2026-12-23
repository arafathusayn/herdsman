package main

import (
	"bytes"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/web"
)

// webStandIn is an executable that counts its starts, prints body and exits with code.
func webStandIn(t *testing.T, dir, body string, code int) (exe, count string) {
	t.Helper()
	exe, count = filepath.Join(dir, "web-stand-in"), filepath.Join(dir, "starts")
	script := fmt.Sprintf("#!/bin/sh\necho x >> %q\nprintf '%%s\\n' %q\nexit %d\n", count, body, code)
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
	return listeningWith(t, web.NewServer(nil, nil, nil, web.Config{}).Handler())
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
	exe, count := webStandIn(t, dir, url, 0)
	var out bytes.Buffer
	if err := upWebProcess(exe, dir, "inbox", 5*time.Second, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), url) || webStarts(t, count) != 1 {
		t.Fatalf("out %q, starts %d", out.String(), webStarts(t, count))
	}
}

func TestUpWebDoesNotStartASecondProcess(t *testing.T) {
	dir := t.TempDir()
	url, _ := listening(t)
	if err := os.WriteFile(filepath.Join(dir, "web.log"), []byte("serving\n"+url+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	exe, count := webStandIn(t, dir, "should not run", 0)
	var out bytes.Buffer
	if err := upWebProcess(exe, dir, "inbox", 5*time.Second, &out); err != nil {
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
	if err := os.WriteFile(filepath.Join(dir, "web.log"), []byte(url+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	exe, count := webStandIn(t, dir, "address already in use", 1)
	var out bytes.Buffer
	err := upWebProcess(exe, dir, "inbox", 5*time.Second, &out)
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
	if err := os.WriteFile(filepath.Join(dir, "web.log"), []byte(stale+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	fresh, _ := listening(t)
	exe, count := webStandIn(t, dir, fresh, 0)
	var out bytes.Buffer
	if err := upWebProcess(exe, dir, "inbox", 5*time.Second, &out); err != nil {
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
			if err := os.WriteFile(filepath.Join(dir, "web.log"), []byte(other+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			fresh, _ := listening(t)
			exe, count := webStandIn(t, dir, fresh, 0)
			var out bytes.Buffer
			if err := upWebProcess(exe, dir, "inbox", 5*time.Second, &out); err != nil {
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
	if err := os.WriteFile(filepath.Join(dir, "web.log"), []byte("  "+address+"\n\n  Hosted app: "+hosted+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	exe, count := webStandIn(t, dir, "should not run", 0)
	var out bytes.Buffer
	if err := upWebProcess(exe, dir, "inbox", 5*time.Second, &out); err != nil {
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
	exe, _ := webStandIn(t, dir, gone, 0)
	var out bytes.Buffer
	if err := upWebProcess(exe, dir, "inbox", 5*time.Second, &out); err == nil || !strings.Contains(err.Error(), "exited") {
		t.Fatalf("err = %v, out %q", err, out.String())
	}
}
