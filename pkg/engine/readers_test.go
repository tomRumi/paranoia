package engine

import (
	"fmt"
	"testing"

	"agent_orchestrator/pkg/graph"
	"agent_orchestrator/pkg/store/dbtest"
)

// line is a graph of the nodes given, each joined to the next by a next edge; a condition goes on by its first word.
func line(t *testing.T, nodes ...graph.Node) *graph.Graph {
	t.Helper()
	g := &graph.Graph{Schema: 1, Nodes: nodes}
	for i := 1; i < len(nodes); i++ {
		kind := graph.Next
		if nodes[i-1].Type == graph.Condition {
			kind = nodes[i-1].Cfg.Values[0]
		}
		g.Edges = append(g.Edges, graph.Edge{From: nodes[i-1].ID, To: nodes[i].ID, Kind: kind})
	}
	b, err := g.MarshalIndent()
	if err != nil {
		t.Fatal(err)
	}
	if g, err = graph.Parse(b); err != nil {
		t.Fatal(err)
	}
	return g
}

var (
	tester    = graph.Node{ID: "t", Type: graph.Agent, Cfg: graph.Cfg{Mode: "ro"}}
	writer    = graph.Node{ID: "w", Type: graph.Agent, Cfg: graph.Cfg{Mode: "rw"}}
	ownerGate = graph.Node{ID: "o", Type: graph.Gate, Cfg: graph.Cfg{Gate: "owner"}}
	reader    = graph.Node{ID: "g", Type: graph.Gate, Cfg: graph.Cfg{Gate: "agent", Consumes: "t"}}
	publisher = graph.Node{ID: "p", Type: graph.Connector, Cfg: graph.Cfg{Action: "publish"}}
)

func cond(id string, words ...string) graph.Node {
	return graph.Node{ID: id, Type: graph.Condition, Cfg: graph.Cfg{On: "verdict", Values: words}}
}

func TestAConditionJudgesTheStepItReads(t *testing.T) {
	dbtest.Parallel(t)
	for name, c := range map[string]struct {
		g    *graph.Graph
		want string
	}{
		"straight":                    {line(t, writer, tester, cond("c", "pass"), publisher), "[tested t]"},
		"an owner gate between":       {line(t, writer, tester, ownerGate, cond("c", "pass"), publisher), "[tested t]"},
		"the gate that reads the run": {line(t, writer, tester, reader, cond("c", "done"), publisher), "[checked t]"},
		"two conditions":              {line(t, writer, tester, cond("c", "pass"), cond("d", "minor"), publisher), "[tested t]"},
		"a step that writes":          {line(t, writer, ownerGate, cond("c", "pass"), publisher), "[]"},
	} {
		var got []string
		for _, s := range judgingSteps(c.g) {
			got = append(got, s.What+" "+s.Node)
		}
		if fmt.Sprint(got) != c.want {
			t.Errorf("%s: %v, want %s", name, got, c.want)
		}
		// what a pass of each condition notes: the second of two notes nothing again
		if d := c.g.Node("d"); d != nil && len(judgedBy(c.g, d)) != 0 {
			t.Errorf("%s: the second condition notes %v", name, judgedBy(c.g, d))
		}
	}
}

func TestTheLiveCheckIsFoundBehindAGate(t *testing.T) {
	dbtest.Parallel(t)
	for name, g := range map[string]*graph.Graph{
		"straight":              line(t, publisher, tester, cond("c", "pass")),
		"an owner gate between": line(t, publisher, tester, ownerGate, cond("c", "pass")),
	} {
		if p, live := publishBefore(g, g.Node("c")); p == nil || p.ID != "p" || live.ID != "t" {
			t.Errorf("%s: publish %v, live check %v", name, p, live)
		}
	}
	other := line(t, publisher, tester, writer, cond("c", "pass"))
	if p, _ := publishBefore(other, other.Node("c")); p != nil {
		t.Errorf("another step's run stands between: publish %v", p)
	}
}
