package engine_test

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/engine"
	"agent_orchestrator/pkg/engine/fakes"
	"agent_orchestrator/pkg/store/dbtest"
)

// The move family (owner's note): every path a card can take must respect the gates and keep the Inbox and the card in step.
// This is a table, not a list of cases: every position a card can be in x every place it can be sent. The expected answer is written here from the rules
// (workflow moves table; "Blocked returns only to the stage it came from"; a forward move needs the gates it leaves passed; Done is never a hand move),
// not read from the code. After EVERY command, accepted or refused, the invariants must hold.

type pos struct {
	name  string
	setup func(r *rig) int64
}

// script lets one rig serve all positions: the behaviour of the fake step depends on the node and on a switch the setup flips.
type script struct{ slowBuild, slowQA bool }

func (s *script) fn(sp contract.WakeSpec) fakes.Behaviour {
	slow := (sp.Node == "n3" && s.slowBuild) || (sp.Node == "n6" && s.slowQA)
	if slow {
		return fakes.Behaviour{After: time.Hour}
	}
	return fakes.Behaviour{After: 30 * time.Millisecond, Result: `{"verdict":"pass"}`}
}

func (r *rig) settle(card int64) view {
	r.t.Helper()
	var last view
	same := 0
	end := time.Now().Add(15 * time.Second)
	for time.Now().Before(end) {
		v := r.view(card)
		if v == last && v.State != "ready" && v.State != "starting" {
			same++
		} else {
			same = 0
		}
		last = v
		if same >= 6 {
			return v
		}
		time.Sleep(40 * time.Millisecond)
	}
	r.t.Fatalf("card %d did not settle: %+v", card, last)
	return last
}

func (r *rig) approve(card int64) {
	r.t.Helper()
	c := r.gate(card)
	c.Kind = "approve"
	if _, err := r.cmd(c); err != nil {
		r.t.Fatal(err)
	}
}

// invariants: the card and the Inbox are in step, and no gate was skipped.
func (r *rig) invariants(card int64, label string) view {
	r.t.Helper()
	v := r.settle(card)
	open := r.count(`SELECT count(*) FROM ao.inbox_items WHERE card_id=$1 AND kind='approval' AND status='open'`, card)
	switch {
	case v.State == "waiting_gate" && open != 1:
		r.t.Errorf("%s: the card waits at a gate and the Inbox has %d open approval items (want 1)", label, open)
	case v.State != "waiting_gate" && open != 0:
		r.t.Errorf("%s: the card is %s and the Inbox still has %d open approval items (a stale request)", label, v.State, open)
	}
	if v.State == "waiting_gate" {
		if n := r.count(`SELECT count(*) FROM ao.inbox_items WHERE card_id=$1 AND kind='approval' AND status='open' AND gate_node_id=$2`, card, v.Node); n != 1 {
			r.t.Errorf("%s: the open approval item is not for the gate the card waits at (%s)", label, v.Node)
		}
	}
	fail := r.count(`SELECT count(*) FROM ao.inbox_items WHERE card_id=$1 AND kind='failure' AND status='open'`, card)
	if v.State == "blocked" && fail != 1 && !strings.Contains(v.Detail, "Moved to Blocked") && !strings.Contains(v.Detail, "Cancelled") {
		r.t.Errorf("%s: blocked card without one open failure item (%d)", label, fail)
	}
	if v.State != "blocked" && fail != 0 {
		r.t.Errorf("%s: the card is %s and the Inbox still lists it as failed (%d open failure items)", label, v.State, fail)
	}
	if v.State != "idle" && (v.Stage == "qa" || v.Stage == "done") {
		if n := r.count(`SELECT count(*) FROM ao.decisions d JOIN ao.cards c ON c.id=d.card_id WHERE d.card_id=$1 AND d.kind='gate' AND d.gate_node_id='n4' AND d.status='decided' AND d.chosen='approve' AND d.placement=c.placement_seq`, card); n != 1 {
			r.t.Errorf("%s: the card is in %s and the Build gate has %d current approvals: a gate was skipped", label, v.Stage, n)
		}
	}
	return v
}

