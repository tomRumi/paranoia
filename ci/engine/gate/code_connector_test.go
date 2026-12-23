package gate

import (
	"strings"
	"testing"

	"agent_orchestrator/pkg/engine/fakes"
)

// LLD 4.2, R17, R20: a project whose connector is of the code profile runs the same workflow. Its restore points are the card's branch (branch_open; main changes only by the merge),
// and its publish is the card's merge request and the merge, which the connector makes only once the request's CI is green. The CI result is the card's ci_run evidence; a fence
// request goes to the owner as one Inbox notice with its link, and the card goes on by itself once the owner merged it.
func TestACodeProjectsCardGoesThroughItsBranchMergeRequestAndCI(t *testing.T) {
	w := NewWorld(t, Options{})
	host := &fakes.CodeHost{CI: "pending", Fence: true}
	w.CN.Code = host
	host.CI = "success" // green at the step after Implement
	id := atTheGate(t, w, "code card")
	key := w.Str(`SELECT p.prefix||'-'||c.no FROM ao.cards c JOIN ao.projects p ON p.id=c.project_id WHERE c.id=$1`, id)
	if n := w.CN.Calls("restore_point"); n != 0 {
		t.Fatalf("a code connector was asked for %d site restore points", n)
	}
	if b := w.Str(`SELECT output->>'branch' FROM ao.effects WHERE kind='restore_point' AND card_id=$1 AND status='done' ORDER BY ended_at LIMIT 1`, id); b != "card/"+key {
		t.Fatalf("the Implement step's restore point is %q, want the card's branch card/%s", b, key)
	}
	host.CI = "pending"
	if err := w.ApproveGate(id); err != nil {
		t.Fatal(err)
	}
	due := func() { w.X(`UPDATE ao.cards SET due_at=now() WHERE id=$1 AND state='ready'`, id); w.Drain() } // the recheck, or the webhook's wake (pkg/broker webhook.go)
	w.Drain()
	green := `SELECT count(*) FROM ao.evidence WHERE card_id=$1 AND kind='ci_run' AND title LIKE 'CI success for %' AND body LIKE 'ci.yml: success http://fake/runs/%'`
	if v := w.View(id); !strings.Contains(v.Detail, "Waiting for the checks of") || w.Int(green, id) != 1 {
		t.Fatalf("while the CI runs: %s (%s), ci_run rows %d", v.State, v.Detail, w.Int(green, id))
	}
	host.CI = "success"
	due()
	due() // asked twice: one notice, one evidence row
	if v := w.View(id); !strings.Contains(v.Detail, "Waiting for the owner to merge http://fake/pulls/"+key) {
		t.Fatalf("a green fence request: %s (%s)", v.State, v.Detail)
	}
	if n := w.Int(`SELECT count(*) FROM ao.inbox_items WHERE card_id=$1 AND kind='notice' AND status='open' AND title LIKE 'Merge %' AND body LIKE '%protected (fence) path%'`, id); n != 1 {
		t.Fatalf("owner notices for the fence request: %d, want 1", n)
	}
	if n := w.Int(green, id); n != 1 { // the step after Implement and Publish saw the same commit green
		t.Fatalf("ci_run evidence rows: %d, want 1", n)
	}
	if w.CN.Merged(key) {
		t.Fatal("the engine merged a fence request")
	}
	host.OwnerMerged = true // the owner merges it in the code host
	due()
	if st := w.Str(`SELECT status FROM ao.effects WHERE kind='publish' AND card_id=$1`, id); st != "done" {
		t.Fatalf("after the owner's merge the publish is %q", st)
	}
	if n := w.Int(`SELECT count(*) FROM ao.inbox_items WHERE card_id=$1 AND kind='notice' AND status='open'`, id); n != 0 {
		t.Fatalf("the owner's notice is still open after the merge")
	}
	w.WalkTo(id, "", "done")
	w.RequireHealthy("after a code card")

	// a plain request: merged by the engine as soon as its CI is green, with no notice
	host.Fence, host.CI = false, "success"
	plain := atTheGate(t, w, "plain code card")
	pk := w.Str(`SELECT p.prefix||'-'||c.no FROM ao.cards c JOIN ao.projects p ON p.id=c.project_id WHERE c.id=$1`, plain)
	w.WalkTo(plain, "", "done")
	if !w.CN.Merged(pk) || w.Int(`SELECT count(*) FROM ao.inbox_items WHERE card_id=$1 AND kind='notice'`, plain) != 0 {
		t.Fatalf("a green plain request: merged %v", w.CN.Merged(pk))
	}
}

