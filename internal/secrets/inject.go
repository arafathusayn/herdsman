// Package secrets reads credentials from the system keychain when a process
// starts and keeps them out of what herdsman shows or records. A value exists
// only in the environment of the process that needs it: never on a command
// line, in a file, or in an error.
package secrets

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// RefsVariable names the environment variable that lists the references. It
// holds names only, in the form NAME=service/account separated by commas.
const RefsVariable = "HERDSMAN_SECRETS"

var envName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// Ref says where one environment variable's value is stored.
type Ref struct{ Env, Service, Account string }

// Keychain reads stored secrets. A missing item is os.ErrNotExist.
type Keychain interface {
	Load(service, account string) (string, error)
}

// noReference is in the error about an entry. The entry is not: it can be the secret, put
// where its reference belongs.
const noReference = "not NAME=service/account; it has to name an item of the keychain, not hold the secret"

// ParseRefs reads a reference list. A service may contain slashes; an account
// may not, so the last slash separates them.
func ParseRefs(spec string) ([]Ref, error) {
	if strings.TrimSpace(spec) == "" {
		return nil, nil
	}
	var refs []Ref
	for item := range strings.SplitSeq(spec, ",") {
		name, location, ok := strings.Cut(strings.TrimSpace(item), "=")
		slash := strings.LastIndexByte(location, '/')
		switch named := ok && envName.MatchString(name); {
		case named && slash > 0 && slash < len(location)-1:
		case named && strings.Trim(location, "=") != "":
			return nil, fmt.Errorf("secrets: the entry for %s in %s is %s", name, RefsVariable, noReference)
		default:
			// Without more behind it, the name can be a key in base64, which ends with =.
			return nil, fmt.Errorf("secrets: an entry of %s is %s", RefsVariable, noReference)
		}
		if slices.ContainsFunc(refs, func(r Ref) bool { return r.Env == name }) {
			return nil, fmt.Errorf("secrets: %s is listed twice", name)
		}
		refs = append(refs, Ref{name, location[:slash], location[slash+1:]})
	}
	return refs, nil
}

// Set is the secrets one process loaded.
type Set struct {
	refs     []Ref
	values   []string
	redactor *Redactor
}

// Load reads every reference. One that cannot be read fails the whole load,
// because a process started without its redaction list could show the value.
func Load(k Keychain, refs []Ref) (*Set, error) {
	s := &Set{refs: refs}
	for _, ref := range refs {
		v, err := k.Load(ref.Service, ref.Account)
		if err != nil {
			return nil, fmt.Errorf("secrets: cannot read %s from the keychain: %w", ref.Env, err)
		}
		if v == "" {
			return nil, fmt.Errorf("secrets: the keychain item for %s is empty", ref.Env)
		}
		s.values = append(s.values, v)
	}
	s.redactor = NewRedactor(s.values...)
	return s, nil
}

// FromEnv loads what RefsVariable lists; unset means no secrets.
func FromEnv(getenv func(string) string, k Keychain) (*Set, error) {
	refs, err := ParseRefs(getenv(RefsVariable))
	if err != nil {
		return nil, err
	}
	return Load(k, refs)
}

// Redactor is the redactor for this set's values.
func (s *Set) Redactor() *Redactor { return s.redactor }

// Environ is base for a child process, with each secret's variable set from
// the keychain. An inherited variable of the same name is dropped, so the
// keychain is the only place the value can come from.
func (s *Set) Environ(base []string) []string {
	out := make([]string, 0, len(base)+len(s.refs))
	for _, kv := range base {
		name, _, _ := strings.Cut(kv, "=")
		if !slices.ContainsFunc(s.refs, func(r Ref) bool { return r.Env == name }) {
			out = append(out, kv)
		}
	}
	for i, ref := range s.refs {
		out = append(out, ref.Env+"="+s.values[i])
	}
	return out
}

// tool is the program that systemKeychain runs.
var tool = ToolName

// SetTool puts another program in the place of the system's tool, so that no test asks the
// real keychain. Only tests call it.
func SetTool(program string) (restore func()) {
	old := tool
	tool = program
	return func() { tool = old }
}

// longest is more than any secret has that fits into an environment.
const longest = 1 << 20

// answer keeps what the tool writes, up to longest. More of it ends the tool. The buffer is
// not embedded, because io.Copy would then go past Write.
type answer struct {
	text bytes.Buffer
	end  func()
	long bool
}

func (a *answer) Write(b []byte) (int, error) {
	if a.text.Len()+len(b) > longest {
		a.long = true
		a.end()
		return 0, errors.New("too long")
	}
	return a.text.Write(b)
}

// systemKeychain runs the platform tool.
type systemKeychain struct {
	limit time.Duration // of one run, in which the system can ask a person
	drain time.Duration // for the rest of the output, which a child of the tool can hold open
}

// System is this machine's keychain. Its limit is the one that the daemon has for a read
// that a person may have to allow.
func System() Keychain { return systemKeychain{limit: 2 * time.Minute, drain: time.Second} }

// Load runs the platform tool. Its standard error is discarded and only the
// exit code is reported, so no tool output can reach an error message.
func (k systemKeychain) Load(service, account string) (string, error) {
	return k.load(tool, service, account)
}

// load does not take the tool out of the terminal's process group, so Ctrl-C ends both.
func (k systemKeychain) load(tool, service, account string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), k.limit)
	defer cancel()
	cmd := exec.CommandContext(ctx, tool, toolArgs(service, account)...)
	out := &answer{end: cancel}
	cmd.Stdout, cmd.WaitDelay = out, k.drain
	err := cmd.Run()
	if out.long {
		return "", fmt.Errorf("%s wrote more than %d bytes, which is no secret that herdsman can use", ToolName, longest)
	}
	if err == nil {
		return strings.TrimSuffix(out.text.String(), "\n"), nil
	}
	exit, ended := errors.AsType[*exec.ExitError](err)
	switch {
	case ctx.Err() != nil:
		return "", fmt.Errorf(noAnswer, k.limit)
	case errors.Is(err, exec.ErrWaitDelay):
		// The value can miss a part, and then nothing would hide the rest of it.
		return "", fmt.Errorf("%s did not end its answer in time; run the command again", ToolName)
	case !ended:
		return "", fmt.Errorf("%s could not run", ToolName)
	case !exit.Exited():
		return "", fmt.Errorf("%s was ended by a signal before it answered; run the command again", ToolName)
	case strconv.Itoa(exit.ExitCode()) == notFoundExit:
		return "", os.ErrNotExist
	}
	return "", fmt.Errorf("%s exited with code %d", ToolName, exit.ExitCode())
}