func TestEveryMoveFromEveryPositionRespectsTheGatesAndKeepsTheInboxInStep(t *testing.T) {
	r := newRig(t, engine.Config{})
	r.pool.Exec(r.ctx, `UPDATE ao.projects SET wip_limit=1000, max_agents=1000; UPDATE ao.settings SET value='1000' WHERE key='max_agents_global'`)
	sc := &script{}
	r.fl.Script = sc.fn
	cancel := func(id int64) {
		if _, err := r.cmd(contract.Command{Kind: "cancel", Card: id}); err != nil {
			t.Fatal(err)
		}
	}
	blockByHand := func(id int64) {
		if _, err := r.cmd(contract.Command{Kind: "move", Card: id, ToStage: "blocked", Reason: "parked"}); err != nil {
			t.Fatal(err)
		}
	}
	positions := []pos{
		{"backlog", func(r *rig) int64 { return r.card("demo", "p") }},
		{"build_running", func(r *rig) int64 {
			sc.slowBuild, sc.slowQA = true, false
			id := r.card("demo", "p")
			r.move(id, "build")
			r.waitState(id, "running", 10*time.Second)
			return id
		}},
		{"build_gate", func(r *rig) int64 {
			sc.slowBuild, sc.slowQA = false, false
			id := r.card("demo", "p")
			r.move(id, "build")
			r.waitState(id, "waiting_gate", 10*time.Second)
			return id
		}},
		{"qa_running", func(r *rig) int64 {
			sc.slowBuild, sc.slowQA = false, true
			id := r.card("demo", "p")
			r.move(id, "build")
			r.waitState(id, "waiting_gate", 10*time.Second)
			r.approve(id)
			r.waitState(id, "running", 10*time.Second)
			return id
		}},
		{"blocked_from_build", func(r *rig) int64 {
			sc.slowBuild, sc.slowQA = true, false
			id := r.card("demo", "p")
			r.move(id, "build")
			r.waitState(id, "running", 10*time.Second)
			cancel(id)
			return id
		}},
		{"blocked_from_qa", func(r *rig) int64 {
			sc.slowBuild, sc.slowQA = false, true
			id := r.card("demo", "p")
			r.move(id, "build")
			r.waitState(id, "waiting_gate", 10*time.Second)
			r.approve(id)
			r.waitState(id, "running", 10*time.Second)
			cancel(id)
			return id
		}},
		{"blocked_from_gate", func(r *rig) int64 {
			sc.slowBuild, sc.slowQA = false, false
			id := r.card("demo", "p")
			r.move(id, "build")
			r.waitState(id, "waiting_gate", 10*time.Second)
			blockByHand(id)
			return id
		}},
		{"done", func(r *rig) int64 {
			sc.slowBuild, sc.slowQA = false, false
			id := r.card("demo", "p")
			r.move(id, "build")
			r.waitState(id, "waiting_gate", 10*time.Second)
			r.approve(id)
			r.waitState(id, "done", 10*time.Second)
			return id
		}},
	}
	// what the rules say, per position and target. "yes": the move is accepted. Anything else is refused with words.
	allowed := map[string]map[string]bool{
		"backlog":            {"build": true},
		"build_running":      {"backlog": true, "blocked": true},
		"build_gate":         {"backlog": true, "blocked": true},
		"qa_running":         {"backlog": true, "build": true, "blocked": true},
		"blocked_from_build": {"backlog": true, "build": true},
		"blocked_from_qa":    {"backlog": true, "qa": true},
		"blocked_from_gate":  {"backlog": true, "build": true},
		"done":               {"backlog": true},
	}
	for _, p := range positions {
		for _, target := range []string{"backlog", "build", "qa", "blocked", "done"} {
			p, target := p, target
			t.Run(p.name+"_to_"+target, func(t *testing.T) {
				id := p.setup(r)
				r.invariants(id, p.name+" (before)")
				before := r.view(id)
				cmd := contract.Command{Kind: "move", Card: id, ToStage: target}
				if target == "blocked" {
					cmd.Reason = "test reason"
				}
				_, err := r.cmd(cmd)
				want := allowed[p.name][target]
				switch {
				case want && err != nil:
					t.Errorf("the rules allow %s -> %s, the engine refused: %v", p.name, target, err)
				case !want && err == nil:
					t.Errorf("the rules forbid %s -> %s, the engine accepted it (card now %+v)", p.name, target, r.view(id))
				case !want:
					if rf, ok := err.(contract.Refusal); !ok || rf.Code != 409 || len(rf.Text) < 10 {
						t.Errorf("a refusal must be a 409 with words: %v", err)
					}
				}
				after := r.invariants(id, fmt.Sprintf("%s -> %s", p.name, target))
				if !want && (after.State != before.State || after.Stage != before.Stage) {
					t.Errorf("a refused move changed the card: %+v -> %+v", before, after)
				}
				if want {
					switch target {
					case "backlog":
						if after.State != "idle" {
							t.Errorf("after the move to Backlog the card is %s", after.State)
						}
					case "blocked":
						if after.State != "blocked" {
							t.Errorf("after the move to Blocked the card is %s", after.State)
						}
					case "build", "qa":
						if after.State == "idle" || after.State == "blocked" || after.Stage != target {
							t.Errorf("after the move to %s the card is %+v", target, after)
						}
					}
				}
				// a stale approval request (any archived one) can never be answered
				rows, _ := r.pool.Query(r.ctx, `SELECT id FROM ao.inbox_items WHERE card_id=$1 AND kind='approval' AND status<>'open'`, id)
				var stale []int64
				for rows.Next() {
					var x int64
					rows.Scan(&x)
					stale = append(stale, x)
				}
				rows.Close()
				owners := func() int { // what a stale click could add: a decision of the owner (the card may move on by itself meanwhile: its run ends; that is not the click)
					return r.count(`SELECT count(*) FROM ao.decisions WHERE card_id=$1 AND decided_by=$2`, id, r.user)
				}
				decided := owners()
				for _, item := range stale {
					c := r.gate(id)
					c.Kind, c.Item, c.Placement = "approve", item, 0
					if _, err := r.cmd(c); err == nil {
						t.Errorf("approving the closed Inbox item %d was accepted", item)
					}
				}
				if len(stale) > 0 {
					r.invariants(id, "after stale approvals")
					if n := owners(); n != decided {
						t.Errorf("a stale approval was recorded as a decision of the owner (%d -> %d)", decided, n)
					}
				}
			})
		}
	}
}

