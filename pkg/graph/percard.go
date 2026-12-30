package graph

// Steps decided per card (PAR-56): the workflow a card with steps left out runs, and the rules that keep a change checked.

import (
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strings"
	"sync"
)

// Choice is a card's "who works on this card", as ao.cards.step_choice keeps it.
type Choice struct {
	Off     []string          `json:"off"`               // the agent steps left out
	When    map[string]string `json:"when,omitempty"`    // each left-out step's "needed when" words as they were answered
	Answers map[string]string `json:"answers,omitempty"` // the answer to those words
	Reason  string            `json:"reason"`
	By      int64             `json:"by"`
	At      string            `json:"at"`
}

// LeftOut is which steps of g the choice leaves out, sorted. A step that is gone, is no longer decided per card or whose "needed when" words changed since counts as on.
func (g *Graph) LeftOut(c *Choice) []string {
	if c == nil {
		return nil
	}
	var out []string
	for _, id := range c.Off {
		if n := g.Node(id); n != nil && n.Type == Agent && n.Cfg.Runs == PerCard && n.Cfg.NeededWhen == c.When[id] && !slices.Contains(out, id) {
			out = append(out, id)
		}
	}
	sort.Strings(out)
	return out
}

// PerCardSteps are the agent steps decided per card, in graph order.
func (g *Graph) PerCardSteps() []Node {
	var out []Node
	for _, n := range g.Nodes {
		if n.Type == Agent && n.Cfg.Runs == PerCard {
			out = append(out, n)
		}
	}
	return out
}

func stepName(n *Node) string {
	if n.Cfg.Name != "" {
		return n.Cfg.Name
	}
	return n.ID
}

// gone is the left-out steps with what only judges or reads them: an agent's gate that consumes or directly follows one, a condition all of whose producers are gone, a consult or notice of
// it, and an owner's gate marked as going with its step (never a publish gate).
func (g *Graph) gone(off []string) map[string]bool {
	gone := map[string]bool{}
	for _, id := range off {
		gone[id] = true
	}
	for again := true; again; {
		again = false
		for i := range g.Nodes {
			n := &g.Nodes[i]
			if gone[n.ID] {
				continue
			}
			// what stands behind a Checks step that goes is not about it: an agent's gate there judges its own run
			follows := slices.ContainsFunc(g.Edges, func(e Edge) bool {
				return e.To == n.ID && !e.Counted() && e.Kind != Policy && gone[e.From] && g.Node(e.From).Type != Checks
			})
			takes := false
			switch n.Type {
			case Gate:
				takes = n.Cfg.Consumes != "" && gone[n.Cfg.Consumes] || follows && (n.Cfg.Gate == "agent" || n.Cfg.Gate == "owner" && n.Cfg.GoesWithStep && !n.Cfg.Publish)
			case Checks:
				list := g.ChecksOf(n.ID)
				takes = len(list) > 0 && !slices.ContainsFunc(list, func(c *Node) bool { return !gone[c.ID] })
			case Condition:
				ups, _ := g.Producers(n.ID)
				takes = len(ups) > 0 && !slices.ContainsFunc(ups, func(id string) bool { return !gone[id] })
			case Consult, Notify:
				takes = slices.ContainsFunc(g.Edges, func(e Edge) bool {
					return e.Kind == Policy && (e.From == n.ID && gone[e.To] || e.To == n.ID && gone[e.From])
				})
			}
			if takes {
				gone[n.ID], again = true, true
			}
		}
	}
	return gone
}

// onward follows the one good way from a node that is gone to the first node that stays.
func (g *Graph) onward(gone map[string]bool, id string) (string, error) {
	for i := 0; gone[id]; i++ {
		var to []string
		for _, e := range g.Out(id) {
			if !e.Counted() && e.To != ToBlocked && e.To != ToBacklog {
				to = append(to, e.To)
			}
		}
		if len(to) != 1 || i > len(g.Nodes) {
			n := g.Node(id)
			return "", fmt.Errorf("%s cannot be left out: %d ways lead on from it, not one", stepName(n), len(to))
		}
		id = to[0]
	}
	return id, nil
}

