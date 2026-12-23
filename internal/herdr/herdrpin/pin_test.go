package herdrpin

import (
	"strings"
	"testing"
)

func TestEmbeddedPin(t *testing.T) {
	if got := Version(); got != "0.9.5" {
		t.Fatalf("Version() = %q, want 0.9.5", got)
	}
	if got := Protocol(); got != 22 {
		t.Fatalf("Protocol() = %d, want 22", got)
	}
	want := map[string]bool{
		"herdr-linux-x86_64":  true,
		"herdr-linux-aarch64": true,
		"herdr-macos-x86_64":  true,
		"herdr-macos-aarch64": true,
	}
	assets := Assets()
	if len(assets) != len(want) {
		t.Fatalf("Assets() has %d entries, want %d: %v", len(assets), len(want), assets)
	}
	for name, sha := range assets {
		if !want[name] {
			t.Errorf("unexpected asset %q", name)
		}
		if len(sha) != 64 || strings.ToLower(sha) != sha {
			t.Errorf("%s sha256 = %q, want 64 lowercase hex", name, sha)
		}
		if got, ok := AssetSHA256(name); !ok || got != sha {
			t.Errorf("AssetSHA256(%q) = %q, %v", name, got, ok)
		}
	}
	if got, ok := AssetSHA256("herdr-windows-x86_64.zip"); ok {
		t.Errorf("AssetSHA256(windows) = %q, want absent", got)
	}
}

func TestAssetName(t *testing.T) {
	cases := []struct {
		goos, goarch, want string
		ok                 bool
	}{
		{"linux", "amd64", "herdr-linux-x86_64", true},
		{"linux", "arm64", "herdr-linux-aarch64", true},
		{"darwin", "amd64", "herdr-macos-x86_64", true},
		{"darwin", "arm64", "herdr-macos-aarch64", true},
		{"windows", "amd64", "", false},
		{"linux", "386", "", false},
		{"darwin", "riscv64", "", false},
	}
	for _, c := range cases {
		got, ok := AssetName(c.goos, c.goarch)
		if got != c.want || ok != c.ok {
			t.Errorf("AssetName(%q, %q) = %q, %v; want %q, %v", c.goos, c.goarch, got, ok, c.want, c.ok)
		}
	}
}

func TestParseRejectsBadPins(t *testing.T) {
	good := `{"version":"0.9.5","protocol":22,"assets":{` +
		`"herdr-linux-x86_64":"14d9e8bc8b4a9e0118d77c32266f76d461f09b40342eb23752960bd89f59929d",` +
		`"herdr-linux-aarch64":"17d7536f2da50859523680ef279dffcac8e4a235f4e46fe8da6c2ec44141897c",` +
		`"herdr-macos-x86_64":"5fb0a908ec7f6745e3e245738b06bfad56c46391c391ab3c0955fbead01f1369",` +
		`"herdr-macos-aarch64":"fb77c2232a05a8035421382c894392f4174e4e38a18e48af3dd0290157c3a7e2"}}`
	if _, err := Parse([]byte(good)); err != nil {
		t.Fatalf("Parse(good) = %v", err)
	}
	cases := map[string]string{
		"unknown field": strings.Replace(good, `"protocol":22`, `"protocol":22,"extra":1`, 1),
		"bad version":   strings.Replace(good, `"0.9.5"`, `"0.9"`, 1),
		"zero protocol": strings.Replace(good, `"protocol":22`, `"protocol":0`, 1),
		"missing asset": strings.Replace(good, `,"herdr-macos-aarch64":"fb77c2232a05a8035421382c894392f4174e4e38a18e48af3dd0290157c3a7e2"`, "", 1),
		"short hash":    strings.Replace(good, `14d9e8bc8b4a9e0118d77c32266f76d461f09b40342eb23752960bd89f59929d`, `14d9`, 1),
		"upper hash":    strings.Replace(good, `14d9e8bc8b4a9e0118d77c32266f76d461f09b40342eb23752960bd89f59929d`, strings.ToUpper(`14d9e8bc8b4a9e0118d77c32266f76d461f09b40342eb23752960bd89f59929d`), 1),
		"trailing data": good + `{}`,
		"not json":      `{`,
	}
	for name, input := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := Parse([]byte(input)); err == nil {
				t.Fatal("Parse accepted bad pin")
			}
		})
	}
}
