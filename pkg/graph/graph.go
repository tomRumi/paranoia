// Package graph parses workflows (design 4.2), validates them, and answers the questions the engine and the board ask.
// A graph is immutable data: Parse once, share freely. Stdlib only.
package graph

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strings"
)

// Node types.
const (
	Trigger   = "trigger"
	Stage     = "stage"
	Agent     = "agent"
	Gate      = "gate"
	Connector = "connector"
	Condition = "condition"
	Consult   = "consult"
	Notify    = "notify"
)

// Edge kinds besides condition values.
const (
	Next   = "next"
	Back   = "back"
	Policy = "policy"
)

// Implicit stage keys' targets in edges.
const (
	ToBlocked = "@blocked"
	ToBacklog = "@backlog"
)

// Evidence is one entry a gate asks for.
type Evidence struct {
	Kind     string          `json:"kind"`
	Label    string          `json:"label"`
	Required bool            `json:"required"`
	Check    json.RawMessage `json:"check,omitempty"`
	MadeBy   string          `json:"made_by,omitempty"` // the agent step whose runs alone supply this entry; "": any run of the placement
}

// EvidenceList reads a list of entries; a consult node writes a bare true, which is not a list and reads as empty.
type EvidenceList []Evidence

// UnmarshalJSON accepts a list or a boolean.
func (e *EvidenceList) UnmarshalJSON(b []byte) error {
	t := bytes.TrimSpace(b)
	if len(t) > 0 && t[0] == '[' {
		var l []Evidence
		if err := json.Unmarshal(b, &l); err != nil {
			return err
		}
		*e = l
		return nil
	}
	if string(t) == "true" || string(t) == "false" || string(t) == "null" {
		*e = nil
		return nil
	}
	return fmt.Errorf("evidence must be a list")
}

// Cfg is the union of every node type's settings; Validate says which ones a type may use.
type Cfg struct {
	Name           string       `json:"name,omitempty"`
	Kind           string       `json:"kind,omitempty"`
	Key            string       `json:"key,omitempty"`
	Icon           string       `json:"icon,omitempty"`
	Owners         []string     `json:"owners,omitempty"`
	WIP            bool         `json:"wip,omitempty"`
	WaitsChildren  bool         `json:"waits_children,omitempty"`
	Agent          string       `json:"agent,omitempty"`
	Env            string       `json:"env,omitempty"` // read from old versions only; ignored, and never written (MarshalJSON): the env is the project's (design fn-projenv 3)
	Mode           string       `json:"mode,omitempty"`
	MCP            []string     `json:"mcp,omitempty"`
	TimeoutMinutes int          `json:"timeout_minutes,omitempty"` // read from old versions only; ignored, and never written (MarshalJSON): a run has no time limit of its own, only the no-progress rule (pkg/progress)
	Retries        int          `json:"retries,omitempty"`
	RestorePoint   bool         `json:"restore_point,omitempty"`
	OnlyWithSite   bool         `json:"only_with_site,omitempty"` // a check of the running site: skipped, on its pass edge, when the project has no site
	Gate           string       `json:"gate,omitempty"`
	Approver       string       `json:"approver,omitempty"`
	Consumes       string       `json:"consumes,omitempty"`
	Evidence       EvidenceList `json:"evidence,omitempty"`
	Publish        bool         `json:"publish,omitempty"`
	Action         string       `json:"action,omitempty"`
	On             string       `json:"on,omitempty"`
	Values         []string     `json:"values,omitempty"`
	To             string       `json:"to,omitempty"`
	Topics         string       `json:"topics,omitempty"`
	Channel        string       `json:"channel,omitempty"`
	When           string       `json:"when,omitempty"`
	Runs           string       `json:"runs,omitempty"`           // agent step: "" always, PerCard decided per card
	NeededWhen     string       `json:"needed_when,omitempty"`    // the owner's words on when a PerCard step is needed
	GoesWithStep   bool         `json:"goes_with_step,omitempty"` // owner gate: left out with the PerCard step directly before it
}

