package chat_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"agent_orchestrator/pkg/chat"
	"agent_orchestrator/pkg/render"
	"agent_orchestrator/pkg/store/dbtest"
)

// cardQuestion is a card waiting for the researcher and the question of its run, as the broker writes it.
func cardQuestion(t *testing.T, x *researchSite, key string, no int) (card, id int64) {
	t.Helper()
	ctx := context.Background()
	pool := x.rs.R.DB
	run, card, err := dbtest.InsertRun(ctx, pool, key, "ro", "", no)
	if err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `INSERT INTO ao.card_research(card_id, run_id, question) VALUES ($1,$2,'Is it true?') RETURNING id`, card, run).Scan(&id); err != nil {
		t.Fatal(err)
	}
	x.pool.Exec(ctx, `UPDATE ao.cards SET state='waiting_research', due_at=NULL WHERE id=$1`, card)
	return
}

// A card's question (PAR-170) gets the same researcher in a workspace of the card: the answer and its screen mark land in the row, the waiting card is due, and a finished card keeps
// neither the workspace nor a running researcher.
func TestACardQuestionIsAnsweredInTheCardsOwnWorkspaceWhichGoesWhenTheCardIsDone(t *testing.T) {
	ctx := context.Background()
	x := newResearchSite(t)
	card, id := cardQuestion(t, x, "cq", 801)
	if err := x.rs.Cards(ctx); err != nil {
		t.Fatal(err)
	}
	x.rs.Wait()
	var state, answer, outcome, mode, agent string
	var runCard *int64
	var due bool
	if err := x.rs.R.DB.QueryRow(ctx, `SELECT q.state, coalesce(q.answer,''), coalesce(q.screen_outcome,''), r.mode, a.name, r.card_id, c.due_at IS NOT NULL
		FROM ao.card_research q JOIN ao.runs r ON r.id=q.research_run_id JOIN ao.agents a ON a.id=r.agent_id JOIN ao.cards c ON c.id=q.card_id WHERE q.id=$1`, id).Scan(&state, &answer, &outcome, &mode, &agent, &runCard, &due); err != nil {
		t.Fatal(err)
	}
	if state != "answered" || !strings.Contains(answer, "An answer.") || outcome != "unscreened" || mode != "ro" || agent != "researcher" || runCard != nil || !due {
		t.Fatalf("state %s answer %q screen %s mode %s agent %s card %v due %v", state, answer, outcome, mode, agent, runCard, due)
	}
	vol := x.rs.CardScratchName(card)
	if !x.vols.has(vol) {
		x.vols.ensure(vol) // the fake launcher makes no volume of its own
	}
	x.pool.Exec(ctx, `UPDATE ao.card_scratch SET last_used=now()-interval '1000 days' WHERE card_id=$1`, card)
	x.pool.Exec(ctx, `UPDATE ao.cards SET state='done' WHERE id=$1`, card)
	if err := x.rs.Cards(ctx); err != nil {
		t.Fatal(err)
	}
	if x.vols.has(vol) {
		t.Errorf("the workspace of a done card is still there")
	}
}

// The janitor keeps the volume of a live card workspace and removes an idle one; a restart and a finished card close an open question with the reason, stopping its researcher first.
func TestEveryEndOfACardQuestionClosesItWithAReason(t *testing.T) {
	ctx := context.Background()
	x := newResearchSite(t)
	row := func(id int64) (s, why string) {
		x.rs.R.DB.QueryRow(ctx, `SELECT state, coalesce(why,'') FROM ao.card_research WHERE id=$1`, id).Scan(&s, &why)
		return
	}
	card, id := cardQuestion(t, x, "cq-restart", 802)
	due := func(card int64) (d bool) {
		x.rs.R.DB.QueryRow(ctx, `SELECT state='waiting_research' AND due_at IS NOT NULL FROM ao.cards WHERE id=$1`, card).Scan(&d)
		return
	}
	if err := x.rs.RecoverCards(ctx); err != nil {
		t.Fatal(err)
	}
	if s, why := row(id); s != "failed" || !strings.Contains(why, "restarted") {
		t.Errorf("after a restart: %s %q", s, why)
	}
	if !due(card) {
		t.Errorf("after a restart the waiting card is not woken")
	}
	vol := x.rs.CardScratchName(card)
	x.vols.ensure(vol)
	x.pool.Exec(ctx, `INSERT INTO ao.card_scratch(card_id, volume) VALUES ($1,$2)`, card, vol)
	if err := x.rs.Sweep(ctx); err != nil || !x.vols.has(vol) {
		t.Fatalf("the janitor took a live card workspace: %v", err)
	}
	x.pool.Exec(ctx, `UPDATE ao.card_scratch SET last_used=now()-interval '1000 days' WHERE card_id=$1`, card)
	if err := x.rs.Sweep(ctx); err != nil || x.vols.has(vol) {
		t.Fatalf("the janitor left an idle card workspace: %v", err)
	}

	// a researcher that is still working when the card is finished
	f := x.f
	sl := slow{f, make(chan struct{})}
	x.rs.R = &chat.Runner{DB: x.rs.R.DB, L: sl, RunDir: f.runDir, Instance: "t-chat", Poll: 5 * time.Millisecond}
	f.rd = &render.Renderer{Pool: x.rs.R.DB}
	card2, id2 := cardQuestion(t, x, "cq-done", 803)
	if err := x.rs.Cards(ctx); err != nil {
		t.Fatal(err)
	}
	var run int64
	for i := 0; i < 1000 && run == 0; i++ {
		x.rs.R.DB.QueryRow(ctx, `SELECT coalesce(research_run_id,0) FROM ao.card_research WHERE id=$1`, id2).Scan(&run)
		time.Sleep(5 * time.Millisecond)
	}
	waitRunning(t, x.rs.R.DB, run)
	x.pool.Exec(ctx, `UPDATE ao.cards SET state='done' WHERE id=$1`, card2)
	if err := x.rs.Cards(ctx); err != nil {
		t.Fatal(err)
	}
	close(sl.release)
	x.rs.Wait()
	if s, why := row(id2); s != "failed" || !strings.Contains(why, "finished") {
		t.Errorf("after the card was done: %s %q", s, why)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.removed) == 0 {
		t.Errorf("the running researcher's container was not removed")
	}
}

