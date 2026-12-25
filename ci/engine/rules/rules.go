// Package rules is the independent statement of who may do what to a card, written from the design, the mockup and the owner's words BEFORE the engine's own rule
// table was read (rules.json cites the source of every rule). The move-table test asks this package what should happen in each cell and compares the engine's answer;
// it imports nothing from pkg/engine or pkg/graph, so the two statements cannot share a mistake.
package rules

import (
	"encoding/json"
	"fmt"
	"sort"
)

// Rule is one line of rules.json.
type Rule struct {
	ID     string `json:"id"`
	Text   string `json:"text"`
	Source string `json:"source"`
}

// Graph is the part of a workflow the rules need, read straight from the JSON.
type Graph struct {
	Nodes []struct {
		ID   string `json:"id"`
		Type string `json:"type"`
		Cfg  struct {
			Key      string `json:"key"`
			Kind     string `json:"kind"`
			Name     string `json:"name"`
			Gate     string `json:"gate"`
			Agent    string `json:"agent"`
			Approver string `json:"approver"`
			Consumes string `json:"consumes"`
			WIP      bool   `json:"wip"`
			Retries  int    `json:"retries"`
			Action   string `json:"action"`
			Mode     string `json:"mode"`
		} `json:"cfg"`
	} `json:"nodes"`
	Edges []struct {
		From     string `json:"from"`
		To       string `json:"to"`
		Kind     string `json:"kind"`
		Loop     bool   `json:"loop"`
		Decision string `json:"decision"`
	} `json:"edges"`
	Implicit map[string]struct {
		Key string `json:"key"`
	} `json:"implicit"`
	Moves map[string][][2]string `json:"moves"`

	stageOf map[string]string
	order   []string
}

// Load reads a graph.
func Load(raw []byte) (*Graph, error) {
	var g Graph
	if err := json.Unmarshal(raw, &g); err != nil {
		return nil, err
	}
	g.stageOf = map[string]string{}
	seen := map[string]bool{}
	var trig string
	for _, n := range g.Nodes {
		if n.Type == "trigger" {
			trig = n.ID
		}
	}
	var walk func(id, cur string)
	walk = func(id, cur string) {
		if seen[id] {
			return
		}
		seen[id] = true
		for _, n := range g.Nodes {
			if n.ID == id && n.Type == "stage" {
				cur = n.Cfg.Key
				g.order = append(g.order, cur)
			}
		}
		g.stageOf[id] = cur
		for _, e := range g.Edges {
			if e.From == id && e.Kind != "policy" && e.Kind != "back" && !e.Loop {
				walk(e.To, cur)
			}
		}
	}
	walk(trig, "")
	// the board order: working stages, then Done
	var work, done []string
	for _, k := range g.order {
		isDone := false
		for _, n := range g.Nodes {
			if n.Type == "stage" && n.Cfg.Key == k && n.Cfg.Kind == "done" {
				isDone = true
			}
		}
		if isDone {
			done = append(done, k)
		} else {
			work = append(work, k)
		}
	}
	g.order = append(work, done...)
	return &g, nil
}

// Columns lists the board's columns in order: Backlog, the stages, Blocked.
func (g *Graph) Columns() []string {
	return append(append([]string{g.Implicit["backlog"].Key}, g.order...), g.Implicit["blocked"].Key)
}

func (g *Graph) idx(col string) int {
	for i, c := range g.Columns() {
		if c == col {
			return i
		}
	}
	return -1
}

// IsDone tells whether a column is an end stage.
func (g *Graph) IsDone(col string) bool {
	for _, n := range g.Nodes {
		if n.Type == "stage" && n.Cfg.Key == col && n.Cfg.Kind == "done" {
			return true
		}
	}
	return false
}

// Roles lists the roles of the moves table.
func (g *Graph) Roles() []string {
	var r []string
	for k := range g.Moves {
		r = append(r, k)
	}
	sort.Strings(r)
	return r
}

// GateNodes lists the gates that have a rule (not kind none), with the stage each sits in.
func (g *Graph) GateNodes() map[string]string {
	m := map[string]string{}
	for _, n := range g.Nodes {
		if n.Type == "gate" && n.Cfg.Gate != "none" {
			m[n.ID] = g.stageOf[n.ID]
		}
	}
	return m
}

// StageOf returns the stage key a node sits in.
func (g *Graph) StageOf(node string) string { return g.stageOf[node] }

// Position is where a card is, in the words of the rules (not the engine's columns).
type Position struct {
	Name      string
	Column    string          // backlog, a stage key, done, blocked
	Node      string          // the node the card is at ("" in Backlog)
	Waiting   bool            // waits at an owner gate (waiting_gate)
	LiveRun   bool            // has a live run
	BlockedIn string          // the stage a blocked card was blocked in
	Passed    map[string]bool // gate node -> has a CURRENT approval
	Placement int
	Parked    bool  // waits for the owner's answer to a question its agent asked (waiting_owner)
	Deciding  bool  // blocked with a waiting engine Decision (rounds exceeded)
	Filed     bool  // a Decision an agent filed waits on the card
	Restoring bool  // a restore of its target is asked for and not answered yet
	Item      int64 // the Inbox item of that question; 0 when there is none
}