// MarshalJSON writes the settings without Env and TimeoutMinutes, so a graph written back never names an env slot or a time limit again.
func (c Cfg) MarshalJSON() ([]byte, error) {
	type plain Cfg
	p := plain(c)
	p.Env = ""
	p.TimeoutMinutes = 0
	return json.Marshal(p)
}

// PerCard is the value of Cfg.Runs of a step that may be left out per card.
const PerCard = "per_card"

// Node is one box of the graph.
type Node struct {
	ID   string  `json:"id"`
	Type string  `json:"type"`
	X    float64 `json:"x"`
	Y    float64 `json:"y"`
	Cfg  Cfg     `json:"cfg"`
}

// Edge joins two nodes. Layout fields (route) are kept so a save through the designer loses nothing.
type Edge struct {
	From     string          `json:"from"`
	To       string          `json:"to"`
	Kind     string          `json:"kind"`
	Loop     bool            `json:"loop,omitempty"`
	Decision string          `json:"decision,omitempty"`
	Route    json.RawMessage `json:"route,omitempty"`
}

// ImplicitStage is Backlog or Blocked: in every workflow, not nodes.
type ImplicitStage struct {
	Key    string   `json:"key"`
	Name   string   `json:"name"`
	Owners []string `json:"owners,omitempty"`
}

// Graph is a parsed workflow.
type Graph struct {
	Schema   int                      `json:"schema"`
	Implicit map[string]ImplicitStage `json:"implicit"`
	Nodes    []Node                   `json:"nodes"`
	Edges    []Edge                   `json:"edges"`
	Moves    map[string][][2]string   `json:"moves"`

	byID    map[string]int
	stageOf map[string]string // node id -> key of the stage it sits in ("" before the first stage)
	SHA256  string            `json:"-"`
}

// Parse reads a graph strictly (unknown fields are an error) and builds its indexes.
func Parse(b []byte) (*Graph, error) {
	var g Graph
	d := json.NewDecoder(bytes.NewReader(b))
	d.DisallowUnknownFields()
	if err := d.Decode(&g); err != nil {
		return nil, fmt.Errorf("graph: %w", err)
	}
	if g.Schema != 1 {
		return nil, fmt.Errorf("graph: schema %d is not supported (this binary reads schema 1)", g.Schema)
	}
	sum := sha256.Sum256(b)
	g.SHA256 = hex.EncodeToString(sum[:])
	g.byID = make(map[string]int, len(g.Nodes))
	for i, n := range g.Nodes {
		if _, dup := g.byID[n.ID]; dup {
			return nil, fmt.Errorf("graph: node id %q twice", n.ID)
		}
		g.byID[n.ID] = i
	}
	g.stageOf = map[string]string{}
	if t := g.Trigger(); t != nil {
		g.walkStages(t.ID, "")
	}
	for i := range g.Nodes { // a check stands in the stage of its Checks step
		if s := g.ChecksStepOf(g.Nodes[i].ID); s != nil {
			g.stageOf[g.Nodes[i].ID] = g.stageOf[s.ID]
		}
	}
	return &g, nil
}

func (g *Graph) walkStages(id, cur string) {
	if _, seen := g.stageOf[id]; seen || g.Node(id) == nil {
		return
	}
	n := g.Node(id)
	if n.Type == Stage {
		cur = n.Cfg.Key
	}
	g.stageOf[id] = cur
	for _, e := range g.Edges {
		if e.From == id && e.Kind != Policy && e.Kind != Back && !e.Loop {
			g.walkStages(e.To, cur)
		}
	}
}

// Node returns the node with this id, or nil.
func (g *Graph) Node(id string) *Node {
	if i, ok := g.byID[id]; ok {
		return &g.Nodes[i]
	}
	return nil
}

// Trigger returns the entry node, or nil.
func (g *Graph) Trigger() *Node {
	for i := range g.Nodes {
		if g.Nodes[i].Type == Trigger {
			return &g.Nodes[i]
		}
	}
	return nil
}