// A red CI at Publish and a refusal of the host: the red goes back to the engineer and nothing is merged; the refusal Blocks in words.
func TestACodeProjectsRedCIGoesBackAndARefusalBlocksInWords(t *testing.T) {
	w := NewWorld(t, Options{})
	host := &fakes.CodeHost{CI: "success"}
	w.CN.Code = host
	id := atTheGate(t, w, "red code card")
	host.CI = "failure"
	if err := w.ApproveGate(id); err != nil {
		t.Fatal(err)
	}
	w.Drain()
	key := w.Str(`SELECT p.prefix||'-'||c.no FROM ao.cards c JOIN ao.projects p ON p.id=c.project_id WHERE c.id=$1`, id)
	if v := w.View(id); v.State == "blocked" || w.CN.Merged(key) {
		t.Fatalf("a red CI at Publish: %s (%s)", v.State, v.Detail)
	}
	if n := w.Int(`SELECT count(*) FROM ao.evidence WHERE card_id=$1 AND kind='ci_run' AND title LIKE 'CI failure for %'`, id); n != 1 {
		t.Fatalf("ci_run rows of the red CI: %d", n)
	}
	host.CI, host.Refuse = "success", "Forgejo refused the merge (HTTP 403): the bot may not merge"
	w.WalkTo(id, "n15", "waiting_gate")
	if err := w.ApproveGate(id); err != nil {
		t.Fatal(err)
	}
	w.Drain()
	if v := w.View(id); v.State != "blocked" || !strings.Contains(v.Detail, "the bot may not merge") {
		t.Fatalf("a refused merge: %s (%s)", v.State, v.Detail)
	}
}

// A connector's words end in a full stop and the engine's sentence goes on after them: the card's words never carry two ("main.. Nothing was merged").
func TestARefusedMergeDetailEndsWithOneFullStop(t *testing.T) {
	w := NewWorld(t, Options{})
	host := &fakes.CodeHost{CI: "success", Refuse: "Forgejo cannot merge pull request 1: the branch has nothing to merge into main."}
	w.CN.Code = host
	id := atTheGate(t, w, "empty code card")
	if err := w.ApproveGate(id); err != nil {
		t.Fatal(err)
	}
	w.Drain()
	if v := w.View(id); v.State != "blocked" || !strings.Contains(v.Detail, "nothing to merge into main. Nothing was merged.") || strings.Contains(v.Detail, "..") {
		t.Fatalf("a refused merge whose words end in a full stop: %s (%s)", v.State, v.Detail)
	}
}

// The host has not finished checking whether the request can be merged (pending): the card is not Blocked, it shows the connector's words, looks again at a set time, and merges on the look after the host is ready.
func TestACodeProjectsPendingMergeWaitsAndThenMerges(t *testing.T) {
	w := NewWorld(t, Options{})
	host := &fakes.CodeHost{CI: "success", Pending: true}
	w.CN.Code = host
	id := atTheGate(t, w, "pending code card")
	key := w.Str(`SELECT p.prefix||'-'||c.no FROM ao.cards c JOIN ao.projects p ON p.id=c.project_id WHERE c.id=$1`, id)
	if err := w.ApproveGate(id); err != nil {
		t.Fatal(err)
	}
	w.Drain()
	v := w.View(id)
	if v.State == "blocked" || v.Detail != "Forgejo is still checking whether pull request 1 can be merged." || w.Int(`SELECT count(*) FROM ao.cards WHERE id=$1 AND due_at IS NOT NULL`, id) != 1 || w.CN.Merged(key) {
		t.Fatalf("a pending merge: %s (%s), merged %v", v.State, v.Detail, w.CN.Merged(key))
	}
	host.Pending = false
	w.X(`UPDATE ao.cards SET due_at=now() WHERE id=$1 AND state='ready'`, id)
	w.Drain()
	if !w.CN.Merged(key) {
		t.Fatalf("after the host finished: %s (%s)", w.View(id).State, w.View(id).Detail)
	}
}
