package graph

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// chain is a graph of the steps given, joined by next edges; more edges come with extra.
func chain(nodes []Node, extra ...Edge) *Graph {
	g := &Graph{Schema: 1, Nodes: nodes}
	for i := 1; i < len(nodes); i++ {
		if nodes[i-1].Type != Condition {
			g.Edges = append(g.Edges, Edge{From: nodes[i-1].ID, To: nodes[i].ID, Kind: Next})
		}
	}
	g.Edges = append(g.Edges, extra...)
	b, err := g.MarshalIndent()
	if err != nil {
		panic(err)
	}
	p, err := Parse(b) // Parse builds the index Node reads
	if err != nil {
		panic(err)
	}
	return p
}

func step(id, typ string, cfg Cfg) Node { return Node{ID: id, Type: typ, Cfg: cfg} }

// The words a step is told are what its first reader acts on, wherever that reader stands behind it.
func TestTheWordsAStepIsToldSuitItsFirstReader(t *testing.T) {
	tester := step("t", Agent, Cfg{})
	cond := func(id string, words ...string) Node {
		return step(id, Condition, Cfg{On: "verdict", Values: words})
	}
	owner := step("o", Gate, Cfg{Gate: "owner"})
	cases := []struct {
		name string
		g    *Graph
		want string
	}{
		{"an owner gate between", chain([]Node{tester, owner, cond("c", "pass", "bug")}), "pass,bug"},
		{"a connector between", chain([]Node{tester, step("x", Connector, Cfg{}), cond("c", "pass", "bug")}), "pass,bug"},
		{"an agent gate that reads the run stands first", chain([]Node{tester, step("g", Gate, Cfg{Gate: "agent", Consumes: "t"}), cond("c", "done", "redo")}), strings.Join(GateWords, ",")},
		{"the condition stands before the gate that reads the run", chain([]Node{tester, cond("c", "approve", "bug")}, Edge{From: "c", To: "g", Kind: "approve"}), "approve,bug"},
		{"of two conditions the first one reads", chain([]Node{tester, cond("c", "pass", "bug"), cond("d", "pass", "minor")}, Edge{From: "c", To: "d", Kind: "pass"}), "pass,bug"},
		{"another agent between", chain([]Node{tester, step("u", Agent, Cfg{}), cond("c", "pass", "bug")}), ""},
		{"a review with a run of its own between", chain([]Node{tester, step("g", Gate, Cfg{Gate: "agent"}), cond("c", "pass", "bug")}), ""},
	}
	for _, c := range cases {
		if got := strings.Join(c.g.VerdictsAfter("t"), ","); got != c.want {
			t.Errorf("%s: told %q, want %q", c.name, got, c.want)
		}
	}
}

// renamed is software.json with one step under another id, wherever it is named.
func renamed(t *testing.T, from, to string) *Graph {
	t.Helper()
	quoted := func(s string) string { b, _ := json.Marshal(s); return string(b) }
	g, err := Parse([]byte(strings.ReplaceAll(string(load(t, "software.json")), quoted(from), quoted(to))))
	if err != nil {
		t.Fatal(err)
	}
	return g
}

// findings returns what Check says about one step.
func findings(g *Graph, id, words string) (out []Finding) {
	for _, f := range Check(g, cat) {
		if f.Node == id && strings.Contains(f.Text, words) {
			out = append(out, f)
		}
	}
	return out
}

func TestAStepIdHoldsSmallLettersDigitsAndHyphens(t *testing.T) {
	for _, id := range []string{"n%", "n_3", "n:3", "N 3", "../n3", ""} {
		f := findings(renamed(t, "n3", id), id, "step id")
		if len(f) != 1 || !f[0].Retired {
			t.Errorf("%q: %v, want one finding that a stored version may carry", id, f)
		}
	}
	if errs := Validate(renamed(t, "n3", "n3-b"), cat); len(errs) != 0 {
		t.Errorf("n3-b: %v", errs)
	}
}

// edit rewires software.json: cut the next edge of each node in cut, then add the nodes and edges.
func edit(t *testing.T, cut []string, nodes []Node, edges ...Edge) *Graph {
	t.Helper()
	g := parse(t, "software.json")
	g.Edges = slices.DeleteFunc(g.Edges, func(e Edge) bool { return e.Kind == Next && slices.Contains(cut, e.From) })
	g.Nodes, g.Edges = append(g.Nodes, nodes...), append(g.Edges, edges...)
	b, err := g.MarshalIndent()
	if err != nil {
		t.Fatal(err)
	}
	if g, err = Parse(b); err != nil {
		t.Fatal(err)
	}
	return g
}