// Out returns the edges leaving id, policy edges excluded.
func (g *Graph) Out(id string) []Edge {
	var o []Edge
	for _, e := range g.Edges {
		if e.From == id && e.Kind != Policy {
			o = append(o, e)
		}
	}
	return o
}

// CouldNotFinish is the verdict word every run may submit whatever its step accepts: the engine ends the run on it (pkg/engine classify) before any condition reads a verdict, so it is never one of
// a condition's values.
const CouldNotFinish = "could_not_finish"

// ExpectsChange says whether this workflow expects its cards to change something: some gate requires evidence of kind diff. A workflow that asks for none (a check, a report) has no change to wait
// for, so nothing is held back until one exists.
func (g *Graph) ExpectsChange() bool {
	for i := range g.Nodes {
		if n := &g.Nodes[i]; n.Holds() && asksDiff(n) {
			return true
		}
	}
	return false
}

func asksDiff(n *Node) bool {
	for _, ev := range n.Cfg.Evidence {
		if ev.Required && ev.Kind == "diff" {
			return true
		}
	}
	return false
}

func (g *Graph) diffAhead(id string) bool {
	for _, gate := range g.GatesFrom(id) {
		if asksDiff(g.Node(gate)) {
			return true
		}
	}
	return false
}

// ProposalGate says whether the step `node` is a step that judges a PROPOSAL: an agent gate (the node itself, or the first one ahead of it) that asks for no diff in a workflow whose other gates do, so the
// change is made at a later step and the card's branch has no change yet, by design (Approve proposal). approver says the node is that gate itself, the one that judges; else it is the step whose
// work the gate judges (Propose). A gate with no gate asking for a diff still ahead of it judges a change that was made, not a proposal. Both the briefs (pkg/render) and the broker's wait for a change (ExpectsChange) read the same graph, so what a role is told and what the broker holds agree.
func (g *Graph) ProposalGate(node string) (approver, ok bool) {
	if !g.ExpectsChange() {
		return false, false
	}
	for _, gn := range g.GatesJudging(node) {
		if (gn.Cfg.Gate == "agent" || gn.Type == Checks) && !asksDiff(gn) && g.diffAhead(gn.ID) {
			return gn.ID == node || gn == g.ChecksStepOf(node), true
		}
	}
	return false, false
}

// GateWords are the verdicts of a run an agent's gate reads: the engine goes on, sends the work back or asks the owner by them.
var GateWords = []string{"approve", "send_back", "escalate"}

// VerdictsAfter lists the verdict words a step accepts: the values of the condition node(s) that read its `verdict` first (VerdictReaders), in graph order; else GateWords where an agent's gate reads the
// run's verdict. Empty: the role's own rules apply. This is the one place the vocabulary of a step is read; ready.md and submit_result both ask it.
func (g *Graph) VerdictsAfter(id string) []string {
	if out := g.conditionWords(id); len(out) > 0 {
		return out
	}
	if g.ReadByGate(id) {
		return slices.Clone(GateWords)
	}
	return nil
}

// ReadByGate says whether an agent's gate reads the verdict of a run at this node (the node is that gate and reviews itself, the gate consumes the node's run, or the node is a check of a Checks step)
// and no verdict condition routes on it.
func (g *Graph) ReadByGate(id string) bool {
	if len(g.conditionWords(id)) > 0 {
		return false
	}
	if g.ChecksStepOf(id) != nil {
		return true
	}
	for i := range g.Nodes {
		n := &g.Nodes[i]
		if n.Type == Gate && n.Cfg.Gate == "agent" && (n.Cfg.Consumes == id || n.ID == id && n.Cfg.Consumes == "") {
			return true
		}
	}
	return false
}

func (g *Graph) conditionWords(id string) []string {
	var out []string
	for _, n := range g.VerdictReaders(id) {
		for _, v := range n.Cfg.Values {
			if !slices.Contains(out, v) {
				out = append(out, v)
			}
		}
	}
	return out
}

