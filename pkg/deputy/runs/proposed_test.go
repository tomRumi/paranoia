package runs_test

import (
	"fmt"
	"strings"
	"testing"

	"agent_orchestrator/pkg/contract"
)

// Where only the owner starts cards: the next card is prepared and proposed once, and Start moves it as the owner.

func ownerStarts(t *testing.T) *woken {
	w := newWoken(t)
	w.tick("demo", [2]string{"build", "backlog"}) // no move out of the Backlog is ticked
	return w
}

// proposal is the open "Start X next?" Inbox item of a card, or 0.
func (w *woken) proposal(card int64) (item int64) {
	w.t.Helper()
	if err := w.pool.QueryRow(w.ctx, `SELECT coalesce(max(id),0) FROM ao.inbox_items WHERE card_id=$1 AND kind='decision' AND status='open' AND title LIKE 'Start %'`, card).Scan(&item); err != nil {
		w.t.Fatal(err)
	}
	return item
}

func (w *woken) press(card, item int64, option string) error {
	_, err := w.cmd(contract.Command{Kind: "decide", Card: card, Item: item, Option: option})
	return err
}

func TestTheNextCardIsPreparedProposedOnceAndStartMovesItAsTheOwner(t *testing.T) {
	w := ownerStarts(t)
	a, b := w.card("demo", "first"), w.card("demo", "second")
	w.exec(`DELETE FROM ao.card_criteria WHERE card=$1`, a)
	w.saveOrder(a, b)
	w.exec(`INSERT INTO ao.settings(key, value) VALUES ('deputy_may_cards','true') ON CONFLICT (key) DO UPDATE SET value=excluded.value`)
	key := w.keys(a)[0]
	w.script = func(call func(string, map[string]any) (string, error)) {
		w.must(call("get_card", map[string]any{"card": key}))
		w.must(call("comment_on_card", map[string]any{"card": key, "text": "Small. Needs the shop's button."}))
		w.must(call("act", map[string]any{"action": "cards_add_criteria", "input": map[string]any{"card": key, "criteria": []string{"the button is green"}}}))
		if _, err := call("act", map[string]any{"action": "moves_move", "input": map[string]any{"card": key, "stage": "build"}}); err == nil {
			t.Error("the preparing run moved the card")
		}
	}
	w.tickTurns()
	w.tickTurns()
	item := w.proposal(a)
	if n := w.count(`SELECT count(*) FROM ao.inbox_items WHERE id=$1 AND body LIKE '%triage is in the card''s comments%'`, item); n != 1 {
		t.Error("the proposal does not say that the card was prepared")
	}
	if w.turns != 1 || item == 0 || w.proposal(b) != 0 || w.view(a).State != "idle" || w.started() != 0 {
		t.Fatalf("turns %d, item %d, %+v", w.turns, item, w.view(a))
	}
	if n := w.count(`SELECT count(*) FROM ao.card_criteria WHERE card=$1`, a); n != 1 {
		t.Fatalf("criteria: %d", n)
	}
	if err := w.press(a, item, "Start"); err != nil {
		t.Fatal(err)
	}
	if v := w.view(a); v.State == "idle" || v.Stage != "build" {
		t.Fatalf("after Start: %+v", v)
	}
	if n := w.count(`SELECT count(*) FROM ao.history WHERE card_id=$1 AND action='card.moved' AND after->>'role'='owner'`, a); n != 1 || w.decisions(a) != 0 || w.proposal(a) != 0 {
		t.Fatalf("moves as the owner: %d, decisions %d", n, w.decisions(a))
	}
}

func TestNotNowHoldsUntilTheOrderChangesAndAStartElsewhereClosesIt(t *testing.T) {
	w := ownerStarts(t)
	a, b := w.card("demo", "first"), w.card("demo", "second")
	w.saveOrder(a, b)
	w.tickTurns()
	if err := w.press(a, w.proposal(a), "Not now"); err != nil {
		t.Fatal(err)
	}
	w.tickTurns()
	if w.proposal(a) != 0 || w.turns != 1 || w.view(a).State != "idle" {
		t.Fatalf("after Not now: item %d, turns %d, %+v", w.proposal(a), w.turns, w.view(a))
	}
	w.saveOrder(b, a) // the order changed
	w.tickTurns()
	if w.proposal(b) == 0 {
		t.Fatal("no new proposal after the order changed")
	}
	w.saveOrder(a, b)
	w.tickTurns()
	if w.proposal(b) != 0 || w.decisions(b) != 0 || w.proposal(a) == 0 {
		t.Fatalf("the proposal of a card that is no longer next stayed: %d %d", w.proposal(b), w.proposal(a))
	}
	if err := w.move(a, "build"); err != nil { // started another way
		t.Fatal(err)
	}
	if w.decisions(a) != 0 || w.proposal(a) != 0 {
		t.Fatal("the proposal stayed open after the card was started")
	}
}

