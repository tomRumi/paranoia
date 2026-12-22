package engine_test

import (
	"strings"
	"testing"
	"time"

	"agent_orchestrator/pkg/engine"
)

// A card is Done only when every acceptance criterion row has passed (stageTick, the one place that decides Done). fn-must M2: the hold in front of Done is an owner wait like a gate's: the
// last gate passes with A2 not passed, so the card waits at the Done node in waiting_gate with ONE Inbox item "grade A2 on <card>" and no timer; the owner passes A2 and approves the item
// (the card page sends that approve after a grade), and the card is Done.
func TestADoneHoldIsOneInboxItemAndTheOwnersPassMakesTheCardDone(t *testing.T) {
	r := newRig(t, engine.Config{})
	id := r.card("demo", "criteria")
	if _, err := r.pool.Exec(r.ctx, `INSERT INTO ao.card_criteria(card,id,ordinal,text) VALUES ($1,'A2',2,'the second property')`, id); err != nil { // A1 came with the card, passed
		t.Fatal(err)
	}
	if err := r.move(id, "build"); err != nil {
		t.Fatal(err)
	}
	r.waitState(id, "waiting_gate", 10*time.Second)
	gate := r.view(id).Node
	r.approve(id)
	var v view
	for until := time.Now().Add(15 * time.Second); time.Now().Before(until); time.Sleep(50 * time.Millisecond) {
		if v = r.view(id); v.State == "waiting_gate" && v.Node != gate {
			break
		}
	}
	if v.State != "waiting_gate" || v.Node == gate || !strings.Contains(v.Detail, "grade A2") || strings.Contains(v.Detail, "A1") {
		t.Fatalf("past the last gate with A2 not passed, the card must wait for the owner at the Done node naming A2 only: %+v", v)
	}
	var title string
	if n := r.count(`SELECT count(*) FROM ao.inbox_items WHERE card_id=$1 AND kind='approval' AND status='open' AND gate_node_id=$2`, id, v.Node); n != 1 {
		t.Fatalf("the hold must be ONE open Inbox item at the Done node, found %d", n)
	}
	r.pool.QueryRow(r.ctx, `SELECT title FROM ao.inbox_items WHERE card_id=$1 AND kind='approval' AND status='open'`, id).Scan(&title)
	if !strings.HasPrefix(title, "grade A2 on ") {
		t.Fatalf("the Inbox item must say what to do: %q", title)
	}
	if n := r.count(`SELECT count(*) FROM ao.cards WHERE id=$1 AND due_at IS NULL`, id); n != 1 {
		t.Fatal("an owner wait has no timer: the card must not be polled")
	}
	r.approve(id) // Approve before the grade: the card looks again, A2 is still open, it waits again with a new item
	v = r.settle(id)
	if v.State != "waiting_gate" || r.count(`SELECT count(*) FROM ao.inbox_items WHERE card_id=$1 AND kind='approval' AND status='open'`, id) != 1 {
		t.Fatalf("approved with A2 still open: the card must wait again with one item: %+v", v)
	}
	c := r.gate(id)
	c.Kind, c.Reason = "send_back", "no"
	if _, err := r.cmd(c); err == nil || !strings.Contains(err.Error(), "nothing to send back") {
		t.Fatalf("send back at the Done hold must be refused in words, got %v", err)
	}
	if _, err := r.pool.Exec(r.ctx, `UPDATE ao.card_criteria SET passed=true, set_by='boss', set_at=now() WHERE card=$1 AND id='A2'`, id); err != nil {
		t.Fatal(err)
	}
	r.approve(id)
	r.waitState(id, "done", 10*time.Second)
	if n := r.count(`SELECT count(*) FROM ao.inbox_items WHERE card_id=$1 AND kind='approval' AND status='open'`, id); n != 0 {
		t.Fatalf("a Done card has no open approval item, found %d", n)
	}
}

// A card with ZERO criteria cannot be placed out of Backlog: the move is refused in words and the card stays where it was.
func TestACardWithNoCriteriaCannotBePlacedOutOfBacklog(t *testing.T) {
	r := newRig(t, engine.Config{})
	id := r.card("demo", "no criteria")
	if _, err := r.pool.Exec(r.ctx, `DELETE FROM ao.card_criteria WHERE card=$1`, id); err != nil {
		t.Fatal(err)
	}
	err := r.move(id, "build")
	if err == nil || !strings.Contains(err.Error(), "has no acceptance criteria") {
		t.Fatalf("a move of a card with no criteria must be refused in words, got %v", err)
	}
	if v := r.view(id); v.State != "idle" {
		t.Fatalf("a refused card stays in Backlog: %+v", v)
	}
}

// A card with ZERO criteria cannot reach Done either (no vacuous pass): its criteria are deleted while it works, and at the last gate it waits for the owner at the Done node and says so.
func TestACardThatLostItsCriteriaCannotReachDone(t *testing.T) {
	r := newRig(t, engine.Config{})
	id := r.card("demo", "lost criteria")
	if err := r.move(id, "build"); err != nil {
		t.Fatal(err)
	}
	r.waitState(id, "waiting_gate", 10*time.Second)
	if _, err := r.pool.Exec(r.ctx, `DELETE FROM ao.card_criteria WHERE card=$1`, id); err != nil {
		t.Fatal(err)
	}
	r.approve(id)
	for until := time.Now().Add(15 * time.Second); !strings.Contains(r.view(id).Detail, "add acceptance criteria") && time.Now().Before(until); {
		time.Sleep(50 * time.Millisecond)
	}
	if v := r.view(id); v.State != "waiting_gate" || !strings.Contains(v.Detail, "add acceptance criteria") {
		t.Fatalf("a card with no criteria must wait for the owner and say why: %+v", v)
	}
}
