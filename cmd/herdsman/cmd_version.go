package main

import (
	"cmp"
	"errors"
	"flag"
	"fmt"
	"io"
	"regexp"
	"runtime"
	"strconv"
	"strings"
)

const versionHelp = `usage: herdsman version [--at-least <version>]

Prints the version, commit and platform on one line. With --at-least,
compares this build against <version> using semver 2.0.0 order: a leading
v is accepted and build metadata is ignored. A dev build is taken as
current.

exit codes:
  0  the version was printed, or this build is at least <version>
  1  this build is older than <version>
  2  usage error: a malformed <version>, a missing value or an extra
     argument
`

func printVersion(w io.Writer) {
	fmt.Fprintf(w, "herdsman %s (%s) %s/%s\n", version, commit, runtime.GOOS, runtime.GOARCH)
}

func runVersion(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("version", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	atLeast := fs.String("at-least", "", "")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fmt.Fprint(stdout, versionHelp)
			return nil
		}
		fmt.Fprint(stderr, versionHelp)
		return &exitError{code: 2}
	}
	given := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "at-least" {
			given = true
		}
	})
	if fs.NArg() > 0 {
		fmt.Fprint(stderr, versionHelp)
		return &exitError{code: 2}
	}
	if !given {
		printVersion(stdout)
		return nil
	}
	want, err := parseVersion(*atLeast)
	if err != nil {
		fmt.Fprintf(stderr, "herdsman version: --at-least: invalid version %q\n", *atLeast)
		fmt.Fprint(stderr, versionHelp)
		return &exitError{code: 2}
	}
	if version == "dev" {
		fmt.Fprintf(stdout, "herdsman dev is at least %s: dev build taken as current\n", *atLeast)
		return nil
	}
	have, err := parseVersion(version)
	if err != nil || have.compare(want) < 0 {
		fmt.Fprintf(stderr, "herdsman version: %s is older than %s\n", version, *atLeast)
		return &exitError{code: 1}
	}
	fmt.Fprintf(stdout, "herdsman %s is at least %s\n", version, *atLeast)
	return nil
}

type semver struct {
	major, minor, patch uint64
	pre                 []preID
}

type preID struct {
	numeric bool
	n       uint64
	text    string
}

var versionPattern = regexp.MustCompile(`^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(?:-([0-9A-Za-z-]+(?:\.[0-9A-Za-z-]+)*))?(?:\+[0-9A-Za-z-]+(?:\.[0-9A-Za-z-]+)*)?$`)

func parseVersion(s string) (semver, error) {
	raw := strings.TrimPrefix(s, "v")
	m := versionPattern.FindStringSubmatch(raw)
	if m == nil {
		return semver{}, fmt.Errorf("not a version: %q", s)
	}
	var v semver
	for i, dst := range []*uint64{&v.major, &v.minor, &v.patch} {
		n, err := strconv.ParseUint(m[i+1], 10, 64)
		if err != nil {
			return semver{}, fmt.Errorf("version number out of range: %q", s)
		}
		*dst = n
	}
	if m[4] == "" {
		return v, nil
	}
	for _, id := range strings.Split(m[4], ".") {
		if isDigits(id) {
			if len(id) > 1 && id[0] == '0' {
				return semver{}, fmt.Errorf("leading zero in prerelease: %q", s)
			}
			n, err := strconv.ParseUint(id, 10, 64)
			if err != nil {
				return semver{}, fmt.Errorf("prerelease number out of range: %q", s)
			}
			v.pre = append(v.pre, preID{numeric: true, n: n})
			continue
		}
		v.pre = append(v.pre, preID{text: id})
	}
	return v, nil
}

func isDigits(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func (a semver) compare(b semver) int {
	if c := cmp.Compare(a.major, b.major); c != 0 {
		return c
	}
	if c := cmp.Compare(a.minor, b.minor); c != 0 {
		return c
	}
	if c := cmp.Compare(a.patch, b.patch); c != 0 {
		return c
	}
	if len(a.pre) == 0 || len(b.pre) == 0 {
		switch {
		case len(a.pre) == 0 && len(b.pre) == 0:
			return 0
		case len(a.pre) == 0:
			return 1
		default:
			return -1
		}
	}
	for i := 0; i < len(a.pre) && i < len(b.pre); i++ {
		x, y := a.pre[i], b.pre[i]
		switch {
		case x.numeric && y.numeric:
			if c := cmp.Compare(x.n, y.n); c != 0 {
				return c
			}
		case x.numeric != y.numeric:
			if x.numeric {
				return -1
			}
			return 1
		default:
			if c := cmp.Compare(x.text, y.text); c != 0 {
				return c
			}
		}
	}
	return cmp.Compare(len(a.pre), len(b.pre))
}
