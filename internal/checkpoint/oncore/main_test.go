package oncore_test

import (
	"os"
	"testing"

	"github.com/arafathusayn/herdsman/internal/agenttest"
)

func TestMain(m *testing.M) { os.Exit(agenttest.Main(m)) }
