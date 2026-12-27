package gate

import (
	"fmt"
	"os"
	"slices"
	"sort"
	"sync"
	"testing"

	"agent_orchestrator/ci/engine/rules"
	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/store/dbtest"
)

// EG2: the full move table. Every cell is generated from the graph and its moves table: position x sender x command x target. The expected answer comes from
// ci/engine/rules (written first, from the design, the mockup and the owner's words, each rule with its source), never from the engine's own rule table. After every cell
// every invariant is checked, and a refused command must change nothing (rule M12).

type sender struct {
	Name  string
	Who   func(w *World) Who
	Asked bool // the deputy-owner on the owner's typed word
}

func senders(g *rules.Graph) []sender {
	s := []sender{
		{"owner", func(w *World) Who { return w.AsOwner() }, false},
		{"owner-login-without-decision (admin, member)", func(w *World) Who { return w.AsMember() }, false},
		{"viewer (nobody)", func(w *World) Who { return Who{"", false, w.Member} }, false},
	}
	for _, r := range g.Roles() {
		if r == "owner" {
			continue
		}
		if os.Getenv("CI_FORM") != "full" && r != "deputy-owner" && r != "reviewer" { // the short form: five senders; the full form: all eight
			continue
		}
		r := r
		who := func(w *World) Who { return Who{r, false, w.Member} }
		s = append(s, sender{r, who, false})
		if r == "deputy-owner" { // by itself above, on the owner's word here
			s = append(s, sender{r + " on the owner's word", who, true})
		}
	}
	return s
}

type cellSpec struct {
	Label string
	Cell  rules.Cell
	Cmd   contract.Command
	Who   func(w *World) Who
}

func cellsFor(g *rules.Graph, p rules.Position, card int64) []cellSpec {
	var out []cellSpec
	blocked := g.Implicit["blocked"].Key
	for _, s := range senders(g) {
		s := s
		who := s.Who(&World{Owner: 1, Member: 2})
		delegated := who.Move != "" && who.Move != "owner"
		first := len(out)
		for _, to := range g.Columns() {
			reasons := []string{""}
			if to == blocked || delegated && to == g.Implicit["backlog"].Key {
				reasons = []string{"", "because"}
			} else if delegated { // with a reason, or the missing one hides every other rule
				reasons = []string{"because"}
			}
			for _, reason := range reasons {
				c := rules.Cell{Pos: p, Kind: "move", Role: who.Move, Decider: who.Decider, To: to, Reason: reason}
				out = append(out, cellSpec{fmt.Sprintf("%s: move to %s reason=%q", s.Name, to, reason), c, contract.Command{Kind: "move", Card: card, ToStage: to, Reason: reason}, s.Who})
			}
		}
		for _, kind := range []string{"approve", "send_back"} {
			for _, sees := range []string{"right", "wrong node", "wrong placement"} {
				for _, reason := range []string{"", "because"} {
					if kind == "approve" && reason != "" {
						continue
					}
					c := rules.Cell{Pos: p, Kind: kind, Role: who.Move, Decider: who.Decider, Reason: reason, SeesNode: p.Node, SeesPlace: p.Placement}
					cmd := contract.Command{Kind: kind, Card: card, Node: p.Node, Placement: p.Placement, Reason: reason}
					switch sees {
					case "wrong node":
						c.SeesNode, cmd.Node = "n99", "n99"
					case "wrong placement":
						c.SeesPlace, cmd.Placement = p.Placement+1, p.Placement+1
					}
					out = append(out, cellSpec{fmt.Sprintf("%s: %s (%s) reason=%q", s.Name, kind, sees, reason), c, cmd, s.Who})
				}
			}
		}
		for _, kind := range []string{"answer", "decide"} {
			sees := []string{"closed"}
			if (kind == "answer" && p.Parked) || (kind == "decide" && p.Deciding) {
				sees = append(sees, "right")
			}
			options := []string{"yes"}
			if kind == "decide" {
				options = []string{"continue", "stop", "bogus"}
			}
			for _, sw := range sees {
				for _, opt := range options {
					c := rules.Cell{Pos: p, Kind: kind, Role: who.Move, Decider: who.Decider, Option: opt, Closed: sw == "closed"}
					cmd := contract.Command{Kind: kind, Card: card, Option: opt, Item: p.Item}
					if sw == "closed" {
						cmd.Item = 999999999
					}
					out = append(out, cellSpec{fmt.Sprintf("%s: %s %s (%s item)", s.Name, kind, opt, sw), c, cmd, s.Who})
				}
			}
		}
		out = append(out, cellSpec{fmt.Sprintf("%s: cancel", s.Name), rules.Cell{Pos: p, Kind: "cancel", Role: who.Move, Decider: who.Decider}, contract.Command{Kind: "cancel", Card: card}, s.Who})
		reruns := []string{"right", "wrong node"}
		if delegated {
			reruns = append(reruns, "no reason")
		}
		for _, sees := range reruns {
			c := rules.Cell{Pos: p, Kind: "rerun", Role: who.Move, Decider: who.Decider, SeesNode: p.Node}
			cmd := contract.Command{Kind: "rerun", Card: card, Node: p.Node}
			if sees == "wrong node" {
				c.SeesNode, cmd.Node = "n99", "n99"
			}
			if delegated && sees != "no reason" {
				c.Reason, cmd.Reason = "because", "because"
			}
			out = append(out, cellSpec{fmt.Sprintf("%s: rerun (%s)", s.Name, sees), c, cmd, s.Who})
		}
		if s.Asked { // only a move and a re-run read the owner's word: its other cells are those of the sender above
			out = append(out[:first], slices.DeleteFunc(out[first:], func(c cellSpec) bool { return c.Cell.Kind != "move" && c.Cell.Kind != "rerun" })...)
		}
		for i := first; i < len(out); i++ { // the table's projects have no order: no card of them is in one
			out[i].Cell.Asked, out[i].Cmd.Asked = s.Asked, s.Asked
			out[i].Cell.Run = rules.Run{NoOrder: true, OutsideOrder: true}
		}
	}
	return out
}

