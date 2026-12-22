package gate

import (
	"context"
	"strings"
	"sync"
	"testing"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/engine/fakes"
)

// Whose evidence counts (design 4.4 real-review rule; fresh-eyes attack 1). Every test of this file puts the evidence where the broker puts it: on the run that produced it.
// The first version of the gate tests gave evidence to the card, with no run, which is exactly why a check that looked at the whole card passed them all: the architect's
// read of the target system in Refinement satisfied the proposal gate's "Reviewer read the target system", and a reviewer could approve having read nothing.

// A reviewer that approves with nothing of its own in its run is asked ONCE to do the checks (design 4.4, finding 8 of the slice-3 review: it used to be refused and Blocked at once); if it
// approves again with nothing, the approval is refused, visibly, and the card waits for a person; a later review that did read passes.
func TestAReviewerThatReadNothingDoesNotPassTheGate(t *testing.T) {
	w := NewWorld(t, Options{})
	w.CheckEvery = true
	var mu sync.Mutex
	var woken []contract.WakeSpec
	w.FL.StartHook = func(ctx context.Context, s contract.WakeSpec) error {
		if s.Node == "n7" {
			mu.Lock()
			woken = append(woken, s)
			mu.Unlock()
		}
		return nil
	}
	id := w.NewCard("lazy reviewer")
	w.WalkTo(id, "n3", "running")
	w.GiveEvidence(id, EvToolCall) // the architect reads the target system (another agent's read: it must not count for the reviewer)
	w.WalkTo(id, "n7", "running")  // the engineer has written its proposal (n6)
	if n := w.Int(`SELECT count(*) FROM ao.tool_calls t JOIN ao.runs r ON r.id=t.run_id WHERE r.card_id=$1 AND r.node_id='n3' AND t.status='ok'`, id); n == 0 {
		t.Fatal("the test did not set up the architect's read: it proves nothing")
	}
	w.Finish(id, fakes.Exit{Result: PassResult("approve")}) // the reviewer's run has no evidence of its own
	w.Settle()
	if v := w.View(id); v.State != "running" || v.Node != "n7" {
		t.Fatalf("the first approval with no evidence is answered with one request to do the checks, not with a Blocked card: %s", v)
	}
	if n := w.Int(`SELECT count(*) FROM ao.decisions WHERE card_id=$1 AND gate_node_id='n7' AND chosen IN ('approve','refused_no_evidence')`, id); n != 0 {
		t.Fatalf("nothing is decided yet (%d decisions)", n)
	}
	mu.Lock()
	if len(woken) != 2 || woken[1].Verb != "deliver" || !woken[1].Nudge || !strings.Contains(woken[1].Message, "evidence") || strings.Contains(woken[1].Message, "no result was submitted") {
		t.Fatalf("the reviewer is woken in its own session with words about the evidence: %+v", woken)
	}
	mu.Unlock()
	w.Finish(id, fakes.Exit{Result: PassResult("approve")}) // and approves again, still with nothing
	w.Settle()
	v := w.View(id)
	if v.State != "blocked" || v.Tag != "AGENT" || v.Node != "n7" {
		t.Fatalf("a second approval with no evidence in the reviewer's own run must block the card at the gate: %s", v)
	}
	if n := w.Int(`SELECT count(*) FROM ao.decisions WHERE card_id=$1 AND gate_node_id='n7' AND chosen='approve'`, id); n != 0 {
		t.Fatalf("the database records %d approvals the evidence does not back", n)
	}
	if n := w.Int(`SELECT count(*) FROM ao.decisions WHERE card_id=$1 AND gate_node_id='n7' AND chosen='refused_no_evidence' AND status='rejected' AND run_id IS NOT NULL`, id); n != 1 {
		t.Fatalf("the refusal must be a visible Decision naming the run (%d)", n)
	}
	// Re-run: the review is asked again, this time the reviewer reads
	if _, err := w.Cmd(w.AsOwner(), cmdRerun(id, "n7")); err != nil {
		t.Fatal(err)
	}
	w.WalkTo(id, "n7", "running")
	w.FinishGolden(id)
	w.Settle()
	if v := w.View(id); v.Node != "n8" || v.State != "running" {
		t.Fatalf("the second review read the system itself and must pass: %s", v)
	}
	if n := w.Int(`SELECT count(*) FROM ao.decisions d JOIN ao.runs r ON r.id=d.run_id WHERE d.card_id=$1 AND d.gate_node_id='n7' AND d.chosen='approve' AND r.node_id='n7' AND r.kind='gate_review'`, id); n != 1 {
		t.Fatalf("the approval must name the reviewer's run (%d)", n)
	}
}

