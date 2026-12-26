package engine

import (
	"os"
	"testing"

	"agent_orchestrator/pkg/graph"
)

// PAR-56: a card without the tester publishes only what the code check has seen; the publish wall does not wait for the left-out test.
func TestWithoutTheTesterThePublishStillWaitsForTheCodeCheck(t *testing.T) {
	b, err := os.ReadFile("../../seed/graphs/software.json")
	if err != nil {
		t.Fatal(err)
	}
	g, err := graph.Parse(b)
	if err != nil {
		t.Fatal(err)
	}
	g.Node("n13").Cfg.Runs = graph.PerCard
	h, err := g.Without([]string{"n13"})
	if err != nil {
		t.Fatal(err)
	}
	said := func(x *graph.Graph) map[string]bool {
		out := map[string]bool{}
		for _, s := range judgingSteps(x) {
			out[s.What+" "+s.Node] = true
		}
		return out
	}
	full, without := said(g), said(h)
	if !full[judgeTested+" n13"] {
		t.Fatalf("the shipped template has no test step before the publish: %v", full)
	}
	delete(full, judgeTested+" n13")
	if len(without) == 0 || len(without) != len(full) {
		t.Fatalf("without the tester: %v, want %v", without, full)
	}
	for k := range full {
		if !without[k] {
			t.Errorf("the publish no longer waits for %s", k)
		}
	}
}