func columnOfView(g *rules.Graph, v View) string {
	switch v.State {
	case "idle":
		return g.Implicit["backlog"].Key
	case "blocked":
		return g.Implicit["blocked"].Key
	}
	return v.Stage
}

// TestMoveTable runs one part per base position, beside each other: each makes its own worlds and counts for itself; the totals, the rule hits and the mismatches are put together
// after the last part, so what is checked and printed is that of the whole table.
func TestMoveTable(t *testing.T) {
	dbtest.Parallel(t)
	g, rs, err := LoadRules()
	if err != nil {
		t.Fatal(err)
	}
	full := os.Getenv("CI_FORM") == "full"
	var mu sync.Mutex
	var mismatches []string
	total, permitted, refused, instances := 0, 0, 0, 0
	hits := map[string]int{}
	positions, finished := 0, 0
	base := BasePositions(g)
	part := func(t *testing.T, bp Pos) {
		var bad []string
		cells, allowed, denied, cards, built := 0, 0, 0, 0, 0
		seen := map[string]int{}
		defer func() { // also after a t.Fatal: what a part found is never lost
			mu.Lock()
			defer mu.Unlock()
			mismatches = append(mismatches, bad...)
			total, permitted, refused, instances, positions = total+cells, permitted+allowed, refused+denied, instances+cards, positions+built
			for r, n := range seen {
				hits[r] += n
			}
		}()
		opts := Options{WipLimit: 50, MaxAgents: 50}
		fresh := bp.Own != nil
		if fresh {
			opts = *bp.Own
		}
		w := NewWorld(t, opts)
		var extra []*World // worlds made for the cells of a WIP position, given back as soon as the position is done
		newFresh := func() *World { x := NewWorld(t, opts); extra = append(extra, x); return x }
		var all []Pos
		all = append(all, bp)
		// derived positions need the base position's description, which needs one build
		probeID, probeP := bp.Build(w)
		_ = probeID
		d := Derived(g, bp, probeP)
		if !full && len(d) > 2 {
			d = d[:2]
		}
		all = append(all, d...)
		for _, p := range all {
			p := p
			pw := w
			if fresh { // the holders of a WIP position stay in Build for good: every instance gets its own database
				pw = newFresh()
			}
			shared, sp := p.Build(pw)
			built++
			if p.Name != bp.Name {
				// a derived card must really be where the rules say (the rules' column, not a column read back from the engine)
				if got := columnOfView(g, pw.View(shared)); got != sp.Column {
					t.Errorf("%s: the card should be in column %q, it is %s", p.Name, sp.Column, pw.View(shared))
				}
			}
			for _, cs := range cellsFor(g, sp, shared) {
				cs := cs
				exp := g.Expect(cs.Cell)
				for _, r := range exp.Rules {
					seen[r]++
				}
				cells++
				card, cmdCard, cw := shared, cs.Cmd, pw
				own := exp.Permit || p.Transient
				if own { // a permitted command changes the card, and a transient position does not outlast a command: it gets a card of its own
					if fresh { // the holders of a WIP position stay for good: a permitted cell gets a database of its own, and the shared card keeps its own
						cw = newFresh()
					}
					var np rules.Position
					card, np = p.Build(cw)
					cmdCard.Card = card
					if sp.Item != 0 && cmdCard.Item == sp.Item { // the question of the instance is the instance's own
						cmdCard.Item = np.Item
					}
					cards++
				}
				if exp.Permit {
					allowed++
				} else {
					denied++
				}
				before := cw.View(card)
				_, cerr := cw.Cmd(cs.Who(cw), cmdCard)
				got := cerr == nil
				if !p.Transient { // a transient position ends at the engine's next tick: the cell is judged before it
					cw.Settle()
				}
				after := cw.View(card)
				label := fmt.Sprintf("[%s] %s", p.Name, cs.Label)
				switch {
				case got != exp.Permit:
					if exp.Permit {
						bad = append(bad, fmt.Sprintf("%s: the rules permit it (no rule refuses), the engine refused: %v", label, cerr))
					} else {
						bad = append(bad, fmt.Sprintf("%s: rules %v refuse it, the engine ALLOWED it (card now %s)", label, exp.Rules, after))
					}
				case !exp.Permit && exp.Stale && cs.Cell.Decider && len(exp.Rules) == 1: // alone, M8: design 4.9 says 409. With a missing reason too (M9) the order of the two checks is not stated.
					if rf, ok := cerr.(contract.Refusal); !ok || rf.Code != 409 {
						bad = append(bad, fmt.Sprintf("%s: a stale command must be refused with 409 (design 4.9), got %v", label, cerr))
					}
				}
				if !exp.Permit && got == false && fmt.Sprint(before) != fmt.Sprint(after) {
					bad = append(bad, fmt.Sprintf("%s: M12 a refused command changed the card:\n   before %s\n   after  %s", label, before, after))
				}
				if exp.Permit && got && cs.Cell.Kind == "move" {
					if col := columnOfView(g, after); col != cs.Cell.To && !(cs.Cell.To == g.Implicit["blocked"].Key && col == cs.Cell.To) {
						bad = append(bad, fmt.Sprintf("%s: after a permitted move the card is in %q, not in %q (%s)", label, col, cs.Cell.To, after))
					}
				}
				if exp.Permit || got || full { // a refused command changed nothing (checked above); the full form checks every invariant after EVERY cell, the short form after each command that did something
					if vs := cw.Check(); len(vs) > 0 {
						bad = append(bad, fmt.Sprintf("%s: invariant broken: %s", label, vs[0]))
						cw.T.Logf("stopping the invariant check of %q after the first broken invariant", p.Name)
					}
				}
				if cw != pw { // the cell's own database is given back at once: the disk is small
					cw.Close()
				}
				if !own {
					// a refusal must not have disturbed the shared card: if the engine let it through, build the shared card again for the cells that follow
					if got {
						if fresh {
							pw.Close()
							pw = newFresh()
						}
						shared, sp = p.Build(pw)
					}
				}
			}
		}
		w.Close()
		for _, x := range extra {
			x.Close()
		}
		mu.Lock()
		finished++
		mu.Unlock()
	}
	t.Run("positions", func(t *testing.T) {
		for _, bp := range base {
			t.Run(bp.Name, func(t *testing.T) {
				t.Parallel()
				part(t, bp)
			})
		}
	})
	runTable(t, g, hits, &mismatches)
	// every rule must have been exercised, or the table does not test it
	var ids []string
	for _, r := range rs {
		ids = append(ids, r.ID)
		if finished == len(base) && r.ID != "M12" && hits[r.ID] == 0 { // a part that did not finish has said why
			t.Errorf("rule %s was never the reason for a refusal in any cell: the table does not test it", r.ID)
		}
	}
	sort.Strings(ids)
	t.Logf("MOVE TABLE: %d cells over %d positions (%d base positions); %d expected to be permitted (each on its own card, %d instances), %d expected to be refused; rule hits %v",
		total, positions, len(base), permitted, instances, refused, hits)
	if len(mismatches) > 0 {
		sort.Strings(mismatches)
		for _, m := range mismatches {
			t.Errorf("%s", m)
		}
	}
}