// acts says a run of this node can act on work sent back: it writes, or its result judges nothing.
func (g *Graph) acts(n *Node) bool {
	return n.Type == Agent && (n.Cfg.Mode == "rw" || len(g.VerdictsAfter(n.ID)) == 0)
}

// pointless says the way back from `from` to `to` passes a left-out step and no kept step on it could act on what is sent back: the same work would only be judged again.
func (g *Graph) pointless(gone map[string]bool, to, from string) bool {
	seen, passed := map[string]bool{}, false
	for id := to; !seen[id]; {
		seen[id], passed = true, passed || gone[id]
		if id == from {
			return passed
		}
		n := g.Node(id)
		if n == nil || !gone[id] && g.acts(n) {
			return false
		}
		next := ""
		for _, e := range g.Out(id) {
			if !e.Counted() && e.To != ToBlocked && e.To != ToBacklog {
				next = e.To
				break
			}
		}
		id = next
	}
	return false
}

// Without is the workflow a card runs that leaves the steps `off` out: they and what goes with them are taken away and the ways are joined; stages stay. A way back whose target
// is gone leads to the next kept node, and to the Backlog when nobody between there and where it came from could act on it. An evidence entry of a left-out step goes too.
// Nothing left out: g itself.
func (g *Graph) Without(off []string) (*Graph, error) {
	if len(off) == 0 {
		return g, nil
	}
	gone := g.gone(off)
	h := Graph{Schema: g.Schema, Implicit: g.Implicit, Moves: g.Moves}
	for _, n := range g.Nodes {
		if gone[n.ID] {
			continue
		}
		n.Cfg.Evidence = slices.DeleteFunc(slices.Clone(n.Cfg.Evidence), func(ev Evidence) bool { return gone[ev.MadeBy] })
		h.Nodes = append(h.Nodes, n)
	}
	for _, e := range g.Edges {
		if gone[e.From] || e.Kind == Policy && gone[e.To] {
			continue
		}
		back := e.Counted() && e.To != ToBlocked && e.To != ToBacklog && g.pointless(gone, e.To, e.From)
		if gone[e.To] {
			to, err := g.onward(gone, e.To)
			if err != nil {
				return nil, err
			}
			e.To = to
		}
		if back {
			e.To = ToBacklog
		}
		h.Edges = append(h.Edges, e)
	}
	b, err := json.Marshal(h)
	if err != nil {
		return nil, err
	}
	out, err := Parse(b)
	if err != nil {
		return nil, err
	}
	return out, g.sameReaders(out)
}

// sameReaders refuses h (g with steps left out) when a condition would read a step it did not read before, or none at all.
func (g *Graph) sameReaders(h *Graph) error {
	for _, n := range h.Nodes {
		if n.Type != Condition {
			continue
		}
		was, wasBare := g.Producers(n.ID)
		now, bare := h.Producers(n.ID)
		other := slices.ContainsFunc(now, func(id string) bool { return !slices.Contains(was, id) })
		if other || bare != "" && wasBare == "" {
			return fmt.Errorf("%s would read another result than it does with every step: leave the step in, or give the condition one step to read", stepName(&n))
		}
	}
	return nil
}

// unchecked names the writing steps of h (g with steps left out) whose work could reach an end stage without passing an agent's gate held by another agent.
func (h *Graph) unchecked() []Node {
	var out []Node
	for _, w := range h.Nodes {
		if w.Type != Agent || w.Cfg.Mode != "rw" {
			continue
		}
		seen := map[string]bool{}
		var open func(string) bool
		open = func(id string) bool {
			n := h.Node(id)
			if n == nil || seen[id] {
				return false
			}
			seen[id] = true
			if n.Type == Gate && n.Cfg.Gate == "agent" && n.Cfg.Approver != w.Cfg.Agent {
				return false
			}
			if n.Type == Checks && slices.ContainsFunc(h.ChecksOf(n.ID), func(c *Node) bool { return c.Cfg.Agent != w.Cfg.Agent }) {
				return false
			}
			if n.Type == Stage && n.Cfg.Kind == "done" {
				return true
			}
			return slices.ContainsFunc(h.Out(id), func(e Edge) bool { return !e.Counted() && open(e.To) })
		}
		if open(w.ID) {
			out = append(out, w)
		}
	}
	return out
}