// ... and a reviewer that does the checks when it is asked passes at once, with no refusal on record.
func TestAReviewerThatReadsWhenAskedPassesTheGate(t *testing.T) {
	w := NewWorld(t, Options{})
	w.CheckEvery = true
	id := w.NewCard("reads when asked")
	w.WalkTo(id, "n7", "running")
	w.Finish(id, fakes.Exit{Result: PassResult("approve")})
	w.Settle()
	if v := w.View(id); v.State != "running" || v.Node != "n7" {
		t.Fatalf("asked once: %s", v)
	}
	w.GiveEvidence(id, EvToolCall) // this time it reads the target system
	w.Finish(id, fakes.Exit{Result: PassResult("approve")})
	w.Settle()
	if v := w.View(id); v.Node != "n8" || v.State != "running" {
		t.Fatalf("a reviewer that did the checks after being asked must pass: %s", v)
	}
	if n := w.Int(`SELECT count(*) FROM ao.decisions WHERE card_id=$1 AND gate_node_id='n7' AND chosen='refused_no_evidence'`, id); n != 0 {
		t.Fatalf("%d refusals for a reviewer that did the work", n)
	}
}

// The reviewer's own entry of the build gate (the artifact it produced when it ran the checks) must come from the check run the gate consumes. An artifact the implementer
// produced in the same placement is not the reviewer's.
func TestTheBuildGateWantsTheReviewersOwnArtifact(t *testing.T) {
	w := NewWorld(t, Options{})
	w.CheckEvery = true
	id := w.NewCard("borrowed artifact")
	w.WalkTo(id, "n8", "running")
	w.GiveEvidence(id, EvArtifact)   // produced by the implementer's run, not by the reviewer
	w.GiveEvidence(id, EvScreenshot) // a screenshot is a stored file, so the one who takes it has produced an artifact (evidence.Typed): the implementer's, here, so the reviewer's run holds none
	w.Finish(id, fakes.Exit{Result: PassResult("pass")})
	w.WalkTo(id, "n10", "running")
	w.GiveEvidence(id, EvDiff) // the reviewer's run produces only the diff
	w.Finish(id, fakes.Exit{Result: PassResult("approve")})
	w.Settle()
	if v := w.View(id); v.Node != "n8" || v.State != "running" {
		t.Fatalf("the reviewer's check run has no artifact of its own: the gate must send the work back to Implement, not pass it: %s", v)
	}
	if n := w.Int(`SELECT count(*) FROM ao.decisions WHERE card_id=$1 AND gate_node_id='n11' AND chosen='approve'`, id); n != 0 {
		t.Fatalf("%d approvals of the build gate on borrowed evidence", n)
	}
}

// Evidence is the evidence of the placement. A card that is sent back to the Backlog and placed again starts with none: what its first life produced is not what stands at the
// gate now. (The Proposal gate n7 asks for the engineer's report; the Refinement gate asks for no evidence since fn-must M1.)
func TestEvidenceOfAnEarlierPlacementDoesNotCount(t *testing.T) {
	w := NewWorld(t, Options{})
	w.CheckEvery = true
	id := w.NewCard("second life")
	w.WalkTo(id, "n7", "running") // placement 1 produced the proposal the Build gate asks for
	if err := w.Move(id, "backlog"); err != nil {
		t.Fatal(err)
	}
	if err := w.Move(id, "refinement"); err != nil {
		t.Fatal(err)
	}
	w.WalkTo(id, "n6", "running")
	w.Finish(id, fakes.Exit{Result: PassResult("pass")}) // the engineer of placement 2 attached nothing
	w.Settle()
	v := w.View(id)
	if v.Node == "n7" {
		t.Fatalf("the gate judged the work on the evidence of a placement that was thrown away: %s", v)
	}
	if v.Node != "n6" || v.Rounds == "{}" {
		t.Fatalf("evidence is missing for this placement: the gate sends the work back to the engineer and counts a round: %s", v)
	}
}

func cmdRerun(card int64, node string) contract.Command {
	return contract.Command{Kind: "rerun", Card: card, Node: node}
}

