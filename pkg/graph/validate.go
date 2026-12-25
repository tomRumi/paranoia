package graph

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"agent_orchestrator/pkg/domain/environment"
)

// Catalog is what names in a graph are checked against. A nil set skips that check (the designer shows the names it knows).
type Catalog struct {
	Agents  map[string]bool // agent names and move roles
	Servers map[string]bool // MCP server slots
}

var evidenceKinds = map[string]bool{"screenshot": true, "diff": true, "report": true, "link": true,
	"reviewer_check": true, "restore_point": true, "consult_approved": true, "checklist": true}

// retiredEvidenceKinds left the kinds on 2026-11-14 (Fable 5.2 M1: the Refinement gate no longer asks for them). A version saved before still names them, and the engine still
// runs it, so a version that is stored is not refused for them (SplitRetired). Such a gate fails closed: no run can attach the kind any more (attach_evidence does not offer it), so
// it cannot pass until "Update from template" replaces it. The designer draws the finding when the version opens; a new save is refused.
var retiredEvidenceKinds = map[string]bool{"scope": true, "live_fact": true}

// kindFinding is the finding about a gate's evidence kind, if any: retired (a stored version may carry it, SplitRetired) or not known.
func kindFinding(node, kind string) (Finding, bool) {
	switch {
	case retiredEvidenceKinds[kind]:
		return Finding{Node: node, Retired: true, Text: fmt.Sprintf("%s: evidence kind %q is retired: this gate cannot pass until Update from template replaces it", node, kind)}, true
	case !evidenceKinds[kind]:
		return Finding{Node: node, Text: fmt.Sprintf("%s: evidence kind %q is not known", node, kind)}, true
	}
	return Finding{}, false
}

func in(set map[string]bool, k string) bool { return set == nil || set[k] }

// Validate returns every rule the graph breaks, in words (design 4.2). Empty means valid.
func Validate(g *Graph, cat Catalog) []string { return texts(Check(g, cat)) }

