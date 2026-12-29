package clients

import (
	"strings"
	"testing"
)

func TestWhereABrowserMayBeSent(t *testing.T) {
	for _, good := range []string{
		"http://127.0.0.1/callback", "http://127.0.0.1:1/", "http://127.0.0.1:65535/a/b?c=d&e=%20f", "http://localhost:8080/callback",
		"https://tool.example.org/callback", "https://tool.example.org:8443/a.b/..c/...?x=/?y", "https://192.0.2.7/x", "https://a/", "https://xn--bcher-kva.example/%C3%BC",
		"https://tool.example.org/a:b@c",
	} {
		if !isRedirect(good) || !matches(good, good) {
			t.Error("refused:", good)
		}
	}
	for _, bad := range []string{
		"", "/", "callback", "://", "https:", "https://", "https:///x", "//tool.example.org/x", "https:/tool.example.org/x", "https:tool.example.org/x",
		// Another way in.
		"http://tool.example.org/x", "HTTPS://tool.example.org/x", "Http://127.0.0.1/x", "ftp://tool.example.org/x", "tool://callback/x", "javascript://127.0.0.1/x", "file://localhost/x",
		// The own computer by another name.
		"http://localhost/x", "http://localhost:/x", "http://LOCALHOST:80/x", "http://localhost.:80/x", "http://[::1]:80/x", "http://[::1]/x", "https://[::1]/x", "https://[2001:db8::1]/x",
		"http://127.0.0.2/x", "http://127.1/x", "http://2130706433/x", "http://0x7f000001/x", "http://0177.0.0.1/x", "http://127.0.0.1./x", "http://127.0.0.1.example.org/x", "http://0.0.0.0/x",
		"https://127.1/x", "https://2130706433/x", "https://0x7f.1/x", "https://1.2.3.04/x",
		// Ports.
		"http://127.0.0.1:/x", "http://127.0.0.1:0/x", "http://127.0.0.1:080/x", "http://127.0.0.1:65536/x", "http://127.0.0.1:+80/x", "http://127.0.0.1:8o/x", "http://127.0.0.1:80:80/x", "https://a.example:-1/x",
		// A user name, and what can hide one.
		"https://me@tool.example.org/x", "https://me:pw@tool.example.org/x", "https://@tool.example.org/x", "http://127.0.0.1:80@evil.example/x", "https://tool.example.org%40evil.example/x",
		// Names.
		"https://Tool.example.org/x", "https://tool..example/x", "https://.example/x", "https://tool.example./x", "https://-a.example/x", "https://a-.example/x", "https://a_b.example/x", "https://b\u00fccher.example/x", "https://a b.example/x", "https://a%2eb.example/x", "https://*.example.org/x",
		"https://" + strings.Repeat("a", 64) + ".example/x",
		// No path, and a fragment.
		"https://tool.example.org", "https://tool.example.org?x=1", "http://127.0.0.1:80", "https://tool.example.org/x#", "https://tool.example.org/x#y", "https://tool.example.org#/x",
		// Points and lines.
		"https://tool.example.org/./x", "https://tool.example.org/a/../x", "https://tool.example.org/..", "https://tool.example.org/.", "https://tool.example.org/%2e%2e/x", "https://tool.example.org/%2E%2E/x", "https://tool.example.org/a%2Fb", "https://tool.example.org/.%2E/x",
		`https://tool.example.org\x`, `https://tool.example.org/\x`, `https:\\tool.example.org/x`, "https://tool.example.org/%5C", "https://tool.example.org/x?%5C", `https://tool.example.org/x?\`, `https://evil.example\@tool.example.org/x`,
		// What cannot be seen, or ends a line or a header.
		"https://tool.example.org/x\n", "https://tool.example.org/\tx", "https://tool.example.org/x y", "\nhttps://tool.example.org/x", " https://tool.example.org/x", "https://tool.example.org/x\x00", "https://tool.example.org/x\x7f",
		"https://tool.example.org/%0A", "https://tool.example.org/%0D%0ALocation:", "https://tool.example.org/x?a=%00", "https://tool.example.org/%7F",
		// Escapes and other letters.
		"https://tool.example.org/%", "https://tool.example.org/%2", "https://tool.example.org/%zz", "https://tool.example.org/%c3%bc", "https://tool.example.org/%+1", "https://tool.example.org/\u00fc", `https://tool.example.org/"x"`, "https://tool.example.org/<x>", "https://tool.example.org/{x}",
		"https://tool.example.org/" + strings.Repeat("a", longestRedirect),
	} {
		if isRedirect(bad) || matches(bad, bad) {
			t.Errorf("taken: %q", bad)
		}
	}
}

