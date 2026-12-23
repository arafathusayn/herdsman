package main

import (
	"fmt"
	"runtime"
	"testing"
)

func TestParseVersionOrdersSemver(t *testing.T) {
	cases := []struct {
		a, b string
		want int
	}{
		{"0.7.0-rc.2", "0.7.0-rc.2", 0},
		{"0.7.0-rc.1", "0.7.0-rc.2", -1},
		{"0.7.0-rc.2", "0.7.0", -1},
		{"0.7.0", "0.7.1", -1},
		{"0.7.0-rc.1", "0.7.0", -1},
		{"0.7.0-rc.2", "0.7.1", -1},
		{"0.7.0-rc.2", "0.7.0-rc.10", -1},
		{"0.7.0-1", "0.7.0-alpha", -1},
		{"0.7.0-alpha", "0.7.0-alpha.1", -1},
		{"0.7.0-alpha.1", "0.7.0-alpha.beta", -1},
		{"0.7.0-alpha.beta", "0.7.0-beta", -1},
		{"0.7.0-beta", "0.7.0-beta.2", -1},
		{"0.7.0-beta.2", "0.7.0-beta.11", -1},
		{"0.7.0-beta.11", "0.7.0-rc.1", -1},
		{"0.7.0-rc.2", "0.7.0-rc.2.1", -1},
		{"0.9.0", "0.10.0", -1},
		{"2.0.0", "10.0.0", -1},
		{"1.0.0", "0.99.99", 1},
		{"0.7.0-alpha-1", "0.7.0-alpha-2", -1},
		{"1.0.0-0", "1.0.0-1", -1},
		{"v0.7.0-rc.2", "0.7.0-rc.2", 0},
		{"v0.7.0", "0.7.1", -1},
		{"0.7.0+build.1", "0.7.0", 0},
		{"0.7.0-rc.2+abc", "0.7.0-rc.2+xyz", 0},
		{"0.7.0+1", "0.7.0-rc.2", 1},
	}
	for _, tc := range cases {
		t.Run(tc.a+"_"+tc.b, func(t *testing.T) {
			a, err := parseVersion(tc.a)
			if err != nil {
				t.Fatalf("parse %q: %v", tc.a, err)
			}
			b, err := parseVersion(tc.b)
			if err != nil {
				t.Fatalf("parse %q: %v", tc.b, err)
			}
			if got := a.compare(b); got != tc.want {
				t.Errorf("%s vs %s = %d, want %d", tc.a, tc.b, got, tc.want)
			}
			if got := b.compare(a); got != -tc.want {
				t.Errorf("%s vs %s = %d, want %d", tc.b, tc.a, got, -tc.want)
			}
		})
	}
}

func TestParseVersionRejectsMalformed(t *testing.T) {
	for _, s := range []string{
		"", "0.7", "0.7.0.1", "0.7.0-", "0.7.0+", "0.7.0-+abc",
		"0.7.0-01", "0.7.0-rc.01", "01.2.3", "1.02.3", "1.2.03",
		"0.7.0-rc..1", "0.7.0-.rc.1", "0.7.0+abc..1",
		" 0.7.0", "0.7.0 ", "0.7.0\n", "dev", "v", "vv1.0.0",
		"1.2.3_4", "1.2.3-α",
		"99999999999999999999999999999.0.0",
		"1.2.3-99999999999999999999999999999",
	} {
		t.Run(s, func(t *testing.T) {
			if _, err := parseVersion(s); err == nil {
				t.Errorf("parseVersion(%q) succeeded, want an error", s)
			}
		})
	}
}