// Check is Validate with each finding placed: the node it is about and, for a rule of the moves table, the role and the move. The designer draws them on the canvas and the grid.
func Check(g *Graph, cat Catalog) []Finding {
	var errs []Finding
	bad := func(where Finding, f string, a ...any) { where.Text = fmt.Sprintf(f, a...); errs = append(errs, where) }
	imp := map[string]bool{ToBlocked: true, ToBacklog: true}
	tr := 0
	for _, n := range g.Nodes {
		if n.Type == Trigger {
			tr++
		}
	}
	if tr != 1 {
		bad(Finding{}, "exactly one trigger is needed, found %d", tr)
		return errs
	}
	for _, e := range g.Edges {
		if g.Node(e.From) == nil {
			bad(Finding{Node: e.From}, "edge from unknown node %s", e.From)
		}
		if g.Node(e.To) == nil && !imp[e.To] {
			bad(Finding{Node: e.From}, "edge to unknown node %s", e.To)
		}
	}
	if len(errs) > 0 {
		return errs
	}
	outKind := func(id, k string) int {
		c := 0
		for _, e := range g.Out(id) {
			if e.Kind == k {
				c++
			}
		}
		return c
	}
	hasConnector := false
	for _, n := range g.Nodes {
		if n.Type == Connector && n.Cfg.Action == "publish" {
			hasConnector = true
		}
	}
	for _, n := range g.Nodes {
		c := n.Cfg
		switch n.Type {
		case Consult, Notify:
			p := 0
			for _, e := range g.Edges {
				if e.From == n.ID && e.Kind == Policy {
					p++
				}
			}
			if p != 1 {
				bad(Finding{Node: n.ID}, "%s (%s) must have exactly one policy edge, has %d", n.ID, n.Type, p)
			}
			continue
		case Condition:
			want := map[string]bool{}
			for _, v := range c.Values {
				want[v] = true
			}
			got := map[string]bool{}
			for _, e := range g.Out(n.ID) {
				got[e.Kind] = true
				if !want[e.Kind] {
					bad(Finding{Node: n.ID}, "%s has an edge %q that is not one of its values %v", n.ID, e.Kind, c.Values)
				}
			}
			for v := range want {
				if !got[v] {
					bad(Finding{Node: n.ID}, "%s has no edge for value %q", n.ID, v)
				}
			}
			if len(g.Out(n.ID)) != len(c.Values) {
				bad(Finding{Node: n.ID}, "%s needs exactly one edge per value (%d values, %d edges)", n.ID, len(c.Values), len(g.Out(n.ID)))
			}
		case Stage:
			if c.Key == "" || c.Name == "" {
				bad(Finding{Node: n.ID}, "%s: a stage needs key and name", n.ID)
			}
			if c.Kind == "done" {
				if len(g.Out(n.ID)) > 0 {
					bad(Finding{Node: n.ID}, "%s: an end stage has outgoing edges", n.ID)
				}
			} else if outKind(n.ID, Next) != 1 {
				bad(Finding{Node: n.ID}, "%s must have exactly one next edge, has %d", n.ID, outKind(n.ID, Next))
			}
		default:
			if outKind(n.ID, Next) != 1 {
				bad(Finding{Node: n.ID}, "%s must have exactly one next edge, has %d", n.ID, outKind(n.ID, Next))
			}
		}
		switch n.Type {
		case Agent:
			for _, e := range g.Out(n.ID) { // the words of a verdict condition after an agent are what the run is told and held to (VerdictsAfter): each must be one a run can submit
				x := g.Node(e.To)
				if x == nil || x.Type != Condition || x.Cfg.On != "verdict" {
					continue
				}
				for _, v := range x.Cfg.Values {
					switch {
					case v == "":
						bad(Finding{Node: x.ID}, "%s: a verdict word is empty, so no run can submit it", x.ID)
					case v != strings.TrimSpace(v):
						bad(Finding{Node: x.ID}, "%s: the verdict word %q has spaces around it, so no run would submit it exactly", x.ID, v)
					case v == CouldNotFinish:
						bad(Finding{Node: x.ID}, "%s: %s is reserved: the engine ends the run on it before any condition reads the verdict", x.ID, v)
					}
				}
			}
			if !in(cat.Agents, c.Agent) {
				bad(Finding{Node: n.ID}, "%s: agent %q does not exist", n.ID, c.Agent)
			}
			for _, m := range c.MCP {
				if m != "factory" && !in(cat.Servers, m) {
					bad(Finding{Node: n.ID}, "%s: server slot %q is not a known slot", n.ID, m)
				}
			}
			checkAgentCfg(g, n, hasConnector, bad)
		case Connector:
			if c.Action != "publish" && c.Action != "checks" {
				bad(Finding{Node: n.ID}, "%s: connector action %q is not known", n.ID, c.Action)
			}
		}
	}
	// reachability and end
	seen := map[string]bool{}
	st := []string{g.Trigger().ID}
	for len(st) > 0 {
		i := st[len(st)-1]
		st = st[:len(st)-1]
		if seen[i] || imp[i] {
			continue
		}
		seen[i] = true
		for _, e := range g.Out(i) {
			st = append(st, e.To)
		}
	}
	for _, n := range g.Nodes {
		if n.Type != Consult && n.Type != Notify && !seen[n.ID] {
			bad(Finding{Node: n.ID}, "%s is unreachable from the trigger", n.ID)
		}
	}
	ends := map[string]bool{}
	for _, n := range g.Nodes {
		if n.Type == Stage && n.Cfg.Kind == "done" {
			ends[n.ID] = true
		}
	}
	ids := sortedKeys(seen)
	for _, i := range ids {
		if !g.reaches(i, ends) {
			bad(Finding{Node: i}, "%s cannot reach an end stage", i)
		}
	}
	// gates
	for _, n := range g.Nodes {
		if n.Type != Gate {
			continue
		}
		c := n.Cfg
		if c.Gate != "owner" && c.Gate != "agent" && c.Gate != "none" {
			bad(Finding{Node: n.ID}, "%s: gate must be owner, agent or none", n.ID)
		}
		if c.Gate != "none" && len(c.Evidence) == 0 {
			bad(Finding{Node: n.ID}, "%s: a gate must list evidence (R12)", n.ID)
		}
		for _, ev := range c.Evidence {
			if f, ok := kindFinding(n.ID, ev.Kind); ok {
				errs = append(errs, f)
			}
		}
		if c.Gate == "agent" {
			if !in(cat.Agents, c.Approver) || c.Approver == "" {
				bad(Finding{Node: n.ID}, "%s: approver %q does not exist", n.ID, c.Approver)
			}
			if c.Consumes != "" {
				cn := g.Node(c.Consumes)
				if cn == nil || cn.Type != Agent {
					bad(Finding{Node: n.ID}, "%s: consumes %q is not an agent node", n.ID, c.Consumes)
				} else if cn.Cfg.Agent != c.Approver {
					bad(Finding{Node: n.ID}, "%s: consumes a node of another agent (%s)", n.ID, cn.Cfg.Agent)
				} else if !g.precedesOnEveryPath(g.stageOf[n.ID], cn.ID, n.ID) {
					// the verdict the gate judges is the consumed node's in THIS placement: a card placed straight into the stage, or sent back into it, must pass that node first
					bad(Finding{Node: n.ID}, "%s: consumes %s, but a card entering stage %s can reach the gate without running it", n.ID, cn.ID, g.stageOf[n.ID])
				}
			}
			s := g.stageOf[n.ID]
			for _, m := range g.Nodes {
				if m.Type == Agent && m.Cfg.Agent == c.Approver && m.Cfg.Mode == "rw" && g.stageOf[m.ID] == s {
					bad(Finding{Node: n.ID}, "%s: the approver %s has an rw step (%s) in stage %s (R13)", n.ID, c.Approver, m.ID, s)
				}
			}
			// mockup rule: in a WIP stage (Build) only the gate's approver may hold the move to the next stage
			if si, _ := g.StageByKey(s); si.WIP {
				if to := g.nextStageAfter(n.ID); to != "" {
					for role, l := range g.Moves {
						if role == c.Approver {
							continue
						}
						for _, m := range l {
							if m[0] == s && m[1] == to {
								bad(Finding{Node: n.ID, Role: role, From: s, To: to}, "moves: only the approver %s of gate %s may hold %s to %s, not %s", c.Approver, n.ID, s, to, role)
							}
						}
					}
				}
			}
		}
		if c.Publish {
			nx, _ := g.NextOf(n.ID)
			nn := g.Node(nx)
			if nn == nil || nn.Type != Connector || nn.Cfg.Action != "publish" {
				bad(Finding{Node: n.ID}, "%s: a publish gate must lead to a publish connector node", n.ID)
			} else {
				if !requiresKind(c.Evidence, "restore_point") {
					bad(Finding{Node: n.ID}, "%s: a publish gate must require a restore point", n.ID)
				}
				lc := g.Node(nextOr(g, nn.ID))
				if lc != nil && lc.Type == Agent {
					lc = g.Node(nextOr(g, lc.ID))
				}
				if lc == nil || lc.Type != Condition {
					bad(Finding{Node: n.ID}, "%s: publish must be followed by a live check and a condition (R14)", n.ID)
				}
			}
		}
	}
	for _, n := range g.Nodes {
		if n.Type == Connector && n.Cfg.Action == "publish" {
			ok := false
			for _, e := range g.Edges {
				if e.To == n.ID && e.Kind == Next {
					if p := g.Node(e.From); p != nil && p.Type == Gate && p.Cfg.Publish {
						ok = true
					}
				}
			}
			if !ok {
				bad(Finding{Node: n.ID}, "%s: a publish connector must follow a publish gate (an agent node cannot publish)", n.ID)
			}
		}
	}
	// moves
	backlog, blocked := g.Implicit["backlog"].Key, g.Implicit["blocked"].Key
	keys := map[string]bool{backlog: true, blocked: true}
	for _, n := range g.Nodes {
		if n.Type == Stage {
			keys[n.Cfg.Key] = true
		}
	}
	for r, l := range g.Moves {
		if r != "owner" && !in(cat.Agents, r) {
			bad(Finding{Role: r}, "moves: role %q is not an agent", r)
		}
		for _, m := range l {
			if !keys[m[0]] || !keys[m[1]] {
				bad(Finding{Role: r, From: m[0], To: m[1]}, "moves: %s %s>%s names a stage that does not exist", r, m[0], m[1])
			} else if m[0] == backlog && m[1] != blocked && !g.Placeable(m[1]) {
				// a move out of the Backlog places the card: refused here, by the engine's own rule, rather than on every later move (R6-21)
				bad(Finding{Role: r, From: m[0], To: m[1]}, "moves: %s may move a card from %s to %s, but a card cannot be placed in %s from the Backlog; it gets there through the stages before it", r, m[0], m[1], m[1])
			}
		}
	}
	// No stage skip around a gate (engine review F9), judged the way the engine judges a move (pkg/engine move.go firstUnpassedGate): in board stage order, a hand
	// move out of a stage asks that stage's exit gates, and a move to Done asks every gate on the way, so neither skips one. A move to a later work stage asks nothing of the
	// stages in between, and a placement from the Backlog asks nothing at all: each gate in a stage it jumps is one a non-owner role could skip. A move back, to Backlog or
	// Blocked, or out of Blocked (the engine's return path) is never a finding.
	stages := g.Stages()
	idx := map[string]int{}
	for i, s := range stages {
		idx[s.Key] = i
	}
	for r, l := range g.Moves {
		if r == "owner" {
			continue
		}
		for _, m := range l {
			fi, okf := idx[m[0]]
			ti, okt := idx[m[1]]
			if !okf || !okt || m[0] == blocked || stages[ti].Implicit || stages[ti].Kind == "done" || ti <= fi {
				continue
			}
			lo := fi + 1 // the exit gates of the stage it leaves are asked
			if m[0] == backlog {
				lo = fi // a placement asks none
			}
			for i := range g.Nodes {
				n := &g.Nodes[i]
				if n.Type != Gate || n.Cfg.Gate == "none" {
					continue
				}
				if gi, ok := idx[g.StageOf(n.ID)]; ok && gi >= lo && gi < ti {
					bad(Finding{Node: n.ID, Role: r, From: m[0], To: m[1]}, "moves: %s may move a card from %s to %s past the gate %s; only the owner may skip a gate", r, m[0], m[1], n.ID)
				}
			}
		}
	}
	// every cycle crosses a counted edge
	state := map[string]int{}
	var dfs func(string)
	dfs = func(i string) {
		if imp[i] {
			return
		}
		if state[i] == 2 {
			return
		}
		if state[i] == 1 {
			bad(Finding{Node: i}, "a cycle through %s has no back or loop edge, so rounds are not counted", i)
			return
		}
		state[i] = 1
		for _, e := range g.Out(i) {
			if !e.Counted() {
				dfs(e.To)
			}
		}
		state[i] = 2
	}
	dfs(g.Trigger().ID)
	sort.SliceStable(errs, func(i, j int) bool { return errs[i].Text < errs[j].Text })
	return errs
}

