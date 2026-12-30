package graph

import "slices"

// PlacesSteps are the steps that name the places a card will change (PAR-298): for each first writing step, the reading agent step that can stand directly before it. Between
// the two lie only gates and other nodes that run no agent, or steps that can be passed over. The writer's own reading step (its proposal) comes first, else those in the
// writer's stage, and of these the earliest, so that an optional review after the plan is not asked. Asked of the workflow with every step: a card that leaves the step out names no places.
func (g *Graph) PlacesSteps() []string {
	forward := func(e Edge) bool { return !e.Counted() && e.Kind != Policy && e.To != ToBlocked && e.To != ToBacklog }
	// reaches says whether to comes after from without passing through skip
	reaches := func(from, to, skip string) bool {
		seen := map[string]bool{skip: true}
		var walk func(string) bool
		walk = func(x string) bool {
			if x == to {
				return true
			}
			if seen[x] {
				return false
			}
			seen[x] = true
			return slices.ContainsFunc(g.Out(x), func(e Edge) bool { return forward(e) && walk(e.To) })
		}
		return walk(from)
	}
	writes := func(n Node) bool { return n.Type == Agent && n.Cfg.Mode == "rw" }
	var out []string
	for _, w := range g.Nodes {
		if !writes(w) || slices.ContainsFunc(g.Nodes, func(o Node) bool { return o.ID != w.ID && writes(o) && reaches(o.ID, w.ID, "") }) {
			continue
		}
		var found []Node
		seen := map[string]bool{w.ID: true}
		var back func(string)
		back = func(to string) {
			for _, e := range g.Edges {
				n := g.Node(e.From)
				if e.To != to || !forward(e) || n == nil || seen[n.ID] || writes(*n) {
					continue
				}
				seen[n.ID] = true
				if n.Type == Agent {
					found = append(found, *n)
					t := g.Trigger()
					if n.Cfg.Runs != PerCard && !(t != nil && reaches(t.ID, w.ID, n.ID)) {
						continue
					}
				}
				back(n.ID)
			}
		}
		back(w.ID)
		if own := slices.DeleteFunc(slices.Clone(found), func(n Node) bool { return n.Cfg.Agent != w.Cfg.Agent }); len(own) > 0 {
			found = own
		} else if near := slices.DeleteFunc(slices.Clone(found), func(n Node) bool { return g.StageOf(n.ID) != g.StageOf(w.ID) }); len(near) > 0 {
			found = near
		}
		for _, n := range found {
			if !slices.ContainsFunc(found, func(o Node) bool { return o.ID != n.ID && reaches(o.ID, n.ID, "") }) {
				if !slices.Contains(out, n.ID) {
					out = append(out, n.ID)
				}
				break
			}
		}
	}
	return out
}
