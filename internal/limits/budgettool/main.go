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

func main() {
	os.Exit(run(os.Args[1:], os.Stderr))
}

func run(args []string, stderr io.Writer) int {
	fs := flag.NewFlagSet("limits-budgets", flag.ContinueOnError)
	fs.SetOutput(stderr)
	in := fs.String("in", ".tools/limits", "artifact directory containing job-summary.json files")
	out := fs.String("out", "internal/limits/budgets.json", "budgets.json output path")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	f, err := limits.BuildFromArtifacts(*in)
	if err != nil {
		fmt.Fprintf(stderr, "limits-budgets: %v\n", err)
		return 1
	}
	data, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		fmt.Fprintf(stderr, "limits-budgets: %v\n", err)
		return 1
	}
	data = append(data, '\n')
	if err := writeAtomic(*out, data); err != nil {
		fmt.Fprintf(stderr, "limits-budgets: %v\n", err)
		return 1
	}
	return 0
}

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
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Chmod(0o644); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(name, path); err != nil {
		return err
	}
	done = true
	return nil
}