// checkAgentCfg checks what an agent step's own settings must say.
func checkAgentCfg(g *Graph, n Node, hasConnector bool, bad func(Finding, string, ...any)) {
	c := n.Cfg
	if c.Mode != "ro" && c.Mode != "rw" {
		bad(Finding{Node: n.ID}, "%s: mode must be ro or rw", n.ID)
	}
	if c.OnlyWithSite {
		next, _ := g.NextOf(n.ID)
		if _, ok := g.EdgeOf(next, "pass"); !ok {
			bad(Finding{Node: n.ID}, "%s: a step for projects with a site only needs a condition with a pass edge after it, which a project without a site takes", n.ID)
		}
	}
	if c.Mode == "rw" && hasConnector && has(c.MCP, environment.TargetSlot) && !c.RestorePoint {
		bad(Finding{Node: n.ID}, "%s: an rw step on the target needs restore_point because the graph has a connector", n.ID)
	}
}

func nextOr(g *Graph, id string) string { t, _ := g.NextOf(id); return t }

func has(l []string, s string) bool {
	for _, x := range l {
		if x == s {
			return true
		}
	}
	return false
}

func requiresKind(l EvidenceList, k string) bool {
	for _, e := range l {
		if e.Kind == k && e.Required {
			return true
		}
	}
	return false
}

