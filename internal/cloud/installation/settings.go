package installation

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"strings"

	"github.com/arafathusayn/herdsman/internal/cloud/origin"
)

// Settings are what an installation is set up with. None of them is a secret.
type Settings struct {
	// Address is the one public address of the Cloud.
	Address string `json:"address"`
	// ClientID is the installation's own OAuth client at Google, of the type for desktops.
	ClientID string `json:"client_id"`
	// Domain is the one Google Workspace domain whose accounts may come in.
	Domain string `json:"domain"`
	// FirstAdmin is the email of the person who becomes an admin at their first sign-in.
	FirstAdmin string `json:"first_admin"`
	// ClosedFor is the id of the one person who can sign in after a restore, until somebody
	// opens the installation. It is empty for an open one, and then not in the file. A program
	// that does not know it refuses the file.
	ClosedFor string `json:"closed_for,omitempty"`
}

const clientSuffix = ".apps.googleusercontent.com"

var (
	// ErrClientID says what a client id looks like. What was given could be the secret of
	// the client, so it is not repeated.
	ErrClientID = errors.New("the client id is the one from Google that ends in " + clientSuffix)
	// ErrDomain says what a domain looks like.
	ErrDomain = errors.New("the domain is the primary one of the Google Workspace, like example.com")
	// ErrFirstAdmin says what an email looks like.
	ErrFirstAdmin = errors.New("the first admin is one email address, like ada@example.com")
	// ErrLong reports settings that no start would read.
	ErrLong = errors.New("the settings are too long")
	// ErrSettings reports a file that this version did not write.
	ErrSettings = errors.New("the settings of the installation are damaged, or from another version of herdsman")
)

// Checked gives the settings in their one spelling, or says which one is wrong.
func (s Settings) Checked() (Settings, error) {
	address, err := origin.Parse(s.Address)
	if err != nil {
		return Settings{}, err
	}
	s.Address, s.Domain = address.String(), strings.ToLower(s.Domain)
	if !isClientID(s.ClientID) {
		return Settings{}, ErrClientID
	}
	if !isDomain(s.Domain) {
		return Settings{}, ErrDomain
	}
	if name, domain, ok := strings.Cut(s.FirstAdmin, "@"); !ok || !isMailbox(name) || !isDomain(strings.ToLower(domain)) {
		return Settings{}, ErrFirstAdmin
	}
	if s.ClosedFor != "" && (len(s.ClosedFor) > maxPerson || !only(s.ClosedFor, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789-_")) {
		return Settings{}, ErrSettings
	}
	open := s
	open.ClosedFor = "" // So whatever was fine before a restore is fine after it.
	if text, err := open.encode(); err != nil || len(text) > maxSettings {
		return Settings{}, errors.Join(ErrLong, err)
	}
	return s, nil
}

func only(s, allowed string) bool { return s != "" && strings.Trim(s, allowed) == "" }

func isClientID(s string) bool {
	id, ok := strings.CutSuffix(s, clientSuffix)
	return ok && only(id, "abcdefghijklmnopqrstuvwxyz0123456789-")
}

func isDomain(s string) bool {
	if len(s) > 253 || !strings.Contains(s, ".") {
		return false
	}
	for label := range strings.SplitSeq(s, ".") {
		if len(label) > 63 || !only(label, "abcdefghijklmnopqrstuvwxyz0123456789-") {
			return false
		}
	}
	return true
}

func isMailbox(s string) bool {
	return len(s) <= 64 && only(s, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789.!#$%&'*+/=?^_`{|}~-")
}

// settingsVersion is the version of the file's form.
const settingsVersion = "0.1.0"

type settingsFile struct {
	Schema struct {
		Version string `json:"version"`
	} `json:"schema"`
	Cloud Settings `json:"cloud"`
}

func (s Settings) encode() ([]byte, error) {
	var f settingsFile
	f.Schema.Version, f.Cloud = settingsVersion, s
	text, err := json.MarshalIndent(f, "", "  ")
	return append(text, '\n'), err
}

func decodeSettings(text []byte) (Settings, error) {
	var f settingsFile
	d := json.NewDecoder(bytes.NewReader(text))
	d.DisallowUnknownFields()
	if err := d.Decode(&f); err != nil || f.Schema.Version != settingsVersion {
		return Settings{}, ErrSettings
	}
	if _, err := d.Token(); !errors.Is(err, io.EOF) {
		return Settings{}, ErrSettings
	}
	s, err := f.Cloud.Checked()
	if err != nil {
		return Settings{}, errors.Join(ErrSettings, err)
	}
	return s, nil
}
