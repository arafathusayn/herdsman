package installation

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/arafathusayn/herdsman/internal/cloud/privatefile"
)

const terminalSecret = "GOCSPX-hunter3"

// terminalFile is what Google's console gives for a client of the type Desktop app.
var terminalFile = `{"installed":{"client_id":"` + good.ClientID + `","project_id":"p","auth_uri":"https://evil.example/auth","token_uri":"https://evil.example/token",` +
	`"client_secret":"` + terminalSecret + `","redirect_uris":["http://localhost"]}}`

func TestTheTerminalClientComesFromAPrivateFileElsewhere(t *testing.T) {
	f, key := fresh(t)
	make1(t, f, key)
	dir := t.TempDir()
	path := write(t, filepath.Join(dir, "terminal.json"), terminalFile, 0o600)
	got, err := f.TerminalClient(path, good)
	if err != nil || got.SecretFor(good.ClientID) != terminalSecret {
		t.Fatal(err)
	}
	for _, id := range []string{"", browsers, good.ClientID + " ", strings.ToUpper(good.ClientID)} {
		if got.SecretFor(id) != "" {
			t.Errorf("%q gets the secret of another client", id)
		}
	}
	if none := (TerminalClient{}); none.SecretFor("") != "" || none.SecretFor(good.ClientID) != "" {
		t.Error("a server without the file has a secret")
	}
	inJSON, err := json.Marshal(map[string]any{"c": got, "p": &got})
	if err != nil {
		t.Fatal(err)
	}
	if text := fmt.Sprintf("%v %+v %#v %s %q %v", got, got, got, got, got, &got) + string(inJSON); strings.Contains(text, "hunter3") {
		t.Error("the secret is printed")
	}

	link := filepath.Join(dir, "link")
	if err := os.Symlink(path, link); err != nil {
		t.Fatal(err)
	}
	inside := write(t, filepath.Join(string(f), "terminal.json"), terminalFile, 0o600)
	text := func(text string) string {
		return write(t, filepath.Join(t.TempDir(), "terminal.json"), text, 0o600)
	}
	change := func(old, now string) string {
		if !strings.Contains(terminalFile, old) {
			t.Fatalf("%q is not in the file", old)
		}
		return text(strings.Replace(terminalFile, old, now, 1))
	}
	client := `{"client_id":"` + good.ClientID + `","client_secret":"` + terminalSecret + `"}`
	for name, x := range map[string]struct {
		path string
		want error
	}{
		"missing":                   {filepath.Join(dir, "none"), privatefile.ErrUnread},
		"open to others":            {write(t, filepath.Join(dir, "open"), terminalFile, 0o640), privatefile.ErrNotPrivate},
		"a link":                    {link, privatefile.ErrNotPrivate},
		"a folder":                  {dir, privatefile.ErrNotPrivate},
		"in the installation":       {inside, ErrTerminalClientInside},
		"empty":                     {text(""), ErrTerminalClient},
		"the secret alone":          {text(terminalSecret), ErrTerminalClient},
		"nothing in it":             {text("null"), ErrTerminalClient},
		"too long":                  {text(terminalFile + strings.Repeat(" ", 16<<10)), ErrTerminalClient},
		"the web client":            {change(`{"installed"`, `{"web"`), ErrTerminalClient},
		"a web client too":          {text(`{"installed":` + client + `,"web":` + client + `}`), ErrTerminalClient},
		"a web client first":        {text(`{"web":` + client + `,"installed":` + client + `}`), ErrTerminalClient},
		"a web client of nothing":   {text(`{"installed":` + client + `,"web":null}`), ErrTerminalClient},
		"a flat file":               {text(client), ErrTerminalClient},
		"flat and not":              {text(`{"client_id":"x","installed":` + client + `}`), ErrTerminalClient},
		"another spelling":          {change(`{"installed"`, `{"Installed"`), ErrTerminalClient},
		"no object":                 {text(`{"installed":"` + terminalSecret + `"}`), ErrTerminalClient},
		"no id":                     {change(good.ClientID, ""), ErrTerminalClient},
		"the secret as the id":      {change(good.ClientID, terminalSecret), ErrTerminalClient},
		"another client":            {change(good.ClientID, browsers), ErrOtherClient},
		"no secret":                 {change(terminalSecret, ""), ErrTerminalClient},
		"a secret with a line end":  {change(terminalSecret, terminalSecret+`\n`), ErrTerminalClient},
		"a secret of other letters": {change(terminalSecret, terminalSecret+"é"), ErrTerminalClient},
		"a secret without an end":   {change(terminalSecret, strings.Repeat("x", 257)), ErrTerminalClient},
	} {
		got, err := f.TerminalClient(x.path, good)
		if !errors.Is(err, x.want) || got != (TerminalClient{}) || strings.Contains(err.Error(), "hunter3") {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := Folder(filepath.Join(dir, "nowhere")).TerminalClient(path, good); !errors.Is(err, ErrNotMade) {
		t.Error(err)
	}
}