// Run is what holds the deputy-owner in a project the owner put it to run (card PAR-136). The zero value holds nothing.
type Run struct {
	Paused       bool // the owner paused it in this project
	Stopped      bool // it stopped in this project and waits for Resume
	Inactive     bool // the project is switched off or archived
	NoOrder      bool // the owner has put no card of the project into an order
	OutsideOrder bool // this card is not in the order
	NoPlace      bool // the project's limit of cards in Build is used up
	OwnerStopped bool // the owner cancelled, blocked or restored this Blocked card, or answered it with "stop"
}

// Cell is one question: this sender, this command, this card position.
type Cell struct {
	Pos       Position
	Kind      string // move, approve, send_back, cancel, rerun, answer, decide
	Role      string // move role of the sender ("" = nobody)
	Decider   bool   // owner login role
	Asked     bool   // the deputy-owner acts on the owner's typed word, not by itself
	Run       Run
	To        string // target column for a move
	Reason    string
	SeesNode  string // node the sender saw (approve, send_back, rerun)
	SeesPlace int    // placement the sender saw
	Option    string // decide: the option chosen
	Closed    bool   // answer, decide: the sender saw an Inbox item that is closed or that never was
}

// Outcome is the expected answer. Refused carries the rule ids that refuse.
type Outcome struct {
	Permit bool
	Rules  []string
	Stale  bool // the refusal is a stale command (409, recorded as dropped)
}

// mayMove tells whether the moves table has the cell for the role.
func (g *Graph) mayMove(role, from, to string) bool {
	for _, m := range g.Moves[role] {
		if m[0] == from && m[1] == to {
			return true
		}
	}
	return false
}

// startsCards: the table lets the role move a card from the Backlog to a stage.
func (g *Graph) startsCards(role string) bool {
	for _, col := range g.order {
		if g.mayMove(role, g.Implicit["backlog"].Key, col) {
			return true
		}
	}
	return false
}

// Expect states what should happen.
func (g *Graph) Expect(c Cell) Outcome {
	var o Outcome
	refuse := func(id string) { o.Rules = append(o.Rules, id) }
	if c.Role == "" {
		refuse("M6")
	}
	delegated := c.Role != "" && c.Role != "owner" // an agent acting on the moves table
	if delegated && (c.Kind == "move" || c.Kind == "rerun") {
		if c.Reason == "" {
			refuse("M17")
		}
		if c.Pos.Parked || c.Pos.Deciding || c.Pos.Restoring {
			refuse("M18")
		}
	}
	if c.Role == "deputy-owner" && (c.Kind == "move" || c.Kind == "rerun") {
		if c.Run.Paused {
			refuse("M22")
		}
		if !c.Asked {
			start := c.Kind == "move" && c.Pos.Column == g.Implicit["backlog"].Key && c.To != c.Pos.Column && c.To != g.Implicit["blocked"].Key
			for _, held := range []struct {
				rule string
				is   bool
			}{
				{"M21", !g.startsCards(c.Role)},
				{"M23", c.Run.Stopped},
				{"M24", c.Run.Inactive},
				{"M25", c.Run.NoOrder},
				{"M26", c.Run.OwnerStopped && c.Pos.Column == g.Implicit["blocked"].Key},
				{"M27", c.Pos.Deciding || c.Pos.Filed},
				{"M28", start && c.Run.OutsideOrder},
				{"M29", start && c.Run.NoPlace},
			} {
				if held.is {
					refuse(held.rule)
				}
			}
		}
	}
	switch c.Kind {
	case "move":
		from := c.Pos.Column
		gatedIn := c.Pos.Column
		if c.Pos.Column == g.Implicit["blocked"].Key {
			gatedIn = c.Pos.BlockedIn
		}
		if from == c.To {
			refuse("M2")
		}
		if !g.mayMove(c.Role, from, c.To) {
			refuse("M1")
		}
		if from == g.Implicit["blocked"].Key && c.To != g.Implicit["backlog"].Key && c.To != c.Pos.BlockedIn {
			refuse("M3")
		}
		if c.To == g.Implicit["blocked"].Key && c.Reason == "" {
			refuse("M5")
		}
		if c.To != g.Implicit["backlog"].Key && c.To != g.Implicit["blocked"].Key && g.idx(c.To) > g.idx(gatedIn) {
			// leaving a stage needs that stage's exit gates; Done needs every gate on the way (design 4.9 move rows). Backlog has no gates.
			last := g.idx(gatedIn) + 1
			if g.IsDone(c.To) || delegated {
				last = g.idx(c.To)
			}
			for gate, st := range g.GateNodes() {
				gi := g.idx(st)
				if gi < g.idx(gatedIn) || gi >= last {
					continue
				}
				if !c.Pos.Passed[gate] {
					refuse("M4")
					break
				}
			}
		}
		if delegated && g.IsDone(c.To) {
			refuse("M19")
		}
	case "answer", "decide":
		if !c.Decider {
			refuse("M7")
		}
		state := c.Pos.Parked
		rule := "M13"
		if c.Kind == "decide" {
			state, rule = c.Pos.Deciding, "M14"
		}
		if !state || c.Closed {
			refuse(rule)
			o.Stale = true
		} else if c.Kind == "decide" && c.Option != "continue" && c.Option != "stop" {
			refuse("M15")
		}
	case "approve", "send_back":
		if !c.Decider {
			refuse("M7")
		}
		if !c.Pos.Waiting || c.SeesNode != c.Pos.Node || (c.SeesPlace != 0 && c.SeesPlace != c.Pos.Placement) {
			refuse("M8")
			o.Stale = true
		}
		if c.Kind == "send_back" && c.Reason == "" {
			refuse("M9")
		}
		if c.Kind == "send_back" && c.Pos.Waiting && g.IsDone(c.Pos.Column) {
			refuse("M16")
		}
	case "restore":
		if !c.Decider {
			refuse("M7") // Restore puts a target back to a restore point: outward-facing, the owner role alone (design 13.4)
		}
	case "cancel":
		if !c.Pos.LiveRun {
			refuse("M10")
		}
		if c.Role == "deputy-owner" {
			refuse("M20")
		}
	case "rerun":
		if c.Pos.Column != g.Implicit["blocked"].Key || c.Pos.Node == "" || (c.SeesNode != "" && c.SeesNode != c.Pos.Node) {
			refuse("M11")
		}
		if delegated && !g.mayMove(c.Role, g.Implicit["blocked"].Key, c.Pos.BlockedIn) {
			refuse("M1")
		}
	default:
		panic(fmt.Sprintf("rules: no command %q", c.Kind))
	}
	o.Permit = len(o.Rules) == 0
	return o
}

