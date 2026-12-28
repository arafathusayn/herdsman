package origin

import "testing"

func TestAnAddressHasOneSpelling(t *testing.T) {
	for raw, want := range map[string]string{
		"https://cloud.example.org":       "https://cloud.example.org",
		"HTTPS://Cloud.Example.ORG/":      "https://cloud.example.org",
		"https://cloud.example.org:443":   "https://cloud.example.org",
		"https://cloud.example.org:0443/": "https://cloud.example.org",
		"https://cloud.example.org:8443":  "https://cloud.example.org:8443",
		"https://cloud.example.org:80":    "https://cloud.example.org:80",
		"https://[2001:DB8:0::1]:443":     "https://[2001:db8::1]",
		"http://localhost:80":             "http://localhost",
		"http://127.0.0.1:7777":           "http://127.0.0.1:7777",
		"http://[::1]:7777":               "http://[::1]:7777",
		"https://xn--bcher-kva.example":   "https://xn--bcher-kva.example",
	} {
		if got, err := Parse(raw); err != nil || got.String() != want {
			t.Errorf("%s: %q, %v", raw, got, err)
		}
	}
	for _, raw := range []string{
		"", "cloud.example.org", "//cloud.example.org", "https://", "https:cloud.example.org", "http://cloud.example.org", "http://10.0.0.1", "ftp://localhost",
		"https://me@cloud.example.org", "https://cloud.example.org/path", "https://cloud.example.org//", "https://cloud.example.org?", "https://cloud.example.org?a=b",
		"https://cloud.example.org#", "https://cloud.example.org#a", "https://cloud.example.org:", "https://cloud.example.org:0", "https://cloud.example.org:65536",
		"https://cloud.example.org.", "https://cloud..example.org", "https://b\u00fccher.example", "https://cloud_1.example.org", "https://[fe80::1%25en0]",
		"https://cloud.example.org%2eevil.test", "https://cloud.example.org\\@evil.test", " https://cloud.example.org",
	} {
		if got, err := Parse(raw); err == nil {
			t.Errorf("%q is taken as %s", raw, got)
		}
	}
}

func TestTheNonce(t *testing.T) {
	parse := func(raw string) Address {
		a, err := Parse(raw)
		if err != nil {
			t.Fatal(err)
		}
		return a
	}
	home := parse("https://cloud.example.org")
	// Computers with an older version have to get the same.
	if got := home.Nonce("challenge"); got != "swAmBA0glN-80ZPFe8B-MwHEyl1us40qUT3NeXqL1AQ" {
		t.Errorf("the nonce is another one: %s", got)
	}
	if home.Nonce("c") != parse("HTTPS://CLOUD.example.org:443/").Nonce("c") {
		t.Error("two spellings of an address have two nonces")
	}
	if home.Nonce("c") == home.Nonce("d") || home.Nonce("c") == parse("https://cloud.example.org:444").Nonce("c") {
		t.Error("the nonce does not depend on both parts")
	}
}
