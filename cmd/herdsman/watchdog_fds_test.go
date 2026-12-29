package main

import (
	"strings"
	"testing"
	"time"
)

// The clients of web, daemon run and mcp decide how many files are open there,
// so only the other commands are held against that number.
func TestOnlyCommandsWithoutClientsCountOpenFiles(t *testing.T) {
	counts := map[string]bool{"watch implementers": true, "web": false, "daemon run": false, "mcp": false}
	for _, tc := range watchedCases() {
		want, ok := counts[tc.name]
		if !ok {
			continue
		}
		t.Run(tc.name, func(t *testing.T) {
			env, ready := tc.setup(t)
			p := newWatched(t, "warn", tc.args, env...).start()
			p.until("start", func() bool { return ready(p) })
			p.stays(500 * time.Millisecond) // the files of the start are counted by then
			p.breach()
			p.until("memory flag", func() bool { return strings.Contains(p.flags(), " RSS ") })
			if want {
				p.until("open files flag", func() bool { return strings.Contains(p.flags(), " FDS ") })
				return
			}
			p.stays(500 * time.Millisecond) // 25 samples
			if strings.Contains(p.flags(), " FDS ") {
				t.Fatalf("flags = %q", p.flags())
			}
		})
	}
}
