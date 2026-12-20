package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"

	"github.com/arafathusayn/herdsman/internal/limits"
)

func main() {
	in := flag.String("in", ".tools/limits", "artifact directory containing job-summary.json files")
	out := flag.String("out", "internal/limits/budgets.json", "budgets.json output path")
	flag.Parse()
	f, err := limits.BuildFromArtifacts(*in)
	if err != nil {
		fmt.Fprintf(os.Stderr, "limits-budgets: %v\n", err)
		os.Exit(1)
	}
	data, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		fmt.Fprintf(os.Stderr, "limits-budgets: %v\n", err)
		os.Exit(1)
	}
	data = append(data, '\n')
	if err := os.WriteFile(*out, data, 0o644); err != nil {
		fmt.Fprintf(os.Stderr, "limits-budgets: %v\n", err)
		os.Exit(1)
	}
}