func TestAnAddressThatLooksAlikeIsAnotherOne(t *testing.T) {
	const web, own, named = "https://tool.example.org/callback?a=1", "http://127.0.0.1:4000/callback?a=1", "http://localhost:4000/callback?a=1"
	for _, x := range []struct {
		registered, asked string
		want              bool
	}{
		{own, "http://127.0.0.1:4001/callback?a=1", true},
		{own, "http://127.0.0.1/callback?a=1", true},
		{"http://127.0.0.1/callback?a=1", own, true},
		// Only the port of that one is free.
		{own, "http://127.0.0.1:4000/callback?a=2", false},
		{own, "http://127.0.0.1:4001/callback?a=2", false},
		{own, "http://127.0.0.1:4001/callback", false},
		{own, "http://127.0.0.1:4001/Callback?a=1", false},
		{own, "http://127.0.0.1:4001/callback/?a=1", false},
		{own, "http://127.0.0.1:4001//callback?a=1", false},
		{own, "http://127.0.0.1:4001/callback?a=1&b=2", false},
		{own, "http://127.0.0.1:4001/callback?a=%31", false},
		{own, "http://127.0.0.1:4001/callback?a=1#", false},
		{own, "http://127.0.0.1:0/callback?a=1", false},
		{own, "http://127.0.0.1:4001@evil.example/callback?a=1", false},
		{own, "http://127.0.0.1.evil.example/callback?a=1", false},
		{own, "https://127.0.0.1:4000/callback?a=1", false},
		{own, named, false},
		{named, own, false},
		{own, "http://[::1]:4000/callback?a=1", false},
		{named, "http://localhost:4001/callback?a=1", false},
		{named, "http://localhost/callback?a=1", false},
		{named, "http://LOCALHOST:4000/callback?a=1", false},
		{named, "https://localhost:4000/callback?a=1", false},
		{"https://127.0.0.1:1/x", "https://127.0.0.1:2/x", false},
		{web, "https://tool.example.org:443/callback?a=1", false},
		{web, "https://tool.example.org:8443/callback?a=1", false},
		{web, "http://tool.example.org/callback?a=1", false},
		{web, "https://TOOL.example.org/callback?a=1", false},
		{web, "https://tool.example.org./callback?a=1", false},
		{web, "https://a.tool.example.org/callback?a=1", false},
		{web, "https://tool.example.org.evil.example/callback?a=1", false},
		{web, "https://tool.example.org/callback?A=1", false},
		{web, "https://tool.example.org/call%62ack?a=1", false},
		{web, "https://tool.example.org/callback", false},
		{web, "", false},
		// A row that was written past the rules counts for nothing.
		{"http://evil.example/x", "http://evil.example/x", false},
	} {
		if got := matches(x.registered, x.asked); got != x.want {
			t.Errorf("%s registered, %s asked: %v", x.registered, x.asked, got)
		}
	}
}

func FuzzRedirect(f *testing.F) {
	for _, seed := range []string{"http://127.0.0.1:80/x", "https://tool.example.org/x?y=%20", `https://a\@b/x`, "https://a/%2e"} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, text string) {
		if !isRedirect(text) {
			return
		}
		if strings.ContainsAny(text, "#\\ \"<>[]\r\n\x00") || strings.Contains(strings.SplitN(text, "/", 4)[2], "@") ||
			!strings.HasPrefix(text, "https://") && !strings.HasPrefix(text, loopback) && !strings.HasPrefix(text, onlyHTTP+":") {
			t.Errorf("taken: %q", text)
		}
	})
}

func TestNamesThatAPageCanShow(t *testing.T) {
	for text, want := range map[string]bool{
		"Claude Code": true, "Büro <b>": true, strings.Repeat("a", 100): true,
		"": false, " a": false, "a ": false, "a\nb": false, "a\u202eb": false, "a\u200bb": false, "a\x00": false, "\xff": false, strings.Repeat("a", 101): false,
	} {
		if isName(text) != want {
			t.Errorf("%q: want %v", text, want)
		}
	}
}
