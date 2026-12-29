package installation

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/arafathusayn/herdsman/internal/cloud/privatefile"
)

const (
	maxClientFile = 16 << 10
	maxSecret     = 256
)

var (
	// ErrWebClient says what the file has to be, and nothing of the one that was given.
	ErrWebClient = errors.New("the file is not the JSON file that Google's console gives for a client of the type Web application")
	// ErrWebClientInside says why the place is wrong.
	ErrWebClientInside = errors.New("the file of the web client lies in the folder of the installation; whoever has a copy of that folder would have its secret")
	// ErrSameClient says that the two kinds of sign-in need two clients.
	ErrSameClient = errors.New("the web client is the client for the terminals; browsers need one of their own")
	// ErrRedirect says that Google would not send anybody back.
	ErrRedirect = errors.New("the file of the web client does not have the address that Google sends a browser back to; add it to the authorised redirect URIs in Google's console and download the file again")
)

// WebClient is the installation's own client at Google for sign-ins in a browser.
type WebClient struct{ ID, Secret string }

// String keeps the secret out of a log.
func (WebClient) String() string { return "web client" }

// GoString does the same for %#v.
func (WebClient) GoString() string { return "web client" }

// MarshalText does the same for JSON.
func (WebClient) MarshalText() ([]byte, error) { return []byte("web client"), nil }

// WebClient reads the private file of the client that sends a browser back to this address.
// The secret stays in that file and in the memory of the process.
func (f Folder) WebClient(path string, s Settings, redirect string) (WebClient, error) {
	text, err := f.clientFile(path, "the web client", ErrWebClient, ErrWebClientInside)
	if err != nil {
		return WebClient{}, err
	}
	return parseWebClient(text, s.ClientID, redirect)
}

// clientFile reads the private file of a client, which has to lie outside the folder of the
// installation. tooLong and within are the errors for a file of the wrong kind or place.
func (f Folder) clientFile(path, name string, tooLong, within error) ([]byte, error) {
	p, err := f.find()
	if errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("%w: %s", ErrNotMade, f)
	}
	if err != nil {
		return nil, err
	}
	text, err := privatefile.Read(path, maxClientFile)
	if errors.Is(err, privatefile.ErrTooLong) {
		return nil, tooLong
	}
	if err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	switch inside, err := privatefile.Within(path, string(p)); {
	case err != nil:
		return nil, fmt.Errorf("%s: %w", name, err)
	case inside:
		return nil, within
	}
	return text, nil
}

// parseWebClient does not look at the addresses of Google in the file. The program has those.
func parseWebClient(text []byte, terminals, redirect string) (WebClient, error) {
	var file struct {
		Web struct {
			ID        string   `json:"client_id"`
			Secret    string   `json:"client_secret"`
			Redirects []string `json:"redirect_uris"`
		} `json:"web"`
	}
	if json.Unmarshal(text, &file) != nil {
		return WebClient{}, ErrWebClient // Its own error could repeat a part of the file.
	}
	c := WebClient{ID: file.Web.ID, Secret: file.Web.Secret}
	switch {
	case !isClientID(c.ID), !isSecret(c.Secret):
		return WebClient{}, ErrWebClient
	case c.ID == terminals:
		return WebClient{}, ErrSameClient
	case !slices.Contains(file.Web.Redirects, redirect):
		return WebClient{}, fmt.Errorf("%w: %s", ErrRedirect, redirect)
	}
	return c, nil
}

func isSecret(s string) bool {
	return s != "" && len(s) <= maxSecret && !strings.ContainsFunc(s, func(r rune) bool { return r <= ' ' || r > '~' })
}
