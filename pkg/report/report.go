// Package report says where the time and the tokens of a period went, per workflow step and per agent. It returns items (runs, send-backs, slices of time);
// every figure is a count or a sum of the items its list shows, so a figure and its list cannot disagree. Compute reads nothing but its arguments.
package report

import (
	"cmp"
	"slices"
	"strings"
	"time"

	"agent_orchestrator/pkg/graph"
)

// Data is what the report is computed from: rows as Load reads them.
type Data struct {
	Cards    []Card
	Runs     []RunRow
	History  []HistRow // of the cards, in id order: every row that moves, blocks, frees or sends back a card
	Waits    []Wait    // open questions, approvals, decisions and failure notices about a card
	Versions map[int64]Version
}

type Card struct {
	ID      int64
	Key     string
	State   string
	Version int64
	Project string // its slug
}

type RunRow struct {
	ID, Card, Version, Agent                              int64 // Card 0: a chat or check run
	Kind, Node, Status, AgentName, Model, Reason, Harness string
	Attempt                                               int
	PrevFailed                                            bool // the attempt before this one, same card, step and round, failed
	Created, Started, Ended                               time.Time
	Calls, In, Out, Cached                                int64
}

type HistRow struct {
	Card                      int64
	Action, Stage, Node, Back string
	Summary, GateNode         string
	Version                   int64 // of the workflow, as the engine wrote it; 0: a row from before it did
	At                        time.Time
	// of a send-back: who wrote the row (kind and name of the actor), the agent of the run it names, and for a condition's the newest ok run of the card before it
	ActorKind, ActorName, RunAgent, SaidBy, SaidVerdict, Said string
}

type Wait struct {
	Card     int64
	From, To time.Time // To zero: still open
}

type Version struct {
	Workflow int64
	Name     string
	Graph    *graph.Graph
}

// Step is one step of one workflow, all its versions together. Name "": the history does not say which step.
type Step struct {
	Workflow int64
	Name     string
}

type Run struct {
	RunRow
	CardKey                 string
	Step                    Step
	InPeriod                bool      // created in the period: only these are counted as runs
	Failed, Repeated, Known bool      // Known: its tokens and model calls were reported
	From, To                time.Time // the part of its working time that lies in the period (zero: none)
}

func (r Run) Worked() time.Duration { return r.To.Sub(r.From) }

// The kinds of a send-back. KindUnknown is a connector's send-back from before the history said why.
const (
	KindGate      = "gate"
	KindEvidence  = "evidence"
	KindCondition = "condition"
	KindCI        = "ci"
	KindConflict  = "conflict"
	KindUnseen    = "unseen"
	KindUnknown   = "unknown"
)

type SendBack struct {
	At           time.Time
	Card         int64
	CardKey      string
	Step         Step
	Kind, Reason string
	// Who sent it back: ByOwner (a person), ByCI, ByParanoia or the agent's name. Why is what was said about it, without the step's name; "": nothing was.
	Who, Why string
}

// The senders of a send-back that are no agent.
const (
	ByOwner    = "owner"
	ByCI       = "CI"
	ByParanoia = "Paranoia"
)

// What a slice of a card's time at a step was.
const (
	Worked = "worked"
	Answer = "answer"
	Rest   = "rest"
	NoStep = "unknown" // the card was at some step, the history does not name it
)

type Slice struct {
	Card     int64
	CardKey  string
	Step     Step
	What     string
	From, To time.Time
}

func (s Slice) Length() time.Duration { return s.To.Sub(s.From) }

type Workflow struct {
	ID    int64
	Name  string
	Steps []string // in the order of its newest graph; "" last, for what names no step
}

type Report struct {
	From, To  time.Time
	Runs      []Run
	SendBacks []SendBack
	Slices    []Slice
	Workflows []Workflow
	Projects  map[int64]string // the slug of each card's project
}

var failed = map[string]bool{"failed": true, "timeout": true, "lost": true, "stopped": true, "cancelled": true}

// Compute builds the report of [from, to) from the rows.
func Compute(d Data, from, to time.Time) *Report {
	m := &maker{d: d, r: &Report{From: from, To: to, Projects: map[int64]string{}}, cards: map[int64]Card{}, runs: map[int64][]RunRow{}}
	for _, c := range d.Cards {
		m.cards[c.ID] = c
		m.r.Projects[c.ID] = c.Project
	}
	for _, x := range d.Runs {
		if x.Card != 0 {
			m.runs[x.Card] = append(m.runs[x.Card], x)
		}
	}
	m.addRuns()
	m.addSlices()
	m.addSendBacks()
	m.r.workflows(d)
	return m.r
}

// maker is the report being built, with the rows by card.
type maker struct {
	d     Data
	r     *Report
	cards map[int64]Card
	runs  map[int64][]RunRow
}

// versionAt is the workflow version a card ran at a moment: that of its newest run created by then, else the card's own.
func (m *maker) versionAt(card int64, at time.Time) int64 {
	var v int64
	var best time.Time
	for _, x := range m.runs[card] {
		if x.Version != 0 && !x.Created.After(at) && x.Created.After(best) {
			v, best = x.Version, x.Created
		}
	}
	return cmp.Or(v, m.cards[card].Version)
}

