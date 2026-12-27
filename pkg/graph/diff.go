package graph

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
)

// Diff says in words what changed from a to b: the steps, the connections, the moves table and the implicit stages, added, removed and changed. A position alone is one line per step.
// No line means the two are the same: a difference that has no words of its own is still said.
func Diff(a, b *Graph) []string {
	var out []string
	say := func(f string, x ...any) { out = append(out, fmt.Sprintf(f, x...)) }
	if a.Schema != b.Schema {
		say("the schema %d became %d", a.Schema, b.Schema)
	}
	diffNodes(a.Nodes, b.Nodes, say)
	diffEdges(a.Edges, b.Edges, say)
	if reordered(a.Edges, b.Edges, edgeKey) {
		say("the connections are listed in another order")
	}
	diffMoves(a.Moves, b.Moves, say)
	for _, k := range union(a.Implicit, b.Implicit) {
		ia, _ := json.Marshal(a.Implicit[k])
		ib, _ := json.Marshal(b.Implicit[k])
		if !bytes.Equal(ia, ib) {
			say("the %s stage changed: %s became %s", k, ia, ib)
		}
	}
	if len(out) == 0 {
		ja, _ := json.Marshal(a)
		jb, _ := json.Marshal(b)
		if !bytes.Equal(ja, jb) {
			say("the two differ in a way these words do not name")
		}
	}
	return out
}

func stepWords(n *Node) string {
	if n.Cfg.Name != "" {
		return fmt.Sprintf("%s %s %q", n.Type, n.ID, n.Cfg.Name)
	}
	return n.Type + " " + n.ID
}

func diffNodes(a, b []Node, say func(string, ...any)) {
	nodeID := func(n Node) string { return n.ID }
	was, is := map[string]*Node{}, map[string]bool{}
	for i := range a {
		was[a[i].ID] = &a[i]
	}
	for _, n := range b {
		is[n.ID] = true
		o := was[n.ID]
		if o == nil {
			// an added step names every setting it has: who approves it, which agent runs it and what it asks for are what it would do
			c := settings(n.Cfg)
			var with []string
			for _, k := range slices.Sorted(maps.Keys(c)) {
				if k != "name" {
					with = append(with, k+" "+c[k])
				}
			}
			if len(with) == 0 {
				say("added %s", stepWords(&n))
			} else {
				say("added %s with %s", stepWords(&n), strings.Join(with, ", "))
			}
			continue
		}
		if o.Type != n.Type {
			say("%s: type %s became %s", n.ID, o.Type, n.Type)
		}
		ca, cb := settings(o.Cfg), settings(n.Cfg)
		for _, k := range union(ca, cb) {
			switch {
			case ca[k] == cb[k]:
			case ca[k] == "":
				say("%s: %s set to %s", stepWords(&n), k, cb[k])
			case cb[k] == "":
				say("%s: %s %s removed", stepWords(&n), k, ca[k])
			default:
				say("%s: %s %s became %s", stepWords(&n), k, ca[k], cb[k])
			}
		}
		if o.X != n.X || o.Y != n.Y {
			say("%s: moved on the canvas", stepWords(&n))
		}
	}
	for _, n := range a {
		if !is[n.ID] {
			say("removed %s", stepWords(&n))
		}
	}
	if reordered(a, b, nodeID) {
		say("the steps are listed in another order")
	}
}

func diffMoves(a, b map[string][][2]string, say func(string, ...any)) {
	for _, r := range union(a, b) {
		ma, mb := moveSet(a[r]), moveSet(b[r])
		changed := false
		for _, k := range slices.Sorted(maps.Keys(mb)) {
			if !ma[k] {
				say("%s may now move %s", r, k)
				changed = true
			}
		}
		for _, k := range slices.Sorted(maps.Keys(ma)) {
			if !mb[k] {
				say("%s may no longer move %s", r, k)
				changed = true
			}
		}
		_, had := a[r]
		_, has := b[r]
		if !changed && (had != has || !slices.Equal(a[r], b[r])) {
			say("the list of moves of %s is written differently, with the same moves", r)
		}
	}
}

func edgeKey(e Edge) string { return e.From + " " + e.Kind + " " + e.To }

