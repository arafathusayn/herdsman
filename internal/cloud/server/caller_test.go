package server

import (
	"net/http"
	"testing"
)

func TestCallersAreToldApart(t *testing.T) {
	for name, x := range map[string]struct {
		behind bool
		from   string
		header []string
		want   string
	}{
		"a header without a proxy is only a word": {false, "192.0.2.1:5000", []string{"198.51.100.7"}, "192.0.2.1"},
		"behind a proxy":                   {true, "192.0.2.1:5000", []string{"198.51.100.7"}, "198.51.100.7"},
		"only the proxy's own word counts": {true, "192.0.2.1:5000", []string{"203.0.113.9, 198.51.100.7"}, "198.51.100.7"},
		"also in a header of its own":      {true, "192.0.2.1:5000", []string{"203.0.113.9", "198.51.100.7"}, "198.51.100.7"},
		"a proxy that says nothing":        {true, "192.0.2.1:5000", nil, "192.0.2.1"},
		"a proxy that says something else": {true, "192.0.2.1:5000", []string{"198.51.100.7, unknown"}, "192.0.2.1"},
		"a whole network of IPv6":          {false, "[2001:db8:1:2:3:4:5:6]:5000", nil, "2001:db8:1:2::/64"},
		"IPv4 in IPv6":                     {false, "[::ffff:192.0.2.1]:5000", nil, "192.0.2.1"},
		"no address":                       {false, "", nil, ""},
	} {
		r := &http.Request{RemoteAddr: x.from, Header: http.Header{"X-Forwarded-For": x.header}}
		if got := Caller(x.behind)(r); got != x.want {
			t.Errorf("%s: %q, want %q", name, got, x.want)
		}
	}
}
