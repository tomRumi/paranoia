package gate

import (
	"testing"
	"time"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/engine"
)

// The engine's lock order (verification 2: 24 "deadlock detected" on board moves in the 4 h soak): inside a transaction a card's row is the only card row it touches; waking the
// cards that wait for a slot or a WIP place happens after the commit. The test holds the row of a waiting card in another connection and ends a run: the command that ends it must
// COMMIT while that row is held (the old command waited for the row with its own card locked, which is what two commands and a tick did to each other under load).
func TestACommandNeverWaitsForAnotherCardsRowWhileItHoldsItsOwn(t *testing.T) {
	w := NewWorld(t, Options{MaxAgents: 1})
	w.CheckEvery = true
	holder := w.NewCard("holds the slot")
	w.WalkTo(holder, "n3", "running")
	waiter := w.NewCard("waits for the slot")
	if err := w.Move(waiter, "refinement"); err != nil {
		t.Fatal(err)
	}
	w.Settle()
	if v := w.View(waiter); v.State != "waiting_slot" {
		t.Fatalf("the project has one slot and it is taken: %s", v)
	}
	lock, err := w.Pool.Begin(w.Ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Rollback(w.Ctx)
	if _, err := lock.Exec(w.Ctx, `SELECT id FROM ao.cards WHERE id=$1 FOR UPDATE`, waiter); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := engine.Apply(w.Ctx, w.Eng, w.Pool, contract.Command{ID: "lock-order", Kind: "cancel", Card: holder, By: contract.ActorID(w.Owner), Role: "owner", Decider: true, Round: -1})
		done <- err
	}()
	deadline := time.Now().Add(5 * time.Second)
	for w.Str(`SELECT state FROM ao.cards WHERE id=$1`, holder) != "blocked" {
		if time.Now().After(deadline) {
			t.Fatal("the cancel did not commit while another card's row was held by someone else: it waits for that row with its own card locked")
		}
		time.Sleep(20 * time.Millisecond)
	}
	lock.Rollback(w.Ctx) // the other card is let go: the wake-up lands, the waiter takes the slot
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	w.Settle()
	if v := w.View(waiter); v.State != "running" {
		t.Fatalf("the slot was freed and the card that waited for it must have been woken now: %s", v)
	}
}

// A command reads the card under its row lock: one that comes while another transaction changes the card waits, and is judged by what the card is after that commit, never by what it was.
func TestACommandNeverActsOnWhatTheCardWasBeforeTheLock(t *testing.T) {
	w := NewWorld(t, Options{})
	card := w.NewCard("re-run by two at once")
	w.WalkTo(card, "n3", "running")
	if _, err := w.Cmd(w.AsOwner(), contract.Command{Kind: "cancel", Card: card, Round: -1}); err != nil {
		t.Fatal(err)
	}
	w.Drain()
	if v := w.View(card); v.State != "blocked" {
		t.Fatalf("the cancelled card: %s", v)
	}
	first, err := w.Pool.Begin(w.Ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Rollback(w.Ctx)
	if _, err := first.Exec(w.Ctx, `UPDATE ao.cards SET state='ready' WHERE id=$1`, card); err != nil { // the other re-run, not committed yet
		t.Fatal(err)
	}
	type answer struct {
		res contract.Result
		err error
	}
	done := make(chan answer, 1)
	go func() {
		res, err := engine.Apply(w.Ctx, w.Eng, w.Pool, contract.Command{ID: "second-rerun", Kind: "rerun", Card: card, By: contract.ActorID(w.Owner), Role: "owner", Decider: true, Round: -1})
		done <- answer{res, err}
	}()
	deadline := time.Now().Add(30 * time.Second)
	for w.Int(`SELECT count(*) FROM pg_stat_activity WHERE datname=current_database() AND wait_event_type='Lock'`) == 0 {
		if time.Now().After(deadline) {
			t.Fatal("the second re-run does not wait for the card's row")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err := first.Commit(w.Ctx); err != nil {
		t.Fatal(err)
	}
	if a := <-done; a.res.Applied || a.err == nil {
		t.Fatalf("the second re-run was applied to a card that was not blocked any more: %+v", a.res)
	}
}
