package gate

import (
	"strings"
	"testing"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/engine/fakes"
)

// A graph the real software workflow cannot stand in for (ci/engine/graphs/gt-moves.json): three working stages with a gate in two of them, a moves table that lets the owner and a reviewer move
// by hand from Refine straight to Done, a back edge to a node INSIDE a stage, and a rework path that only a back edge leads to. Moves are editable in the GUI and the
// validator allows all of this, so the engine's rules have to hold on it: the real graph has only one stage that leads to Done, and a back edge that always lands on a stage node.

const movesGraph = "../graphs/gt-moves.json"

func reviewer(w *World) Who { return Who{"reviewer", false, w.Member} }

// passRun ends the card's live run with a passing verdict and lets the engine go on.
func passRun(w *World, id int64) {
	w.T.Helper()
	if !w.Finish(id, fakes.Exit{Result: PassResult("pass")}) {
		w.T.Fatalf("no live run: %s", w.View(id))
	}
	w.Settle()
}

// toDone walks a card placed in Refine through every gate to Done, as the owner.
func toDone(w *World, id int64) {
	w.T.Helper()
	for i := 0; i < 20 && w.View(id).State != "done"; i++ {
		w.Settle()
		switch w.View(id).State {
		case "running":
			passRun(w, id)
		case "waiting_gate":
			if err := w.ApproveGate(id); err != nil {
				w.T.Fatal(err)
			}
			w.Settle()
		default:
			w.T.Fatalf("stuck: %s", w.View(id))
		}
	}
	if w.View(id).State != "done" {
		w.T.Fatalf("did not reach Done: %s", w.View(id))
	}
}

// A move to Done needs every gate on the way, not only the exit gates of the stage the card leaves (design 4.9: "Done: every gate on the way passed"). From Refine the way leads
// through the Build gate and the QA gate; the first stage has no gate of its own.
func TestAHandMoveToDoneFromAnEarlyStageNeedsEveryGateOnTheWay(t *testing.T) {
	w := NewWorld(t, Options{Graph: movesGraph})
	w.CheckEvery = true
	id := w.NewCard("early to done")
	if err := w.Move(id, "refine"); err != nil {
		t.Fatal(err)
	}
	w.Settle()
	_, err := w.Cmd(w.AsOwner(), contract.Command{Kind: "move", Card: id, ToStage: "done"})
	if err == nil {
		t.Fatalf("a card in Refine was moved to Done past two gates nobody passed: %s", w.View(id))
	}
	if !strings.Contains(err.Error(), "Build gate") {
		t.Fatalf("the refusal must name the first gate that is not passed: %v", err)
	}
	// Done is the owner's, also where the table ticks it for another role (PAR-121)
	if _, err := w.Cmd(reviewer(w), contract.Command{Kind: "move", Card: id, ToStage: "done", Reason: "looks finished"}); err == nil || !strings.Contains(err.Error(), "only the owner moves") {
		t.Fatalf("a reviewer moved a card to Done, or was refused in other words: %v; %s", err, w.View(id))
	}
	if v := w.View(id); v.State == "done" {
		t.Fatalf("%s", v)
	}
}

// Approvals are given for the work they covered. A card that goes back to an earlier stage by hand must pass every gate from there on again (design 4.4 / R6): the approvals
// of the stages after it are void, also where the stage it returns to has no gate of its own (mutant supersede-only-own-stage survived the first mutation run).
func TestABackwardMoveVoidsTheApprovalsOfEveryLaterStage(t *testing.T) {
	w := NewWorld(t, Options{Graph: movesGraph})
	w.CheckEvery = true
	id := w.NewCard("back to refine")
	if err := w.Move(id, "refine"); err != nil {
		t.Fatal(err)
	}
	toDone(w, id)
	if err := w.Move(id, "refine"); err != nil { // the owner takes it back to the first stage, which has no gate
		t.Fatal(err)
	}
	if n := w.Int(`SELECT count(*) FROM ao.decisions WHERE card_id=$1 AND kind='gate' AND status='decided' AND chosen='approve'`, id); n != 0 {
		t.Fatalf("%d approvals of the first pass still stand after the card went back to Refine", n)
	}
	if _, err := w.Cmd(reviewer(w), contract.Command{Kind: "move", Card: id, ToStage: "done"}); err == nil {
		t.Fatalf("the card was moved to Done on approvals for work that is going to be done again: %s", w.View(id))
	}
}

// A counted edge (back, loop) to a node that is not a stage takes the work back to that node: the approvals of the gates after it are void, as they are when a stage is entered
// (fresh-eyes attack 8). Here the QA gate sends the work back to the first node of Build; the Build gate's approval is for work that is about to be redone, and a hand move out of
// Build may not use it.
func TestABackEdgeToANodeInsideAStageVoidsTheApprovalsAfterIt(t *testing.T) {
	w := NewWorld(t, Options{Graph: movesGraph})
	w.CheckEvery = true
	id := w.NewCard("back edge to a node")
	if err := w.Move(id, "build"); err != nil {
		t.Fatal(err)
	}
	w.Settle()
	passRun(w, id)                            // Work
	if err := w.ApproveGate(id); err != nil { // the Build gate
		t.Fatal(err)
	}
	w.Settle()
	passRun(w, id) // Check, then the QA gate waits
	v := w.View(id)
	if v.State != "waiting_gate" || v.Node != "n7" {
		t.Fatalf("the card should wait at the QA gate: %s", v)
	}
	if _, err := w.Cmd(w.AsOwner(), contract.Command{Kind: "send_back", Card: id, Node: v.Node, Placement: v.Placement, Reason: "redo the work"}); err != nil {
		t.Fatal(err)
	}
	w.Settle()
	if v := w.View(id); v.Node != "n3" || v.State != "running" || v.Stage != "build" {
		t.Fatalf("the back edge leads to Work, in Build: %s", v)
	}
	if n := w.Int(`SELECT count(*) FROM ao.decisions WHERE card_id=$1 AND gate_node_id='n4' AND status='decided' AND chosen='approve'`, id); n != 0 {
		t.Fatalf("the Build gate's approval still stands for work that is being redone")
	}
	if _, err := w.Cmd(reviewer(w), contract.Command{Kind: "move", Card: id, ToStage: "qa"}); err == nil {
		t.Fatalf("a hand move left Build on an approval for work that is being redone: %s", w.View(id))
	}
}
