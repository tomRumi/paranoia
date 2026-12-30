package graph

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

// checksGraph is the software template with the code check and its gate replaced by a Checks step: a code check and a security check.
func checksGraph(t *testing.T, edit func(*Graph)) *Graph {
	t.Helper()
	g := parse(t, "software.json")
	g.Nodes = slices.DeleteFunc(g.Nodes, func(n Node) bool { return n.ID == "n10" || n.ID == "n11" })
	g.Edges = slices.DeleteFunc(g.Edges, func(e Edge) bool { return e.From == "n10" || e.From == "n11" })
	for i := range g.Edges {
		if g.Edges[i].To == "n10" {
			g.Edges[i].To = "ks"
		}
	}
	g.Nodes = append(g.Nodes,
		Node{ID: "ks", Type: Checks, Cfg: Cfg{Name: "Checks", Evidence: EvidenceList{
			{Kind: "diff", Label: "Diff", Required: true, MadeBy: "k1"},
			{Kind: "report", Label: "Security report", Required: true, MadeBy: "k2"}}}},
		Node{ID: "k1", Type: Agent, Cfg: Cfg{Name: "Code check", Agent: "reviewer", Mode: "ro"}},
		Node{ID: "k2", Type: Agent, Cfg: Cfg{Name: "Security check", Agent: "itsec", Mode: "ro"}})
	g.Edges = append(g.Edges, Edge{From: "ks", To: "k1", Kind: Policy}, Edge{From: "ks", To: "k2", Kind: Policy},
		Edge{From: "ks", To: "n12", Kind: Next}, Edge{From: "ks", To: "n8", Kind: Back})
	g.byID = map[string]int{}
	for i, n := range g.Nodes {
		g.byID[n.ID] = i
	}
	if edit != nil {
		edit(g)
	}
	b, err := json.Marshal(g)
	if err != nil {
		t.Fatal(err)
	}
	out, err := Parse(b)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestChecksStepIsAWorkflow(t *testing.T) {
	g := checksGraph(t, nil)
	if errs := Validate(g, cat); len(errs) > 0 {
		t.Fatal(errs)
	}
	if got := g.StageOf("k2"); got != "build" {
		t.Errorf("a check stands in stage %q", got)
	}
	if w := g.VerdictsAfter("k1"); !slices.Equal(w, GateWords) {
		t.Errorf("words of a check: %v", w)
	}
	for _, from := range []string{"n8", "k1"} {
		if js := g.GatesJudging(from); len(js) != 1 || js[0].ID != "ks" {
			t.Errorf("%s is judged by %v", from, js)
		}
	}
	if !slices.Contains(g.GatesFrom("n8"), "ks") || !g.ExpectsChange() {
		t.Errorf("the Checks step does not count as a gate: %v", g.GatesFrom("n8"))
	}
	if id, ok := g.OwnerGateAfter("k2", "escalate"); !ok || id != "ks" {
		t.Errorf("escalate of a check: %q %v", id, ok)
	}
}

func TestChecksStepRules(t *testing.T) {
	for name, c := range map[string]struct {
		edit func(*Graph)
		want string
	}{
		"one check": {func(g *Graph) {
			g.Edges = slices.DeleteFunc(g.Edges, func(e Edge) bool { return e.To == "k2" })
			g.Nodes = slices.DeleteFunc(g.Nodes, func(n Node) bool { return n.ID == "k2" })
		}, "at least two checks"},
		"a writing check":    {func(g *Graph) { g.Node("k2").Cfg.Mode = "rw" }, "Security check may change the project's files. A check only reads: steps that write at the same time would overwrite each other."},
		"one agent twice":    {func(g *Graph) { g.Node("k2").Cfg.Agent = "reviewer" }, "have the same agent"},
		"the builder":        {func(g *Graph) { g.Node("k2").Cfg.Agent = "engineer" }, "who built the change cannot check it"},
		"an edge of its own": {func(g *Graph) { g.Edges = append(g.Edges, Edge{From: "k2", To: "n12", Kind: Next}) }, "no connection besides"},
		"no back edge": {func(g *Graph) {
			g.Edges = slices.DeleteFunc(g.Edges, func(e Edge) bool { return e.From == "ks" && e.Kind == Back })
		}, "exactly one back edge"},
		"entry of no check": {func(g *Graph) { g.Node("ks").Cfg.Evidence[0].MadeBy = "n8" }, "which of its checks makes"},
		"no evidence":       {func(g *Graph) { g.Node("ks").Cfg.Evidence = nil }, "must list evidence"},
		"read by a gate": {func(g *Graph) {
			g.Node("n15").Cfg = Cfg{Name: "Gate", Gate: "agent", Approver: "reviewer", Consumes: "k1", Evidence: g.Node("n15").Cfg.Evidence}
		}, "a gate cannot read a check"},
		"a role jumps the step": {func(g *Graph) {
			g.Moves["deputy-owner"] = append(g.Moves["deputy-owner"], [2]string{"build", "done"}, [2]string{"refinement", "qa"})
		}, "past the gate ks"},
	} {
		errs := strings.Join(Validate(checksGraph(t, c.edit), cat), "\n")
		if !strings.Contains(errs, c.want) {
			t.Errorf("%s: want %q, got %q", name, c.want, errs)
		}
	}
}

func TestChecksLeftOutPerCard(t *testing.T) {
	g := checksGraph(t, func(g *Graph) { g.Node("k1").Cfg.Runs, g.Node("k2").Cfg.Runs = PerCard, PerCard })
	// both left out: nothing would check the Implement step, so the workflow is refused
	if errs := strings.Join(Validate(g, cat), "\n"); !strings.Contains(errs, "without a check by another agent") {
		t.Error(errs)
	}
	g = checksGraph(t, func(g *Graph) { g.Node("k2").Cfg.Runs = PerCard })
	if errs := Validate(g, cat); len(errs) > 0 {
		t.Fatal(errs)
	}
	h, err := g.Without([]string{"k2"})
	if err != nil {
		t.Fatal(err)
	}
	if list := h.ChecksOf("ks"); len(list) != 1 || list[0].ID != "k1" || h.Node("k2") != nil || len(h.Node("ks").Cfg.Evidence) != 1 {
		t.Errorf("one check left: %v %v", list, h.Node("ks").Cfg.Evidence)
	}
	all, err := g.Without([]string{"k1", "k2"})
	if err != nil {
		t.Fatal(err)
	}
	if to, _ := all.NextOf("n22"); all.Node("ks") != nil || to != "n12" || all.Node("n12") == nil {
		t.Errorf("no check left: step %v, after CI %q", all.Node("ks"), to)
	}
}
