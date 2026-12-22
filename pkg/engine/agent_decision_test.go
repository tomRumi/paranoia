package engine_test

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/engine"
)

// (fn-decisions; design 4.9, agreement 12) An agent's Decision (file_decision, kind choice) is answered by the owner in the Inbox through the decide command, under the same rules as an
// engine Decision: the owner role only, one answer, the Decision and its item closed together, one history row the agent reads on its next wake. A card waits at Done while any
// Decision of it is open (S6.b) and goes on as soon as the last one is answered.

// fileAgentDecision files a waiting choice Decision with its Inbox item, as the broker's file_decision does (pkg/broker/factory.go, one statement).
func fileAgentDecision(t *testing.T, r *rig, card int64, title, options string) (decision, item int64) {
	t.Helper()
	if err := r.pool.QueryRow(r.ctx, `WITH d AS (INSERT INTO ao.decisions(idempotency_key,project_id,card_id,kind,title,why,options,status,raised_by)
		SELECT 'agent-decision-'||c.id||'-'||$2::text, c.project_id, c.id, 'choice', $2::text, 'the agent asks', $3::jsonb, 'waiting', $4 FROM ao.cards c WHERE c.id=$1 RETURNING id, card_id),
		i AS (INSERT INTO ao.inbox_items(idempotency_key,kind,card_id,from_actor,title,body,options,decision_id) SELECT 'decision:'||d.id,'decision',d.card_id,$4,$2,'the agent asks',$3::jsonb,d.id FROM d RETURNING id)
		SELECT (SELECT id FROM d), (SELECT id FROM i)`, card, title, options, r.user).Scan(&decision, &item); err != nil {
		t.Fatal(err)
	}
	return
}

// cardAtDone places a card and passes its gate: with the long recheck it can only leave the Done node fast because an answer wakes it.
func cardAtDone(t *testing.T, r *rig, title string, decisions ...string) (card int64, ds, items []int64) {
	t.Helper()
	card = r.card("demo", title)
	if err := r.move(card, "build"); err != nil {
		t.Fatal(err)
	}
	r.waitState(card, "waiting_gate", 10*time.Second)
	for i, opts := range decisions {
		d, it := fileAgentDecision(t, r, card, fmt.Sprintf("Question %d?", i+1), opts)
		ds, items = append(ds, d), append(items, it)
	}
	r.approve(card)
	end := time.Now().Add(10 * time.Second)
	for !strings.Contains(r.view(card).Detail, "Waiting for Decision") {
		if time.Now().After(end) {
			t.Fatalf("the card must wait at Done for the Decision: %+v", r.view(card))
		}
		time.Sleep(50 * time.Millisecond)
	}
	return
}

func notDoneFor(t *testing.T, r *rig, card int64, d time.Duration) {
	t.Helper()
	for end := time.Now().Add(d); time.Now().Before(end); time.Sleep(50 * time.Millisecond) {
		if v := r.view(card); v.State == "done" {
			t.Fatalf("a card with an open Decision is Done: %+v", v)
		}
	}
}

