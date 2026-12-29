package attach_test

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/usage/attach"
)

type agySettings struct {
	Theme      string
	StatusLine map[string]any
}

func agy(t *testing.T, url, secretFile string, found attach.Found, args ...string) (attach.Start, agySettings) {
	t.Helper()
	got, err := attach.Attach("antigravity", start(args...), found, attach.Target{URL: url, File: target.File, SecretFile: secretFile}, noFile)
	if err != nil {
		t.Fatal(err)
	}
	var s agySettings
	if err := json.Unmarshal(got.Settings, &s); err != nil {
		t.Fatal(err)
	}
	return got, s
}

func TestAntigravityGetsAStatusLine(t *testing.T) {
	mine := attach.Found{StatusLine: []byte(`{"type":"command","command":"mine","padding":3}`)}
	got, s := agy(t, target.URL, "/private/secret", mine, "--model", "x")
	if !slices.Equal(got.Args, []string{"--settings", target.File, "--model", "x"}) || !slices.Equal(got.Env, []string{"A=b"}) {
		t.Errorf("%q %q", got.Args, got.Env)
	}
	if command := s.StatusLine["command"].(string); s.StatusLine["padding"] != 3.0 || s.StatusLine["stack_with_default"] != nil || !strings.Contains(command, "/private/secret") {
		t.Errorf("%v", s)
	}
	// Without a line of the person, the tool's own stays.
	if _, s = agy(t, target.URL, "/private/secret", attach.Found{}); s.StatusLine["stack_with_default"] != true {
		t.Errorf("%v", s)
	}
	// The settings that the person starts it with come first.
	for _, args := range [][]string{{"--settings", `{"theme":"dark"}`, "-c"}, {`-settings={"theme":"dark"}`, "-c"}} {
		got, s = agy(t, target.URL, "/private/secret", mine, args...)
		if s.Theme != "dark" || !slices.Equal(got.Args, []string{"--settings", target.File, "-c"}) {
			t.Errorf("%q %v", got.Args, s)
		}
	}
}

func TestAntigravityThatCannotReport(t *testing.T) {
	for name, c := range map[string]struct {
		args  []string
		found attach.Found
		want  error
	}{
		"a command":            {args: []string{"update"}, want: attach.ErrMode},
		"it prints":            {args: []string{"-p", "hi"}, want: attach.ErrMode},
		"it prints, with =":    {args: []string{"--print=hi"}, want: attach.ErrMode},
		"another folder":       {args: []string{"--gemini_dir", "x"}, want: attach.ErrMode},
		"unreadable settings":  {args: []string{"--settings", "none.json"}, want: attach.ErrUnreadable},
		"somebody else's line": {found: attach.Found{KeepLine: true}, want: attach.ErrLine},
	} {
		if _, err := attach.Attach("antigravity", start(c.args...), c.found, target, noFile); !errors.Is(err, c.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// The person sees what their own command writes, to the byte, with a secret in the
// file and without the file.
func TestTheAntigravityLineOfThePersonIsTheSame(t *testing.T) {
	nothing := httptest.NewServer(http.NotFoundHandler())
	nothing.Close()
	there, gone := filepath.Join(t.TempDir(), "it's a secret"), filepath.Join(t.TempDir(), "none")
	if err := os.WriteFile(there, []byte(secret+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, theirs := range map[string]string{
		"colours, no last newline":    `printf '\033[31mred\033[0m\tit%ss 100%%' "'"; exit 13`,
		"the input itself":            `cat`,
		"it reads nothing":            `echo hi; echo no >&2; exit 3`,
		"it looks for the secret":     `echo "[$HERDSMAN_USAGE_SESSION]"; /usr/bin/env | /usr/bin/grep HERDSMAN; exit 5`,
		"newlines at the end, a kill": `printf 'a\n\n\n'; kill -9 $$`,
	} {
		raw, _ := json.Marshal(map[string]string{"type": "command", "command": theirs})
		for _, file := range []string{there, gone} {
			_, s := agy(t, nothing.URL, file, attach.Found{StatusLine: raw})
			for _, input := range []string{"{\"session_id\":\"a\"}\n\n", "", strings.Repeat("y", 100_000)} {
				for _, path := range []string{os.Getenv("PATH"), "/bin", "/usr/bin:/bin"} {
					o1, e1, c1 := line(t, theirs, input, "PATH="+path)
					o2, e2, c2 := line(t, s.StatusLine["command"].(string), input, "PATH="+path)
					if strings.Contains(name, "kill") {
						// Only a shell in between can tell of a signal. It gives a code for it.
						c1, c2, e1, e2 = 0, 0, "", ""
					}
					if o1 != o2 || e1 != e2 || c1 != c2 {
						t.Errorf("%s, %d bytes, %s: %.60q %q %d became %.60q %q %d", name, len(input), path, o1, e1, c1, o2, e2, c2)
					}
				}
			}
		}
	}
}

func TestTheAntigravityLineSendsOnlyWhatIsNeeded(t *testing.T) {
	for _, tool := range []string{"jq", "curl"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skip(tool + " is not here")
		}
	}
	got := make(chan string, 1)
	server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		got <- r.URL.Path + " " + r.Header.Get("X-Herdsman-Session") + " " + strings.TrimSpace(string(raw))
	}))
	defer server.Close()
	file := filepath.Join(t.TempDir(), "secret")
	if err := os.WriteFile(file, []byte(secret+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, s := agy(t, server.URL, file, attach.Found{})
	input := `{"session_id":"a","email":"x@example.com","cwd":"/private","plan_tier":"Pro","quota":{"q":1},"context_window":{"total_output_tokens":5,"current_usage":null,"other":"private"}}`
	if out, errs, code := line(t, s.StatusLine["command"].(string), input, "PATH="+os.Getenv("PATH"), "HOME="+t.TempDir()); out+errs != "" || code != 0 {
		t.Errorf("%q %q %d", out, errs, code)
	}
	select {
	case r := <-got:
		if r != "/line "+secret+` {"session_id":"a","plan_tier":"Pro","quota":{"q":1},"context_window":{"total_output_tokens":5,"current_usage":null}}` {
			t.Error(r)
		}
	case <-time.After(10 * time.Second):
		t.Error("nothing came")
	}
}
