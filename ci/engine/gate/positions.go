package gate

import (
	"fmt"
	"os"
	"sort"

	"agent_orchestrator/ci/engine/rules"
	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/engine"
	"agent_orchestrator/pkg/engine/fakes"
)

// Pos is a position the move table tests: how to build a card there by legitimate commands, and how the rules describe it.
type Pos struct {
	Name  string
	Build func(w *World) (card int64, p rules.Position)
	// Own: the position cannot be built next to others in one database (it fills the project's WIP or agent slots, or switches the engine off), so every cell of it gets worlds
	// of its own, made with these options.
	Own *Options
	// Transient: the position lasts only until the engine's next tick (placed and not looked at, run row written and not launched). A cell may not share the card with the cells
	// before it, because the first command's settling moves it on: every cell gets a card built for it.
	Transient bool
}

// LoadRules reads the independent statement and the graph it is about.
func LoadRules() (*rules.Graph, []rules.Rule, error) {
	raw, err := os.ReadFile("../../../seed/graphs/software.json")
	if err != nil {
		return nil, nil, err
	}
	g, err := rules.Load(raw)
	if err != nil {
		return nil, nil, err
	}
	rj, err := os.ReadFile("../rules/rules.json")
	if err != nil {
		return nil, nil, err
	}
	rs, err := rules.LoadRules(rj)
	return g, rs, err
}

func ledgerBefore(g *rules.Graph, node string) *rules.Ledger {
	l := g.NewLedger()
	for _, gate := range g.GatesBefore(node) {
		l.Approve(gate)
	}
	return l
}