func next(from, to string) Edge { return Edge{From: from, To: to, Kind: Next} }

func TestAConditionNeedsARunOnEveryWayIn(t *testing.T) {
	const words = "no step that runs an agent"
	two := func(on string) Node { return step("c2", Condition, Cfg{On: on, Values: []string{"pass", "bug"}}) }
	afterStage := edit(t, []string{"n12"}, []Node{two("verdict")}, next("n12", "c2"), Edge{From: "c2", To: "n13", Kind: "pass"}, Edge{From: "c2", To: "n6", Kind: "bug", Loop: true})
	if f := findings(afterStage, "c2", words); len(f) != 1 || !f[0].Retired || !strings.HasPrefix(f[0].Text, `"c2": a way leads from the stage "QA" `) {
		t.Errorf("a condition right after a stage, named by its id when it has no title: %v", f)
	}
	afterStage.Node("c2").Cfg.Name, afterStage.Node("n12").Cfg.Name = "Early", ""
	if f := findings(afterStage, "c2", words); len(f) != 1 || !strings.HasPrefix(f[0].Text, `"Early": a way leads from the stage "n12" `) {
		t.Errorf("titles, the id for a stage without one: %v", f)
	}
	start := edit(t, nil, []Node{two("verdict")})
	for i, e := range start.Edges {
		if start.Node(e.From).Type == Trigger {
			start.Edges[i].To = "c2"
			start.Edges = append(start.Edges, Edge{From: "c2", To: e.To, Kind: "pass"}, Edge{From: "c2", To: e.To, Kind: "bug"})
			break
		}
	}
	if f := findings(start, "c2", words); len(f) != 1 || !strings.Contains(f[0].Text, "a way leads from the start ") {
		t.Errorf("a condition right after the start: %v", f)
	}
	// n14 has its tester, and a second way in that comes straight from the stage
	secondWay := edit(t, []string{"n12"}, []Node{two("verdict")}, next("n12", "c2"), Edge{From: "c2", To: "n13", Kind: "pass"}, Edge{From: "c2", To: "n14", Kind: "bug"})
	if f := findings(secondWay, "n14", words); len(f) != 1 {
		t.Errorf("a second way in without an agent step: %v", f)
	}
	accepted := map[string]*Graph{
		"behind an owner gate": edit(t, []string{"n13"}, []Node{step("o", Gate, Cfg{Name: "Look", Gate: "owner", Approver: "owner"})}, next("n13", "o"), next("o", "n14"), Edge{From: "o", To: "n6", Kind: Back}),
		"two in a row":         edit(t, []string{"n13"}, []Node{two("verdict")}, next("n13", "c2"), Edge{From: "c2", To: "n14", Kind: "pass"}, Edge{From: "c2", To: "n6", Kind: "bug", Loop: true}),
	}
	files, _ := filepath.Glob(filepath.Join("..", "..", "seed", "graphs", "*.json"))
	for _, f := range files {
		accepted[filepath.Base(f)] = parse(t, filepath.Base(f))
	}
	for name, g := range accepted {
		for _, f := range Check(g, cat) {
			if strings.Contains(f.Text, words) || strings.Contains(f.Text, "step id") {
				t.Errorf("%s: %s", name, f.Text)
			}
		}
	}
}

// A word a run cannot submit is refused at any condition that reads it; behind an owner gate that is new, so a stored version may carry it.
func TestAWordNoRunCanSubmitIsRefusedBehindAGateToo(t *testing.T) {
	g := edit(t, []string{"n13"}, []Node{step("o", Gate, Cfg{Name: "Look", Gate: "owner", Approver: "owner"})}, next("n13", "o"), next("o", "n14"), Edge{From: "o", To: "n6", Kind: Back})
	for _, direct := range []bool{false, true} {
		if direct {
			g = parse(t, "software.json")
		}
		g.Node("n14").Cfg.Values[1] = CouldNotFinish
		f := findings(g, "n14", "reserved")
		if len(f) != 1 || f[0].Retired == direct {
			t.Errorf("direct=%v: %s", direct, fmt.Sprint(f))
		}
	}
}
