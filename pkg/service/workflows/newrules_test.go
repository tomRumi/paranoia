package workflows_test

import (
	"os"
	"slices"
	"strings"
	"testing"

	"agent_orchestrator/pkg/graph"
)

// A save through the service refuses what a stored version may still carry: a step id that could match other runs, a condition with no run to read.
func TestSaveRefusesAStrangeStepIdAndAConditionWithNoRun(t *testing.T) {
	s, st := setup(t)
	load := func(from, to string) *graph.Graph {
		t.Helper()
		b, err := os.ReadFile("../../../seed/graphs/software.json")
		if err != nil {
			t.Fatal(err)
		}
		g, err := graph.Parse([]byte(strings.ReplaceAll(string(b), from, to)))
		if err != nil {
			t.Fatal(err)
		}
		return g
	}
	bare := load("", "")
	bare.Edges = slices.DeleteFunc(bare.Edges, func(e graph.Edge) bool { return e.From == "n12" })
	bare.Nodes = append(bare.Nodes, graph.Node{ID: "c2", Type: graph.Condition, Cfg: graph.Cfg{Name: "Early", On: "verdict", Values: []string{"pass", "bug"}}})
	bare.Edges = append(bare.Edges, graph.Edge{From: "n12", To: "c2", Kind: graph.Next}, graph.Edge{From: "c2", To: "n13", Kind: "pass"}, graph.Edge{From: "c2", To: "n6", Kind: "bug", Loop: true})
	for want, g := range map[string]*graph.Graph{"step id": load(`"n3"`, `"n_3"`), `"Early": a way leads from the stage "QA" to this condition with no step that runs an agent`: bare} {
		_, err := s.Save(ctx, 3, "software", st.CurrentID("software"), "", g)
		r := refusal(t, err)
		if !slices.ContainsFunc(r.Findings, func(f graph.Finding) bool { return strings.Contains(f.Text, want) }) {
			t.Errorf("%s: %+v", want, r.Findings)
		}
	}
	if len(st.Versions("software")) != 1 {
		t.Fatal("a refused save wrote")
	}
}