// EdgeOf returns the edge of this kind leaving id (the only one for next, one per value for a condition).
func (g *Graph) EdgeOf(id, kind string) (Edge, bool) {
	for _, e := range g.Edges {
		if e.From == id && e.Kind == kind {
			return e, true
		}
	}
	return Edge{}, false
}

// NextOf is the target of the next edge of id.
func (g *Graph) NextOf(id string) (string, bool) {
	e, ok := g.EdgeOf(id, Next)
	return e.To, ok
}

// Counted tells whether following e counts a round (back edges and loop edges).
func (e Edge) Counted() bool { return e.Kind == Back || e.Loop }

// GatesFrom lists the gates (any kind but none) and Checks steps on the way from this node to the end: reachable along next and condition edges, the node itself included. A counted edge (back, loop)
// is not followed: it goes back to work that was already done. This is what the work from `id` on has to pass again, so it is what an approval given earlier no longer covers
// when the card is sent back to `id` (or placed or moved there).
func (g *Graph) GatesFrom(id string) []string {
	var out []string
	seen := map[string]bool{}
	var walk func(string)
	walk = func(x string) {
		n := g.Node(x)
		if n == nil || seen[x] {
			return
		}
		seen[x] = true
		if n.Holds() {
			out = append(out, x)
		}
		for _, e := range g.Out(x) {
			if !e.Counted() {
				walk(e.To)
			}
		}
	}
	walk(id)
	sort.Strings(out)
	return out
}

// StageOf is the stage key a node sits in.
func (g *Graph) StageOf(id string) string { return g.stageOf[id] }

// StageInfo is one stage as the board shows it.
type StageInfo struct {
	Key, Name, Icon, Kind string
	Owners                []string
	WIP, WaitsChildren    bool
	Node                  string // the stage node's id; "" for the implicit stages
	Implicit              bool
}

// Stages lists the board columns in order: Backlog, the stage nodes by position along the main path, Blocked.
func (g *Graph) Stages() []StageInfo {
	bl := g.Implicit["backlog"]
	out := []StageInfo{{Key: bl.Key, Name: bl.Name, Owners: bl.Owners, Kind: "backlog", Implicit: true}}
	order := g.mainPath()
	seen := map[string]bool{}
	add := func(n *Node) {
		if n.Type != Stage || seen[n.ID] {
			return
		}
		seen[n.ID] = true
		c := n.Cfg
		out = append(out, StageInfo{Key: c.Key, Name: c.Name, Icon: c.Icon, Kind: c.Kind, Owners: c.Owners, WIP: c.WIP, WaitsChildren: c.WaitsChildren, Node: n.ID})
	}
	for _, id := range order {
		add(g.Node(id))
	}
	for i := range g.Nodes {
		add(&g.Nodes[i])
	}
	// The mockup's order: the working stages, then Done, then Blocked last
	bk := g.Implicit["blocked"]
	var done []StageInfo
	var work []StageInfo
	for _, s := range out {
		if s.Kind == "done" {
			done = append(done, s)
		} else {
			work = append(work, s)
		}
	}
	work = append(work, done...)
	return append(work, StageInfo{Key: bk.Key, Name: bk.Name, Kind: "blocked", Implicit: true})
}

// StageGate is the gate a board column wears: the kind ("owner" when any gate in the stage is the owner's, else "agent"), and the words for its tooltip. kind is "" when the stage has no
// gate. The board and the workflow's board preview both ask it, so they cannot disagree.
func (g *Graph) StageGate(s StageInfo) (kind, title string) {
	for _, n := range g.Nodes {
		if n.Holds() && g.StageOf(n.ID) == s.Key {
			if kind != "owner" {
				kind = n.Cfg.Gate
			}
			who := "owner approves"
			if n.Cfg.Gate == "agent" {
				who = n.Cfg.Approver + " passes"
			}
			if n.Type == Checks {
				var names []string
				for _, c := range g.ChecksOf(n.ID) {
					names = append(names, c.Cfg.Agent)
				}
				who = strings.Join(names, ", ") + " pass"
				if kind != "owner" {
					kind = "agent"
				}
			}
			title = fmt.Sprintf("Gate: %s before a card leaves %s", who, s.Name)
		}
	}
	return kind, title
}

