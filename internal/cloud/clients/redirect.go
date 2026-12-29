package clients

import (
	"net/netip"
	"net/url"
	"strconv"
	"strings"
)

// longestRedirect is the most bytes of an address.
const longestRedirect = 500

const (
	loopback = "http://127.0.0.1"
	onlyHTTP = "http://localhost"
)

// isRedirect says whether a browser may be sent to an address with a code. It takes one
// spelling only, so that two programs that read it cannot see two places in it: https, or
// the same computer over http. The text of an address that is not taken is never repaired.
func isRedirect(text string) bool {
	scheme, rest, ok := strings.Cut(text, "://")
	if !ok || len(text) > longestRedirect {
		return false
	}
	end := strings.IndexAny(rest, "/?")
	if end < 0 || rest[end] != '/' {
		return false // Browsers would add the path, and then it is another address.
	}
	host, port, hasPort := strings.Cut(rest[:end], ":")
	if hasPort && !isPort(port) {
		return false
	}
	switch {
	case scheme == "http" && host == "127.0.0.1", scheme == "http" && host == "localhost" && hasPort:
	case scheme == "https" && isHost(host):
	default:
		return false
	}
	path, query, _ := strings.Cut(rest[end:], "?")
	if !isPath(path) || !isText(query, "/?") {
		return false
	}
	u, err := url.Parse(text)
	return err == nil && u.String() == text // What goes into the header is the same text.
}

// matches says whether an address in a request is one that was registered. For the number of
// the own computer the port is free, because a tool gets one from the system at each start
// (RFC 8252, 7.3). Everything else is compared letter by letter.
func matches(registered, asked string) bool {
	if !isRedirect(registered) || !isRedirect(asked) {
		return false
	}
	return registered == asked || freePort(registered) && freePort(asked) && withoutPort(registered) == withoutPort(asked)
}

func freePort(address string) bool {
	return strings.HasPrefix(address, loopback+":") || strings.HasPrefix(address, loopback+"/")
}

func withoutPort(address string) string {
	rest := strings.TrimPrefix(address, loopback)
	return rest[strings.IndexByte(rest, '/'):]
}

func isPort(text string) bool {
	n, err := strconv.ParseUint(text, 10, 16)
	return err == nil && n > 0 && strconv.FormatUint(n, 10) == text
}

// isHost takes a name in small letters or the four numbers of an address. A name whose last
// part is a number is one that some programs read as an address.
func isHost(text string) bool {
	if a, err := netip.ParseAddr(text); err == nil {
		return a.Is4() && a.String() == text
	}
	parts := strings.Split(text, ".")
	for _, part := range parts {
		if part == "" || len(part) > 63 || part[0] == '-' || part[len(part)-1] == '-' ||
			strings.Trim(part, "abcdefghijklmnopqrstuvwxyz0123456789-") != "" {
			return false
		}
	}
	last := parts[len(parts)-1]
	return len(text) <= 253 && last[0] >= 'a' && last[0] <= 'z'
}

func isPath(text string) bool {
	if !isText(text, "/") {
		return false
	}
	for part := range strings.SplitSeq(text, "/") {
		if part == "." || part == ".." {
			return false
		}
	}
	return true
}

// isText says whether these are letters that a path or a query can have as they are, and
// the ones in more. An escape is good for what has no other way in, and not for a letter
// that means something: a point, a line between folders, or what cannot be seen.
func isText(text, more string) bool {
	for i := 0; i < len(text); i++ {
		c := text[i]
		if c == '%' {
			b, ok := escaped(text[i+1:])
			if !ok || b < 0x20 || b == 0x7f || strings.IndexByte(`./\`, b) >= 0 {
				return false
			}
			i += 2
			continue
		}
		letter := c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9'
		if !letter && strings.IndexByte("-._~!$&'()*+,;=:@"+more, c) < 0 {
			return false
		}
	}
	return true
}

func escaped(text string) (byte, bool) {
	if len(text) < 2 || strings.HasPrefix(text, "+") {
		return 0, false
	}
	n, err := strconv.ParseUint(text[:2], 16, 8)
	return byte(n), err == nil && strings.ToUpper(text[:2]) == text[:2]
}
