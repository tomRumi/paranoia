package gate

import (
	"strings"
	"testing"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/engine/fakes"
	"agent_orchestrator/pkg/store"
)

// What the test gate found on the Checks step (PAR-293).

// blocked is the card's tag, and whether the image machinery takes it as blocked on a missing program.
func (w *checkWorld) blocked() (tag string, image bool) {
	return w.Str(`SELECT coalesce(blocked_tag,'') FROM ao.cards WHERE id=$1`, w.card),
		w.Int(`SELECT count(*) FROM ao.cards c WHERE c.id=$1 AND `+store.MissingProgramBlocked, w.card) == 1
}

func (w *checkWorld) rerun() {
	w.T.Helper()
	if _, err := w.Cmd(w.AsOwner(), contract.Command{Kind: "rerun", Card: w.card}); err != nil {
		w.T.Fatal(err)
	}
	w.see()
}

func TestChecksContinueAtTheRoundLimitSendsTheReportsBack(t *testing.T) {
	w := newCheckWorld(t, Options{Rounds: 1})
	w.build()
	for i, fault := range [][2]string{{"first fault", "second fault"}, {"third fault", "fourth fault"}} {
		if i == 1 {
			w.head = "commit-2"
			w.work()
		}
		w.give("k1", EvDiff)
		w.end("k1", "send_back", fault[0])
		w.end("k2", "send_back", fault[1])
	}
	w.want("ks", "blocked")
	item := w.Int(`SELECT id FROM ao.inbox_items WHERE card_id=$1 AND kind='decision' AND status='open'`, w.card)
	if _, err := w.Cmd(w.AsOwner(), contract.Command{Kind: "decide", Card: w.card, Item: int64(item), Option: "continue"}); err != nil {
		t.Fatal(err)
	}
	w.see()
	if w.live("n8") == "" {
		t.Fatalf("the engineer was not woken: %+v", w.View(w.card))
	}
	if b := w.brief("n8"); !strings.Contains(b, "third fault") || !strings.Contains(b, "fourth fault") {
		t.Errorf("the engineer does not get both reports:\n%s", b)
	}
}

func TestCheckMissingAProgramBlocksAsAnAgentStepDoes(t *testing.T) {
	w := newCheckWorld(t, Options{})
	w.build()
	w.pass("k1")
	w.FL.Finish(w.live("k2"), fakes.Exit{Result: `{"verdict":"could_not_finish","summary":"no scanner","cause":"infra","needs":"to scan","missing":["trivy"]}`})
	w.see()
	v := w.want("ks", "blocked")
	if tag, image := w.blocked(); tag != "INFRA" || !image {
		t.Errorf("tag %q, on a missing program %v", tag, image)
	}
	// the words a project run knows a missing program by
	if !strings.HasPrefix(v.Detail, store.MissingProgramBlock) || !strings.Contains(v.Detail, "trivy") {
		t.Errorf("words: %s", v.Detail)
	}
}

func TestCheckThatCannotStartLetsTheOthersEnd(t *testing.T) {
	w := newCheckWorld(t, Options{})
	w.X(`UPDATE ao.agents SET archived_at=now() WHERE name='architect'`)
	w.build()
	w.want("ks", "running")
	if w.live("k1") == "" {
		t.Fatalf("k1 must go on: %+v", w.View(w.card))
	}
	w.pass("k1")
	v := w.want("ks", "blocked")
	if tag, _ := w.blocked(); tag != "INFRA" || !strings.Contains(v.Detail, `Agent "architect" does not exist`) {
		t.Errorf("tag %q: %s", tag, v.Detail)
	}
	w.X(`UPDATE ao.agents SET archived_at=NULL WHERE name='architect'`)
	w.rerun()
	if w.runs("k1") != 1 || w.live("k2") == "" {
		t.Fatalf("only k2 runs after the re-run: k1 %d runs, %+v", w.runs("k1"), w.View(w.card))
	}
	w.pass("k2")
	w.wantPast()
}

func TestCheckThatCannotStartLeavesAQuestionOpen(t *testing.T) {
	w := newCheckWorld(t, Options{MaxAgents: 1})
	w.build()
	w.X(`INSERT INTO ao.inbox_items(idempotency_key, kind, card_id, run_id, from_actor, title, body)
		SELECT 'ask:'||r.run_key, 'question', r.card_id, r.id, r.agent_id, 'q1', 'q1' FROM ao.runs r WHERE r.card_id=$1 AND r.node_id='k1'`, w.card)
	w.X(`UPDATE ao.agents SET archived_at=now() WHERE name='architect'`)
	w.FL.Finish(w.live("k1"), fakes.Exit{})
	w.see()
	w.want("ks", "waiting_owner")
	if n := w.Int(`SELECT count(*) FROM ao.inbox_items WHERE card_id=$1 AND kind='question' AND status='open'`, w.card); n != 1 {
		t.Errorf("the question was withdrawn")
	}
}

func TestCheckByTheBuilderDoesNotAskForARerun(t *testing.T) {
	w := newCheckWorld(t, Options{})
	w.build()
	w.X(`UPDATE ao.runs SET agent_id=(SELECT id FROM ao.agents WHERE name='reviewer') WHERE card_id=$1 AND node_id='n8'`, w.card)
	if err := w.Move(w.card, "backlog"); err != nil {
		t.Fatal(err)
	}
	w.Settle()
	w.build()
	w.pass("k2")
	v := w.want("ks", "blocked")
	if strings.Contains(v.Detail, "Press Re-run") || !strings.Contains(v.Detail, "another agent") {
		t.Errorf("words: %s", v.Detail)
	}
}

func TestSendBackOnAnOlderCommitDoesNotCount(t *testing.T) {
	w := newCheckWorld(t, Options{MaxAgents: 1})
	w.build()
	w.head = "commit-2"
	w.end("k1", "send_back", "a fault of the old commit")
	w.pass("k2")
	w.want("ks", "running")
	if w.runs("k1") != 2 || len(w.decisions()) != 0 {
		t.Fatalf("k1 must look again: %d runs, %v", w.runs("k1"), w.decisions())
	}
	w.pass("k1")
	w.wantPast()
}

func TestEvidenceOfAnOlderCommitDoesNotCount(t *testing.T) {
	w := newCheckWorld(t, Options{MaxAgents: 1})
	w.build()
	w.head = "commit-2"
	w.pass("k1") // with its diff, on commit-1
	w.pass("k2")
	w.end("k1", "approve", "nothing attached this time")
	w.want("ks", "running")
	if len(w.decisions()) != 0 || w.Int(`SELECT count(*) FROM ao.history WHERE card_id=$1 AND action='run.nudge'`, w.card) != 1 {
		t.Fatalf("k1 passed on the old commit's evidence: %v %+v", w.decisions(), w.View(w.card))
	}
}