// N3 (targeted check of the gate fix round): the reviewer's own evidence is the evidence of its SESSION at this placement, not of one run. A reviewer that reads the target system, asks
// the owner a question, and approves after the answer did look itself: its read was in the run that asked. Judging only the run that approves refused it falsely. (The same cause as
// N1: one agent session spans several runs.) What still does not count: another agent's evidence, and an earlier placement's.
func TestAReviewerWhoReadBeforeAskingTheOwnerIsNotRefusedAfterTheAnswer(t *testing.T) {
	w := NewWorld(t, Options{})
	w.CheckEvery = true
	id := w.NewCard("reads, asks, approves")
	w.WalkTo(id, "n7", "running")
	w.GiveEvidence(id, EvToolCall) // the reviewer reads the target system in this run ...
	item := w.Ask(id, "May I approve with this risk?", `["yes","no"]`)
	if !w.Finish(id, fakes.Exit{}) { // ... and ends its turn by asking
		t.Fatal("the reviewer's run was not there to finish")
	}
	w.Settle()
	if v := w.View(id); v.State != "waiting_owner" || v.Node != "n7" {
		t.Fatalf("the reviewer that asked must park the card: %s", v)
	}
	if _, err := w.Cmd(w.AsOwner(), contract.Command{Kind: "answer", Card: id, Item: item, Option: "yes"}); err != nil {
		t.Fatal(err)
	}
	w.Settle()
	if v := w.View(id); v.State != "running" || v.Node != "n7" {
		t.Fatalf("the answer must wake the reviewer: %s", v)
	}
	w.Finish(id, fakes.Exit{Result: PassResult("approve")}) // the new run reads nothing more: it has the read of its session
	w.Settle()
	if v := w.View(id); v.Node != "n8" || v.State != "running" {
		t.Fatalf("a reviewer that read before it asked must pass after the answer: %s", v)
	}
	if n := w.Int(`SELECT count(*) FROM ao.decisions WHERE card_id=$1 AND gate_node_id='n7' AND chosen='refused_no_evidence'`, id); n != 0 {
		t.Fatalf("%d false refusals", n)
	}
}

// ... and the session is the reviewer's own: a read that another agent of the same placement made (the architect's, at n3) is still not the reviewer's.
func TestAnotherAgentsReadDoesNotCountForTheReviewersSession(t *testing.T) {
	w := NewWorld(t, Options{})
	w.CheckEvery = true
	id := w.NewCard("borrowed read")
	w.WalkTo(id, "n7", "running") // the architect read at n3 (the walk gave it), the engineer wrote at n6
	item := w.Ask(id, "Proceed?", `["yes","no"]`)
	w.Finish(id, fakes.Exit{})
	w.Settle()
	if _, err := w.Cmd(w.AsOwner(), contract.Command{Kind: "answer", Card: id, Item: item, Option: "yes"}); err != nil {
		t.Fatal(err)
	}
	w.Settle()
	w.Finish(id, fakes.Exit{Result: PassResult("approve")})
	w.Settle()
	if v := w.View(id); v.State != "running" || v.Node != "n7" { // asked once to do the checks (finding 8 of the slice-3 review)
		t.Fatalf("the first approval on borrowed reads is answered with one request, not with a block: %s", v)
	}
	w.Finish(id, fakes.Exit{Result: PassResult("approve")})
	w.Settle()
	if v := w.View(id); v.State != "blocked" || v.Node != "n7" {
		t.Fatalf("a reviewer that read nothing in its own session is refused whatever the other agents read: %s", v)
	}
}

// Self-approval is refused at Validate (R13: an approver with an rw step in the stage) and again at run time (design 4.4, backlog M5.2): an approval from an agent that did rw work on this card in this
// placement is refused, visibly, whatever the graph says and however complete its evidence, because it is the agent marking its own work. The graph here is a legal one; the data is made to look
// as if the reviewer had also written the change.
func TestAnApprovalFromTheAgentThatDidTheWorkIsRefused(t *testing.T) {
	w := NewWorld(t, Options{})
	w.CheckEvery = true
	id := w.NewCard("marks its own work")
	w.WalkTo(id, "n8", "running")
	w.Finish(id, fakes.Exit{Result: PassResult("pass")})
	w.WalkTo(id, "n10", "running")
	// the rw run of the implementer is, in the data, the reviewer's own
	w.X(`UPDATE ao.runs SET agent_id=(SELECT id FROM ao.agents WHERE name='reviewer') WHERE card_id=$1 AND node_id='n8'`, id)
	for _, it := range []string{EvScreenshot, EvDiff, EvArtifact} {
		w.GiveEvidence(id, it)
	}
	w.Finish(id, fakes.Exit{Result: PassResult("approve")})
	w.Settle()
	if n := w.Int(`SELECT count(*) FROM ao.decisions WHERE card_id=$1 AND gate_node_id='n11' AND chosen='refused_self_approval' AND status='rejected'`, id); n != 1 {
		t.Fatalf("the approval of the agent's own work must leave one rejected Decision refused_self_approval, got %d", n)
	}
	if n := w.Int(`SELECT count(*) FROM ao.decisions WHERE card_id=$1 AND gate_node_id='n11' AND chosen='approve'`, id); n != 0 {
		t.Fatalf("%d approvals of the agent's own work", n)
	}
	if v := w.View(id); v.State != "blocked" {
		t.Fatalf("the card waits for a person: %s", v)
	}
}
