package engine_test

import (
	"strings"
	"testing"
	"time"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/engine"
)

// (design 4.9, "Engine Decisions in the MVP") A waiting Decision of kind engine opens an Inbox item of kind decision, with its options as buttons, so the rarest
// card never waits with no control. "Rounds exceeded" is one: the spec needs a person. Before, the Decision stayed waiting for ever, the person was shown a failure notice
// with only Re-run, and Re-run does not answer the question.

// roundsExceeded drives a card to the point where the cap is passed: one allowed round, the second send-back needs a person.
func roundsExceeded(t *testing.T, r *rig) (card, item, decision int64) {
	t.Helper()
	r.pool.Exec(r.ctx, `UPDATE ao.projects SET review_rounds=1 WHERE slug='demo'`)
	card = r.card("demo", "rounds")
	r.move(card, "build")
	for i := 0; i < 2; i++ {
		r.waitState(card, "waiting_gate", 10*time.Second)
		c := r.gate(card)
		c.Kind, c.Reason = "send_back", "not good enough"
		if _, err := r.cmd(c); err != nil {
			t.Fatal(err)
		}
	}
	r.waitState(card, "blocked", 10*time.Second)
	return card, 0, 0
}

func TestRoundsExceededOpensADecisionItemWithButtons(t *testing.T) {
	r := newRig(t, engine.Config{})
	card, _, _ := roundsExceeded(t, r)
	var item, decision int64
	var opts string
	if err := r.pool.QueryRow(r.ctx, `SELECT id, decision_id, options::text FROM ao.inbox_items WHERE card_id=$1 AND kind='decision' AND status='open'`, card).Scan(&item, &decision, &opts); err != nil {
		t.Fatalf("a rounds Decision must open an Inbox item of kind decision: %v", err)
	}
	if !strings.Contains(opts, "continue") || !strings.Contains(opts, "stop") || decision == 0 {
		t.Fatalf("the item must carry the Decision and its options as buttons: decision %d options %s", decision, opts)
	}
	if n := r.count(`SELECT count(*) FROM ao.inbox_items WHERE card_id=$1 AND status='open'`, card); n != 1 {
		t.Fatalf("one question, one open item (no second failure notice beside it): %d", n)
	}
	if n := r.count(`SELECT count(*) FROM ao.decisions WHERE id=$1 AND kind='engine' AND status='waiting'`, decision); n != 1 {
		t.Fatal("the Decision waits for the answer")
	}
}

func TestDecidingContinueResetsTheRoundsAndSendsTheWorkBack(t *testing.T) {
	r := newRig(t, engine.Config{})
	card, _, _ := roundsExceeded(t, r)
	var item, decision int64
	r.pool.QueryRow(r.ctx, `SELECT id, decision_id FROM ao.inbox_items WHERE card_id=$1 AND kind='decision' AND status='open'`, card).Scan(&item, &decision)
	// a member cannot answer; an option the Decision does not offer is refused
	m := contract.Command{Kind: "decide", Card: card, Item: item, Option: "continue", By: contract.ActorID(r.user), Role: "owner", Decider: false, ID: "member-decide", Round: -1}
	if _, err := engine.Apply(r.ctx, r.eng, r.pool, m); err == nil || err.(contract.Refusal).Code != 403 {
		t.Fatalf("a member answered the Decision: %v", err)
	}
	if _, err := r.cmd(contract.Command{Kind: "decide", Card: card, Item: item, Option: "burn it"}); err == nil || err.(contract.Refusal).Code != 400 {
		t.Fatalf("an option the Decision does not offer: %v", err)
	}
	if _, err := r.cmd(contract.Command{Kind: "decide", Card: card, Item: item, Option: "continue"}); err != nil {
		t.Fatal(err)
	}
	if n := r.count(`SELECT count(*) FROM ao.decisions WHERE id=$1 AND status='decided' AND chosen='continue' AND decided_by=$2`, decision, r.user); n != 1 {
		t.Fatal("the Decision must be decided, by the person, with the chosen option")
	}
	if n := r.count(`SELECT count(*) FROM ao.inbox_items WHERE id=$1 AND status='resolved' AND answer='continue'`, item); n != 1 {
		t.Fatal("the item must be resolved with the answer")
	}
	if n := r.count(`SELECT count(*) FROM ao.history WHERE card_id=$1 AND action='card.unblocked' AND after->>'node'<>''`, card); n != 1 {
		t.Fatalf("the way out of Blocked leaves its own history row with its step (the report ends the wait there): %d", n)
	}
	// the work goes back to the stage owner with the count at zero: the card reaches its gate again, and the next send-back is round 1 of the new count
	r.waitState(card, "waiting_gate", 10*time.Second)
	if v := r.view(card); !strings.Contains(v.Rounds, `"n4": 1`) {
		t.Fatalf("the round count must restart at one for the work that goes back now: %s", v.Rounds)
	}
	if _, err := r.cmd(contract.Command{Kind: "decide", Card: card, Item: item, Option: "continue"}); err == nil || err.(contract.Refusal).Code != 409 {
		t.Fatalf("answering the same item twice: %v", err)
	}
}

func TestDecidingStopLeavesTheCardBlockedAndClosesTheQuestion(t *testing.T) {
	r := newRig(t, engine.Config{})
	card, _, _ := roundsExceeded(t, r)
	var item, decision int64
	r.pool.QueryRow(r.ctx, `SELECT id, decision_id FROM ao.inbox_items WHERE card_id=$1 AND kind='decision' AND status='open'`, card).Scan(&item, &decision)
	if _, err := r.cmd(contract.Command{Kind: "decide", Card: card, Item: item, Option: "stop"}); err != nil {
		t.Fatal(err)
	}
	if v := r.view(card); v.State != "blocked" {
		t.Fatalf("stop leaves the card Blocked: %+v", v)
	}
	if n := r.count(`SELECT count(*) FROM ao.decisions WHERE id=$1 AND status='decided' AND chosen='stop'`, decision); n != 1 {
		t.Fatal("the Decision must be decided: stop")
	}
	if n := r.count(`SELECT count(*) FROM ao.inbox_items WHERE card_id=$1 AND status='open'`, card); n != 0 {
		t.Fatalf("the question is answered: %d open items", n)
	}
}

// The database keeps it in step (like the approval and failure items of migration 0004): a card that a person moves out of Blocked by hand takes the question with it.
func TestMovingTheCardAwayClosesTheDecisionItemAndSupersedesTheDecision(t *testing.T) {
	r := newRig(t, engine.Config{})
	card, _, _ := roundsExceeded(t, r)
	if err := r.move(card, "backlog"); err != nil {
		t.Fatal(err)
	}
	if n := r.count(`SELECT count(*) FROM ao.inbox_items WHERE card_id=$1 AND kind='decision' AND status='open'`, card); n != 0 {
		t.Fatalf("the card left Blocked and the question is still open: %d", n)
	}
	if n := r.count(`SELECT count(*) FROM ao.decisions WHERE card_id=$1 AND kind='engine' AND status='waiting'`, card); n != 0 {
		t.Fatalf("a Decision nobody can answer any more is still waiting: %d", n)
	}
}
