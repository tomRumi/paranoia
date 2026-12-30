package graph

import (
	"encoding/json"
	"os"
	"slices"
	"testing"
)

// PAR-298: which step is asked for the places.
func TestPlacesAreNamedByTheStepBeforeTheFirstWritingOne(t *testing.T) {
	for name, want := range map[string][]string{"software": {"n6"}, "software-full": {"n6"}, "check": {"n3"}} {
		b, err := os.ReadFile("../../seed/graphs/" + name + ".json")
		if err != nil {
			t.Fatal(err)
		}
		g, err := Parse(b)
		if err != nil {
			t.Fatal(err)
		}
		if got := g.PlacesSteps(); !slices.Equal(got, want) {
			t.Errorf("%s: %v, want %v", name, got, want)
		}
	}
	agent := func(id, who, mode, runs string) Node {
		return Node{ID: id, Type: Agent, Cfg: Cfg{Agent: who, Mode: mode, Runs: runs}}
	}
	line := func(nodes ...Node) Graph {
		g := Graph{Schema: 1, Nodes: nodes}
		for i := 1; i < len(nodes); i++ {
			g.Edges = append(g.Edges, Edge{From: nodes[i-1].ID, To: nodes[i].ID, Kind: "next"})
		}
		return g
	}
	start, gate := Node{ID: "t", Type: Trigger}, Node{ID: "gate", Type: Gate}
	for _, c := range []struct {
		name string
		g    Graph
		want []string
	}{
		{"an optional plan, then an optional review: the plan", line(start, agent("po", "po", "ro", ""), Node{ID: "build-stage", Type: Stage, Cfg: Cfg{Key: "build", Kind: "work"}}, agent("plan", "architect", "ro", PerCard), agent("sec", "itsec", "ro", PerCard), gate, agent("build", "engineer", "rw", "")), []string{"plan"}},
		{"a step that always runs hides what stands before it", line(start, agent("plan", "architect", "ro", ""), agent("sec", "itsec", "ro", ""), agent("build", "engineer", "rw", "")), []string{"sec"}},
		{"nothing reads before the writing", line(start, gate, agent("build", "engineer", "rw", "")), nil},
		{"the second writing step asks nobody", line(start, agent("build", "engineer", "rw", ""), agent("read", "qa", "ro", ""), agent("more", "engineer", "rw", "")), nil},
	} {
		b, err := json.Marshal(c.g)
		if err != nil {
			t.Fatal(err)
		}
		g, err := Parse(b)
		if err != nil {
			t.Fatal(err)
		}
		if got := g.PlacesSteps(); !slices.Equal(got, c.want) {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}
