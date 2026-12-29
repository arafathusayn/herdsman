package server

import (
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestTheHeaderForTheCallerNamesOne(t *testing.T) {
	for name, x := range map[string]struct {
		values []string
		want   string
	}{
		"once":                    {[]string{"198.51.100.7"}, "198.51.100.7"},
		"with spaces around it":   {[]string{" \t198.51.100.7 "}, "198.51.100.7"},
		"IPv6":                    {[]string{"2001:db8:1:2:3:4:5:6"}, "2001:db8:1:2::/64"},
		"IPv4 in IPv6":            {[]string{"::ffff:198.51.100.7"}, "198.51.100.7"},
		"missing":                 {nil, Unnamed},
		"empty":                   {[]string{""}, Unnamed},
		"twice":                   {[]string{"198.51.100.7", "198.51.100.8"}, Unnamed},
		"twice the same":          {[]string{"198.51.100.7", "198.51.100.7"}, Unnamed},
		"once and once empty":     {[]string{"198.51.100.7", ""}, Unnamed},
		"a list":                  {[]string{"198.51.100.7, 198.51.100.8"}, Unnamed},
		"a space inside":          {[]string{"198.51.100.7 198.51.100.8"}, Unnamed},
		"a port":                  {[]string{"198.51.100.7:5000"}, Unnamed},
		"IPv6 in brackets":        {[]string{"[2001:db8::1]"}, Unnamed},
		"IPv6 with a port":        {[]string{"[2001:db8::1]:5000"}, Unnamed},
		"a zone":                  {[]string{"fe80::1%eth0"}, Unnamed},
		"a network":               {[]string{"198.51.100.0/24"}, Unnamed},
		"a word":                  {[]string{"unknown"}, Unnamed},
		"what the unnamed one is": {[]string{Unnamed}, Unnamed},
	} {
		// The other two would give each of them a name.
		r := &http.Request{RemoteAddr: "192.0.2.1:5000", Header: http.Header{"X-Forwarded-For": {"203.0.113.9"}}}
		if x.values != nil {
			r.Header["X-Real-Ip"] = x.values
		}
		told := 0
		got := CallerIn("x-REAL-ip", func() { told++ })(r)
		if got != x.want || (told == 1) != (got == Unnamed) || told > 1 {
			t.Errorf("%s: %q, want %q; told %d times", name, got, x.want, told)
		}
	}
}

func TestTheNameOfTheHeader(t *testing.T) {
	for name, good := range map[string]bool{
		"X-Real-IP": true, "x-real-ip": true, "Caller": true, "X1": true, "X-Forwarded-For-Me": true, strings.Repeat("a", 64): true,
		"": false, strings.Repeat("a", 65): false, "X Real": false, " X-Real-IP": false, "X-Real-IP:": false, "X_Real": false, "X-Réal": false, "X-Real\n": false,
		"-": false, "-X": false, "X-": false,
		"X-Forwarded-For": false, "x-forwarded-for": false, "X-FORWARDED-FOR": false, "Forwarded": false, "forwarded": false,
	} {
		if err := CheckCallerHeader(name); (err == nil) != good || err != nil && !errors.Is(err, ErrCallerHeader) {
			t.Errorf("%q: %v", name, err)
		}
	}
}

func TestSomethingIsToldSeldom(t *testing.T) {
	now := time.Unix(1000, 0)
	var told []int
	note := Seldom(time.Hour, func() time.Time { return now }, func(n int) { told = append(told, n) })
	is := func(what string, want ...int) {
		t.Helper()
		if !slices.Equal(told, want) {
			t.Errorf("%s: it told %v, want %v", what, told, want)
		}
	}
	is("before anything happened")
	note()
	is("the first time", 1)
	note()
	now = now.Add(time.Hour - 1)
	note()
	is("just before the hour is over", 1)
	now = now.Add(1)
	note()
	is("an hour later", 1, 3)
	note()
	now = now.Add(5 * time.Hour)
	is("while nothing happens", 1, 3)
	note()
	is("much later", 1, 3, 2)
}

func TestSomethingIsToldOnceByManyAtTheSameTime(t *testing.T) {
	var hour, told, sum atomic.Int64
	note := Seldom(time.Hour, func() time.Time { return time.Unix(1000, 0).Add(time.Duration(hour.Load()) * time.Hour) },
		func(n int) { told.Add(1); sum.Add(int64(n)) })
	many := func() {
		var all sync.WaitGroup
		for range 50 {
			all.Go(func() {
				for range 20 {
					note()
				}
			})
		}
		all.Wait()
	}
	many()
	if told.Load() != 1 || sum.Load() != 1 {
		t.Errorf("told %d times about %d", told.Load(), sum.Load())
	}
	hour.Add(1)
	many()
	if told.Load() != 2 || sum.Load() != 1001 {
		t.Errorf("an hour later: told %d times about %d", told.Load(), sum.Load())
	}
}
