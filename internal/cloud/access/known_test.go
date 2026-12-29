package access

import "testing"

func TestWhatOthersAskOfTheTable(t *testing.T) {
	p := mustBuiltin(t)
	if !p.Known("person.read") || !p.Known("audit.delete") || p.Known("person.fly") || p.Known("") {
		t.Error("the actions are not those of the table")
	}
	for action, want := range map[string]bool{"person.read": false, "rights.read": false, "person.end_access": true, "platform_admin.grant": true, "person.fly": false} {
		if p.Changes(action) != want {
			t.Errorf("%s: changes %v", action, !want)
		}
	}
	last := ""
	for _, f := range p.forbids {
		if f.when == lastPlatformAdmin {
			last = f.name
		}
	}
	for _, c := range []struct {
		d    Decision
		want bool
	}{{Decision{Rule: last}, true}, {Decision{Rule: last, Allow: true}, false}, {Decision{Rule: "never"}, false}, {Decision{}, false}} {
		if got := p.ForLastAdmin(c.d); got != c.want {
			t.Errorf("%+v: %v", c.d, got)
		}
	}
}
