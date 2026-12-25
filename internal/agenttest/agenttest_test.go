package agenttest

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const childEnv = "HERDSMAN_AGENTTEST_CHILD"

func TestMain(m *testing.M) {
	if os.Getenv(childEnv) != "" {
		os.Exit(Main(m))
	}
	os.Exit(m.Run())
}

// TestChild is the test that the cases below run in a process of its own.
func TestChild(t *testing.T) {
	switch os.Getenv(childEnv) {
	case "reaches":
		if err := exec.Command("claude", "--help").Run(); err == nil {
			t.Fatal("the stand-in succeeded")
		}
	case "stubbed":
		own := t.TempDir()
		if err := os.WriteFile(filepath.Join(own, "claude"), []byte("#!/bin/sh\necho stub\n"), 0o700); err != nil {
			t.Fatal(err)
		}
		t.Setenv("PATH", own+string(os.PathListSeparator)+os.Getenv("PATH"))
		if out, err := exec.Command("claude", "--help").Output(); err != nil || string(out) != "stub\n" {
			t.Fatalf("%q %v", out, err)
		}
	}
}

func TestATestThatReachesAnAgentFailsItsPackage(t *testing.T) {
	for mode, fails := range map[string]bool{"reaches": true, "stubbed": false} {
		cmd := exec.Command(os.Args[0], "-test.run=^TestChild$", "-test.count=1")
		cmd.Env = append(os.Environ(), childEnv+"="+mode, liveEnv+"=")
		out, err := cmd.CombinedOutput()
		if (err != nil) != fails {
			t.Errorf("%s: err = %v\n%s", mode, err, out)
		}
		if named := strings.Contains(string(out), "claude --help"); named != fails {
			t.Errorf("%s: the command is named: %v\n%s", mode, named, out)
		}
	}
}
