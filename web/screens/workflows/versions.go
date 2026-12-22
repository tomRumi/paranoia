package workflows

// Versions: the list, and what changed between two of them in words (nodes, edges, moves, the implicit stages). Restore and Duplicate are in create.go.

import (
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strconv"

	wfdom "agent_orchestrator/pkg/domain/workflows"
	"agent_orchestrator/pkg/graph"
	"agent_orchestrator/web/core"
)

func itoa(i int) string { return strconv.Itoa(i) }

type verRow struct {
	wfdom.VersionRow
	OnA, OnB bool
}

func (w *W) versions(rw http.ResponseWriter, r *http.Request, u *core.User) {
	w.showVersions(rw, r, u, 200, "", nil)
}

// showVersions draws the list, the diff of a to b (?a=&b=), Restore for b when it is not the current one, and Duplicate; after a refused Restore or Duplicate it shows the
// refusal with its findings.
func (w *W) showVersions(rw http.ResponseWriter, r *http.Request, u *core.User, status int, text string, f []graph.Finding) {
	x, err := w.Svc.Workflow(r.Context(), r.PathValue("slug"))
	if err != nil {
		http.NotFound(rw, r)
		return
	}
	rows, _ := w.Svc.Versions(r.Context(), &x)
	var vs []verRow
	for _, v := range rows {
		vs = append(vs, verRow{VersionRow: v})
	}
	pick := func(k string, def int) int {
		if n, err := strconv.Atoi(r.FormValue(k)); err == nil {
			return n
		}
		return def
	}
	b := pick("b", pick("version", x.Version))
	a := pick("a", b-1)
	var ga, gb *graph.Graph
	for i := range vs {
		vs[i].OnA, vs[i].OnB = vs[i].Version == a, vs[i].Version == b
		if vs[i].OnA {
			ga = vs[i].G
		}
		if vs[i].OnB {
			gb = vs[i].G
		}
	}
	var lines []string
	if ga != nil && gb != nil {
		lines = Diff(ga, gb)
	}
	w.page(rw, r, u, status, &x, "versions", "wf_versions", map[string]any{"Rows": vs, "A": a, "B": b, "Lines": lines, "Compared": ga != nil && gb != nil,
		"Restore": gb != nil && b != x.Version, "Refusal": text, "Findings": f})
}

// Diff says in words what changed from a to b: nodes, edges, the moves table and the implicit stages, added, removed and changed. A position alone is one line per node.
func Diff(a, b *graph.Graph) []string {
	var out []string
	say := func(f string, x ...any) { out = append(out, fmt.Sprintf(f, x...)) }
	label := func(n *graph.Node) string {
		if n.Cfg.Name != "" {
			return fmt.Sprintf("%s %s %q", n.Type, n.ID, n.Cfg.Name)
		}
		return n.Type + " " + n.ID
	}
	for _, n := range b.Nodes {
		o := a.Node(n.ID)
		if o == nil {
			say("added %s", label(&n))
			continue
		}
		if o.Type != n.Type {
			say("%s: type %s became %s", n.ID, o.Type, n.Type)
		}
		ca, cb := cfgMap(o.Cfg), cfgMap(n.Cfg)
		for _, k := range keys(ca, cb) {
			if ca[k] != cb[k] {
				switch {
				case ca[k] == "":
					say("%s: %s set to %s", label(&n), k, cb[k])
				case cb[k] == "":
					say("%s: %s %s removed", label(&n), k, ca[k])
				default:
					say("%s: %s %s became %s", label(&n), k, ca[k], cb[k])
				}
			}
		}
		if o.X != n.X || o.Y != n.Y {
			say("%s: moved on the canvas", label(&n))
		}
	}
	for _, n := range a.Nodes {
		if b.Node(n.ID) == nil {
			say("removed %s", label(&n))
		}
	}
	ek := func(e graph.Edge) string { return e.From + " " + e.Kind + " " + e.To }
	ea, eb := map[string]graph.Edge{}, map[string]graph.Edge{}
	for _, e := range a.Edges {
		ea[ek(e)] = e
	}
	for _, e := range b.Edges {
		eb[ek(e)] = e
	}
	edgeWords := func(e graph.Edge) string {
		s := fmt.Sprintf("connection %s to %s (%s)", e.From, e.To, e.Kind)
		if e.Loop {
			s += ", a loop"
		}
		if e.Decision != "" {
			s += ", decision " + e.Decision
		}
		return s
	}
	for _, k := range sortedKeysE(eb) {
		e := eb[k]
		o, ok := ea[k]
		if !ok {
			say("added %s", edgeWords(e))
		} else if o.Loop != e.Loop || o.Decision != e.Decision || string(o.Route) != string(e.Route) {
			say("changed %s (was: %s)", edgeWords(e), edgeWords(o))
		}
	}
	for _, k := range sortedKeysE(ea) {
		if _, ok := eb[k]; !ok {
			say("removed %s", edgeWords(ea[k]))
		}
	}
	roles := map[string]bool{}
	for r := range a.Moves {
		roles[r] = true
	}
	for r := range b.Moves {
		roles[r] = true
	}
	for _, r := range sortedSet(roles) {
		ma, mb := moveSet(a.Moves[r]), moveSet(b.Moves[r])
		for _, k := range sortedSet(mb) {
			if !ma[k] {
				say("%s may now move %s", r, k)
			}
		}
		for _, k := range sortedSet(ma) {
			if !mb[k] {
				say("%s may no longer move %s", r, k)
			}
		}
	}
	for _, k := range []string{"backlog", "blocked"} {
		ia, _ := json.Marshal(a.Implicit[k])
		ib, _ := json.Marshal(b.Implicit[k])
		if string(ia) != string(ib) {
			say("the %s stage changed: %s became %s", k, ia, ib)
		}
	}
	return out
}

// cfgMap is a node's settings, each field as its JSON text (absent: not in the map).
func cfgMap(c graph.Cfg) map[string]string {
	raw, _ := json.Marshal(c)
	var m map[string]json.RawMessage
	json.Unmarshal(raw, &m)
	out := map[string]string{}
	for k, v := range m {
		out[k] = string(v)
	}
	return out
}

func keys(a, b map[string]string) []string {
	s := map[string]bool{}
	for k := range a {
		s[k] = true
	}
	for k := range b {
		s[k] = true
	}
	return sortedSet(s)
}

func sortedKeysE(m map[string]graph.Edge) []string {
	var o []string
	for k := range m {
		o = append(o, k)
	}
	sort.Strings(o)
	return o
}

func moveSet(l [][2]string) map[string]bool {
	m := map[string]bool{}
	for _, x := range l {
		m[x[0]+" > "+x[1]] = true
	}
	return m
}