func edgeWords(e Edge) string {
	s := fmt.Sprintf("connection %s to %s (%s)", e.From, e.To, e.Kind)
	if e.Loop {
		s += ", a loop"
	}
	if e.Decision != "" {
		s += ", decision " + e.Decision
	}
	return s
}

// diffEdges compares the connections between the same two steps as a list, so that one that is doubled is a change.
func diffEdges(a, b []Edge, say func(string, ...any)) {
	group := func(l []Edge) map[string][]Edge {
		m := map[string][]Edge{}
		for _, e := range l {
			m[edgeKey(e)] = append(m[edgeKey(e)], e)
		}
		return m
	}
	same := func(x, y Edge) bool {
		jx, _ := json.Marshal(x)
		jy, _ := json.Marshal(y)
		return bytes.Equal(jx, jy)
	}
	ga, gb := group(a), group(b)
	for _, k := range union(ga, gb) {
		old, now := slices.Clone(ga[k]), []Edge{}
		for _, e := range gb[k] {
			if i := slices.IndexFunc(old, func(o Edge) bool { return same(o, e) }); i >= 0 {
				old = slices.Delete(old, i, i+1)
			} else {
				now = append(now, e)
			}
		}
		times := ""
		if n := len(gb[k]); n > 1 && n != len(ga[k]) {
			times = fmt.Sprintf(" (it is there %d times now)", n)
		}
		for i, e := range now {
			switch {
			case i >= len(old):
				say("added %s%s", edgeWords(e), times)
			case old[i].Loop == e.Loop && old[i].Decision == e.Decision:
				say("redrawn %s: only its line on the canvas changed", edgeWords(e))
			default:
				say("changed %s (was: %s)", edgeWords(e), edgeWords(old[i]))
			}
		}
		for i := len(now); i < len(old); i++ {
			left := ""
			if n := len(gb[k]); n > 0 {
				left = fmt.Sprintf(" (it is there %d times now)", n)
			}
			say("removed %s%s", edgeWords(old[i]), left)
		}
	}
}

// reordered says whether the things both lists hold stand in another order.
func reordered[T any](a, b []T, key func(T) string) bool {
	common := func(l, other []T) []string {
		left := map[string]int{}
		for _, x := range other {
			left[key(x)]++
		}
		var out []string
		for _, x := range l {
			if k := key(x); left[k] > 0 {
				left[k]--
				out = append(out, k)
			}
		}
		return out
	}
	return !slices.Equal(common(a, b), common(b, a))
}

// settings is a step's settings, each field as its JSON text (absent: not in the map).
func settings(c Cfg) map[string]string {
	raw, _ := json.Marshal(c)
	var m map[string]json.RawMessage
	json.Unmarshal(raw, &m)
	out := map[string]string{}
	for k, v := range m {
		out[k] = string(v)
	}
	return out
}

func union[V any](a, b map[string]V) []string {
	s := map[string]bool{}
	for k := range a {
		s[k] = true
	}
	for k := range b {
		s[k] = true
	}
	return slices.Sorted(maps.Keys(s))
}

func moveSet(l [][2]string) map[string]bool {
	m := map[string]bool{}
	for _, x := range l {
		m[x[0]+" > "+x[1]] = true
	}
	return m
}

// WithMoves is a copy of g in which the role's moves are the ticked "from>to" cells between two different stages, in the board's order: what a save of the moves writes.
func WithMoves(g *Graph, role string, ticked []string) (*Graph, error) {
	raw, err := g.MarshalIndent()
	if err != nil {
		return nil, err
	}
	next, err := Parse(raw)
	if err != nil {
		return nil, err
	}
	on := map[string]bool{}
	for _, k := range ticked {
		on[k] = true
	}
	row := [][2]string{}
	for _, a := range g.Stages() {
		for _, b := range g.Stages() {
			if a.Key != b.Key && on[a.Key+">"+b.Key] {
				row = append(row, [2]string{a.Key, b.Key})
			}
		}
	}
	if next.Moves == nil {
		next.Moves = map[string][][2]string{}
	}
	next.Moves[role] = row
	return next, nil
}
