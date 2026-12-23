package graph

import (
	"slices"
	"testing"
)

// Trigger → backlog stage → plan agent → owner gate → build stage → connector.
func widensBase() *Graph {
	gate := Node{ID: "g", Type: Gate}
	gate.Cfg.Gate, gate.Cfg.Name = "owner", "Plan gate"
	stage := func(id, key, name string) Node {
		n := Node{ID: id, Type: Stage}
		n.Cfg.Key, n.Cfg.Name = key, name
		return n
	}
	agent, out := Node{ID: "a", Type: Agent}, Node{ID: "c", Type: Connector}
	agent.Cfg.Name, out.Cfg.Name = "Architect", "Push"
	return &Graph{Schema: 1,
		Nodes: []Node{{ID: "t", Type: Trigger}, stage("s1", "backlog", "Backlog"), agent, gate, stage("s2", "build", "Build"), out},
		Edges: []Edge{{From: "t", To: "s1"}, {From: "s1", To: "a"}, {From: "a", To: "g"}, {From: "g", To: "s2"}, {From: "s2", To: "c"}},
		Moves: map[string][][2]string{"deputy-owner": {{"build", "backlog"}}},
	}
}

func TestWidensSaysWhatTheRoleCouldDoThen(t *testing.T) {
	for name, c := range map[string]struct {
		change func(g *Graph)
		want   []string
	}{
		"the same graph":      {func(*Graph) {}, nil},
		"a tick taken away":   {func(g *Graph) { g.Moves = nil }, nil},
		"another role's tick": {func(g *Graph) { g.Moves["architect"] = [][2]string{{"backlog", "build"}} }, nil},
		"an agent renamed":    {func(g *Graph) { g.Nodes[2].Cfg.Name = "Planner" }, nil},
		"a gate added":        {func(g *Graph) { g.Nodes = append(g.Nodes, Node{ID: "g2", Type: Gate}) }, nil},
		"a new tick": {func(g *Graph) {
			g.Moves["deputy-owner"] = append(g.Moves["deputy-owner"], [2]string{"backlog", "build"})
		}, []string{"the deputy-owner may move a card from Backlog to Build"}},
		"the gate asks nobody":  {func(g *Graph) { g.Nodes[3].Cfg.Gate = "none" }, []string{`your gate "Plan gate" asks nobody`}},
		"the gate to an agent":  {func(g *Graph) { g.Nodes[3].Cfg.Gate = "agent" }, []string{`your gate "Plan gate" is given to an agent`}},
		"the gate node is gone": {func(g *Graph) { g.Nodes = slices.Delete(g.Nodes, 3, 4) }, []string{`your gate "Plan gate" is removed`}},
		"an edge round the gate": {func(g *Graph) { g.Edges = append(g.Edges, Edge{From: "a", To: "s2"}) },
			[]string{`"Build" no longer waits for your gate "Plan gate"`, `"Push" no longer waits for your gate "Plan gate"`}},
		"a new connector before the gate": {func(g *Graph) {
			n := Node{ID: "c2", Type: Connector}
			n.Cfg.Name = "Early push"
			g.Nodes, g.Edges = append(g.Nodes, n), append(g.Edges, Edge{From: "a", To: "c2"})
		}, []string{`"Early push" no longer waits for your gate "Plan gate"`}},
	} {
		next := widensBase()
		c.change(next)
		if got := Widens(parsed(t, widensBase()), parsed(t, next), "deputy-owner"); !slices.Equal(got, c.want) {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
	}
}

// parsed is g as every reader gets a graph: through Parse.
func parsed(t *testing.T, g *Graph) *Graph {
	b, err := g.MarshalIndent()
	if err != nil {
		t.Fatal(err)
	}
	p, err := Parse(b)
	if err != nil {
		t.Fatal(err)
	}
	return p
}