func sortedKeys(m map[string]bool) []string {
	var o []string
	for k := range m {
		o = append(o, k)
	}
	sort.Strings(o)
	return o
}

func (g *Graph) reaches(from string, ends map[string]bool) bool {
	seen := map[string]bool{}
	st := []string{from}
	for len(st) > 0 {
		j := st[len(st)-1]
		st = st[:len(st)-1]
		if ends[j] {
			return true
		}
		if seen[j] || g.Node(j) == nil {
			continue
		}
		seen[j] = true
		for _, e := range g.Out(j) {
			st = append(st, e.To)
		}
	}
	return false
}

// precedesOnEveryPath says whether every forward path (no back or loop edge) from the entry of a stage to the node `to` passes the node `via`: removing `via`, `to` cannot be reached.
func (g *Graph) precedesOnEveryPath(stage, via, to string) bool {
	si, ok := g.StageByKey(stage)
	if !ok || si.Node == "" {
		return true // not a stage the rule can speak of; the stage rules say their own
	}
	seen := map[string]bool{via: true}
	st := []string{si.Node}
	for len(st) > 0 {
		j := st[len(st)-1]
		st = st[:len(st)-1]
		if j == to {
			return false
		}
		if seen[j] || g.Node(j) == nil {
			continue
		}
		seen[j] = true
		for _, e := range g.Out(j) {
			if e.Kind != Back && !e.Loop {
				st = append(st, e.To)
			}
		}
	}
	return true
}