// BasePositions are generated from the graph: for every node a card can rest at, how it rests there.
func BasePositions(g *rules.Graph) []Pos {
	var ps []Pos
	backlog := g.Implicit["backlog"].Key
	blocked := g.Implicit["blocked"].Key
	ps = append(ps, Pos{"backlog (never placed)", func(w *World) (int64, rules.Position) {
		id := w.NewCard("pos")
		return id, rules.Position{Name: "backlog (never placed)", Column: backlog, Passed: map[string]bool{}}
	}, nil, false})
	for _, n := range g.NodeList() {
		n := n
		stage := g.StageOf(n.ID)
		switch {
		case n.Type == "agent":
			ps = append(ps, Pos{"running@" + n.ID, func(w *World) (int64, rules.Position) {
				id := w.NewCard("pos")
				w.WalkTo(id, n.ID, "running")
				return id, rules.Position{Name: "running@" + n.ID, Column: stage, Node: n.ID, LiveRun: true, Passed: ledgerBefore(g, n.ID).Copy(), Placement: w.View(id).Placement}
			}, nil, false})
			ps = append(ps, Pos{"blocked@" + n.ID + " (agent stopped at a cap)", func(w *World) (int64, rules.Position) {
				id := w.NewCard("pos")
				w.WalkTo(id, n.ID, "running")
				w.Finish(id, fakes.Exit{Code: 15})
				w.Settle()
				return id, rules.Position{Name: "blocked@" + n.ID, Column: blocked, Node: n.ID, BlockedIn: stage, Passed: ledgerBefore(g, n.ID).Copy(), Placement: w.View(id).Placement}
			}, nil, false})
		case n.Type == "gate" && n.Gate == "agent" && n.Consumes == "": // an agent gate that uses another node's verdict has no run of its own
			ps = append(ps, Pos{"review run@" + n.ID, func(w *World) (int64, rules.Position) {
				id := w.NewCard("pos")
				w.WalkTo(id, n.ID, "running")
				return id, rules.Position{Name: "review run@" + n.ID, Column: stage, Node: n.ID, LiveRun: true, Passed: ledgerBefore(g, n.ID).Copy(), Placement: w.View(id).Placement}
			}, nil, false})
		case n.Type == "gate" && n.Gate == "owner":
			ps = append(ps, Pos{"waiting@" + n.ID, func(w *World) (int64, rules.Position) {
				id := w.NewCard("pos")
				w.WalkTo(id, n.ID, "waiting_gate")
				return id, rules.Position{Name: "waiting@" + n.ID, Column: stage, Node: n.ID, Waiting: true, Passed: ledgerBefore(g, n.ID).Copy(), Placement: w.View(id).Placement}
			}, nil, false})
			ps = append(ps, Pos{"blocked@" + n.ID + " (moved to Blocked by hand)", func(w *World) (int64, rules.Position) {
				id := w.NewCard("pos")
				w.WalkTo(id, n.ID, "waiting_gate")
				if _, err := w.Cmd(w.AsOwner(), contract.Command{Kind: "move", Card: id, ToStage: blocked, Reason: "by hand"}); err != nil {
					w.T.Fatalf("blocking by hand at %s: %v", n.ID, err)
				}
				w.Settle()
				return id, rules.Position{Name: "blocked@" + n.ID, Column: blocked, Node: n.ID, BlockedIn: stage, Passed: ledgerBefore(g, n.ID).Copy(), Placement: w.View(id).Placement}
			}, nil, false})
		case publishes(g, n.ID):
			ps = append(ps, Pos{"blocked@" + n.ID + " (the connector refused the publish)", func(w *World) (int64, rules.Position) {
				id := w.NewCard("pos")
				w.WalkTo(id, "n15", "waiting_gate")
				w.CN.PublishRefuse = true
				defer func() { w.CN.PublishRefuse = false }()
				if err := w.ApproveGate(id); err != nil {
					w.T.Fatalf("approving the publish gate: %v", err)
				}
				w.Settle()
				l := ledgerBefore(g, n.ID)
				return id, rules.Position{Name: "blocked@" + n.ID, Column: blocked, Node: n.ID, BlockedIn: stage, Passed: l.Copy(), Placement: w.View(id).Placement}
			}, nil, false})
		case n.Type == "stage":
			isDone, wip := false, false
			for _, x := range g.Nodes {
				if x.ID == n.ID {
					isDone, wip = x.Cfg.Kind == "done", x.Cfg.WIP
				}
			}
			if isDone {
				ps = append(ps, Pos{"done@" + n.ID, func(w *World) (int64, rules.Position) {
					id := w.NewCard("pos")
					w.WalkTo(id, "", "done")
					return id, rules.Position{Name: "done@" + n.ID, Column: stage, Node: n.ID, Passed: ledgerBefore(g, n.ID).Copy(), Placement: w.View(id).Placement}
				}, nil, false})
				ps = append(ps, Pos{"waiting for grades@" + n.ID, func(w *World) (int64, rules.Position) { // its criterion is not passed: the owner's wait in front of Done (fn-must M2)
					id := w.NewCard("pos")
					w.X(`UPDATE ao.card_criteria SET passed=NULL, set_by=NULL, set_at=NULL WHERE card=$1`, id)
					w.WalkTo(id, n.ID, "waiting_gate")
					return id, rules.Position{Name: "waiting for grades@" + n.ID, Column: stage, Node: n.ID, Waiting: true, Passed: ledgerBefore(g, n.ID).Copy(), Placement: w.View(id).Placement}
				}, nil, false})
			} else if wip && stage == "build" {
				ps = append(ps, Pos{"waiting for WIP@" + n.ID, func(w *World) (int64, rules.Position) {
					for i := 0; i < 2; i++ { // the project's WIP limit is 2: two holders
						h := w.NewCard("holder")
						w.WalkTo(h, "n6", "running")
					}
					id := w.NewCard("pos")
					w.WalkTo(id, n.ID, "waiting_wip")
					return id, rules.Position{Name: "waiting for WIP@" + n.ID, Column: stage, Node: n.ID, Passed: ledgerBefore(g, n.ID).Copy(), Placement: w.View(id).Placement}
				}, &Options{WipLimit: 2, MaxAgents: 50}, false})
			}
		}
	}
	ps = append(ps, stateBound(g)...)
	ps = append(ps, Pos{"backlog (after a trip to Build)", func(w *World) (int64, rules.Position) {
		id := w.NewCard("pos")
		w.WalkTo(id, "n6", "running")
		if err := w.Move(id, backlog); err != nil {
			w.T.Fatalf("to backlog: %v", err)
		}
		w.Settle()
		return id, rules.Position{Name: "backlog (after a trip to Build)", Column: backlog, Passed: map[string]bool{}, Placement: w.View(id).Placement}
	}, nil, false})
	sort.SliceStable(ps, func(i, j int) bool { return false })
	return ps
}

