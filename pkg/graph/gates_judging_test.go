package graph_test

import (
	"os"
	"testing"

	"agent_orchestrator/pkg/graph"
)

// The gates that judge a step's work: the gate itself, the first gate ahead on each path (next and condition edges), and the gate that consumes its result, each once (the seeded software workflow).
func TestGatesJudgingAStep(t *testing.T) {
	b, err := os.ReadFile("../../seed/graphs/software.json")
	if err != nil {
		t.Fatal(err)
	}
	g, err := graph.Parse(b)
	if err != nil {
		t.Fatal(err)
	}
	ids := func(node string) (o []string) {
		for _, n := range g.GatesJudging(node) {
			o = append(o, n.ID)
		}
		return
	}
	for node, want := range map[string]string{"n6": "n7", "n7": "n7", "n10": "n11", "n11": "n11", "n3": "n4", "n8": "n11", "n13": "n15", "n14": "n15", "n20": ""} {
		got := ids(node)
		if (want == "" && len(got) != 0) || (want != "" && (len(got) != 1 || got[0] != want)) {
			t.Errorf("gates judging %s: %v, want [%s]", node, got, want)
		}
	}
}