// LoadRules reads rules.json.
func LoadRules(raw []byte) ([]Rule, error) {
	var r []Rule
	if err := json.Unmarshal(raw, &r); err != nil {
		return nil, err
	}
	for _, x := range r {
		if x.Source == "" {
			return nil, fmt.Errorf("rule %s has no source: a rule with no source goes into the state file as a question, not into the table", x.ID)
		}
	}
	return r, nil
}

// Ledger applies the approval rules to a sequence of events and says which gates have a current approval. It is the independent statement of design 4.4/4.9 and
// slices/1-state.md R6 about approvals: a gate approval counts until the card is placed again or re-enters a stage at or before the gate.
type Ledger struct {
	g      *Graph
	Passed map[string]bool
}

// NewLedger starts a placement: nothing is passed.
func (g *Graph) NewLedger() *Ledger { return &Ledger{g: g, Passed: map[string]bool{}} }

// Approve records the approval of an owner or agent gate.
func (l *Ledger) Approve(gate string) { l.Passed[gate] = true }

// Reenter records that the card entered a stage by hand (or was placed): approvals of gates in that stage and later ones are void.
func (l *Ledger) Reenter(stage string) {
	for gate, st := range l.g.GateNodes() {
		if l.g.idx(st) >= l.g.idx(stage) {
			delete(l.Passed, gate)
		}
	}
}

// Copy returns an independent ledger.
func (l *Ledger) Copy() map[string]bool {
	m := map[string]bool{}
	for k, v := range l.Passed {
		m[k] = v
	}
	return m
}

// GatesBefore lists the gates (with a rule) that lie behind a node on the main path: those from which the node can be reached without a back or loop edge.
func (g *Graph) GatesBefore(node string) []string {
	var out []string
	for gate := range g.GateNodes() {
		if gate == node {
			continue
		}
		seen := map[string]bool{}
		var reach func(string) bool
		reach = func(x string) bool {
			if x == node {
				return true
			}
			if seen[x] {
				return false
			}
			seen[x] = true
			for _, e := range g.Edges {
				if e.From == x && e.Kind != "policy" && e.Kind != "back" && !e.Loop && reach(e.To) {
					return true
				}
			}
			return false
		}
		if reach(gate) {
			out = append(out, gate)
		}
	}
	sort.Strings(out)
	return out
}

// NodeTypes lists the nodes with their type and, for agents, whether a run happens there.
func (g *Graph) NodeList() []struct{ ID, Type, Gate, Consumes string } {
	var o []struct{ ID, Type, Gate, Consumes string }
	for _, n := range g.Nodes {
		o = append(o, struct{ ID, Type, Gate, Consumes string }{n.ID, n.Type, n.Cfg.Gate, n.Cfg.Consumes})
	}
	return o
}