// Derived applies every move the rules PERMIT for the owner from a base position and describes where the card is then: positions a card reaches by hand, with the
// approvals the rules say are void. This is how "backward", "sideways" and "after a re-entry" cells come to exist without anyone listing them.
func Derived(g *rules.Graph, base Pos, bp rules.Position) []Pos {
	var out []Pos
	for _, to := range g.Columns() {
		for _, reason := range []string{"", "because"} {
			c := rules.Cell{Pos: bp, Kind: "move", Role: "owner", Decider: true, To: to, Reason: reason}
			if to != g.Implicit["blocked"].Key && reason != "" {
				continue
			}
			if o := g.Expect(c); !o.Permit {
				continue
			}
			to, reason := to, reason
			name := fmt.Sprintf("%s, then moved to %s", base.Name, to)
			out = append(out, Pos{name, func(w *World) (int64, rules.Position) {
				id, p := base.Build(w)
				if _, err := w.Cmd(w.AsOwner(), contract.Command{Kind: "move", Card: id, ToStage: to, Reason: reason}); err != nil {
					w.T.Fatalf("building %q: the move to %s was refused: %v", name, to, err)
				}
				w.Settle()
				v := w.View(id)
				np := rules.Position{Name: name, Column: to, Node: v.Node, Waiting: v.State == "waiting_gate", LiveRun: v.State == "running", Placement: v.Placement}
				l := g.NewLedger()
				l.Passed = map[string]bool{}
				for k, val := range p.Passed {
					l.Passed[k] = val
				}
				switch {
				case to == g.Implicit["backlog"].Key:
					l = g.NewLedger() // a new placement starts with nothing
					np.Node = ""
				case to == g.Implicit["blocked"].Key:
					np.BlockedIn = p.Column
					if p.Column == g.Implicit["blocked"].Key {
						np.BlockedIn = p.BlockedIn
					}
				default:
					l.Reenter(to)
				}
				np.Passed = l.Copy()
				return id, np
			}, base.Own, base.Transient})
		}
	}
	return out
}