func TestVersionAtLeast(t *testing.T) {
	plain := func(v string) string {
		return fmt.Sprintf("herdsman %s (%s) %s/%s\n", v, commit, runtime.GOOS, runtime.GOARCH)
	}
	cases := []struct {
		name, version string
		args          []string
		wantCode      int
		wantOut       string
		wantErr       string
	}{
		{
			name: "plain version unchanged", version: "0.7.0-rc.2",
			args:     []string{"version"},
			wantCode: 0, wantOut: plain("0.7.0-rc.2"),
		},
		{
			name: "version alias unchanged", version: "0.7.0-rc.2",
			args:     []string{"--version"},
			wantCode: 0, wantOut: plain("0.7.0-rc.2"),
		},
		{
			name: "equal", version: "0.7.0-rc.2",
			args:     []string{"version", "--at-least", "0.7.0-rc.2"},
			wantCode: 0, wantOut: "herdsman 0.7.0-rc.2 is at least 0.7.0-rc.2\n",
		},
		{
			name: "newer release candidate", version: "0.7.0-rc.3",
			args:     []string{"version", "--at-least", "0.7.0-rc.2"},
			wantCode: 0, wantOut: "herdsman 0.7.0-rc.3 is at least 0.7.0-rc.2\n",
		},
		{
			name: "release is newer than rc", version: "0.7.0",
			args:     []string{"version", "--at-least", "0.7.0-rc.2"},
			wantCode: 0, wantOut: "herdsman 0.7.0 is at least 0.7.0-rc.2\n",
		},
		{
			name: "newer patch", version: "0.7.1",
			args:     []string{"version", "--at-least", "0.7.0"},
			wantCode: 0, wantOut: "herdsman 0.7.1 is at least 0.7.0\n",
		},
		{
			name: "rc numeric order", version: "0.7.0-rc.10",
			args:     []string{"version", "--at-least", "0.7.0-rc.2"},
			wantCode: 0, wantOut: "herdsman 0.7.0-rc.10 is at least 0.7.0-rc.2\n",
		},
		{
			name: "older release candidate", version: "0.7.0-rc.1",
			args:     []string{"version", "--at-least", "0.7.0-rc.2"},
			wantCode: 1, wantErr: "herdsman version: 0.7.0-rc.1 is older than 0.7.0-rc.2\n",
		},
		{
			name: "older release", version: "0.6.9",
			args:     []string{"version", "--at-least", "0.7.0-rc.2"},
			wantCode: 1, wantErr: "herdsman version: 0.6.9 is older than 0.7.0-rc.2\n",
		},
		{
			name: "leading v on minimum", version: "0.7.0-rc.2",
			args:     []string{"version", "--at-least", "v0.7.0-rc.2"},
			wantCode: 0, wantOut: "herdsman 0.7.0-rc.2 is at least v0.7.0-rc.2\n",
		},
		{
			name: "flag with equals", version: "0.7.0-rc.2",
			args:     []string{"version", "--at-least=0.7.0-rc.2"},
			wantCode: 0, wantOut: "herdsman 0.7.0-rc.2 is at least 0.7.0-rc.2\n",
		},
		{
			name: "build metadata ignored on build", version: "0.7.0+build.7",
			args:     []string{"version", "--at-least", "0.7.0"},
			wantCode: 0, wantOut: "herdsman 0.7.0+build.7 is at least 0.7.0\n",
		},
		{
			name: "build metadata ignored on minimum", version: "0.7.0",
			args:     []string{"version", "--at-least", "0.7.0+20130313144700"},
			wantCode: 0, wantOut: "herdsman 0.7.0 is at least 0.7.0+20130313144700\n",
		},
		{
			name: "dev build taken as current", version: "dev",
			args:     []string{"version", "--at-least", "0.7.0-rc.2"},
			wantCode: 0, wantOut: "herdsman dev is at least 0.7.0-rc.2: dev build taken as current\n",
		},
		{
			name: "dev build ignores minimum", version: "dev",
			args:     []string{"version", "--at-least", "99.0.0"},
			wantCode: 0, wantOut: "herdsman dev is at least 99.0.0: dev build taken as current\n",
		},
		{
			name: "dev build still rejects malformed minimum", version: "dev",
			args:     []string{"version", "--at-least", "0.7"},
			wantCode: 2, wantErr: "herdsman version: --at-least: invalid version \"0.7\"\n" + versionHelp,
		},
		{
			name: "unparseable non-dev build is older", version: "garbage",
			args:     []string{"version", "--at-least", "0.7.0"},
			wantCode: 1, wantErr: "herdsman version: garbage is older than 0.7.0\n",
		},
		{
			name: "empty minimum value", version: "0.7.0",
			args:     []string{"version", "--at-least", ""},
			wantCode: 2, wantErr: "herdsman version: --at-least: invalid version \"\"\n" + versionHelp,
		},
		{
			name: "missing minimum value", version: "0.7.0",
			args:     []string{"version", "--at-least"},
			wantCode: 2, wantErr: versionHelp,
		},
		{
			name: "unknown flag", version: "0.7.0",
			args:     []string{"version", "--nope"},
			wantCode: 2, wantErr: versionHelp,
		},
		{
			name: "extra argument after flag", version: "0.7.0",
			args:     []string{"version", "--at-least", "0.7.0", "extra"},
			wantCode: 2, wantErr: versionHelp,
		},
		{
			name: "extra positional argument", version: "0.7.0",
			args:     []string{"version", "extra"},
			wantCode: 2, wantErr: versionHelp,
		},
		{
			name: "help", version: "0.7.0",
			args:     []string{"version", "--help"},
			wantCode: 0, wantOut: versionHelp,
		},
		{
			name: "short help", version: "0.7.0",
			args:     []string{"version", "-h"},
			wantCode: 0, wantOut: versionHelp,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			old := version
			version = tc.version
			t.Cleanup(func() { version = old })
			out, errOut, code := call(t, tc.args...)
			if code != tc.wantCode || out != tc.wantOut || errOut != tc.wantErr {
				t.Errorf("args %v, version %s: code %d out %q err %q; want code %d out %q err %q",
					tc.args, tc.version, code, out, errOut, tc.wantCode, tc.wantOut, tc.wantErr)
			}
		})
	}
}

func TestVersionAtLeastMalformed(t *testing.T) {
	for _, x := range []string{"0.7", "0.7.0-", "01.2.3", "0.7.0-rc..1", "0.7.0-01", "dev", "v"} {
		t.Run(x, func(t *testing.T) {
			old := version
			version = "0.7.0"
			t.Cleanup(func() { version = old })
			out, errOut, code := call(t, "version", "--at-least", x)
			wantErr := fmt.Sprintf("herdsman version: --at-least: invalid version %q\n", x) + versionHelp
			if code != 2 || out != "" || errOut != wantErr {
				t.Errorf("malformed %q: code %d out %q err %q; want code 2 out empty err %q", x, code, out, errOut, wantErr)
			}
		})
	}
}
