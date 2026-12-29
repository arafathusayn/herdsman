package server

import (
	"errors"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"time"
)

// Unnamed is the caller of every request whose header does not name one. No address reads
// like this, so nobody else has it.
const Unnamed = "no caller header"

// longestHeader is the most bytes that the name of the header may have.
const longestHeader = 64

// ErrCallerHeader reports a name that is of no use for CallerIn.
var ErrCallerHeader = errors.New("the header for the address of the caller has a name of 1 to 64 letters, digits and hyphens, with no hyphen at an end; X-Forwarded-For and Forwarded hold lists and cannot be it")

// CheckCallerHeader sees that a header with this name can hold the one address of a caller.
func CheckCallerHeader(name string) error {
	odd := func(r rune) bool {
		return r != '-' && (r < '0' || r > '9') && (r < 'A' || r > 'Z') && (r < 'a' || r > 'z')
	}
	if name == "" || len(name) > longestHeader || strings.ContainsFunc(name, odd) || strings.Trim(name, "-") != name ||
		strings.EqualFold(name, forwardedFor) || strings.EqualFold(name, "Forwarded") {
		return ErrCallerHeader
	}
	return nil
}

// CallerIn is Caller for a proxy that writes the address of the caller, and nothing else, into
// one header of its own. Nothing else in a request is asked. When the header is missing, is
// there twice or holds anything but one address, the caller is Unnamed, and unnamed runs.
func CallerIn(header string, unnamed func()) func(*http.Request) string {
	return func(r *http.Request) string {
		if all := r.Header.Values(header); len(all) == 1 {
			// A zone means something on one computer only, so no proxy sends one.
			if a, err := netip.ParseAddr(strings.Trim(all[0], " \t")); err == nil && a.Zone() == "" {
				return nameOf(a)
			}
		}
		unnamed()
		return Unnamed
	}
}

// Seldom gives a function that counts how often it runs. It tells the count the first time,
// and then at most once in the time between, with how many there were since it told the last
// one. It is safe for several requests at once.
func Seldom(between time.Duration, now func() time.Time, tell func(count int)) func() {
	var mu sync.Mutex
	var told time.Time
	count := 0
	due := func() (n int, ok bool) {
		mu.Lock()
		defer mu.Unlock()
		count++
		at := now()
		if !told.IsZero() && at.Sub(told) < between {
			return 0, false
		}
		n, count, told = count, 0, at
		return n, true
	}
	return func() {
		if n, ok := due(); ok {
			tell(n)
		}
	}
}