// Revisited gate: the card leaves the gate and comes back to it. The second visit needs its own request in the Inbox, and the first request stays closed.
func TestARevisitedGateAsksAgainAndTheOldRequestStaysDead(t *testing.T) {
	r := newRig(t, engine.Config{})
	sc := &script{}
	r.fl.Script = sc.fn
	id := r.card("demo", "revisit")
	r.move(id, "build")
	r.waitState(id, "waiting_gate", 10*time.Second)
	var first int64
	r.pool.QueryRow(r.ctx, `SELECT id FROM ao.inbox_items WHERE card_id=$1 AND status='open'`, id).Scan(&first)
	if err := r.move(id, "backlog"); err != nil {
		t.Fatal(err)
	}
	if n := r.count(`SELECT count(*) FROM ao.inbox_items WHERE card_id=$1 AND status='open'`, id); n != 0 {
		t.Fatalf("the card left the gate and %d requests are still open", n)
	}
	if n := r.count(`SELECT count(*) FROM ao.history WHERE card_id=$1 AND action='gate.withdrawn'`, id); n != 1 {
		t.Fatalf("closing the request must leave a history row (gate.withdrawn): %d", n)
	}
	r.move(id, "build")
	r.waitState(id, "waiting_gate", 10*time.Second)
	if n := r.count(`SELECT count(*) FROM ao.inbox_items WHERE card_id=$1 AND status='open' AND kind='approval'`, id); n != 1 {
		t.Fatalf("second visit: %d open requests, want 1", n)
	}
	c := r.gate(id)
	c.Kind, c.Item = "approve", first
	if _, err := r.cmd(c); err == nil {
		t.Fatal("the first (closed) request approved the second visit")
	}
	if v := r.view(id); v.State != "waiting_gate" {
		t.Fatalf("%+v", v)
	}
	var second int64
	r.pool.QueryRow(r.ctx, `SELECT id FROM ao.inbox_items WHERE card_id=$1 AND status='open'`, id).Scan(&second)
	c.ID, c.Item = "", second
	if _, err := r.cmd(c); err != nil {
		t.Fatalf("the open request must work: %v", err)
	}
	r.waitState(id, "done", 10*time.Second)
	if n := r.count(`SELECT count(*) FROM ao.decisions WHERE card_id=$1 AND kind='gate' AND chosen='approve'`, id); n != 1 {
		t.Fatalf("one approval expected, got %d", n)
	}
}