// nextStageAfter follows next edges from a node to the first stage node and returns its key ("" if none).
func (g *Graph) nextStageAfter(id string) string {
	for i := 0; i < len(g.Nodes)+1; i++ {
		nx, ok := g.NextOf(id)
		if !ok {
			return ""
		}
		n := g.Node(nx)
		if n == nil {
			return ""
		}
		if n.Type == Stage {
			return n.Cfg.Key
		}
		id = nx
	}
	return ""
}

// Project is what binding a workflow to a project checks (design 4.2, "Binding").
type Project struct {
	HasEnv         bool // the project has an environment whose current version has a recorded digest (design fn-projenv 3)
	ServerSlots    map[string]bool
	HasConnector   bool
	ConnectorVerbs []string
	PublishIsNoop  bool
	NoopApproved   bool         // the owner's OK recorded in the project's settings
	Targets        []BindTarget // the project's live targets (ao.project_targets): the rw and restore-point rules hold each of them
}

// Bind returns the reasons this graph cannot serve this project.
func Bind(g *Graph, p Project) []string { return texts(BindCheck(g, p)) }

// BindCheck is Bind with each finding placed on its node, as Check is to Validate.
func BindCheck(g *Graph, p Project) []Finding {
	var errs []Finding
	bad := func(where Finding, f string, a ...any) { where.Text = fmt.Sprintf(f, a...); errs = append(errs, where) }
	need := func(verb string) bool {
		for _, v := range p.ConnectorVerbs {
			if v == verb {
				return true
			}
		}
		return false
	}
	if !p.HasEnv {
		bad(Finding{}, "the project has no environment with a recorded image digest")
	}
	needsRestore, publishes := false, false
	for _, n := range g.Nodes {
		switch n.Type {
		case Agent:
			c := n.Cfg
			for _, m := range c.MCP {
				if !environment.Fixed(m) && !p.ServerSlots[m] {
					bad(Finding{Node: n.ID}, "%s: the project has not filled the server slot %q", n.ID, m)
				}
			}
			if c.Mode == "rw" && has(c.MCP, environment.TargetSlot) {
				p.bindTargets(n.ID, c.RestorePoint, bad)
			}
			if c.RestorePoint {
				needsRestore = true
			}
		case Gate:
			if n.Cfg.Publish {
				publishes = true
			}
			if requiresKind(n.Cfg.Evidence, "restore_point") {
				needsRestore = true
			}
		}
	}
	if (needsRestore || publishes) && !p.HasConnector {
		bad(Finding{}, "the workflow takes restore points or publishes, and the project has no connector")
	}
	if p.HasConnector && need("merge") {
		// a code connector (pkg/connector Profiles "code"): the card's branch is the way back (main changes only by the merge), and the publish is the merge request and its merge, which
		// the connector makes only once the request's CI is green (and answers with that CI)
		var want []string
		if needsRestore {
			want = append(want, "branch_open")
		}
		if publishes {
			want = append(want, "mr_open")
		}
		for _, v := range want {
			if !need(v) {
				bad(Finding{}, "the project's connector does not offer %q", v)
			}
		}
	} else if p.HasConnector {
		if needsRestore {
			for _, v := range []string{"restore_point", "verify"} {
				if !need(v) {
					bad(Finding{}, "the project's connector does not offer %q", v)
				}
			}
		}
		if publishes {
			if !need("publish") {
				bad(Finding{}, "the project's connector does not offer \"publish\"")
			}
			if !need("effect_check") {
				bad(Finding{}, "the project's connector must offer effect_check, or publish cannot be bound")
			}
			if p.PublishIsNoop && !p.NoopApproved {
				bad(Finding{}, "the connector declares publish_is_noop: binding needs the owner's OK recorded in the project's settings")
			}
		}
	}
	return errs
}

// MarshalIndent is a helper for tools that write a graph back out.
func (g *Graph) MarshalIndent() ([]byte, error) { return json.MarshalIndent(g, "", " ") }
