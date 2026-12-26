package runs_test

import (
	"context"
	"strings"
	"sync"
	"testing"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/engine"
	"agent_orchestrator/pkg/ops"
	"agent_orchestrator/pkg/store"
)

// "after PAR-N" (PAR-225) and A10: what a card comes after, and a question, hold that card only.

func (r *rig) wait(card, after int64) error {
	r.t.Helper()
	k := r.keys(card, after)
	return r.runner().SetWait(r.ctx, r.project("demo"), k[0], k[1], false, contract.ActorID(r.user))
}

func (r *rig) mustWait(card, after int64) {
	r.t.Helper()
	if err := r.wait(card, after); err != nil {
		r.t.Fatal(err)
	}
}

func (r *rig) words() string {
	r.t.Helper()
	st, err := r.runner().Read(r.ctx, r.project("demo"))
	if err != nil {
		r.t.Fatal(err)
	}
	_, why := st.Words()
	return why
}

func (r *rig) inState(card int64, state string) bool {
	return r.count(`SELECT count(*) FROM ao.cards WHERE id=$1 AND state=$2`, card, state) == 1
}

func (r *rig) finish(card int64) {
	r.at(card, "", "done", "done", "")
}

func (r *rig) decisionOn(card int64) {
	r.exec(`INSERT INTO ao.decisions(idempotency_key, kind, card_id, project_id, title, status, raised_by) SELECT 'test:'||c.id, 'choice', c.id, c.project_id, 'a test decision', 'waiting', $2 FROM ao.cards c WHERE c.id=$1`, card, r.user)
}

// A1, A2: a card that comes after others is passed over, holds nothing and stops nothing, and starts by itself once all of them are Done.
func TestAWaitingCardIsPassedOverAndStartsOnceTheNamedOnesAreDone(t *testing.T) {
	r := runRig(t, 1)
	x, z := r.card("demo", "x"), r.card("demo", "z")
	v, y := r.card("demo", "v"), r.card("demo", "y")
	r.saveOrder(x, y, z, v)
	r.mustWait(y, x)
	r.mustWait(y, v)
	r.exec(`DELETE FROM ao.card_criteria WHERE card=$1`, y)
	r.at(x, "n2", "waiting_owner", "build", "") // x holds the only place
	r.tickRuns(r.runner())
	if r.started() != 0 {
		t.Fatal("something started without a free place")
	}
	r.finish(x)
	r.tickRuns(r.runner())
	if !r.inState(y, "idle") || r.inState(z, "idle") {
		t.Fatalf("y waits for v still and z is next: %s", r.words())
	}
	if n := r.count(`SELECT count(*) FROM ao.project_runs WHERE stopped<>''`) + r.count(`SELECT count(*) FROM ao.runs WHERE card_id=$1`, y) + r.count(`SELECT count(*) FROM ao.inbox_items WHERE card_id=$1`, y) + r.count(`SELECT count(*) FROM ao.alerts WHERE resolved_at IS NULL`); n != 0 {
		t.Fatalf("a waiting card stops, runs, asks or alerts nothing: %d", n)
	}
	r.finish(z)
	r.exec(`INSERT INTO ao.card_criteria(card,id,ordinal,text) VALUES ($1,'A1',1,'it is')`, y)
	r.tickRuns(r.runner())
	if !r.inState(y, "idle") {
		t.Fatal("y started before both named cards were Done")
	}
	r.finish(v)
	r.tickRuns(r.runner())
	if r.inState(y, "idle") {
		t.Fatalf("y did not start by itself: %s", r.words())
	}
	if r.count(`SELECT count(*) FROM ao.card_waits`) != 0 {
		t.Fatal("the waits of a card that left the Backlog stay")
	}
}