// writesNothing says g publishes, has writing steps, and h (g with steps left out) has a publish no writing step leads to.
func writesNothing(g, h *Graph) bool {
	led := func(x *Graph, p string) bool {
		return slices.ContainsFunc(x.Nodes, func(w Node) bool { return w.Type == Agent && w.Cfg.Mode == "rw" && slices.Contains(x.forward(w.ID), p) })
	}
	return slices.ContainsFunc(g.Nodes, func(p Node) bool {
		return p.Type == Connector && p.Cfg.Action == "publish" && led(g, p.ID) && h.Node(p.ID) != nil && !led(h, p.ID)
	})
}

// forward is what a node reaches along next and condition edges.
func (g *Graph) forward(id string) []string {
	seen := map[string]bool{}
	var out []string
	var walk func(string)
	walk = func(x string) {
		if seen[x] {
			return
		}
		seen[x] = true
		out = append(out, x)
		for _, e := range g.Out(x) {
			if !e.Counted() {
				walk(e.To)
			}
		}
	}
	walk(id)
	return out
}

// ChoiceProblem is why a card may not run g with the steps `off` left out, in words; "" when it may. The one rule for the save, the choice and Start.
func (g *Graph) ChoiceProblem(off []string) string {
	if len(off) == 0 {
		return ""
	}
	h, err := g.Without(off)
	if err != nil {
		return err.Error()
	}
	var names []string
	for _, id := range off {
		if n := g.Node(id); n != nil {
			names = append(names, stepName(n))
		}
	}
	without := "without " + strings.Join(names, ", ")
	if writesNothing(g, h) {
		return without + " no step is left that writes what would be published"
	}
	if u := h.unchecked(); len(u) > 0 {
		return fmt.Sprintf("%s the work of %q would reach the end without a check by another agent", without, stepName(&u[0]))
	}
	if errs := broken(h); len(errs) > 0 {
		return without + " the workflow breaks a rule: " + errs[0]
	}
	return ""
}

// everyCombination is how many per-card steps are still checked in every combination on a save; above it each alone and all together (the choice and Start check the real one).
const everyCombination = 10

// withPerCard adds the rules of the per-card marks to a graph that is a workflow as it stands.
func withPerCard(g *Graph, cat Catalog, errs []Finding) []Finding {
	if must, _ := SplitRetired(errs); cat.shapeOnly || len(must) > 0 {
		return errs
	}
	return append(errs, checkPerCard(g)...)
}

// checkPerCard is the rules of the per-card marks. A workflow without any saves as before.
func checkPerCard(g *Graph) []Finding {
	steps := g.PerCardSteps()
	errs := checkMarks(g, steps)
	if len(errs) > 0 || len(steps) == 0 {
		return errs
	}
	if errs = checkStillChecked(g, steps); len(errs) > 0 {
		return errs
	}
	return checkChoices(g, steps)
}

func checkMarks(g *Graph, steps []Node) []Finding {
	var errs []Finding
	bad := func(node, f string, a ...any) { errs = append(errs, Finding{Node: node, Text: fmt.Sprintf(f, a...)}) }
	for _, n := range g.Nodes {
		c := n.Cfg
		if c.Runs != "" && (n.Type != Agent || c.Runs != PerCard) {
			bad(n.ID, "%s: only an agent step can be decided per card", stepName(&n))
		}
		if c.NeededWhen != "" && c.Runs != PerCard {
			bad(n.ID, "%s: \"needed when\" belongs to a step decided per card", stepName(&n))
		}
		if c.GoesWithStep {
			switch {
			case n.Type != Gate || c.Gate != "owner":
				bad(n.ID, "%s: only your own gate can be marked as going with its step", stepName(&n))
			case c.Publish:
				bad(n.ID, "%s: a Publish gate is never passed over", stepName(&n))
			case !slices.ContainsFunc(steps, func(s Node) bool { to, _ := g.NextOf(s.ID); return to == n.ID }):
				bad(n.ID, "%s: a gate can go with a step only when it stands directly after a step decided per card", stepName(&n))
			}
		}
		for _, ev := range c.Evidence {
			if m := g.Node(ev.MadeBy); ev.MadeBy != "" && (m == nil || m.Type != Agent) {
				bad(n.ID, "%s: %q is made by %q, which is no agent step of this workflow", stepName(&n), ev.Label, ev.MadeBy)
			}
			if len(steps) > 0 && n.Type == Gate && c.Gate == "owner" && ev.Required && ev.MadeBy == "" &&
				ev.Kind != "restore_point" && ev.Kind != "consult_approved" && ev.Kind != "reviewer_check" {
				bad(n.ID, "%s: say which step makes %q (Made by): with a step decided per card, what your gate requires names its step", stepName(&n), ev.Label)
			}
		}
	}
	return errs
}

