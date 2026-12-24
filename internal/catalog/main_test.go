package catalog

import (
	"os"
	"slices"
	"testing"

	"github.com/arafathusayn/herdsman/internal/agenttest"
)

func TestMain(m *testing.M) { os.Exit(agenttest.Main(m)) }

func TestEveryProbedProgramHasAStandIn(t *testing.T) {
	programs := slices.Clone(Probed)
	for _, program := range Others {
		programs = append(programs, program)
	}
	for _, program := range programs {
		if !slices.Contains(agenttest.Programs, program) {
			t.Errorf("agenttest.Programs lacks %s", program)
		}
	}
}