// Cards that ask at once are each answered, with every agent place taken; a researcher that fails closes its question with the reason and wakes the card.
func TestSeveralCardsAreAnsweredAtOnceAndAFailingResearcherSaysWhy(t *testing.T) {
	ctx := context.Background()
	x := newResearchSite(t)
	var ids []int64
	for i, key := range []string{"cq-a", "cq-b", "cq-c"} {
		_, id := cardQuestion(t, x, key, 811+i)
		ids = append(ids, id)
	}
	// every agent place is taken by the asking runs: the researcher needs none of them
	x.pool.Exec(ctx, `UPDATE ao.settings SET value='3' WHERE key='max_agents_global'`)
	x.pool.Exec(ctx, `UPDATE ao.runs SET status='running', slot_pool='agents' WHERE run_key IN ('cq-a','cq-b','cq-c')`)
	if err := x.rs.Cards(ctx); err != nil {
		t.Fatal(err)
	}
	x.rs.Wait()
	var answered int
	x.rs.R.DB.QueryRow(ctx, `SELECT count(*) FROM ao.card_research WHERE id=ANY($1) AND state='answered'`, ids).Scan(&answered)
	if answered != len(ids) {
		t.Errorf("%d of %d questions asked at once were answered", answered, len(ids))
	}

	x.f.exit = 1
	card, id := cardQuestion(t, x, "cq-fail", 814)
	if err := x.rs.Cards(ctx); err != nil {
		t.Fatal(err)
	}
	x.rs.Wait()
	var state, why string
	var due bool
	x.rs.R.DB.QueryRow(ctx, `SELECT q.state, coalesce(q.why,''), c.due_at IS NOT NULL FROM ao.card_research q JOIN ao.cards c ON c.id=q.card_id WHERE q.id=$1 AND c.id=$2`, id, card).Scan(&state, &why, &due)
	if state != "failed" || !strings.Contains(why, "researcher's run") || !due {
		t.Errorf("a failing researcher: state %s why %q card due %v", state, why, due)
	}
}

// A researcher that hangs is ended by the one hung-run rule of every run (no progress), and the waiting card wakes with that reason.
func TestAHungResearcherIsEndedAndTheCardWakesWithTheReason(t *testing.T) {
	ctx := context.Background()
	x := newResearchSite(t)
	sl := slow{x.f, make(chan struct{})} // never released
	x.rs.R = &chat.Runner{DB: x.rs.R.DB, L: sl, RunDir: x.f.runDir, Instance: "t-chat", Poll: 5 * time.Millisecond, Unit: 100 * time.Millisecond}
	x.f.rd = &render.Renderer{Pool: x.rs.R.DB}
	x.pool.Exec(ctx, `UPDATE ao.settings SET value='1' WHERE key='no_progress_minutes'`)
	card, id := cardQuestion(t, x, "cq-hung", 821)
	if err := x.rs.Cards(ctx); err != nil {
		t.Fatal(err)
	}
	x.rs.Wait()
	var state, why string
	var due bool
	x.rs.R.DB.QueryRow(ctx, `SELECT q.state, coalesce(q.why,''), c.due_at IS NOT NULL FROM ao.card_research q JOIN ao.cards c ON c.id=q.card_id WHERE q.id=$1 AND c.id=$2`, id, card).Scan(&state, &why, &due)
	if state != "failed" || !strings.Contains(why, "timeout") || !due {
		t.Errorf("a hung researcher: state %s why %q card due %v", state, why, due)
	}
}

// A question already asked (a restored database, or a run that asked just before the switch) waits while the factory is paused, and is answered after it.
func TestACardQuestionWaitsWhilePaused(t *testing.T) {
	ctx := context.Background()
	x := newResearchSite(t)
	_, id := cardQuestion(t, x, "pz", 811)
	x.pool.Exec(ctx, `INSERT INTO ao.settings(key, value) VALUES ('paused','true') ON CONFLICT (key) DO UPDATE SET value='true'`)
	state := func() (s string, runs int) {
		if err := x.pool.QueryRow(ctx, `SELECT state, (SELECT count(*) FROM ao.runs WHERE run_key LIKE 'research:%') FROM ao.card_research WHERE id=$1`, id).Scan(&s, &runs); err != nil {
			t.Fatal(err)
		}
		return
	}
	before := 0
	_, before = state()
	if err := x.rs.Cards(ctx); err != nil {
		t.Fatal(err)
	}
	x.rs.Wait()
	if s, n := state(); s != "asked" || n != before {
		t.Fatalf("paused: %s, %d researcher runs more", s, n-before)
	}
	x.pool.Exec(ctx, `UPDATE ao.settings SET value='false' WHERE key='paused'`)
	if err := x.rs.Cards(ctx); err != nil {
		t.Fatal(err)
	}
	x.rs.Wait()
	if s, _ := state(); s != "answered" {
		t.Errorf("after the pause: %s", s)
	}
}
