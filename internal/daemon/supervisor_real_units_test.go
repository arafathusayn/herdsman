package daemon

import (
	"path/filepath"
	"strings"
	"testing"
)

// The first three service files are copies of what releases wrote, and stay as they are when the
// templates change: a person can have each of them. A new form is one more row.
//
//	macOS: v0.7.0-rc.1 to v0.8.0, and the previews of 1.0.0
//	Linux: v0.7.0-rc.1 to v0.7.0-rc.7
//	Linux: v0.7.0-rc.8, v0.8.0 and the previews of 1.0.0
//
// The others are what a person can have made of them. With one folder start and restart go on with each, whether the service is
// stopped or runs, and change no letter. The file can name the folder by a link to it.
func TestStartTakesTheServiceFilesOfEveryRelease(t *testing.T) {
	const (
		plist = `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>Label</key>
	<string>ai.herdsman.daemon</string>
	<key>ProgramArguments</key>
	<array>
		<string>/opt/before/herdsman</string>
		<string>daemon</string>
		<string>run</string>
		<string>--private-home</string>
		<string>FOLDER</string>
	</array>
	<key>KeepAlive</key>
	<true/>
	<key>RunAtLoad</key>
	<true/>
	<key>ProcessType</key>
	<string>Background</string>
	<key>StandardErrorPath</key>
	<string>FOLDER/daemon/daemon.log</string>
</dict>
</plist>
`
		unit = `[Unit]
Description=herdsman daemon: the adjutant message channel
StartLimitIntervalSec=0

[Service]
ExecStart="/opt/before/herdsman" daemon run --private-home "FOLDER"
Restart=always
RestartSec=1

[Install]
WantedBy=default.target
`
	)
	for name, k := range map[string]struct {
		goos, text string
		reads      bool // the folder can be read from it
	}{
		"macOS, every release":            {"darwin", plist, true},
		"Linux, 0.7.0-rc.1 to rc.7":       {"linux", strings.Replace(unit, "StartLimitIntervalSec=0\n", "", 1), true},
		"Linux, 0.7.0-rc.8 and later":     {"linux", unit, true},
		"macOS, by hand without a folder": {"darwin", strings.Replace(plist, "\t\t<string>--private-home</string>\n\t\t<string>FOLDER</string>\n", "", 1), false},
		"Linux, by hand without a folder": {"linux", strings.Replace(unit, ` --private-home "FOLDER"`, "", 1), false},
		"Linux, by hand without quotes":   {"linux", strings.Replace(unit, `"FOLDER"`, "FOLDER", 1), false},
	} {
		for i := range 4 {
			runs, link := i&1 != 0, i&2 != 0
			t.Run(name+map[bool]string{false: ", stopped", true: ", running"}[runs]+map[bool]string{true: ", by a link"}[link], func(t *testing.T) {
				c := newEnsureCase(t, k.goos)
				c.s.Binary = filepath.Join(c.dir, "no-such-program")
				folder := c.ph
				if link {
					folder = filepath.Join(c.dir, "link")
					linkTo(t, c.ph, folder)
				}
				text := strings.ReplaceAll(k.text, "FOLDER", folder)
				writeUnit(t, c.s, text)
				if runs {
					c.cfg.Version = "0.8.0"
					c.f.loaded = true
					c.start()
				}
				want := ""
				if k.reads {
					want = folder
				}
				if got := c.s.installedUnit().folder; got != want {
					t.Errorf("it reads the folder %q, want %q", got, want)
				}
				out, errb, code := adminRun(c.harness, c.s, nil, nil, false, "start")
				if code != 0 || c.f.index(" enable ") < 0 || !lockHeld(c.home) {
					t.Errorf("start: exit %d, %q, %q (calls %v)", code, out, errb, c.f.calls)
				}
				c.neverStopped() // by start
				// The program at its place is a new one now.
				c.cfg.Version = testVersion
				if out, errb, code := adminRun(c.harness, c.s, nil, nil, false, "restart"); code != 0 || !strings.HasPrefix(out, "restarted herdsman "+testVersion) || errb != "" {
					t.Errorf("restart: exit %d, %q, %q", code, out, errb)
				}
				if c.unit() != text {
					t.Error("start or restart changed the file")
				}
				// install writes the file again, also over the service that runs.
				if _, errb, code := adminRun(c.harness, c.s, nil, nil, false, "install"); code != 0 {
					t.Errorf("install: exit %d, %q", code, errb)
				}
			})
		}
	}
}