// A3: the deputy-owner's own start of a waiting card is refused by the engine, whoever picked it; the owner's and one on the owner's word go through.
func TestTheEngineHoldsTheDeputyOwnersOwnStartOfAWaitingCard(t *testing.T) {
	r := runRig(t, 3)
	a, b, c := r.card("demo", "a"), r.card("demo", "b"), r.card("demo", "c")
	r.saveOrder(a, b, c)
	r.mustWait(b, a)
	r.mustWait(c, a)
	var deputy int64
	if err := r.pool.QueryRow(r.ctx, `SELECT id FROM ao.actors WHERE name='deputy-owner'`).Scan(&deputy); err != nil {
		t.Fatal(err)
	}
	move := contract.Command{Kind: "move", Card: b, ToStage: "build", Round: -1, By: contract.ActorID(deputy), Role: "deputy-owner", Reason: "test", ID: "by-itself"}
	_, err := engine.Apply(r.ctx, r.eng, r.pool, move)
	if err == nil || !strings.Contains(err.Error(), "comes after "+r.keys(a)[0]) || !r.inState(b, "idle") {
		t.Fatalf("by itself: %v", err)
	}
	move.Asked, move.ID = true, "on-word"
	if _, err := engine.Apply(r.ctx, r.eng, r.pool, move); err != nil {
		t.Fatalf("on the owner's word: %v", err)
	}
	if err := r.move(c, "build"); err != nil {
		t.Fatalf("the owner: %v", err)
	}
}

// A5: the wait outlives the order and a named card that is taken out of Done.
func TestAWaitOutlivesTheOrderAndHoldsAgainWhenTheNamedCardIsNotDone(t *testing.T) {
	r := runRig(t, 3)
	a, b := r.card("demo", "a"), r.card("demo", "b")
	r.saveOrder(a, b)
	r.mustWait(b, a)
	r.saveOrder(b) // a leaves the order
	r.saveOrder()
	r.saveOrder(b)
	r.finish(a)
	if got := r.words(); !strings.Contains(got, "starts next") {
		t.Fatalf("a is Done: %s", got)
	}
	r.at(a, "", "idle", "backlog", "")
	r.tickRuns(r.runner())
	if !r.inState(b, "idle") || !strings.Contains(r.words(), "Every card left in the Backlog waits: "+r.keys(b)[0]+" after "+r.keys(a)[0]+".") {
		t.Fatalf("a is in the Backlog again, so b waits again: %s", r.words())
	}
	r.close(b)
	if r.count(`SELECT count(*) FROM ao.card_waits`) != 0 {
		t.Fatal("the waits of a closed card stay")
	}
}

// A6: each refusal says why and changes nothing.
func TestAWaitThatCannotBeIsRefused(t *testing.T) {
	r := runRig(t, 3)
	a, b, c, p, q := r.card("demo", "a"), r.card("demo", "b"), r.card("demo", "c"), r.card("demo", "parent"), r.card("demo", "q")
	sub, done, closed, busy := r.card("demo", "sub"), r.card("demo", "done"), r.card("demo", "closed"), r.card("demo", "busy")
	other := r.card("check", "other")
	r.exec(`UPDATE ao.cards SET parent_card_id=$2 WHERE id=$1`, sub, p)
	r.finish(done)
	r.close(closed)
	r.at(busy, "n2", "waiting_owner", "build", "")
	refused := func(card, after int64, words string) {
		t.Helper()
		before := r.count(`SELECT count(*) FROM ao.card_waits`) + r.count(`SELECT count(*) FROM ao.history WHERE action LIKE 'card.%wait'`)
		err := r.wait(card, after)
		if err == nil || !strings.Contains(err.Error(), words) {
			t.Errorf("want %q: %v", words, err)
		}
		if now := r.count(`SELECT count(*) FROM ao.card_waits`) + r.count(`SELECT count(*) FROM ao.history WHERE action LIKE 'card.%wait'`); now != before {
			t.Errorf("%q changed something", words)
		}
	}
	refused(a, a, "cannot wait for itself")
	r.mustWait(a, b)
	refused(b, a, "circle")
	r.mustWait(b, c)
	refused(c, a, "circle")
	refused(p, sub, "circle")
	r.mustWait(p, q)
	refused(q, sub, "circle")
	r.mustWait(c, sub) // waiting FOR a subtask is allowed
	refused(sub, q, "is a subtask")
	refused(a, other, "not a card of this project")
	refused(a, done, "Done already")
	refused(a, closed, "is closed, so it never gets Done")
	refused(busy, a, "not in the Backlog")
	if err := r.runner().SetWait(r.ctx, r.project("demo"), r.keys(a)[0], "DEMO-999", false, contract.ActorID(r.user)); err == nil || !strings.Contains(err.Error(), "no card DEMO-999") {
		t.Errorf("unknown card: %v", err)
	}
	if n := r.count(`SELECT count(*) FROM ao.history h WHERE h.action='card.wait' AND h.card_id=$1 AND h.actor_id=$2 AND h.summary LIKE '%'||$3||'%'`, a, r.user, r.keys(b)[0]); n != 1 {
		t.Errorf("history of the waiting card: %d", n)
	}
	// the circle also through a wait whose named card is Done by now: it may come back
	r.finish(c)
	refused(c, a, "not in the Backlog")
	r.at(c, "", "idle", "backlog", "")
	refused(c, a, "circle")
	if err := r.runner().SetWait(r.ctx, r.project("demo"), r.keys(a)[0], r.keys(b)[0], true, contract.ActorID(r.user)); err != nil {
		t.Fatal(err)
	}
	if r.count(`SELECT count(*) FROM ao.card_waits WHERE card_id=$1`, a) != 0 || r.count(`SELECT count(*) FROM ao.history WHERE action='card.unwait' AND card_id=$1`, a) != 1 {
		t.Error("the wait was not removed with its history")
	}
}

