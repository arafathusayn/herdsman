package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/arafathusayn/herdsman/internal/limits"
)

var marshalIndent = json.MarshalIndent

func main() {
	os.Exit(run(os.Args[1:], os.Stderr))
}

func run(args []string, stderr io.Writer) int {
	fs := flag.NewFlagSet("limits-budgets", flag.ContinueOnError)
	fs.SetOutput(stderr)
	in := fs.String("in", ".tools/limits-baseline", "folder of the five baseline runs, each with a job-summary.json file")
	out := fs.String("out", "internal/limits/budgets.json", "budgets.json output path")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 0 {
		fmt.Fprintf(stderr, "limits-budgets: unexpected arguments: %v\n", fs.Args())
		return 2
	}
	f, err := limits.BuildFromArtifacts(*in)
	if err != nil {
		fmt.Fprintf(stderr, "limits-budgets: %v\n", err)
		return 1
	}
	data, err := marshalIndent(f, "", "  ")
	if err != nil {
		fmt.Fprintf(stderr, "limits-budgets: %v\n", err)
		return 1
	}
	data = append(data, '\n')
	if _, err := limits.Parse(data); err != nil {
		fmt.Fprintf(stderr, "limits-budgets: refused table: %v\n", err)
		return 1
	}
	if err := writeAtomic(*out, data); err != nil {
		fmt.Fprintf(stderr, "limits-budgets: %v\n", err)
		return 1
	}
	return 0
}

var (
	writeTemp = func(f *os.File, p []byte) (int, error) { return f.Write(p) }
	chmodTemp = func(f *os.File, mode os.FileMode) error { return f.Chmod(mode) }
	syncTemp  = func(f *os.File) error { return f.Sync() }
	closeTemp = func(f *os.File) error { return f.Close() }
)

func writeAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".budgets-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	done := false
	defer func() {
		if !done {
			_ = os.Remove(name)
		}
	}()
	if _, err := writeTemp(tmp, data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := chmodTemp(tmp, 0o644); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := syncTemp(tmp); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := closeTemp(tmp); err != nil {
		return err
	}
	if err := os.Rename(name, path); err != nil {
		return err
	}
	done = true
	return nil
}
