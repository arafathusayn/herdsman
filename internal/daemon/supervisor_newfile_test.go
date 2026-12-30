package daemon

import (
	"context"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

// Of many logins at once, one can make the file between another one's look at the file and its
// question to systemd. That is no foreign service, unless the next look says so.
func TestEnsureLooksAgainWhenSystemdKnowsANewFile(t *testing.T) {
	const own = "is not the one that this herdsman"
	for name, k := range map[string]struct {
		put  func(c *ensureCase, text string)
		drop bool
		says string // "": it starts the service
	}{
		"the file of another login": {put: func(c *ensureCase, text string) { writeUnit(c.t, c.s, text) }},
		"with a drop-in":            {func(c *ensureCase, text string) { writeUnit(c.t, c.s, text) }, true, "herdsman-daemon.service.d"},
		"somebody's own file":       {func(c *ensureCase, _ string) { writeUnit(c.t, c.s, "my own") }, false, own},
		"a file that is gone again": {func(*ensureCase, string) {}, false, "which is not the service that this herdsman writes"},
	} {
		for _, told := range []bool{false, true} { // The first look, or the last one.
			t.Run(name+map[bool]string{true: ", told"}[told], func(t *testing.T) {
				c := newEnsureCase(t, "linux")
				text, err := c.s.UnitText()
				if err != nil {
					t.Fatal(err)
				}
				asked := false
				c.s.Query = func(name string, args ...string) (string, error) {
					if !slices.Contains(args, "LoadState") || len(c.announced) == 0 && told {
						return c.f.query(name, args...)
					}
					if !asked {
						asked = true
						k.put(c, text)
						return "LoadState=loaded\nFragmentPath=" + c.s.UnitPath() + "\nDropInPaths=\nNeedDaemonReload=no\n", nil
					}
					out, err := c.f.query(name, args...)
					if k.drop {
						out = strings.Replace(out, "DropInPaths=\n", "DropInPaths=/etc/systemd/user/herdsman-daemon.service.d/a.conf\n", 1)
					}
					return out, err
				}
				err = c.ensure()
				if k.says != "" {
					if err == nil || !strings.Contains(err.Error(), k.says) || c.said != didNothing {
						t.Errorf("got %v, and it says %q", err, c.said)
					}
					c.onlyLooked()
					return
				}
				if err != nil || c.starts() != 1 || len(c.staged()) != 0 {
					t.Errorf("got %v (calls %v), and %v stays", err, c.f.calls, c.staged())
				}
				c.wantAnnounced(map[bool]Ensured{false: Starts, true: Installs}[told])
			})
		}
	}
}

// A file that comes and goes does not hold the command longer than any other start.
func TestEnsureLooksAgainOnlyUntilTheDeadline(t *testing.T) {
	c := newEnsureCase(t, "linux")
	text, err := c.s.UnitText()
	if err != nil {
		t.Fatal(err)
	}
	at, looks := time.Unix(1_800_000_000, 0), 0
	c.s.Now = func() time.Time { return at }
	c.s.Query = func(name string, args ...string) (string, error) {
		if !slices.Contains(args, "LoadState") {
			_ = os.Remove(c.s.UnitPath())
			return c.f.query(name, args...)
		}
		at = at.Add(time.Second)
		if looks++; looks > 20 {
			t.Fatal("it looks without an end")
		}
		writeUnit(t, c.s, text)
		return c.f.query(name, args...)
	}
	err = c.ensureWith(context.Background(), func(Ensured) {})
	if err == nil || !strings.Contains(err.Error(), "changed again and again") || looks != 3 || c.said != didNothing {
		t.Errorf("got %v after %d looks, and it says %q", err, looks, c.said)
	}
	c.wantAnnounced()
	c.onlyLooked()
}