func (m *maker) step(version int64, node string) Step {
	v := m.d.Versions[version]
	s := Step{Workflow: v.Workflow}
	if v.Graph != nil && node != "" {
		if n := v.Graph.Node(node); n != nil {
			s.Name = n.Cfg.Name
		} else {
			s.Name = node
		}
	}
	return s
}

// clip cuts a stretch to the period; b zero: still going.
func (m *maker) clip(a, b time.Time) span {
	if a.Before(m.r.From) {
		a = m.r.From
	}
	if b.IsZero() || b.After(m.r.To) {
		b = m.r.To
	}
	return span{a, b}
}

func (m *maker) addRuns() {
	for _, x := range m.d.Runs {
		v := Run{RunRow: x, CardKey: m.cards[x.Card].Key, InPeriod: !x.Created.Before(m.r.From) && x.Created.Before(m.r.To),
			Failed: failed[x.Status], Repeated: x.Attempt > 1 && x.PrevFailed, Known: x.Calls > 0}
		if x.Card != 0 {
			v.Step = m.step(cmp.Or(x.Version, m.cards[x.Card].Version), x.Node)
		}
		if !x.Started.IsZero() {
			if s := m.clip(x.Started, x.Ended); s.to.After(s.from) {
				v.From, v.To = s.from, s.to
			}
		}
		if v.InPeriod || !v.From.IsZero() {
			m.r.Runs = append(m.r.Runs, v)
		}
	}
}

// stays is when the card was at each step, by the rows of its history.
func (m *maker) stays(card int64, h []HistRow) map[Step]spans {
	at := map[Step]spans{}
	var cur Step
	var node string
	var since time.Time
	leave := func(t time.Time) {
		if !since.IsZero() {
			if s := m.clip(since, t); s.to.After(s.from) {
				at[cur] = append(at[cur], s)
			}
		}
		since, node = time.Time{}, ""
	}
	for _, e := range h {
		switch e.Action {
		case "card.backlog", "card.done":
			leave(e.At)
		case "card.placed", "card.enter", "card.moved":
			version := cmp.Or(e.Version, m.versionAt(card, e.At))
			backlog, blockedKey := "backlog", "blocked"
			if g := m.d.Versions[version].Graph; g != nil {
				backlog, blockedKey = g.Implicit["backlog"].Key, g.Implicit["blocked"].Key
			}
			s := m.step(version, e.Node)
			switch {
			case e.Stage == backlog:
				leave(e.At)
			case e.Node == "" && e.Stage == blockedKey: // an old hand move to Blocked: the card stays at its step
			case e.Node == "" || e.Node != node || s != cur:
				leave(e.At)
				cur, node, since = s, e.Node, e.At
			}
		}
	}
	leave(m.r.To)
	return at
}

func (m *maker) addSlices() {
	hist := map[int64][]HistRow{}
	for _, h := range m.d.History {
		hist[h.Card] = append(hist[h.Card], h)
	}
	waits := map[int64]spans{}
	for _, w := range m.d.Waits {
		waits[w.Card] = append(waits[w.Card], m.clip(w.From, w.To))
	}
	work := map[int64]map[Step]spans{} // when a run of that step was working
	for _, x := range m.r.Runs {
		if x.From.IsZero() {
			continue
		}
		if work[x.Card] == nil {
			work[x.Card] = map[Step]spans{}
		}
		work[x.Card][x.Step] = append(work[x.Card][x.Step], span{x.From, x.To})
	}
	for _, c := range m.d.Cards {
		waiting := waits[c.ID]
		for _, v := range blockedSpans(c, hist[c.ID], m.runs[c.ID]) {
			waiting = append(waiting, m.clip(v.from, v.to))
		}
		m.cardSlices(c, m.stays(c.ID, hist[c.ID]), work[c.ID], waiting.merge())
	}
	slices.SortStableFunc(m.r.Slices, func(a, b Slice) int { return cmp.Or(a.From.Compare(b.From), cmp.Compare(a.Card, b.Card)) })
}

// cardSlices cuts one card's time at its steps into worked, waiting for an answer and the rest.
func (m *maker) cardSlices(c Card, at, work map[Step]spans, waiting spans) {
	add := func(s Step, what string, sp spans) {
		for _, v := range sp {
			m.r.Slices = append(m.r.Slices, Slice{Card: c.ID, CardKey: c.Key, Step: s, What: what, From: v.from, To: v.to})
		}
	}
	steps := map[Step]bool{}
	for s := range at {
		steps[s] = true
	}
	for s := range work {
		steps[s] = true
	}
	for s := range steps {
		if s.Name == "" {
			add(s, NoStep, at[s].merge())
			continue
		}
		var elsewhere spans
		for o, sp := range at {
			if o != s && o.Name != "" {
				elsewhere = append(elsewhere, sp...)
			}
		}
		w := work[s].merge().minus(elsewhere.merge())
		stay := at[s].merge().minus(w)
		answer := stay.and(waiting)
		add(s, Worked, w)
		add(s, Answer, answer)
		add(s, Rest, stay.minus(answer))
	}
}