// A6: two waits set at once that would form a circle: exactly one is stored.
func TestTwoWaitsAtOnceMakeNoCircle(t *testing.T) {
	r := runRig(t, 3)
	for range 10 {
		a, b := r.card("demo", "a"), r.card("demo", "b")
		var wg sync.WaitGroup
		errs := make([]error, 2)
		for i, pair := range [][2]int64{{a, b}, {b, a}} {
			wg.Add(1)
			go func() { defer wg.Done(); errs[i] = r.wait(pair[0], pair[1]) }()
		}
		wg.Wait()
		if n := r.count(`SELECT count(*) FROM ao.card_waits WHERE card_id IN ($1,$2)`, a, b); n != 1 || (errs[0] == nil) == (errs[1] == nil) {
			t.Fatalf("stored %d, %v", n, errs)
		}
	}
}

// A10 and review condition 1: a question or a Decision about one card holds that card only, and the box keeps saying it.
func TestAQuestionHoldsOnlyItsCard(t *testing.T) {
	r := runRig(t, 3)
	a, b, c := r.card("demo", "a"), r.card("demo", "b"), r.card("demo", "c")
	r.saveOrder(a, b, c)
	r.question(a, "spending")
	r.decisionOn(b)
	if got := r.words(); !strings.HasPrefix(got, r.keys(c)[0]+" starts next. For you: "+r.keys(a)[0]+" asks") {
		t.Fatalf("words: %s", got)
	}
	r.tickRuns(r.runner())
	if !r.inState(a, "idle") || !r.inState(b, "idle") || r.inState(c, "idle") {
		t.Fatalf("only c starts: %s", r.words())
	}
	got := r.words()
	if !strings.Contains(got, "For you: "+r.keys(a)[0]+" asks") || !strings.Contains(got, "A Decision waits on "+r.keys(b)[0]) || strings.Contains(got, "No card of the order") {
		t.Fatalf("words when none can start: %s", got)
	}
}

func TestTheBoxSaysWhyNoCardCanStart(t *testing.T) {
	r := runRig(t, 1)
	a, b, c, work := r.card("demo", "a"), r.card("demo", "b"), r.card("demo", "c"), r.card("demo", "work")
	r.saveOrder(a, b, work)
	r.mustWait(a, c)
	r.mustWait(b, c)
	k := r.keys(a, b, c, work)
	r.at(work, "n2", "waiting_owner", "build", "")
	if got, want := r.words(), "Every card left in the Backlog waits: "+k[0]+" after "+k[2]+", "+k[1]+" after "+k[2]+"."; got != want {
		t.Fatalf("all wait: %q", got)
	}
	r.exec(`DELETE FROM ao.card_waits WHERE card_id=$1`, b)
	r.decisionOn(b)
	if got, want := r.words(), "Waiting: "+k[0]+" after "+k[2]+". A Decision waits on "+k[1]+"."; got != want {
		t.Fatalf("a mix: %q", got)
	}
	r.saveOrder(b, work)
	if got, want := r.words(), "A Decision waits on "+k[1]+"."; got != want {
		t.Fatalf("decisions only: %q", got)
	}
	// an open question of the card that also holds the only Build place
	r.question(work, "spending")
	r.saveOrder(a, work)
	if got := r.words(); !strings.HasPrefix(got, "For you: "+k[3]+" asks") || !strings.Contains(got, k[0]+" after "+k[2]) {
		t.Fatalf("question on the place holder: %q", got)
	}
}