// A passed gate is voided when the card re-enters the stage it guards: after QA sends the card back to Build, the hand move forward needs the gate again.
func TestAGatePassedBeforeAReturnToBuildNeedsPassingAgain(t *testing.T) {
	r := newRig(t, engine.Config{})
	sc := &script{slowQA: true}
	r.fl.Script = sc.fn
	id := r.card("demo", "again")
	r.move(id, "build")
	r.waitState(id, "waiting_gate", 10*time.Second)
	r.approve(id)
	r.waitState(id, "running", 10*time.Second)
	if err := r.move(id, "build"); err != nil { // QA -> Build by hand
		t.Fatal(err)
	}
	if n := r.count(`SELECT count(*) FROM ao.decisions WHERE card_id=$1 AND kind='gate' AND chosen='approve' AND status='decided'`, id); n != 0 {
		t.Fatalf("the approval of the old work is still current after the card re-entered Build: %d", n)
	}
	r.waitState(id, "waiting_gate", 10*time.Second)
	if n := r.count(`SELECT count(*) FROM ao.inbox_items WHERE card_id=$1 AND status='open' AND kind='approval'`, id); n != 1 {
		t.Fatalf("the new work was not put to the owner: %d open requests", n)
	}
}

// Re-run on a Blocked card that was waiting at a gate: the gate asks again.
func TestRerunAtABlockedGateAsksAgain(t *testing.T) {
	r := newRig(t, engine.Config{})
	id := r.card("demo", "timeout")
	r.move(id, "build")
	r.waitState(id, "waiting_gate", 10*time.Second)
	r.cmd(contract.Command{Kind: "move", Card: id, ToStage: "blocked", Reason: "parked"}) // blocked by hand: a gate has no timer, so only the owner or a failure takes a card out of its wait
	r.waitState(id, "blocked", 10*time.Second)
	if n := r.count(`SELECT count(*) FROM ao.inbox_items WHERE card_id=$1 AND status='open' AND kind='approval'`, id); n != 0 {
		t.Fatalf("a blocked gate left %d open approval requests", n)
	}
	if _, err := r.cmd(contract.Command{Kind: "rerun", Card: id}); err != nil {
		t.Fatal(err)
	}
	r.waitState(id, "waiting_gate", 10*time.Second)
	if n := r.count(`SELECT count(*) FROM ao.inbox_items WHERE card_id=$1 AND status='open' AND kind='approval'`, id); n != 1 {
		t.Fatalf("the gate asked again and the Inbox has %d open requests", n)
	}
	if n := r.count(`SELECT count(*) FROM ao.inbox_items WHERE card_id=$1 AND kind='failure' AND status='open'`, id); n != 0 {
		t.Fatalf("Re-run left the failure item open: %d", n)
	}
}

// Placing a card binds the workflow to the project first. A project that has no environment refuses the placement in words,
// instead of placing the card and blocking it at its first step.
func TestPlacingRefusesAProjectThatCannotRunItsWorkflow(t *testing.T) {
	r := newRig(t, engine.Config{})
	dbtest.UnownEnvs(t, r.ctx, r.pool, "p.slug='demo'") // a state the data refuses (0705); the placement's refusal stays the defence
	id := r.card("demo", "unbound")
	err := r.move(id, "build")
	if rf, ok := err.(contract.Refusal); !ok || rf.Code != 409 || !strings.Contains(rf.Text, "no environment") {
		t.Fatalf("placing in a project with no environment: %v", err)
	}
	if v := r.view(id); v.State != "idle" {
		t.Fatalf("the refused placement changed the card: %+v", v)
	}
}