// stateBound: the resting places a card has at the ENTRANCE of the flow that are not a gate, a finished run or Done: placed and not looked at yet, run row written and not
// launched, waiting for an agent slot, waiting because the engine is paused, waiting for the provider, waiting for the owner's answer to the agent's question, waiting for the researcher, and blocked
// with the engine's own question open (rounds exceeded). Until the gate fix round the table had none of these positions, so no command was ever tried on a card in them.
func stateBound(g *rules.Graph) []Pos {
	stage := g.StageOf("n3")
	blocked := g.Implicit["blocked"].Key
	at := func(name string, w *World, id int64) rules.Position {
		return rules.Position{Name: name, Column: stage, Node: "n3", Passed: ledgerBefore(g, "n3").Copy(), Placement: w.View(id).Placement}
	}
	place := func(w *World, id int64) {
		if err := w.Move(id, stage); err != nil {
			w.T.Fatalf("placing: %v", err)
		}
	}
	upTo := func(w *World, id int64, state string) { // tick until the card is in this state (a tick at a time: Drain would carry it further)
		for i := 0; i < 20 && w.View(id).State != state; i++ {
			if did, err := engine.Tick(w.Ctx, w.Eng); err != nil || !did {
				break
			}
		}
		if v := w.View(id); v.State != state {
			w.T.Fatalf("the card should be %s: %s", state, v)
		}
	}
	return []Pos{
		{"ready@" + g.StageOf("n3") + " (placed, no tick yet)", func(w *World) (int64, rules.Position) {
			id := w.NewCard("pos")
			place(w, id)
			p := at("ready", w, id)
			p.Node = "n2"
			return id, p
		}, nil, true},
		{"starting@n3 (run row written, container not launched)", func(w *World) (int64, rules.Position) {
			id := w.NewCard("pos")
			place(w, id)
			upTo(w, id, "starting")
			p := at("starting", w, id)
			p.LiveRun = true
			return id, p
		}, &Options{WipLimit: 50, MaxAgents: 50}, true}, // its run holds an agent slot for good: every cell has a database of its own
		{"waiting for a slot@n3", func(w *World) (int64, rules.Position) {
			holder := w.NewCard("holder")
			w.WalkTo(holder, "n3", "running")
			id := w.NewCard("pos")
			place(w, id)
			w.Settle()
			if v := w.View(id); v.State != "waiting_slot" {
				w.T.Fatalf("the project's one agent slot is taken: %s", v)
			}
			return id, at("waiting_slot", w, id)
		}, &Options{WipLimit: 50, MaxAgents: 1}, false},
		{"waiting_infra@n3 (the engine is paused)", func(w *World) (int64, rules.Position) {
			w.X(`UPDATE ao.settings SET value='true' WHERE key='paused'`)
			id := w.NewCard("pos")
			place(w, id)
			w.Settle()
			if v := w.View(id); v.State != "waiting_infra" {
				w.T.Fatalf("a paused engine starts nothing: %s", v)
			}
			return id, at("waiting_infra", w, id)
		}, &Options{WipLimit: 50, MaxAgents: 50}, false},
		{"waiting_provider@n3 (rate limit)", func(w *World) (int64, rules.Position) {
			id := w.NewCard("pos")
			w.WalkTo(id, "n3", "running")
			w.Finish(id, fakes.Exit{Code: 12})
			w.Settle()
			if v := w.View(id); v.State != "waiting_provider" {
				w.T.Fatalf("exit 12 makes the card wait for the provider: %s", v)
			}
			return id, at("waiting_provider", w, id)
		}, nil, false},
		{"waiting_owner@n3 (the agent asked and ended its turn)", func(w *World) (int64, rules.Position) {
			id, item := parkedAt(w, "pos", "n3")
			p := at("waiting_owner", w, id)
			p.Parked, p.Item = true, item
			return id, p
		}, nil, false},
		{"waiting_research@n3 (the agent waits for the researcher)", func(w *World) (int64, rules.Position) {
			id := w.NewCard("pos")
			w.WalkTo(id, "n3", "running")
			w.X(`INSERT INTO ao.card_research(card_id, run_id, question) SELECT card_id, id, 'is it so?' FROM ao.runs WHERE card_id=$1 AND status IN ('starting','running')`, id)
			w.Finish(id, fakes.Exit{Code: 0})
			w.Settle()
			if v := w.View(id); v.State != "waiting_research" {
				w.T.Fatalf("an exit 0 with no result and an open question waits for the researcher: %s", v)
			}
			return id, at("waiting_research", w, id)
		}, nil, false},
		{"blocked@n4 (rounds exceeded: the engine's question is open)", func(w *World) (int64, rules.Position) {
			id := w.NewCard("pos")
			w.WalkTo(id, "n4", "waiting_gate")
			for i := 0; i < 3 && w.View(id).State == "waiting_gate"; i++ { // the project allows 2 rounds
				v := w.View(id)
				if _, err := w.Cmd(w.AsOwner(), contract.Command{Kind: "send_back", Card: id, Node: v.Node, Placement: v.Placement, Reason: "again"}); err != nil {
					w.T.Fatal(err)
				}
				w.Settle()
				if w.View(id).State == "running" {
					w.FinishGolden(id)
					w.Settle()
				}
			}
			if v := w.View(id); v.State != "blocked" {
				w.T.Fatalf("three send-backs exceed two rounds: %s", v)
			}
			p := rules.Position{Name: "blocked@n4 rounds", Column: blocked, Node: "n4", BlockedIn: stage, Passed: ledgerBefore(g, "n4").Copy(), Placement: w.View(id).Placement, Deciding: true}
			p.Item = int64(w.Int(`SELECT id FROM ao.inbox_items WHERE card_id=$1 AND kind='decision' AND status='open'`, id))
			return id, p
		}, nil, false},
	}
}

func publishes(g *rules.Graph, id string) bool {
	n, _ := g.N(id)
	return n.Type == "connector" && n.Action == "publish"
}
