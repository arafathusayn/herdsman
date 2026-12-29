package installation

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/arafathusayn/herdsman/internal/cloud/privatefile"
)

const (
	browsers  = "456-web.apps.googleusercontent.com"
	webSecret = "GOCSPX-hunter2"
	comeBack  = "https://cloud.example.org/sign-in/callback"
	// webFile is what Google's console gives, with addresses that nobody here looks at.
	webFile = `{"web":{"client_id":"` + browsers + `","project_id":"p","auth_uri":"https://evil.example/auth","token_uri":"https://evil.example/token",` +
		`"client_secret":"` + webSecret + `","redirect_uris":["https://other.example.org/x","` + comeBack + `"]}}`
)

func TestTheWebClientComesFromAPrivateFileElsewhere(t *testing.T) {
	f, key := fresh(t)
	make1(t, f, key)
	dir := t.TempDir()
	path := write(t, filepath.Join(dir, "web.json"), webFile, 0o600)
	got, err := f.WebClient(path, good, comeBack)
	if err != nil || got.ID != browsers || got.Secret != webSecret {
		t.Fatal(got.ID, err)
	}
	if text := fmt.Sprintf("%v %+v %#v", got, got, got); strings.Contains(text, webSecret) {
		t.Error("the secret is printed")
	}

	link := filepath.Join(dir, "link")
	if err := os.Symlink(path, link); err != nil {
		t.Fatal(err)
	}
	inside := write(t, filepath.Join(string(f), "web.json"), webFile, 0o600)
	change := func(old, now string) string {
		if !strings.Contains(webFile, old) {
			t.Fatalf("%q is not in the file", old)
		}
		return write(t, filepath.Join(t.TempDir(), "web.json"), strings.Replace(webFile, old, now, 1), 0o600)
	}
	for name, x := range map[string]struct {
		path string
		want error
	}{
		"missing":                    {filepath.Join(dir, "none"), privatefile.ErrUnread},
		"open to others":             {write(t, filepath.Join(dir, "open"), webFile, 0o640), privatefile.ErrNotPrivate},
		"a link":                     {link, privatefile.ErrNotPrivate},
		"in the installation":        {inside, ErrWebClientInside},
		"empty":                      {write(t, filepath.Join(dir, "empty"), "", 0o600), ErrWebClient},
		"the secret alone":           {write(t, filepath.Join(dir, "alone"), webSecret, 0o600), ErrWebClient},
		"too long":                   {write(t, filepath.Join(dir, "long"), webFile+strings.Repeat(" ", 16<<10), 0o600), ErrWebClient},
		"a client for desktops":      {change(`{"web"`, `{"installed"`), ErrWebClient},
		"no id":                      {change(browsers, ""), ErrWebClient},
		"the secret as the id":       {change(browsers, webSecret), ErrWebClient},
		"no secret":                  {change(webSecret, ""), ErrWebClient},
		"a secret with a line end":   {change(webSecret, webSecret+`\n`), ErrWebClient},
		"a secret without an end":    {change(webSecret, strings.Repeat("x", 257)), ErrWebClient},
		"the client of terminals":    {change(browsers, good.ClientID), ErrSameClient},
		"no way back":                {change(comeBack, "https://cloud.example.org/callback"), ErrRedirect},
		"another case":               {change(comeBack, "https://cloud.example.org/Sign-in/callback"), ErrRedirect},
		"a longer way back":          {change(comeBack, comeBack+"/"), ErrRedirect},
		"a way back over plain http": {change(comeBack, strings.Replace(comeBack, "https", "http", 1)), ErrRedirect},
	} {
		got, err := f.WebClient(x.path, good, comeBack)
		if !errors.Is(err, x.want) || got != (WebClient{}) || strings.Contains(err.Error(), "hunter2") {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := Folder(filepath.Join(dir, "nowhere")).WebClient(path, good, comeBack); !errors.Is(err, ErrNotMade) {
		t.Error(err)
	}
}
