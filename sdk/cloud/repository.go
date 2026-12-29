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
// sent. Where an address is mistyped, so that a password could be read as a part of the
// path, it is refused, and the error does not repeat it. A folder of this computer is
// refused too. A server checks an address c with CanonicalRepository("https://" + c) == c,
// and that holds for every result.
func CanonicalRepository(remote string) (string, error) {
	host, path := "", "" // The path is not escaped.
	plain := false       // Nothing before the path can be the beginning of a password.
	if scheme, _, given := strings.Cut(remote, "://"); given {
		u, err := url.Parse(remote)
		if err != nil || strings.ContainsAny(remote, "?#") || !strings.Contains(" https http ssh git ", " "+strings.ToLower(scheme)+" ") ||
			strings.Contains(strings.ToLower(u.RawPath), "%2f") { // A "/" within a name.
			return "", ErrRepository
		}
		host, path = u.Hostname(), u.Path
		plain = u.User == nil && u.Host == host
	} else {
		before, rest, remotely := strings.Cut(remote, ":") // Here "%" is a letter like others.
		// After a slash, a colon is part of a folder's name.
		remotely = remotely && !strings.ContainsAny(before, `/\`)
		at := strings.LastIndexByte(before, '@')
		host, path = before[at+1:], rest
		// A single letter is a drive, and two colons follow the name of a program. A word
		// alone can be the name in "name:password@host", or the "https" of "https:/host".
		if !remotely || len(host) == 1 || strings.HasPrefix(path, ":") || strings.ContainsAny(path, "?#") ||
			at < 0 && !strings.Contains(host, ".") {
			return "", ErrRepository
		}
		plain = strings.HasPrefix(before, "git@") && at == len("git")
	}
	// An "@" in the path can be the one before the real host, and then a password is before
	// it. It is part of a name only where nothing else can be meant.
	if strings.Contains(path, "@") && !(plain && strings.Contains(host, ".")) {
		return "", ErrRepository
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
