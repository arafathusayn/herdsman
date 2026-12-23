package route

import (
	"crypto/sha256"
	"encoding/hex"
	"path/filepath"
	"strings"

	"github.com/arafathusayn/herdsman/internal/inbox"
	"github.com/arafathusayn/herdsman/internal/ops"
)

// Names are what a route's start calls its workspace and its agents. The
// private inbox takes the workspace's name.
type Names struct{ Workspace, Adjutant, Orchestrator string }

// NamesOf reads the names a journaled start gave, nil when it holds none.
func NamesOf(op *ops.Operation) *Names {
	if op == nil || len(op.Steps) == 0 {
		return nil
	}
	d, err := decode(op.Steps[0])
	if err != nil || d.Workspace == "" || d.Orchestrator == "" {
		return nil
	}
	return &Names{Workspace: d.Workspace, Adjutant: d.Adjutant, Orchestrator: d.Orchestrator}
}

// WorkspaceName is the usual workspace name of a repository's route.
func WorkspaceName(repo, route string) string { return filepath.Base(repo) + "-" + route }

// OrchestratorOf is the name of a journaled start's orchestrator: the one it
// recorded, or the usual one for a start that recorded none.
func OrchestratorOf(op *ops.Operation) string {
	if n := NamesOf(op); n != nil {
		return n.Orchestrator
	}
	if facts := Describe(op); facts.Route != "" {
		return WorkspaceName(RepoOf(op), facts.Route) + "-" + roleOrchestrator
	}
	return ""
}

// names picks a start's names. The usual ones are <repo>-<route> and that with
// a role after it. A workspace name another checkout's route has gets a
// checksum of the repository and route, and so do the agents there, and agents
// whose usual names the channel would refuse.
func (q UpRequest) names() Names {
	base := WorkspaceName(q.Repo, q.Route)
	n := Names{Workspace: base}
	switch {
	case q.Named != nil:
		n.Workspace = q.Named.Workspace
		if inbox.NameOK(q.Named.Orchestrator) && inbox.NameOK(q.Named.Adjutant) || q.NoAdjutant {
			return *q.Named
		}
	case q.Taken:
		n.Workspace += "-" + checksum(q.Repo, q.Route)
	}
	if n.Workspace != base || !inbox.NameOK(base+"-"+roleOrchestrator) {
		base = shortBase(q.Repo, q.Route)
	}
	n.Adjutant, n.Orchestrator = base+"-"+roleAdjutant, base+"-"+roleOrchestrator
	return n
}

const (
	// maxAgentName is the longest name the channel takes.
	maxAgentName = 32
	checksumSize = 6
)

func checksum(repo, route string) string {
	sum := sha256.Sum256([]byte(repo + "\x00" + route))
	return hex.EncodeToString(sum[:])[:checksumSize]
}

// shortBase is the start of <repo>-<route>, in the letters a name may hold, and
// the checksum, short enough for every role to follow.
func shortBase(repo, route string) string {
	text := strings.Map(func(r rune) rune {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '_' {
			return r
		}
		return '-'
	}, strings.ToLower(WorkspaceName(repo, route)))
	text = strings.TrimLeft(text, "0123456789_-")
	text = strings.TrimRight(text[:min(len(text), maxAgentName-len("-"+roleOrchestrator)-1-checksumSize)], "-")
	if text == "" {
		text = "route"
	}
	return text + "-" + checksum(repo, route)
}
