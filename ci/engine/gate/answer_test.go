package gate

import (
	"context"
	"strings"
	"sync"
	"testing"

	"agent_orchestrator/pkg/contract"
)

// Design 5.5 / 4.9: the owner answers a question; the card gets a NEW run of the same agent that continues its session (`deliver`) and carries the answer, with a deadline of its
// own; the question is answered, not archived; the answer is not an attempt (fresh-eyes attack 2: the answer command returned 501 and only a hand move got a parked card out).
func TestTheOwnerAnswersAQuestionAndTheAgentIsWokenWithTheAnswer(t *testing.T) {
	w := NewWorld(t, Options{})
	w.CheckEvery = true
	var mu sync.Mutex
	var woken []contract.WakeSpec
	w.FL.StartHook = func(ctx context.Context, s contract.WakeSpec) error {
		if s.Node == "n6" { // the agent that asks
			mu.Lock()
			woken = append(woken, s)
			mu.Unlock()
		}
		return nil
	}
	id, item := parkedCard(w, "asks")
	mu.Lock()
	first := woken[len(woken)-1]
	mu.Unlock()
	if _, err := w.Cmd(w.AsMember(), contract.Command{Kind: "answer", Card: id, Item: item, Option: "yes"}); err == nil {
		t.Fatal("a member answered the owner's question")
	}
	if _, err := w.Cmd(w.AsOwner(), contract.Command{Kind: "answer", Card: id, Item: item}); err == nil {
		t.Fatal("an answer with no words was accepted")
	}
	if res, err := w.Cmd(w.AsOwner(), contract.Command{Kind: "answer", Card: id, Item: item, Option: "yes"}); err != nil || !res.Applied {
		t.Fatalf("the answer: %+v %v", res, err)
	}
	w.Settle()
	v := w.View(id)
	if v.State != "running" || v.Node != "n6" || v.Attempts != 0 {
		t.Fatalf("the agent must be running again at the node that asked, no attempt spent: %s", v)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(woken) != 2 {
		t.Fatalf("starts: %d, want 2", len(woken))
	}
	second := woken[1]
	if second.Name == first.Name || second.Verb != "deliver" || second.Message != "yes" {
		t.Fatalf("the answer must start a new run (new name, deliver, the answer as its message): first %+v second %+v", first, second)
	}
	if got := w.Str(`SELECT status||'/'||coalesce(answer,'') FROM ao.inbox_items WHERE id=$1`, item); got != "resolved/yes" {
		t.Fatalf("the question is %q, want resolved/yes", got)
	}
	if n := w.Int(`SELECT count(*) FROM ao.history WHERE card_id=$1 AND action='card.answered'`, id); n != 1 {
		t.Fatalf("history rows of the answer: %d", n)
	}
	// the same click again, or an answer to a question that is closed, changes nothing
	if _, err := w.Cmd(w.AsOwner(), contract.Command{Kind: "answer", Card: id, Item: item, Option: "no"}); err == nil {
		t.Fatal("a closed question was answered again")
	}
}

// A card that leaves the park by any other road (here: the owner moves it) takes its question with it: the Inbox never shows a question nobody can answer (migration 0008).
func TestAMovedCardTakesItsQuestionWithIt(t *testing.T) {
	w := NewWorld(t, Options{})
	w.CheckEvery = true
	id, item := parkedCard(w, "moved while asking")
	if err := w.Move(id, "backlog"); err != nil {
		t.Fatal(err)
	}
	if got := w.Str(`SELECT status FROM ao.inbox_items WHERE id=$1`, item); got != "archived" {
		t.Fatalf("the question of a card that was moved away is %q, want archived", got)
	}
	if n := w.Int(`SELECT count(*) FROM ao.history WHERE card_id=$1 AND action='inbox.closed' AND summary LIKE 'agent question closed%'`, id); n != 1 {
		t.Fatalf("history rows of the closed question: %d", n)
	}
	// and a question that is still open when its card is not parked is a broken state the checker names
	w.X(`UPDATE ao.inbox_items SET status='open', answer=NULL, resolved_at=NULL WHERE id=$1`, item)
	if vs := w.Check(); len(vs) == 0 {
		t.Fatal("an open question of a card in Backlog is not reported")
	}
}

// A question is answered when the agent has ended its turn and the card is parked (design 4.9: valid when waiting_owner). While the agent is still running, with the question
// asked and the turn not yet over, the answer would start a second run beside the live one: it is refused as stale.
func TestAnAnswerWhileTheAgentIsStillRunningIsRefused(t *testing.T) {
	w := NewWorld(t, Options{})
	w.CheckEvery = true
	id := w.NewCard("still running")
	w.WalkTo(id, "n6", "running")
	item := w.Ask(id, "May I?", `["yes","no"]`)
	_, err := w.Cmd(w.AsOwner(), contract.Command{Kind: "answer", Card: id, Item: item, Option: "yes"})
	if err == nil {
		t.Fatal("the question was answered while its agent was still running")
	}
	if strings.Contains(err.Error(), "closed") || !strings.Contains(err.Error(), "still working") {
		t.Fatalf("an open question is not 'closed': the refusal must say the agent is still working: %v", err)
	}
	if v := w.View(id); v.State != "running" || w.Str(`SELECT status FROM ao.inbox_items WHERE id=$1`, item) != "open" {
		t.Fatalf("a refused answer changed something: %s", v)
	}
}
