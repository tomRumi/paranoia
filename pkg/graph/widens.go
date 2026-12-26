package graph

import (
	"fmt"
	"slices"
)

// Widens says in words what next lets role do that g does not: each move target the role's row gains, and each owner gate of g that next removes, gives to somebody else or no longer
// keeps in front of what it stood before. nil: next gives the role nothing more. g nil is the empty workflow.
func Widens(g, next *Graph, role string) []string {
	if g == nil {
		g = &Graph{}
	}
	var out []string
	title := func(k string) string {
		if s, ok := next.StageByKey(k); ok {
			return s.Name
		}
		return k
	}
	for _, m := range next.Moves[role] {
		if !slices.Contains(g.Moves[role], m) {
			out = append(out, fmt.Sprintf("the %s may move a card from %s to %s", role, title(m[0]), title(m[1])))
		}
	}
	out = append(out, widensPerCard(g, next)...)
	for _, n := range g.Nodes {
		if n.Type != Gate || n.Cfg.Gate != "owner" {
			continue
		}
		name := n.Cfg.Name
		if name == "" {
			name = n.ID
		}
		m := next.Node(n.ID)
		switch {
		case m == nil || m.Type != Gate:
			out = append(out, fmt.Sprintf("your gate %q is removed", name))
		case m.Cfg.Gate == "none":
			out = append(out, fmt.Sprintf("your gate %q asks nobody", name))
		case m.Cfg.Gate != "owner":
			out = append(out, fmt.Sprintf("your gate %q is given to an agent", name))
		default:
			had, was, now := g.openWithout(""), g.openWithout(n.ID), next.openWithout(n.ID)
			for _, l := range next.guardable() {
				// a connector acts outward: a new one in front of the gate counts too
				if now[l.id] && !was[l.id] && (had[l.id] || l.kind == Connector) {
					out = append(out, fmt.Sprintf("%q no longer waits for your gate %q", l.words, name))
				}
			}
		}
	}
	return out
}

type guarded struct{ id, kind, words string }

// guardable is what a gate can stand in front of: stages (by key, so a re-made node is the same stage), agents and connectors.
func (g *Graph) guardable() []guarded {
	var out []guarded
	for i := range g.Nodes {
		if l, ok := label(&g.Nodes[i]); ok {
			out = append(out, l)
		}
	}
	return out
}

func label(n *Node) (guarded, bool) {
	id, words := n.ID, n.Cfg.Name
	switch n.Type {
	case Stage:
		id = "stage:" + n.Cfg.Key
	case Agent, Connector:
	default:
		return guarded{}, false
	}
	if words == "" {
		words = n.ID
	}
	return guarded{id, n.Type, words}, true
}

// openWithout is what a card reaches from the trigger along any edge without passing the node `gate` ("" : everything it reaches).
func (g *Graph) openWithout(gate string) map[string]bool {
	open, seen := map[string]bool{}, map[string]bool{gate: true}
	var walk func(id string)
	walk = func(id string) {
		n := g.Node(id)
		if seen[id] || n == nil {
			return
		}
		seen[id] = true
		if l, ok := label(n); ok {
			open[l.id] = true
		}
		for _, e := range g.Edges {
			if e.From == id && e.Kind != Policy {
				walk(e.To)
			}
		}
	}
	if t := g.Trigger(); t != nil {
		walk(t.ID)
	}
	return open
}

// widensPerCard: what next newly lets the card's triage leave out, or decide on other words.
func widensPerCard(g, next *Graph) []string {
	var out []string
	for i := range next.Nodes {
		n := &next.Nodes[i]
		old := g.Node(n.ID)
		if old == nil || old.Type != n.Type {
			old = &Node{}
		}
		switch {
		case n.Type == Agent && n.Cfg.Runs == PerCard && old.Cfg.Runs != PerCard:
			out = append(out, fmt.Sprintf("the step %q may be left out per card", stepName(n)))
		case n.Type == Agent && n.Cfg.Runs == PerCard && old.Cfg.NeededWhen != "" && old.Cfg.NeededWhen != n.Cfg.NeededWhen:
			out = append(out, fmt.Sprintf("your words on when %q is needed are changed or removed", stepName(n)))
		case n.Type == Gate && n.Cfg.GoesWithStep && !old.Cfg.GoesWithStep:
			out = append(out, fmt.Sprintf("your gate %q is passed over when the step before it is left out", stepName(n)))
		}
	}
	return out
}