// StageSteps lists the agent steps that sit in a stage, in graph order: the agents a column's cards meet, with the mode (ro or rw) each works in.
func (g *Graph) StageSteps(s StageInfo) []*Node {
	var out []*Node
	for i := range g.Nodes {
		if n := &g.Nodes[i]; n.Type == Agent && g.StageOf(n.ID) == s.Key {
			out = append(out, n)
		}
	}
	return out
}

// mainPath lists node ids from the trigger along next, condition-first and loop edges, each once (layout order of the board).
func (g *Graph) mainPath() []string {
	var o []string
	seen := map[string]bool{}
	var walk func(string)
	walk = func(id string) {
		if seen[id] || g.Node(id) == nil {
			return
		}
		seen[id] = true
		o = append(o, id)
		for _, e := range g.Out(id) {
			if !e.Counted() {
				walk(e.To)
			}
		}
	}
	if t := g.Trigger(); t != nil {
		walk(t.ID)
	}
	return o
}

// StageByKey finds a stage (explicit or implicit).
func (g *Graph) StageByKey(key string) (StageInfo, bool) {
	for _, s := range g.Stages() {
		if s.Key == key {
			return s, true
		}
	}
	return StageInfo{}, false
}

// Placeable tells whether a card can be placed in a stage from the Backlog: a stage of the workflow with a node, not Done (design 4.9). One rule: the engine refuses a
// placement by it (pkg/engine place) and a save of the moves table is checked against it (Check).
func (g *Graph) Placeable(key string) bool {
	si, ok := g.StageByKey(key)
	return ok && si.Node != "" && si.Kind != "done"
}

// CanMove tells whether a role may move a card by hand from one stage to another. Gates still apply: the engine never skips one.
func (g *Graph) CanMove(role, from, to string) bool {
	for _, m := range g.Moves[role] {
		if m[0] == from && m[1] == to {
			return true
		}
	}
	return false
}

// RoundKey names the counter of a counted edge: the node it leaves.
func (e Edge) RoundKey() string { return e.From }

// Roles lists the roles that have a moves table, sorted.
func (g *Graph) Roles() []string {
	var r []string
	for k := range g.Moves {
		r = append(r, k)
	}
	sort.Strings(r)
	return r
}

// GatesJudging lists the gates (any kind but none) that judge the work of this step: the node itself when it is a gate (the reviewer's own run), the FIRST gate ahead on each path (next and condition
// edges, a counted edge is not followed; the walk stops at a gate, what lies past it is that gate's to judge), and the gates that consume its result. In graph order of discovery, each once.
// This is what a step's run is told the gate asks of it (ready.md), the one reader besides the engine's own evidence check.
func (g *Graph) GatesJudging(id string) []*Node {
	var out []*Node
	add := func(n *Node) {
		if n == nil || !n.Holds() {
			return
		}
		for _, o := range out {
			if o.ID == n.ID {
				return
			}
		}
		out = append(out, n)
	}
	seen := map[string]bool{}
	var walk func(string)
	walk = func(x string) {
		n := g.Node(x)
		if n == nil || seen[x] {
			return
		}
		seen[x] = true
		if n.Holds() {
			add(n)
			return
		}
		for _, e := range g.Out(x) {
			if !e.Counted() {
				walk(e.To)
			}
		}
	}
	walk(id)
	add(g.ChecksStepOf(id))
	for i := range g.Nodes {
		if g.Nodes[i].Type == Gate && g.Nodes[i].Cfg.Consumes == id {
			add(&g.Nodes[i])
		}
	}
	return out
}
