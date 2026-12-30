package graph

import (
	"cmp"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strings"
)

// MakesRun says whether a card that stands at this node starts a run: an agent step, or an agent gate with a review run of its own.
func (n *Node) MakesRun() bool {
	return n.Type == Agent || n.Type == Gate && n.Cfg.Gate == "agent" && n.Cfg.Consumes == ""
}

// title is what the designer shows for a node; its id when it has no name.
func (n *Node) title() string { return cmp.Or(n.Cfg.Name, n.ID) }

// Producers walks back from a node to the nearest steps that make a run, over the steps that make none: these are whose result a condition reads. bare is the stage or start a way in meets
// before any run ("" none); the walk goes on past a stage, as the card did.
func (g *Graph) Producers(id string) (steps []string, bare string) {
	seen := map[string]bool{id: true}
	for todo := []string{id}; len(todo) > 0; todo = todo[1:] {
		for _, e := range g.Edges {
			if e.To != todo[0] || e.Kind == Policy || seen[e.From] {
				continue
			}
			seen[e.From] = true
			n := g.Node(e.From)
			switch {
			case n == nil:
				continue
			case n.MakesRun():
				steps = append(steps, n.ID)
				continue
			case n.Type == Checks: // the checks' results are decided at their step: no condition reads through it
				bare = n.ID
				continue
			case (n.Type == Stage || n.Type == Trigger) && bare == "":
				bare = n.ID
			}
			todo = append(todo, n.ID)
		}
	}
	return steps, bare
}

// VerdictReaders are the verdict conditions that read the verdict of a run at this step first. A further condition only gets what the first one let through, and an agent's gate that
// consumes the run reads it before anything behind that gate.
func (g *Graph) VerdictReaders(id string) []*Node {
	var out []*Node
	seen := map[string]bool{}
	for todo := []string{id}; len(todo) > 0; todo = todo[1:] {
		for _, e := range g.Out(todo[0]) {
			n := g.Node(e.To)
			if n == nil || seen[n.ID] {
				continue
			}
			seen[n.ID] = true
			switch {
			case n.Type == Condition && n.Cfg.On == "verdict":
				out = append(out, n)
			case n.MakesRun(), n.Type == Gate && n.Cfg.Gate == "agent" && n.Cfg.Consumes == id:
			default:
				todo = append(todo, n.ID)
			}
		}
	}
	return out
}

var stepID = regexp.MustCompile(`^[a-z0-9-]+$`)

// withProducerRules adds the rules about ids and about whose result a condition reads. The newer ones are Retired: a version saved before them runs on, a new save is refused.
func withProducerRules(g *Graph, errs []Finding) []Finding {
	bad := func(node string, retired bool, f string, a ...any) {
		x := Finding{Node: node, Retired: retired, Text: fmt.Sprintf(f, a...)}
		if !slices.Contains(errs, x) {
			errs = append(errs, x)
		}
	}
	for _, n := range g.Nodes {
		if !stepID.MatchString(n.ID) {
			bad(n.ID, true, "%q: a step id may hold only small letters, digits and hyphens; remove the step and add it again to give it a new one", n.ID)
		}
		if n.Type == Condition {
			if _, bare := g.Producers(n.ID); bare != "" {
				from := g.Node(bare)
				if from.Type == Checks {
					bad(n.ID, false, "%q: a way leads from the Checks step %q to this condition, and a condition cannot read what checks said", n.title(), from.title())
					continue
				}
				bad(n.ID, true, "%q: a way leads from the %s %q to this condition with no step that runs an agent on it, so there is no result to read there", n.title(), map[string]string{Stage: "stage", Trigger: "start"}[from.Type], from.title())
			}
		}
		if !n.MakesRun() {
			continue
		}
		for _, c := range g.VerdictReaders(n.ID) {
			retired := !(n.Type == Agent && slices.ContainsFunc(g.Out(n.ID), func(e Edge) bool { return e.To == c.ID })) // only the step right behind an agent was checked before
			for _, v := range c.Cfg.Values {
				switch {
				case v == "":
					bad(c.ID, retired, "%s: a verdict word is empty, so no run can submit it", c.ID)
				case v != strings.TrimSpace(v):
					bad(c.ID, retired, "%s: the verdict word %q has spaces around it, so no run would submit it exactly", c.ID, v)
				case v == CouldNotFinish:
					bad(c.ID, retired, "%s: %s is reserved: the engine ends the run on it before any condition reads the verdict", c.ID, v)
				}
			}
		}
	}
	sort.SliceStable(errs, func(i, j int) bool { return errs[i].Text < errs[j].Text })
	return errs
}