func TestAnsweringAnAgentDecisionLetsTheCardReachDone(t *testing.T) {
	r := newRig(t, engine.Config{DecisionRecheck: time.Hour})
	card, ds, items := cardAtDone(t, r, "agent decision", `["red","blue"]`)
	dec, item := ds[0], items[0]
	m := contract.Command{Kind: "decide", Card: card, Item: item, Option: "red", By: contract.ActorID(r.user), Role: "member", Decider: false, ID: "member-decide-choice", Round: -1}
	if _, err := engine.Apply(r.ctx, r.eng, r.pool, m); err == nil || err.(contract.Refusal).Code != 403 {
		t.Fatalf("a member answered the agent's Decision: %v", err)
	}
	if _, err := r.cmd(contract.Command{Kind: "decide", Card: card, Item: item, Option: "green"}); err == nil || err.(contract.Refusal).Code != 400 {
		t.Fatalf("an option the Decision does not offer: %v", err)
	}
	notDoneFor(t, r, card, 500*time.Millisecond)
	if _, err := r.cmd(contract.Command{Kind: "decide", Card: card, Item: item, Option: "red"}); err != nil {
		t.Fatal(err)
	}
	if n := r.count(`SELECT count(*) FROM ao.decisions WHERE id=$1 AND status='decided' AND chosen='red' AND decided_by=$2`, dec, r.user); n != 1 {
		t.Fatal("the Decision must be decided, by the owner, with the chosen option")
	}
	if n := r.count(`SELECT count(*) FROM ao.inbox_items WHERE id=$1 AND status='resolved' AND answer='red'`, item); n != 1 {
		t.Fatal("the item must be resolved with the answer")
	}
	// the agent learns it from this row on its next wake (pkg/render: history.md, and delta.md lists decision.decided)
	if n := r.count(`SELECT count(*) FROM ao.history WHERE card_id=$1 AND action='decision.decided' AND summary=$2`, card, fmt.Sprintf("D-%d Question 1?: red", dec)); n != 1 {
		t.Fatal("one history row names the Decision and the answer")
	}
	r.waitState(card, "done", 5*time.Second) // the answer wakes the card: the recheck is an hour away
	if _, err := r.cmd(contract.Command{Kind: "decide", Card: card, Item: item, Option: "blue"}); err == nil || err.(contract.Refusal).Code != 409 {
		t.Fatalf("a second answer to the same Decision: %v", err)
	}
	if n := r.count(`SELECT count(*) FROM ao.decisions WHERE id=$1 AND chosen='red'`, dec); n != 1 {
		t.Fatal("a refused second answer changed the Decision")
	}
}

func TestDoneWaitsUntilEveryAgentDecisionIsAnswered(t *testing.T) {
	r := newRig(t, engine.Config{DecisionRecheck: time.Hour})
	card, _, items := cardAtDone(t, r, "two decisions", `["a","b"]`, `[]`)
	if _, err := r.cmd(contract.Command{Kind: "decide", Card: card, Item: items[0], Option: "a"}); err != nil {
		t.Fatal(err)
	}
	notDoneFor(t, r, card, time.Second)
	if v := r.view(card); !strings.Contains(v.Detail, "Question 2?") {
		t.Fatalf("the card names the Decision it still waits for: %+v", v)
	}
	// the second offers no options: it is answered in words, and words are needed
	if _, err := r.cmd(contract.Command{Kind: "decide", Card: card, Item: items[1], Option: "  "}); err == nil || err.(contract.Refusal).Code != 400 {
		t.Fatalf("an empty answer: %v", err)
	}
	if _, err := r.cmd(contract.Command{Kind: "decide", Card: card, Item: items[1], Option: " keep it simple "}); err != nil {
		t.Fatal(err)
	}
	if n := r.count(`SELECT count(*) FROM ao.inbox_items WHERE id=$1 AND status='resolved' AND answer='keep it simple'`, items[1]); n != 1 {
		t.Fatal("the words are the answer")
	}
	r.waitState(card, "done", 5*time.Second)
}

// An agent's Decision is not part of the card's Blocked state (migration 0690): a card leaving Blocked closes the engine's question, not the agent's, which still keeps it from Done.
func TestLeavingBlockedKeepsTheAgentDecisionOpen(t *testing.T) {
	r := newRig(t, engine.Config{})
	card, _, _ := roundsExceeded(t, r)
	_, item := fileAgentDecision(t, r, card, "Which layout?", `["one","two"]`)
	if err := r.move(card, "backlog"); err != nil {
		t.Fatal(err)
	}
	if n := r.count(`SELECT count(*) FROM ao.inbox_items i JOIN ao.decisions d ON d.id=i.decision_id WHERE i.card_id=$1 AND i.status='open' AND d.kind='engine'`, card); n != 0 {
		t.Fatalf("the engine's question is still open: %d", n)
	}
	if n := r.count(`SELECT count(*) FROM ao.inbox_items WHERE id=$1 AND status='open'`, item); n != 1 {
		t.Fatal("leaving Blocked closed the agent's Decision item: its Decision would wait with nothing to answer")
	}
	if _, err := r.cmd(contract.Command{Kind: "decide", Card: card, Item: item, Option: "two"}); err != nil {
		t.Fatalf("the agent's Decision can be answered with the card in the Backlog: %v", err)
	}
}
