package evidence

import (
	"strings"
	"testing"

	"agent_orchestrator/pkg/graph"
)

// A check of a Checks step is asked for the entries made by it and no other, the reviewer's own look among them (PAR-293).
func TestACheckIsAskedForItsOwnEntriesOnly(t *testing.T) {
	step := &graph.Node{ID: "ks", Type: graph.Checks, Cfg: graph.Cfg{Evidence: []graph.Evidence{
		{Kind: "diff", Label: "Diff", Required: true, MadeBy: "k1"},
		{Kind: ownKind, Label: "Own look", Required: true, MadeBy: "k1"},
		{Kind: "report", Label: "Security report", Required: true, MadeBy: "k2"},
	}}}
	got := Brief([]*graph.Node{step}, "k1", "")
	if !strings.Contains(got, `"Diff"`) || !strings.Contains(got, `"Own look"`) || strings.Contains(got, "Security report") {
		t.Errorf("the brief of k1:\n%s", got)
	}
}
