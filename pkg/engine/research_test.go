package engine_test

import (
	"sync"
	"testing"
	"time"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/engine"
	"agent_orchestrator/pkg/engine/fakes"
)

// what the broker's research tool does during a run: one question of this run
const askResearch = `INSERT INTO ao.card_research(card_id, run_id, question, state) SELECT card_id, id, 'does the API still page?', 'asked' FROM ao.runs WHERE run_key=$1`

// A run that ended its turn to wait for the researcher holds no place and the card waits in waiting_research, not for the owner; once the question is closed the step is run again
// (PAR-170).
func TestACardWaitsForTheResearcherAndWakesWhenTheAnswerIsIn(t *testing.T) {
	r := newRig(t, engine.Config{})
	var mu sync.Mutex
	var wakes []contract.WakeSpec
	r.fl.Script = func(s contract.WakeSpec) fakes.Behaviour {
		mu.Lock()
		defer mu.Unlock()
		wakes = append(wakes, s)
		if len(wakes) == 1 {
			r.pool.Exec(r.ctx, askResearch, s.RunKey)
			return fakes.Behaviour{After: 50 * time.Millisecond} // exit 0, no result
		}
		return fakes.Behaviour{After: 50 * time.Millisecond, Result: `{"verdict":"pass"}`}
	}
	r.pool.Exec(r.ctx, `UPDATE ao.settings SET value='100000000' WHERE key='run_horizon_hours'`) // the engine gate's worlds: now() minus it is out of the timestamp range
	id := r.card("demo", "ask the researcher")
	r.move(id, "build")
	if v := r.waitState(id, "waiting_research", 10*time.Second); v.Detail != "Waits for the researcher" || v.Node != "n3" {
		t.Fatalf("the waiting card: %+v", v)
	}
	if n := r.count(`SELECT count(*) FROM ao.runs WHERE card_id=$1 AND status='parked' AND stop_reason='waiting_research' AND slot_pool IS NULL`, id); n != 1 {
		t.Fatal("the run is not parked for research with its slot free")
	}
	if n := r.count(`SELECT count(*) FROM ao.inbox_items WHERE card_id=$1 AND status='open'`, id); n != 0 {
		t.Fatal("something waits on the owner")
	}
	time.Sleep(time.Second)
	if v := r.view(id); v.State != "waiting_research" {
		t.Fatalf("the card did not stay waiting: %+v", v)
	}
	// what the app does when the research ends
	r.pool.Exec(r.ctx, `UPDATE ao.card_research SET state='answered', answer='yes', closed_at=now() WHERE card_id=$1`, id)
	r.pool.Exec(r.ctx, `UPDATE ao.cards SET due_at=now() WHERE id=$1`, id)
	r.pool.Exec(r.ctx, `SELECT pg_notify('ao','')`)
	r.waitState(id, "waiting_gate", 10*time.Second)
	mu.Lock()
	defer mu.Unlock()
	if len(wakes) != 2 || wakes[1].Verb != "deliver" || wakes[1].Nudge {
		t.Fatalf("wakes: %+v", wakes)
	}
}

// A run that handed in its result goes on although its question is open; a run whose answer closed before the engine looked, and was never taken, is woken without a nudge; a question
// nobody closes is closed by the engine.
func TestResearchNeverHoldsAResultAndNeverHangsACard(t *testing.T) {
	r := newRig(t, engine.Config{})
	var mu sync.Mutex
	wakes := map[string]int{}
	r.fl.Script = func(s contract.WakeSpec) fakes.Behaviour {
		mu.Lock()
		defer mu.Unlock()
		wakes[s.CardTitle]++
		if wakes[s.CardTitle] > 1 {
			return fakes.Behaviour{After: 50 * time.Millisecond, Result: `{"verdict":"pass"}`}
		}
		r.pool.Exec(r.ctx, askResearch, s.RunKey)
		switch s.CardTitle {
		case "result":
			return fakes.Behaviour{After: 50 * time.Millisecond, Result: `{"verdict":"pass"}`}
		case "answered at once":
			r.pool.Exec(r.ctx, `UPDATE ao.card_research SET state='answered', answer='yes', closed_at=now() WHERE run_id=(SELECT id FROM ao.runs WHERE run_key=$1)`, s.RunKey)
		case "lost":
			r.pool.Exec(r.ctx, `UPDATE ao.card_research SET created_at=now()-interval '1 hour' WHERE run_id=(SELECT id FROM ao.runs WHERE run_key=$1)`, s.RunKey)
		}
		return fakes.Behaviour{After: 50 * time.Millisecond}
	}
	r.pool.Exec(r.ctx, `UPDATE ao.projects SET wip_limit=10`)
	for _, title := range []string{"result", "answered at once", "lost"} {
		id := r.card("demo", title)
		r.move(id, "build")
		r.waitState(id, "waiting_gate", 20*time.Second)
	}
	if n := r.count(`SELECT count(*) FROM ao.history WHERE action='run.nudge'`); n != 0 {
		t.Fatalf("nudged %d times", n)
	}
	if n := r.count(`SELECT count(*) FROM ao.card_research WHERE state='failed' AND why LIKE '%the research was lost%'`); n != 1 {
		t.Fatalf("the lost question is not closed: %d", n)
	}
}