func TestNothingIsPreparedWhilePausedAndWithoutUnattendedRunsTheProposalSaysWhatIsMissing(t *testing.T) {
	w := ownerStarts(t)
	a := w.card("demo", "first")
	w.exec(`DELETE FROM ao.card_criteria WHERE card=$1`, a)
	w.saveOrder(a)
	if err := w.x.Pause(w.ctx, w.project("demo"), contract.ActorID(w.user)); err != nil {
		t.Fatal(err)
	}
	w.tickTurns()
	if w.turns != 0 || w.proposal(a) != 0 {
		t.Fatalf("paused: turns %d, item %d", w.turns, w.proposal(a))
	}
	w.x.Unattended = nil
	if err := w.x.Resume(w.ctx, w.project("demo"), contract.ActorID(w.user)); err != nil {
		t.Fatal(err)
	}
	w.tickTurns()
	item := w.proposal(a)
	if w.turns != 0 || item == 0 || w.count(`SELECT count(*) FROM ao.inbox_items WHERE id=$1 AND body LIKE '%no acceptance criteria%' AND body LIKE '%not allowed%'`, item) != 1 {
		t.Fatalf("without unattended runs: turns %d, item %d", w.turns, item)
	}
	if err := w.press(a, item, "Start"); err == nil {
		t.Fatal("a card without criteria was started")
	}
	if w.proposal(a) != item || w.view(a).State != "idle" {
		t.Fatal("a refused Start must leave the proposal open")
	}
}

func TestAProposalInATypedTurnCarriesStart(t *testing.T) {
	w := ownerStarts(t)
	a := w.card("demo", "asked")
	key := w.keys(a)[0]
	var chat, run int64
	if err := w.pool.QueryRow(w.ctx, `INSERT INTO ao.chats(agent_id, title, created_by) SELECT id,'typed',$1 FROM ao.agents WHERE name='deputy-owner' RETURNING id`, w.user).Scan(&chat); err != nil {
		t.Fatal(err)
	}
	w.script = func(call func(string, map[string]any) (string, error)) {
		if _, err := call("propose_start", map[string]any{"card": key}); err == nil {
			t.Error("a run nobody typed for proposed a start")
		}
	}
	if err := w.fire(w.ctx, chat, 0, "typed-test", ""); err != nil {
		t.Fatal(err)
	}
	if err := w.pool.QueryRow(w.ctx, `SELECT max(id) FROM ao.runs WHERE chat_id=$1`, chat).Scan(&run); err != nil {
		t.Fatal(err)
	}
	item, err := w.x.Propose(w.ctx, key, run)
	if err != nil {
		t.Fatal(err)
	}
	again, err := w.x.Propose(w.ctx, key, run)
	if err != nil || again != item || w.decisions(a) != 1 {
		t.Fatal(fmt.Sprint("a second proposal: ", again, item, err))
	}
	w.tickTurns() // no order: the runner leaves it alone
	if w.proposal(a) != item {
		t.Fatal("the proposal was withdrawn")
	}
	if err := w.press(a, item, "Start"); err != nil || w.view(a).State == "idle" {
		t.Fatal(err)
	}
}

// The box names a proposal in the Inbox only while one is there.
func TestTheBoxSaysWhatIsTrueAboutTheProposal(t *testing.T) {
	w := ownerStarts(t)
	a, b := w.card("demo", "first"), w.card("demo", "second")
	demo, by := w.project("demo"), contract.ActorID(w.user)
	says := func(what, want string) {
		t.Helper()
		st, err := w.x.Read(w.ctx, demo)
		if err != nil {
			t.Fatal(err)
		}
		if _, why := st.Words(); !strings.Contains(why, want) {
			t.Errorf("%s: %q, want %q", what, why, want)
		}
	}
	holder := w.card("demo", "holds the only place")
	w.at(holder, "n2", "waiting_gate", "build", "")
	w.saveOrder(a, b)
	w.tickTurns()
	says("no place", "No place is free")
	w.exec(`UPDATE ao.cards SET state='done', done_at=now() WHERE id=$1`, holder)
	says("before the tick", "once the deputy-owner has prepared it")
	w.tickTurns()
	says("open", "is proposed in the Inbox and starts when you press Start")

	// the workflow lets the deputy-owner start for a while, which takes the proposal back; then only the owner again
	if err := w.x.Pause(w.ctx, demo, by); err != nil {
		t.Fatal(err)
	}
	w.tick("demo", [2]string{"backlog", "build"})
	w.tickTurns()
	w.tick("demo")
	if err := w.x.Resume(w.ctx, demo, by); err != nil {
		t.Fatal(err)
	}
	w.tickTurns()
	item := w.proposal(a)
	if item == 0 {
		t.Fatal("not proposed again after the proposal was taken back")
	}

	if err := w.press(a, item, "Not now"); err != nil {
		t.Fatal(err)
	}
	w.tickTurns()
	says("after Not now", "You did not start")

	if err := w.move(a, "build"); err != nil {
		t.Fatal(err)
	}
	w.tickTurns()
	says("the next card after a start", "No place is free")
}
