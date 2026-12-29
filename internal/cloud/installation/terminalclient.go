package installation

import (
	"encoding/json"
	"errors"
)

var (
	// ErrTerminalClient says what the file has to be, and nothing of the one that was given.
	ErrTerminalClient = errors.New("the file is not the JSON file that Google's console gives for a client of the type Desktop app")
	// ErrTerminalClientInside says why the place is wrong.
	ErrTerminalClientInside = errors.New("the file of the client for the terminals lies in the folder of the installation; whoever has a copy of that folder would have its secret")
	// ErrOtherClient says that the secret would be of no use, or of a client that nobody meant.
	ErrOtherClient = errors.New("the file is of another client than the one for the terminals in the settings of the installation")
)

// TerminalClient is the installation's own client at Google for programs on a computer. The
// zero value is for a server that was not given its file. Everybody who can reach the server
// can get the secret, so it is only ever made from the file of a Desktop client.
type TerminalClient struct{ id, secret string }

// String keeps the secret out of a log.
func (TerminalClient) String() string { return "terminal client" }

// GoString does the same for %#v.
func (TerminalClient) GoString() string { return "terminal client" }

// MarshalText does the same for JSON.
func (TerminalClient) MarshalText() ([]byte, error) { return []byte("terminal client"), nil }

// SecretFor gives the secret to whoever names this client, and nothing for another one.
func (c TerminalClient) SecretFor(id string) string {
	if id != c.id {
		return ""
	}
	return c.secret
}

// TerminalClient reads the private file of the client in the settings. The secret stays in
// that file and in the memory of the process.
func (f Folder) TerminalClient(path string, s Settings) (TerminalClient, error) {
	text, err := f.clientFile(path, "the client for the terminals", ErrTerminalClient, ErrTerminalClientInside)
	if err != nil {
		return TerminalClient{}, err
	}
	return parseTerminalClient(text, s.ClientID)
}

// parseTerminalClient takes a file with a Desktop client and nothing else. So a file that has
// a client for browsers too is refused, whatever else is in it.
func parseTerminalClient(text []byte, terminals string) (TerminalClient, error) {
	var (
		file   map[string]json.RawMessage
		client struct {
			ID     string `json:"client_id"`
			Secret string `json:"client_secret"`
		}
	)
	// The errors of json could repeat a part of the file.
	if json.Unmarshal(text, &file) != nil || len(file) != 1 || json.Unmarshal(file["installed"], &client) != nil {
		return TerminalClient{}, ErrTerminalClient
	}
	switch {
	case !isClientID(client.ID), !isSecret(client.Secret):
		return TerminalClient{}, ErrTerminalClient
	case client.ID != terminals:
		return TerminalClient{}, ErrOtherClient
	}
	return TerminalClient{client.ID, client.Secret}, nil
}
