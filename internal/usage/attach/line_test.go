package attach_test

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/usage/attach"
)

// line runs a status line command as the tool does.
func line(t *testing.T, command, input string, env ...string) (stdout, stderr string, code int) {
	t.Helper()
	cmd := exec.Command("/bin/sh", "-c", command)
	var out, errs strings.Builder
	cmd.Stdin, cmd.Stdout, cmd.Stderr, cmd.Env = strings.NewReader(input), &out, &errs, env
	err := cmd.Run()
	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) {
		t.Fatal(err)
	}
	return out.String(), errs.String(), cmd.ProcessState.ExitCode()
}

// attached returns the status line command that is around theirs, and the
// variable with the secret.
func attached(t *testing.T, url, theirs string) (command, variable string) {
	t.Helper()
	found := attach.Found{}
	if theirs != "" {
		raw, err := json.Marshal(map[string]string{"type": "command", "command": theirs})
		if err != nil {
			t.Fatal(err)
		}
		found.StatusLine = raw
	}
	s, err := attach.Attach("claude", attach.Start{}, found, attach.Target{URL: url, File: target.File}, noFile)
	if err != nil {
		t.Fatal(err)
	}
	return settingsOf(t, s).StatusLine.Command, attach.WithSecret("claude", nil, secret)[1]
}

// The person sees what their own command writes, to the byte.
func TestTheStatusLineOfThePersonIsTheSame(t *testing.T) {
	nothing := httptest.NewServer(http.NotFoundHandler())
	nothing.Close() // Nobody answers there.
	path := "PATH=" + os.Getenv("PATH")
	for name, theirs := range map[string]string{
		"colours, a tab, no last newline": `printf '\033[31mred\033[0m\tit%ss 100%%' "'"; exit 13`,
		"newlines at the end":             `printf 'a\n\n\n'`,
		"the input itself":                `cat`,
		"only the shell":                  `read -r x; printf '%s\n' "$x"; exit 13`,
		"it reads nothing":                `echo hi; echo no >&2; exit 3`,
		"none":                            ``,
	} {
		command, variable := attached(t, nothing.URL, theirs)
		for _, input := range []string{"{\"session_id\":\"a\\\\n\"}\n\n", `{"x":"100% $HOME \n"}`, "", strings.Repeat("y", 300_000)} {
			for _, env := range [][]string{{path, variable}, {"PATH=/bin", variable}, {"PATH=/nowhere", variable}, {path}} {
				o1, e1, c1 := line(t, theirs, input, env...)
				o2, e2, c2 := line(t, command, input, env...)
				if o1 != o2 || e1 != e2 || c1 != c2 {
					t.Errorf("%s, input of %d bytes, %.40q: %.80q %q %d became %.80q %q %d", name, len(input), env, o1, e1, c1, o2, e2, c2)
				}
			}
		}
	}
}

func TestTheStatusLineSendsOnlyWhatIsNeeded(t *testing.T) {
	for _, tool := range []string{"jq", "curl"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skip(tool + " is not here")
		}
	}
	type request struct{ path, session, body string }
	got := make(chan request, 1)
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		got <- request{r.URL.Path, r.Header.Get("X-Herdsman-Session"), strings.TrimSpace(string(raw))}
		<-release
	}))
	defer server.Close()
	defer close(release)
	command, variable := attached(t, server.URL, "echo mine")
	began := time.Now()
	input := `{"session_id":"a","cwd":"/private","rate_limits":{"five_hour":{"used_percentage":7}}}`
	out, _, _ := line(t, command, input, "PATH="+os.Getenv("PATH"), variable, "HOME="+t.TempDir())
	if took := time.Since(began); out != "mine\n" || took > 1500*time.Millisecond {
		t.Errorf("%q after %v, while the receiver does not answer", out, took)
	}
	select {
	case r := <-got:
		if want := (request{"/line", secret, `{"session_id":"a","rate_limits":{"five_hour":{"used_percentage":7}}}`}); r != want {
			t.Errorf("%+v", r)
		}
	case <-time.After(10 * time.Second):
		t.Error("nothing came")
	}
}
