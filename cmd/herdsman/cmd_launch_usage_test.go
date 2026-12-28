package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/arafathusayn/herdsman/internal/launch"
)

// The policy is asked for the port, and nothing but that is asked of the program.
func TestAContainerReportsOnlyWhenThePolicyLetsIt(t *testing.T) {
	for name, c := range map[string]struct {
		answer string
		says   string
	}{
		"yes":       {`{"allowed":true}`, ""},
		"no":        {`{"allowed":false}`, "sbx policy allow network localhost:4777"},
		"no answer": {`what?`, "is not known"},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			asked := filepath.Join(dir, "asked")
			if err := os.WriteFile(filepath.Join(dir, "sbx"), []byte("#!/bin/sh\necho \"$@\" >>'"+asked+"'\necho '"+c.answer+"'\n"), 0o700); err != nil {
				t.Fatal(err)
			}
			env := []string{"HOME=" + dir, "PATH=" + dir + ":/usr/bin:/bin"}
			ready, err := reportUsage(launch.Reporting{Service: "claude", URL: "http://host.docker.internal:4777", Container: "sbx"}, dir, []string{"run", "claude"}, env)
			if raw, _ := os.ReadFile(asked); string(raw) != "policy check network --json localhost:4777\n" {
				t.Errorf("%q", raw)
			}
			if c.says != "" {
				if ready.Start != nil || err == nil || !strings.Contains(err.Error(), c.says) {
					t.Errorf("%v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			args, env := ready.Start("5ec2e7")
			if !slices.Equal(args[:5], []string{"run", "--env", "HERDSMAN_USAGE_SESSION", "claude", "--"}) || strings.Contains(strings.Join(args, " "), "5ec2e7") || !slices.Contains(env, "HERDSMAN_USAGE_SESSION=5ec2e7") {
				t.Errorf("%q %q", args, env)
			}
		})
	}
}