// A8: a wait that cannot end by itself tells the owner once and ends when it can.
func TestAWaitThatCannotEndAlertsOnce(t *testing.T) {
	r := runRig(t, 3)
	a, b, into := r.card("demo", "a"), r.card("demo", "b"), r.card("demo", "into")
	r.saveOrder(a)
	r.mustWait(a, b)
	open := func() int {
		return r.count(`SELECT count(*) FROM ao.alerts WHERE cause='deputy_runs' AND resolved_at IS NULL AND text LIKE '%'||$1||' waits for '||$2||'%'`, r.keys(a)[0], r.keys(b)[0])
	}
	r.tickRuns(r.runner())
	r.tickRuns(r.runner())
	if open() != 1 || r.count(`SELECT count(*) FROM ao.alerts`) != 1 {
		t.Fatalf("outside the order: %d open", open())
	}
	r.saveOrder(a, b)
	r.exec(`UPDATE ao.cards SET run_position=NULL WHERE id=$1`, into)
	r.question(b, "spending") // b is in the order and does not start by this tick
	r.tickRuns(r.runner())
	if open() != 0 {
		t.Fatal("the named card is in the order again")
	}
	r.saveOrder(a)
	r.at(b, "n2", "blocked", "blocked", "build")
	r.tickRuns(r.runner())
	if open() != 0 {
		t.Fatal("a blocked card counts as in work")
	}
	r.at(b, "", "idle", "backlog", "")
	r.exec(`UPDATE ao.cards SET parent_card_id=$2 WHERE id=$1`, b, into)
	r.tickRuns(r.runner())
	if open() != 1 {
		t.Fatal("a subtask of a card that is not in the order")
	}
	r.saveOrder(a, into)
	r.question(into, "spending")
	r.tickRuns(r.runner())
	if open() != 0 {
		t.Fatal("a subtask of a card in the order starts with its parent")
	}
	r.saveOrder(a)
	r.exec(`UPDATE ao.cards SET parent_card_id=NULL WHERE id=$1`, b)
	r.exec(`UPDATE ao.inbox_items SET status='resolved' WHERE status='open'`)
	if err := (&store.Cards{DB: r.pool}).Close(r.ctx, r.keys(b)[0], "merged", r.keys(into)[0], "", contract.ActorID(r.user), "owner"); err != nil {
		t.Fatal(err)
	}
	r.tickTo(`%closed (merged into ` + r.keys(into)[0] + `)%`)
	if err := r.runner().SetWait(r.ctx, r.project("demo"), r.keys(a)[0], r.keys(b)[0], true, contract.ActorID(r.user)); err != nil {
		t.Fatal(err)
	}
	r.tickRuns(r.runner())
	if open() != 0 {
		t.Fatal("the removed wait still alerts")
	}
}

// A8: nothing starts a subtask of a Done parent, so a wait for it cannot end; and the open alert's words follow the named card being reopened.
func TestAWaitForASubtaskOfADoneCardAlerts(t *testing.T) {
	r := runRig(t, 2)
	a, p, s := r.card("demo", "a"), r.card("demo", "parent"), r.card("demo", "sub")
	r.exec(`UPDATE ao.cards SET parent_card_id=$2 WHERE id=$1`, s, p)
	r.saveOrder(a)
	cards, by := &store.Cards{DB: r.pool}, contract.ActorID(r.user)
	key := r.keys(s)[0]
	r.mustWait(a, s)
	if err := cards.Close(r.ctx, key, "unwanted", "", "", by, "owner"); err != nil {
		t.Fatal(err)
	}
	r.tickTo(`%it is closed%`)
	r.finish(p)
	if _, err := cards.Reopen(r.ctx, key, by, "owner"); err != nil {
		t.Fatal(err)
	}
	r.tickTo(`%not in the order%`)
}

// A8, the other door: parent and subtask Done, the subtask moved back to the Backlog.
func TestAWaitForADoneSubtaskMovedBackAlerts(t *testing.T) {
	r := runRig(t, 2)
	a, p, s := r.card("demo", "a"), r.card("demo", "parent"), r.card("demo", "sub")
	r.exec(`UPDATE ao.cards SET parent_card_id=$2 WHERE id=$1`, s, p)
	r.saveOrder(a)
	r.mustWait(a, s)
	r.at(p, "n2", "done", "done", "")
	r.at(s, "n2", "done", "done", "")
	if err := r.move(s, "backlog"); err != nil {
		t.Fatal(err)
	}
	r.tickTo(`%not in the order%`)
}

