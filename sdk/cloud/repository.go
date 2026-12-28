package cloud

import (
	"errors"
	"net/url"
	"strings"
)

// ErrRepository says that an address is not one that a Cloud can link.
var ErrRepository = errors.New("the address of a repository is that of an HTTPS or SSH remote")

// CanonicalRepository gives the spelling of Repository.address for what Git has as the
// address of a remote: https://host/path, ssh://git@host/path or git@host:path become
// host/path. A name, a password and a port are left out, so call it before anything is
// sent. A folder of this computer is refused. A server checks an address c with
// CanonicalRepository("https://" + c) == c.
func CanonicalRepository(remote string) (string, error) {
	host, path := "", ""
	if scheme, _, given := strings.Cut(remote, "://"); given {
		u, err := url.Parse(remote)
		if err != nil || u.Host == "" || strings.ContainsAny(remote, "?#") || !strings.Contains(" https http ssh git ", " "+strings.ToLower(scheme)+" ") {
			return "", ErrRepository
		}
		host, path = u.Hostname(), u.EscapedPath()
	} else {
		var remotely bool
		host, path, remotely = strings.Cut(remote, ":")
		host = host[strings.LastIndexByte(host, '@')+1:]
		if !remotely || len(host) == 1 { // A single letter is a drive.
			return "", ErrRepository
		}
	}
	host, path = lower(host), lower(strings.Trim(path, "/"))
	for strings.HasSuffix(path, ".git") {
		path = strings.TrimSuffix(path, ".git")
	}
	if !isName(host) || strings.ContainsFunc(path, func(r rune) bool { return r <= ' ' || r > '~' || strings.ContainsRune(`?#\`, r) }) {
		return "", ErrRepository
	}
	for part := range strings.SplitSeq(path, "/") {
		if part == "" || part == "." || part == ".." {
			return "", ErrRepository
		}
	}
	return host + "/" + path, nil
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