// checkStillChecked is never without a check: each writing step, with every other per-card step left out.
func checkStillChecked(g *Graph, steps []Node) []Finding {
	var errs []Finding
	bad := func(node, f string, a ...any) { errs = append(errs, Finding{Node: node, Text: fmt.Sprintf(f, a...)}) }
	for _, w := range g.Nodes {
		if w.Type != Agent || w.Cfg.Mode != "rw" {
			continue
		}
		var others []string
		for _, s := range steps {
			if s.ID != w.ID {
				others = append(others, s.ID)
			}
		}
		h, err := g.Without(others)
		if err != nil {
			bad(w.ID, "%s", err.Error())
			continue
		}
		if slices.ContainsFunc(h.unchecked(), func(u Node) bool { return u.ID == w.ID }) {
			bad(w.ID, "%s: its work could reach the end without a check by another agent. A step that writes needs an agent's gate of another agent on every way, one that is not decided per card", stepName(&w))
		}
	}
	return errs
}

// checkChoices asks that every choice that could be made is still a workflow.
func checkChoices(g *Graph, steps []Node) []Finding {
	var sets [][]string
	if len(steps) <= everyCombination {
		for mask := 1; mask < 1<<len(steps); mask++ {
			var off []string
			for i, s := range steps {
				if mask&(1<<i) != 0 {
					off = append(off, s.ID)
				}
			}
			sets = append(sets, off)
		}
	} else {
		var all []string
		for _, s := range steps {
			sets, all = append(sets, []string{s.ID}), append(all, s.ID)
		}
		sets = append(sets, all)
	}
	for _, off := range sets {
		h, err := g.Without(off)
		if err != nil {
			return []Finding{{Node: off[0], Text: err.Error()}}
		}
		if e := broken(h); len(e) > 0 {
			var names []string
			for _, id := range off {
				names = append(names, stepName(g.Node(id)))
			}
			return []Finding{{Node: off[0], Text: fmt.Sprintf("without %s the workflow breaks a rule: %s", strings.Join(names, ", "), e[0])}}
		}
	}
	return nil
}

// broken is the shape rules h breaks; a retired evidence kind a stored version may carry is not one.
func broken(h *Graph) []string {
	must, _ := SplitRetired(Check(h, Catalog{shapeOnly: true}))
	return texts(must)
}

// ParseChoice reads ao.cards.step_choice; nil when the card has none.
func ParseChoice(raw []byte) *Choice {
	var c Choice
	if len(raw) == 0 || json.Unmarshal(raw, &c) != nil {
		return nil
	}
	return &c
}

// For is the graph a card with this stored choice runs.
func (g *Graph) For(choice []byte) (*Graph, error) { return g.Without(g.LeftOut(ParseChoice(choice))) }

// Reduced keeps the graphs of cards: one per workflow version and set of steps left out.
type Reduced struct {
	mu sync.Mutex
	m  map[string]*Graph
}

func (r *Reduced) For(version int64, g *Graph, choice []byte) (*Graph, error) {
	off := g.LeftOut(ParseChoice(choice))
	if len(off) == 0 {
		return g, nil
	}
	key := fmt.Sprint(version, off)
	r.mu.Lock()
	defer r.mu.Unlock()
	if h := r.m[key]; h != nil {
		return h, nil
	}
	h, err := g.Without(off)
	if err != nil {
		return nil, err
	}
	if r.m == nil {
		r.m = map[string]*Graph{}
	}
	r.m[key] = h
	return h, nil
}
