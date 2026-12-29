package sqlite

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

func TestTheStatusSaysWhatBringsTheDataBack(t *testing.T) {
	s := team(t)
	st, err := s.Status(t.Context())
	if err != nil || st.Installation != s.installation || st.Epoch == "" || !st.Since.Equal(at(1)) || st.Last != 3 || !strings.Contains(st.Recovery, "herdsman cloud backup") {
		t.Errorf("%+v, %v", st, err)
	}
}

func TestDefinitionsNameNoPeople(t *testing.T) {
	s := team(t)
	must(t, s.Write(t.Context(), func(tx Tx) error {
		_, err := tx.c.Exec("INSERT INTO project(id, name, budget) VALUES ('orchard', 'The Orchard', 'a secret plan'), ('ada', 'Ada L.', 'x'), ('nobody', 'No Node', 'x')")
		return err
	}))
	do(t, s, "link.add", 3, "link", "i1", "kind", "includes", "from", "orchard", "to", "api")
	do(t, s, "link.add", 3, "link", "i2", "kind", "tracks", "from", "orchard", "to", "api")
	do(t, s, "link.end", 4, "kind", "tracks", "from", "orchard", "to", "api")
	before := dump(t, s.w)
	var out bytes.Buffer
	must(t, s.Definitions(t.Context(), &out))
	for _, want := range []string{"orchard", "The Orchard", "api", "includes"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("no %s in %s", want, out.String())
		}
	}
	for _, not := range []string{"ada", "bob", "member_of", "tracks", "secret plan", "clickup", "Ada L.", "No Node"} {
		if strings.Contains(out.String(), not) {
			t.Errorf("%s in %s", not, out.String())
		}
	}
	if !json.Valid(out.Bytes()) || dump(t, s.w) != before {
		t.Error("not JSON, or the export changed the installation")
	}
}
