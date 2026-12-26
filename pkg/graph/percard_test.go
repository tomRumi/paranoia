package graph

import (
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"
)

// marked is a shipped template with a designer (writes) before Propose and ITSEC after the test, and every step but Implement and the code check decided per card.
func marked(t *testing.T, file string, edit func(*Graph)) *Graph {
	t.Helper()
	b, err := os.ReadFile("../../seed/graphs/" + file + ".json")
	if err != nil {
		t.Fatal(err)
	}
	g, err := Parse(b)
	if err != nil {
		t.Fatal(err)
	}
	insert := func(before string, n Node) {
		for i := range g.Edges {
			if g.Edges[i].To == before && !g.Edges[i].Counted() {
				g.Edges[i].To = n.ID
			}
		}
		g.Nodes, g.byID[n.ID] = append(g.Nodes, n), len(g.Nodes)
		g.Edges = append(g.Edges, Edge{From: n.ID, To: before, Kind: Next})
	}
	insert("n6", Node{ID: "d1", Type: Agent, Cfg: Cfg{Name: "Design", Agent: "designer", Mode: "rw"}})
	insert("n15", Node{ID: "s1", Type: Agent, Cfg: Cfg{Name: "ITSEC", Agent: "itsec", Mode: "ro"}})
	// ITSEC's result is read, as the tester's is
	for i := range g.Edges {
		if g.Edges[i].From == "s1" {
			g.Edges[i].To = "c1"
		}
	}
	g.Nodes, g.byID["c1"] = append(g.Nodes, Node{ID: "c1", Type: Condition, Cfg: Cfg{Name: "ITSEC result", On: "verdict", Values: []string{"pass", "bug"}}}), len(g.Nodes)
	g.Edges = append(g.Edges, Edge{From: "c1", To: "n15", Kind: "pass"}, Edge{From: "c1", To: "n8", Kind: "bug", Loop: true})
	for _, id := range []string{"n3", "d1", "n6", "n13", "s1"} {
		g.Node(id).Cfg.Runs = PerCard
	}
	g.Node("n4").Cfg.GoesWithStep = true
	if edit != nil {
		edit(g)
	}
	b, err = json.Marshal(g)
	if err != nil {
		t.Fatal(err)
	}
	out, err := Parse(b)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func way(g *Graph) string {
	var out []string
	for id := g.Trigger().ID; id != ""; {
		n := g.Node(id)
		if n.Type == Agent || n.Type == Gate {
			out = append(out, id)
		}
		next, ok := g.NextOf(id)
		if !ok {
			e, _ := g.EdgeOf(id, "pass")
			next = e.To
		}
		id = next
	}
	return strings.Join(out, " ")
}

func TestPerCardWithout(t *testing.T) {
	for _, file := range []string{"software", "software-full"} {
		g := marked(t, file, nil)
		if errs := Validate(g, Catalog{}); len(errs) > 0 {
			t.Fatalf("%s: %v", file, errs)
		}
		steps := g.PerCardSteps()
		for mask := 0; mask < 1<<len(steps); mask++ {
			var off []string
			for i, s := range steps {
				if mask&(1<<i) != 0 {
					off = append(off, s.ID)
				}
			}
			if p := g.ChoiceProblem(off); p != "" {
				t.Errorf("%s %v: %s", file, off, p)
			}
		}
		h, err := g.Without([]string{"n3", "d1", "n6", "n13", "s1"})
		if err != nil {
			t.Fatal(err)
		}
		if got := way(h); got != "n8 n10 n11 n15 n20" {
			t.Errorf("%s: only engineer and code check: %s", file, got)
		}
		for _, ev := range h.Node("n15").Cfg.Evidence {
			if ev.MadeBy == "n13" {
				t.Errorf("%s: the Publish gate still asks the left-out tester's report", file)
			}
		}
		if len(h.Stages()) != len(g.Stages()) {
			t.Errorf("%s: a stage is gone", file)
		}
		if same, _ := g.Without(nil); same != g {
			t.Error("nothing left out must be the same graph")
		}
	}
}

// A way back to a left-out step leads to the next kept one, or to the Backlog when nobody there could act on it.
func TestPerCardSendBack(t *testing.T) {
	g := marked(t, "software", func(g *Graph) {
		g.Node("n8").Cfg.Runs = PerCard
		g.Node("n4").Cfg.GoesWithStep = false
	})
	back := func(h *Graph, from, kind string) string {
		e, ok := h.EdgeOf(from, kind)
		if !ok {
			t.Fatalf("no %s edge of %s", kind, from)
		}
		return e.To
	}
	h, err := g.Without([]string{"n3"})
	if err != nil {
		t.Fatal(err)
	}
	if to := back(h, "n4", Back); to != ToBacklog {
		t.Errorf("architect left out, the Refinement gate sends back to %s", to)
	}
	h, _ = g.Without([]string{"n6"})
	if back(h, "n11", Back) != "n8" {
		t.Error("an untouched way back changed")
	}
	// Implement left out, the designer writes: nobody between the CI wait and any judge can act
	h, err = g.Without([]string{"n8"})
	if err != nil {
		t.Fatal(err)
	}
	for _, x := range [][2]string{{"n22", Back}, {"n11", Back}, {"n15", Back}, {"n14", "bug"}, {"n16", Back}} {
		if to := back(h, x[0], x[1]); to != ToBacklog {
			t.Errorf("%s %s leads to %s, want the Backlog", x[0], x[1], to)
		}
	}
}

func TestPerCardSaveRefusals(t *testing.T) {
	for name, x := range map[string]struct {
		edit func(*Graph)
		want string
	}{
		"code check":   {func(g *Graph) { g.Node("n10").Cfg.Runs = PerCard }, "without a check"},
		"publish gate": {func(g *Graph) { g.Node("n15").Cfg.GoesWithStep = true }, "never passed over"},
		"gate apart":   {func(g *Graph) { g.Node("n3").Cfg.Runs = "" }, "directly after"},
		"made by none": {func(g *Graph) { g.Node("n7").Cfg.Evidence[0].MadeBy = "nope" }, "no agent step"},
		"unnamed": {func(g *Graph) {
			for i := range g.Node("n15").Cfg.Evidence {
				g.Node("n15").Cfg.Evidence[i].MadeBy = ""
			}
		}, "Made by"},
		"word": {func(g *Graph) { g.Node("n3").Cfg.Runs = "sometimes" }, "only an agent step"},
	} {
		errs := Validate(marked(t, "software", x.edit), Catalog{})
		if !slices.ContainsFunc(errs, func(s string) bool { return strings.Contains(s, x.want) }) {
			t.Errorf("%s: want %q in %v", name, x.want, errs)
		}
	}
	// the choice: no writer left before the publish
	g := marked(t, "software", func(g *Graph) { g.Node("n8").Cfg.Runs = PerCard })
	if p := g.ChoiceProblem([]string{"n8", "d1"}); !strings.Contains(p, "no step is left that writes") {
		t.Errorf("no writer: %q", p)
	}
}

func TestPerCardLeftOut(t *testing.T) {
	g := marked(t, "software", func(g *Graph) { g.Node("s1").Cfg.NeededWhen = "logins" })
	c := &Choice{Off: []string{"s1", "n3", "gone", "n8"}, When: map[string]string{"s1": "logins"}}
	if got := g.LeftOut(c); !slices.Equal(got, []string{"n3", "s1"}) {
		t.Errorf("left out %v", got)
	}
	c.When["s1"] = "payment"
	if got := g.LeftOut(c); !slices.Equal(got, []string{"n3"}) {
		t.Errorf("changed words count as on: %v", got)
	}
}

func TestPerCardWidens(t *testing.T) {
	plain := marked(t, "software", func(g *Graph) {
		for i := range g.Nodes {
			g.Nodes[i].Cfg.Runs, g.Nodes[i].Cfg.GoesWithStep = "", false
		}
	})
	g := marked(t, "software", func(g *Graph) { g.Node("s1").Cfg.NeededWhen = "logins" })
	out := strings.Join(Widens(plain, g, "deputy-owner"), "\n")
	for _, want := range []string{`"ITSEC" may be left out`, "passed over when the step before it"} {
		if !strings.Contains(out, want) {
			t.Errorf("want %q in %q", want, out)
		}
	}
	less := marked(t, "software", nil)
	if out := Widens(g, less, "x"); len(out) != 1 || !strings.Contains(out[0], "changed or removed") {
		t.Errorf("needed when removed: %v", out)
	}
	if out := Widens(g, plain, "x"); len(out) != 0 {
		t.Errorf("narrowing widens nothing: %v", out)
	}
}

// A condition with two sources may not start to read a third step when one of them is left out.
func TestPerCardConditionReadsNoOtherStep(t *testing.T) {
	g, err := Parse([]byte(`{"schema":1,"nodes":[
	  {"id":"a","type":"agent","cfg":{"name":"Build it","agent":"engineer","mode":"ro"}},
	  {"id":"t","type":"agent","cfg":{"name":"Test","agent":"tester","mode":"ro","runs":"per_card"}},
	  {"id":"x","type":"agent","cfg":{"name":"Look","agent":"reviewer","mode":"ro"}},
	  {"id":"c","type":"condition","cfg":{"name":"Result","on":"verdict","values":["pass"]}},
	  {"id":"d","type":"stage","cfg":{"key":"done","name":"Done","kind":"done"}}],
	 "edges":[{"from":"a","to":"t","kind":"next"},{"from":"t","to":"c","kind":"next"},{"from":"x","to":"c","kind":"next"},{"from":"c","to":"d","kind":"pass"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := g.Without([]string{"t"}); err == nil || !strings.Contains(err.Error(), "Result would read another result") {
		t.Errorf("got %v", err)
	}
}
