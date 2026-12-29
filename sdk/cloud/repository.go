package cloud

import (
	"errors"
	"net/url"
	"strings"
	"unicode"
	"unicode/utf8"
)

// ErrRepository says that an address is not one that a Cloud can link.
var ErrRepository = errors.New("the address of a repository is that of an HTTPS or SSH remote")

// longestRepository is the most bytes of an address.
const longestRepository = 1024

// CanonicalRepository gives the spelling of Repository.address for what Git has as the
// address of a remote: https://host/path, ssh://git@host/path or git@host:path become
// host/path. A name, a password and a port are left out, so call it before anything is
// sent. A folder of this computer is refused. A server checks an address c with
// CanonicalRepository("https://" + c) == c, and that holds for every result.
func CanonicalRepository(remote string) (string, error) {
	host, path := "", "" // The path is not escaped.
	if scheme, _, given := strings.Cut(remote, "://"); given {
		u, err := url.Parse(remote)
		if err != nil || strings.ContainsAny(remote, "?#") || !strings.Contains(" https http ssh git ", " "+strings.ToLower(scheme)+" ") ||
			strings.Contains(strings.ToLower(u.RawPath), "%2f") { // A "/" within a name.
			return "", ErrRepository
		}
		host, path = u.Hostname(), u.Path
	} else {
		var remotely bool
		host, path, remotely = strings.Cut(remote, ":") // Here "%" is a letter like others.
		// After a slash, a colon is part of a folder's name.
		remotely = remotely && !strings.ContainsAny(host, `/\`)
		host = host[strings.LastIndexByte(host, '@')+1:]
		// A single letter is a drive, and two colons follow the name of a program.
		if !remotely || len(host) == 1 || strings.HasPrefix(path, ":") {
			return "", ErrRepository
		}
	}
	if !utf8.ValidString(path) {
		return "", ErrRepository
	}
	host, path = lower(host), lower(strings.Trim(path, "/"))
	for strings.HasSuffix(path, ".git") {
		path = strings.TrimSuffix(path, ".git")
	}
	if !isName(host) || strings.ContainsFunc(path, func(r rune) bool { return r == '\\' || unicode.IsControl(r) }) {
		return "", ErrRepository
	}
	for part := range strings.SplitSeq(path, "/") {
		if part == "" || part == "." || part == ".." {
			return "", ErrRepository
		}
	}
	// One path has several escaped forms, and this has the one that is made anew.
	escaped := (&url.URL{Path: "/" + path}).EscapedPath()
	if len(host)+len(escaped) > longestRepository {
		return "", ErrRepository
	}
	return host + lower(escaped), nil
}

// lower changes the letters of ASCII and no others.
func lower(text string) string {
	return strings.Map(func(r rune) rune {
		if 'A' <= r && r <= 'Z' {
			r += 'a' - 'A'
		}
		return r
	}, text)
}
