package graph

// A Checks step (PAR-293) holds several reading agent steps, its checks, that look at the card at the same time. A policy edge from the step ties each check to it; a check has no
// other edge and is never where a card stands.

import (
	"fmt"
	"slices"
)

// Checks is the node type of a step with several checks.
const Checks = "checks"

// Holds says the card passes this node only with a verdict: a gate that asks somebody, or a Checks step.
func (n *Node) Holds() bool { return n.Type == Checks || n.Type == Gate && n.Cfg.Gate != "none" }

// ChecksOf are the checks of the Checks step id, in graph order; nil when id is no such step.
func (g *Graph) ChecksOf(id string) []*Node {
	if n := g.Node(id); n == nil || n.Type != Checks {
		return nil
	}
	var out []*Node
	for i := range g.Nodes {
		m := &g.Nodes[i]
		if m.Type == Agent && slices.ContainsFunc(g.Edges, func(e Edge) bool { return e.From == id && e.To == m.ID && e.Kind == Policy }) {
			out = append(out, m)
		}
	}
	return out
}

// ChecksStepOf is the Checks step the node id is a check of, or nil.
func (g *Graph) ChecksStepOf(id string) *Node {
	if n := g.Node(id); n == nil || n.Type != Agent {
		return nil
	}
	for _, e := range g.Edges {
		if e.To == id && e.Kind == Policy {
			if s := g.Node(e.From); s != nil && s.Type == Checks {
				return s
			}
		}
	}
	return nil
}

// checkChecks is the rules of the Checks steps and their checks.
func checkChecks(g *Graph, cat Catalog, errs *[]Finding) {
	bad := func(node, f string, a ...any) { *errs = append(*errs, Finding{Node: node, Text: fmt.Sprintf(f, a...)}) }
	tied := map[string]int{}
	for i := range g.Nodes {
		n := &g.Nodes[i]
		if n.Type != Checks {
			continue
		}
		name := stepName(n)
		list := g.ChecksOf(n.ID)
		for _, e := range g.Edges {
			if e.From == n.ID && e.Kind == Policy {
				if m := g.Node(e.To); m == nil || m.Type != Agent {
					bad(n.ID, "%s: a Checks step holds agent steps only", name)
				}
			}
		}
		// a card with a step left out may keep one check, which then runs alone
		if len(list) < 2 && !cat.shapeOnly {
			bad(n.ID, "%s: a Checks step needs at least two checks, has %d", name, len(list))
		}
		backs := 0
		for _, e := range g.Out(n.ID) {
			if e.Kind == Back {
				backs++
			}
		}
		if backs != 1 {
			bad(n.ID, "%s: a Checks step needs exactly one back edge, for the work a check finds a fault in, has %d", name, backs)
		}
		if len(n.Cfg.Evidence) == 0 && !cat.shapeOnly {
			bad(n.ID, "%s: a Checks step must list evidence (R12)", name)
		}
		for _, ev := range n.Cfg.Evidence {
			if f, ok := kindFinding(n.ID, ev.Kind); ok {
				*errs = append(*errs, f)
			}
			if !slices.ContainsFunc(list, func(c *Node) bool { return c.ID == ev.MadeBy }) {
				bad(n.ID, "%s: say which of its checks makes %q (Made by)", name, ev.Label)
			}
		}
		agents := map[string]string{}
		for _, c := range list {
			tied[c.ID]++
			if tied[c.ID] == 2 {
				bad(c.ID, "%s: a check belongs to one Checks step only", stepName(c))
			}
			if c.Cfg.Mode == "rw" {
				bad(c.ID, "%s may change the project's files. A check only reads: steps that write at the same time would overwrite each other.", stepName(c))
			}
			if first, ok := agents[c.Cfg.Agent]; ok {
				bad(c.ID, "%s and %s have the same agent (%s): each check of a step needs its own", first, stepName(c), c.Cfg.Agent)
			}
			agents[c.Cfg.Agent] = stepName(c)
			if slices.ContainsFunc(g.Edges, func(e Edge) bool {
				return e.From == c.ID || e.To == c.ID && !(e.Kind == Policy && g.Node(e.From).Type == Checks)
			}) {
				bad(c.ID, "%s: a check has no connection besides the one to its Checks step", stepName(c))
			}
			if slices.ContainsFunc(g.Nodes, func(o Node) bool { return o.Type == Gate && o.Cfg.Consumes == c.ID }) {
				bad(c.ID, "%s: a gate cannot read a check; the Checks step decides", stepName(c))
			}
			ends := map[string]bool{n.ID: true}
			for _, w := range g.Nodes {
				if w.Type == Agent && w.Cfg.Mode == "rw" && w.Cfg.Agent == c.Cfg.Agent && w.ID != c.ID && g.reaches(w.ID, ends) {
					bad(c.ID, "%s: its agent %s has a writing step (%s) on the way to %s; who built the change cannot check it", stepName(c), c.Cfg.Agent, stepName(&w), name)
				}
			}
		}
	}
}