func (r *rig) tickTo(text string) {
	r.t.Helper()
	r.tickRuns(r.runner())
	if r.count(`SELECT count(*) FROM ao.alerts WHERE resolved_at IS NULL AND text LIKE $1`, text) != 1 {
		var all string
		r.pool.QueryRow(r.ctx, `SELECT coalesce(string_agg(text||' ['||coalesce(resolved_at::text,'open')||']', ' | '),'') FROM ao.alerts`).Scan(&all)
		r.t.Fatalf("no alert like %q: %s", text, all)
	}
}

// A9 and review condition 2: where only the owner starts cards, no proposal for a card that waits, one for the next that can start; a wait takes an open one back.
func TestNoProposalForAWaitingCard(t *testing.T) {
	w := ownerStarts(t)
	a, b, c := w.card("demo", "a"), w.card("demo", "b"), w.card("demo", "c")
	w.saveOrder(a, b)
	w.tickTurns()
	if w.proposal(a) == 0 {
		t.Fatal("no proposal for a")
	}
	w.mustWait(a, c)
	if w.proposal(a) != 0 {
		t.Fatal("the proposal of a card that now waits stays open")
	}
	w.tickTurns()
	w.tickTurns()
	if w.proposal(a) != 0 || w.proposal(b) == 0 {
		t.Fatalf("a waits, b is proposed: %s", w.words())
	}
	if _, err := w.runner().Propose(w.ctx, w.keys(a)[0], 0); err == nil || !strings.Contains(err.Error(), "comes after "+w.keys(c)[0]) {
		t.Fatalf("proposed in chat: %v", err)
	}
	w.finish(c)
	w.tickTurns()
	w.tickTurns()
	if w.proposal(a) == 0 {
		t.Fatalf("a is proposed again once c is Done: %s", w.words())
	}
}

// Two waits that share no card close a circle with the stored ones: only the project's lock keeps the second from missing the first.
func TestTwoWaitsOfFourCardsAtOnceMakeNoCircle(t *testing.T) {
	r := runRig(t, 3)
	for range 25 {
		a, b, c, d := r.card("demo", "a"), r.card("demo", "b"), r.card("demo", "c"), r.card("demo", "d")
		r.mustWait(b, c)
		r.mustWait(d, a)
		var wg sync.WaitGroup
		for _, pair := range [][2]int64{{a, b}, {c, d}} {
			wg.Add(1)
			go func() { defer wg.Done(); r.wait(pair[0], pair[1]) }()
		}
		wg.Wait()
		if n := r.count(`SELECT count(*) FROM ao.card_waits WHERE card_id IN ($1,$2,$3,$4)`, a, b, c, d); n != 3 {
			t.Fatalf("stored %d of 4: a circle", n)
		}
	}
}

// meanwhile does something between the runner's read and its start, which is when the alerts are raised.
type meanwhile struct {
	ops.Store
	do func()
}

func (m meanwhile) Raise(ctx context.Context, project int64, key, text, cause string) error {
	m.do()
	return m.Store.Raise(ctx, project, key, text, cause)
}

func TestAWaitOrDecisionSetWhileACardIsBeingStartedStopsNothing(t *testing.T) {
	for _, how := range []string{"wait", "decision"} {
		t.Run(how, func(t *testing.T) {
			r := runRig(t, 3)
			a, b, asks := r.card("demo", "a"), r.card("demo", "b"), r.card("demo", "asks")
			r.saveOrder(a, b)
			r.question(asks, "spending")
			r.at(asks, "n2", "waiting_owner", "build", "")
			x := r.runner()
			var once sync.Once
			x.Alerts = meanwhile{ops.Store{DB: r.pool}, func() {
				once.Do(func() {
					if how == "wait" {
						r.mustWait(a, b)
					} else {
						r.decisionOn(a)
					}
				})
			}}
			r.tickRuns(x)
			r.tickRuns(x)
			if n := r.count(`SELECT count(*) FROM ao.project_runs WHERE stopped<>''`); n != 0 || !r.inState(a, "idle") || r.inState(b, "idle") {
				t.Fatalf("stopped %d: %s", n, r.words())
			}
		})
	}
}
