package engine_test

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"agent_orchestrator/pkg/engine"
)

// (drift row 24; agreement 12 "Decisions separate from Blocked") A card is Done only when no Decision linked to it is open. The last gate passes, a choice Decision filed on the card
// is still waiting: the card stays at the Done node, says which Decision it waits for, holds no WIP slot and is not Blocked. When the Decision is decided, the card is Done.
func TestAnOpenDecisionKeepsACardFromDone(t *testing.T) {
	r := newRig(t, engine.Config{DecisionRecheck: 200 * time.Millisecond})
	id := r.card("demo", "decision")
	if err := r.move(id, "build"); err != nil {
		t.Fatal(err)
	}
	r.waitState(id, "waiting_gate", 10*time.Second)
	var dec int64
	if err := r.pool.QueryRow(r.ctx, `INSERT INTO ao.decisions(idempotency_key,project_id,card_id,kind,title,options,status,raised_by)
		SELECT 'open-decision-'||c.id, c.project_id, c.id, 'choice', 'Which colour?', '["red","blue"]', 'waiting', $2 FROM ao.cards c WHERE c.id=$1 RETURNING id`, id, r.user).Scan(&dec); err != nil {
		t.Fatal(err)
	}
	r.approve(id)
	for until := time.Now().Add(15 * time.Second); !strings.Contains(r.view(id).Detail, "Waiting for Decision") && time.Now().Before(until); { // the card reaches the Done node when the engine gets to it, which a loaded box may take longer than any fixed window; the test is about what it does there
		time.Sleep(50 * time.Millisecond)
	}
	end := time.Now().Add(2 * time.Second) // well past the time a free card needs to reach Done
	for time.Now().Before(end) {
		v := r.view(id)
		if v.State == "done" || v.State == "blocked" {
			t.Fatalf("a card with an open Decision is %s: %+v", v.State, v)
		}
		time.Sleep(50 * time.Millisecond)
	}
	v := r.view(id)
	if want := fmt.Sprintf("D-%d", dec); !strings.Contains(v.Detail, want) || !strings.Contains(v.Detail, "Which colour?") {
		t.Fatalf("the card must say which Decision it waits for (%s): %+v", want, v)
	}
	if n := r.count(`SELECT count(*) FROM ao.cards WHERE id=$1 AND done_at IS NULL AND NOT wip_held`, id); n != 1 {
		t.Fatalf("a waiting card is not Done and holds no WIP slot")
	}
	if _, err := r.pool.Exec(r.ctx, `UPDATE ao.decisions SET status='decided', chosen='red', decided_by=$2, decided_at=now() WHERE id=$1`, dec, r.user); err != nil {
		t.Fatal(err)
	}
	r.waitState(id, "done", 10*time.Second)
}
