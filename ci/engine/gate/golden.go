package gate

import (
	"fmt"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/engine/fakes"
)

// The golden path of the real software graph, node by node. This is how the tests put a card at a chosen position by legitimate means (commands and
// finished runs, never by writing the card's row): each agent run ends with the verdict the next node expects, each gate gets the evidence it asks for.
//
//	n3 Write scope -> n4 owner gate -> (Build) n6 Propose -> n7 agent gate (review run) -> n8 Implement -> n10 Check result -> n11 agent gate (uses n10)
//	-> (QA) n13 -> n14 condition -> n15 owner publish gate -> n16 connector -> n20 Live check -> n21 condition -> Done

// verdictAt: what a run at this node reports on the golden path.
var verdictAt = map[string]string{"n3": "pass", "n6": "pass", "n7": "approve", "n8": "pass", "n10": "approve", "n13": "pass", "n20": "pass"}

// evidenceAfter: the evidence the NEXT gate asks for, given when the run at this node ends.
var evidenceAfter = map[string][]string{
	"n6":  {EvReport},   // the engineer's proposal
	"n7":  {EvToolCall}, // the REVIEWER's own read, in its own run: the gate asks for it from the approver, not from the architect
	"n10": {EvScreenshot, EvDiff, EvArtifact},
	"n13": {EvReport},
}

// RunNodes are the nodes where a run exists.
var RunNodes = []string{"n3", "n6", "n7", "n8", "n10", "n13", "n20"}

// GateNodes are the nodes with a gate that waits for the owner.
var OwnerGates = []string{"n4", "n15"}

// FinishGolden ends the live run of the card the way the golden path wants, with the evidence for the gate that follows.
func (w *World) FinishGolden(card int64) bool {
	v := w.View(card)
	if v.State != "running" {
		return false
	}
	for _, it := range evidenceAfter[v.Node] {
		w.GiveEvidence(card, it)
	}
	return w.Finish(card, fakes.Exit{Result: PassResult(verdictAt[v.Node])})
}

// ApproveGate approves the gate the card waits at, as the owner, with the position the page would send.
func (w *World) ApproveGate(card int64) error {
	v := w.View(card)
	_, err := w.Cmd(w.AsOwner(), contract.Command{Kind: "approve", Card: card, Node: v.Node, Placement: v.Placement})
	return err
}

// WalkTo drives the card along the golden path until it is at `node` in state `state` (running, waiting_gate, done...) or fails the test after too many steps.
// A card in Backlog is first placed in Refinement.
func (w *World) WalkTo(card int64, node, state string) {
	w.T.Helper()
	for i := 0; i < 80; i++ {
		w.Settle()
		v := w.View(card)
		if v.State == "idle" {
			if err := w.Move(card, "refinement"); err != nil {
				w.T.Fatalf("placing %s: %v", v.Key, err)
			}
			continue
		}
		if node == "" && v.State == state {
			return
		}
		if v.Node == node && v.State == state {
			return
		}
		switch v.State {
		case "running":
			if !w.FinishGolden(card) {
				w.T.Fatalf("%s: running with no live container at %s", v.Key, v.Node)
			}
		case "waiting_gate":
			if err := w.ApproveGate(card); err != nil {
				w.T.Fatalf("approving %s at %s: %v", v.Key, v.Node, err)
			}
		case "done":
			w.T.Fatalf("%s reached Done before %s/%s", v.Key, node, state)
		default:
			w.T.Fatalf("%s: stuck %s (%s) at %s on the way to %s/%s", v.Key, v.State, v.Detail, v.Node, node, state)
		}
	}
	w.T.Fatalf("card %d did not reach %s/%s in 80 steps: %+v", card, node, state, w.View(card))
}

// Describe is a one-line account of a card for failure messages.
func (v View) String() string {
	return fmt.Sprintf("%s %s@%s stage=%s p%d att=%d wip=%v tag=%s from=%s rounds=%s %q", v.Key, v.State, v.Node, v.Stage, v.Placement, v.Attempts, v.Wip, v.Tag, v.BlockedFrom, v.Rounds, v.Detail)
}

// parkedCard walks a card to Propose (n6), has the agent ask the owner a question and end its turn, and returns the card and the question's Inbox item.
func parkedCard(w *World, title string) (int64, int64) { return parkedAt(w, title, "n6") }

// parkedAt does the same at any agent node.
func parkedAt(w *World, title, node string) (int64, int64) {
	w.T.Helper()
	id := w.NewCard(title)
	w.WalkTo(id, node, "running")
	item := w.Ask(id, "May I delete the old table?", `["yes","no"]`)
	if !w.Finish(id, fakes.Exit{}) { // exit 0 and no result: an agent that asked has no verdict yet
		w.T.Fatal("the run was not there to finish")
	}
	w.Settle()
	if v := w.View(id); v.State != "waiting_owner" {
		w.T.Fatalf("an agent that asked and ended its turn must park the card: %s", v)
	}
	return id, item
}