func (m *maker) addSendBacks() {
	for _, h := range m.d.History {
		kind := sendBackKind(h)
		if kind == "" || h.At.Before(m.r.From) || !h.At.Before(m.r.To) {
			continue
		}
		who, why := said(kind, h)
		m.r.SendBacks = append(m.r.SendBacks, SendBack{Who: who, Why: why, At: h.At, Card: h.Card, CardKey: m.cards[h.Card].Key,
			Step: m.step(cmp.Or(h.Version, m.versionAt(h.Card, h.At)), cmp.Or(h.Node, h.GateNode)), Kind: kind, Reason: h.Summary})
	}
}

// said is who sent a card back and with which words. A condition's row holds only "STEP: value": the words are those of the run that reported the value, when it can be told.
func said(kind string, h HistRow) (who, why string) {
	_, why, _ = strings.Cut(h.Summary, ": ")
	switch kind {
	case KindCI, KindConflict:
		who = ByCI
	case KindEvidence, KindUnseen, KindUnknown:
		who = ByParanoia
	case KindCondition:
		who, why = ByParanoia, ""
		_, value, _ := strings.Cut(h.Summary, ": ")
		if h.SaidBy != "" && h.SaidVerdict == value {
			who, why = h.SaidBy, h.Said
		}
	default:
		who = cmp.Or(h.RunAgent, ByParanoia)
		if h.RunAgent == "" && h.ActorKind == "agent" {
			who = h.ActorName
		}
	}
	if h.ActorKind == "user" {
		who = ByOwner
	}
	return who, strings.TrimSpace(why)
}

// sendBackKind reads the fields of a history row, never its words. "": the row is no send-back.
func sendBackKind(h HistRow) string {
	if h.Back == "held" {
		return ""
	}
	switch h.Action {
	case "gate.sent_back":
		return KindGate
	case "gate.evidence_missing":
		return KindEvidence
	case "publish.unseen":
		return KindUnseen
	case "card.routed":
		if h.Back == KindCondition {
			return KindCondition
		}
	case "connector.sent_back":
		return cmp.Or(h.Back, KindUnknown)
	}
	return ""
}

// blockedSpans: from each block to the next row or run that shows the card going on.
func blockedSpans(c Card, h []HistRow, runs []RunRow) spans {
	var out spans
	var since time.Time
	end := func(t time.Time) {
		for _, x := range runs {
			if !since.IsZero() && x.Created.After(since) && (t.IsZero() || x.Created.Before(t)) {
				t = x.Created
			}
		}
		if !since.IsZero() && !t.IsZero() {
			out = append(out, span{since, t})
		}
		since = time.Time{}
	}
	for _, e := range h {
		switch e.Action {
		case "card.blocked":
			if since.IsZero() {
				since = e.At
			}
		case "card.moved":
			if e.Stage != "blocked" && !since.IsZero() {
				end(e.At)
			}
		case "card.placed", "card.enter", "card.backlog", "card.done", "card.rerun", "card.answered", "card.unblocked", "card.routed", "card.waits_children":
			if !since.IsZero() {
				end(e.At)
			}
		}
	}
	if !since.IsZero() {
		if c.State == "blocked" {
			out = append(out, span{from: since}) // still blocked: open
		} else {
			end(time.Time{})
		}
	}
	return out
}

func (r *Report) workflows(d Data) {
	seen := map[int64]map[string]bool{}
	add := func(s Step) {
		if seen[s.Workflow] == nil {
			seen[s.Workflow] = map[string]bool{}
		}
		seen[s.Workflow][s.Name] = true
	}
	for _, x := range r.Runs {
		if x.Card != 0 {
			add(x.Step)
		}
	}
	for _, x := range r.Slices {
		if x.What != NoStep {
			add(x.Step)
		} else if seen[x.Step.Workflow] == nil {
			seen[x.Step.Workflow] = map[string]bool{} // the workflow is listed for its note, with no row for this
		}
	}
	for _, x := range r.SendBacks {
		add(x.Step)
	}
	newest := map[int64]int64{}
	for id, v := range d.Versions {
		if id > newest[v.Workflow] {
			newest[v.Workflow] = id
		}
	}
	for wf, names := range seen {
		v := d.Versions[newest[wf]]
		w := Workflow{ID: wf, Name: v.Name}
		if v.Graph != nil {
			for _, n := range v.Graph.Nodes {
				if names[n.Cfg.Name] {
					w.Steps = append(w.Steps, n.Cfg.Name)
					delete(names, n.Cfg.Name)
				}
			}
		}
		var rest []string
		for n := range names {
			if n != "" {
				rest = append(rest, n)
			}
		}
		slices.Sort(rest)
		w.Steps = append(w.Steps, rest...)
		if names[""] {
			w.Steps = append(w.Steps, "")
		}
		r.Workflows = append(r.Workflows, w)
	}
	slices.SortFunc(r.Workflows, func(a, b Workflow) int { return cmp.Or(cmp.Compare(a.Name, b.Name), cmp.Compare(a.ID, b.ID)) })
}
