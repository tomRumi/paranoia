package engine_test

import (
	"github.com/jackc/pgx/v5"
	"sync"
	"testing"
	"time"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/engine"
	"agent_orchestrator/pkg/engine/fakes"
)

// runRig: the demo project's workflow ticks what the deputy-owner needs, its Build limit is `limit`, and order puts cards into the owner's order.
func runRig(t *testing.T, limit int) *rig {
	t.Helper()
	r := newRig(t, engine.Config{})
	r.tick("demo", [2]string{"backlog", "build"}, [2]string{"blocked", "build"}, [2]string{"blocked", "backlog"}, [2]string{"build", "blocked"}, [2]string{"build", "backlog"})
	r.exec(`UPDATE ao.projects SET wip_limit=$1 WHERE slug='demo'`, limit)
	return r
}

func (r *rig) order(cards ...int64) {
	r.t.Helper()
	for i, c := range cards {
		r.exec(`UPDATE ao.cards SET run_position=$2 WHERE id=$1`, c, i+1)
	}
}

// ask files a Decision (or a question) that waits on the card.
func (r *rig) waiting(card int64, kind string) {
	r.t.Helper()
	r.exec(`INSERT INTO ao.decisions(idempotency_key,project_id,card_id,kind,title,status,raised_by) SELECT 'w:'||id, project_id, id, $2, 'which colour?', 'waiting', created_by FROM ao.cards WHERE id=$1`, card, kind)
}

func (r *rig) question(card int64, neverAlone string) (item int64) {
	r.t.Helper()
	if err := r.pool.QueryRow(r.ctx, `INSERT INTO ao.inbox_items(idempotency_key,kind,card_id,from_actor,title,body,never_alone) VALUES ('q:'||$1::bigint,'question',$1::bigint,$2,'which colour?','',$3) RETURNING id`, card, r.user, neverAlone).Scan(&item); err != nil {
		r.t.Fatal(err)
	}
	return item
}

// Condition 1: what the owner stopped, the deputy-owner does not take up again by itself; on the owner's word it does.
func TestTheDeputyOwnerLeavesACardTheOwnerStopped(t *testing.T) {
	r := runRig(t, 10)
	r.fl.Script = func(contract.WakeSpec) fakes.Behaviour { return fakes.Behaviour{After: time.Hour} }
	stop := map[string]func(c int64){
		"cancelled": func(c int64) {
			r.move(c, "build")
			r.waitState(c, "running", 10*time.Second)
			if _, err := r.cmd(contract.Command{Kind: "cancel", Card: c}); err != nil {
				t.Fatal(err)
			}
		},
		"moved to Blocked": func(c int64) {
			r.at(c, "n2", "waiting_gate", "build", "")
			if _, err := r.cmd(contract.Command{Kind: "move", Card: c, ToStage: "blocked", Reason: "stop this"}); err != nil {
				t.Fatal(err)
			}
		},
		"answered with stop": func(c int64) {
			r.at(c, "n2", "blocked", "build", "build")
			r.waiting(c, "engine")
			r.exec(`UPDATE ao.decisions SET status='decided', chosen='stop', decided_at=now() WHERE card_id=$1`, c)
		},
		"with a waiting choice": func(c int64) {
			r.at(c, "n2", "blocked", "build", "build")
			r.waiting(c, "choice")
		},
	}
	for name, do := range stop {
		c := r.card("demo", name)
		r.order(c)
		do(c)
		for _, x := range []struct{ kind, to string }{{"rerun", ""}, {"move", "build"}, {"move", "backlog"}} {
			if err := r.itself(x.kind, c, x.to); err == nil {
				t.Errorf("%s: %s %s by itself was accepted", name, x.kind, x.to)
			}
		}
		if v := r.view(c); v.State != "blocked" {
			t.Errorf("%s: the card moved: %+v", name, v)
		}
		r.exec(`UPDATE ao.cards SET run_position=NULL WHERE id=$1`, c)
	}
	// the control: a block nobody chose is its to re-run
	c := r.card("demo", "the engine's block")
	r.order(c)
	r.at(c, "n2", "blocked", "build", "build")
	if err := r.itself("rerun", c, ""); err != nil {
		t.Fatalf("an engine block: %v", err)
	}
}

func (r *rig) free() (free int) {
	r.t.Helper()
	err := pgx.BeginFunc(r.ctx, r.pool, func(tx pgx.Tx) (err error) {
		_, free, err = engine.NextStart(r.ctx, r.eng, tx, int64(r.count(`SELECT id FROM ao.projects WHERE slug='demo'`)))
		return err
	})
	if err != nil {
		r.t.Fatal(err)
	}
	return free
}

// Conditions 2 and 3: a start takes a free place, counted under the project's lock, and one place starts one card.
func TestTheDeputyOwnerStartsOnlyIntoAFreePlace(t *testing.T) {
	r := runRig(t, 1)
	a, b, out := r.card("demo", "a"), r.card("demo", "b"), r.card("demo", "not in the order")
	refusedWith(t, r.itself("move", a, "build"), "no cards of this project into an order")
	r.order(a, b)
	refusedWith(t, r.itself("move", out, "build"), "not in the owner's order")
	// a card outside the order, about to take the Build place, holds it; one that waits for a person there is set aside (PAR-320)
	r.at(out, "n4", "ready", "build", "")
	refusedWith(t, r.itself("move", a, "build"), "no place is free")
	for _, parked := range []string{"waiting_gate", "waiting_owner", "blocked"} {
		r.at(out, "n4", parked, "build", map[bool]string{true: "build"}[parked == "blocked"])
		if free := r.free(); free != 1 {
			t.Errorf("a %s card in Build: %d places free, want 1", parked, free)
		}
	}
	r.exec(`UPDATE ao.cards SET state='idle', stage_key='backlog' WHERE id=$1`, out)
	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i, c := range []int64{a, b} {
		wg.Add(1)
		go func() { defer wg.Done(); errs[i] = r.itself("move", c, "build") }()
	}
	wg.Wait()
	if (errs[0] == nil) == (errs[1] == nil) {
		t.Fatalf("two starts for one place: %v and %v, want exactly one", errs[0], errs[1])
	}
	if n := r.count(`SELECT count(*) FROM ao.cards c JOIN ao.projects p ON p.id=c.project_id WHERE p.slug='demo' AND c.state<>'idle'`); n != 1 {
		t.Errorf("%d cards in work, want 1", n)
	}
}

func TestPausedStoppedAndOnlyTheOwnerStarts(t *testing.T) {
	r := runRig(t, 5)
	c := r.card("demo", "c")
	r.order(c)
	r.exec(`INSERT INTO ao.project_runs(project_id,paused) SELECT id,true FROM ao.projects WHERE slug='demo'`)
	refusedWith(t, r.itself("move", c, "build"), "paused")
	refusedWith(t, r.deputy("move", c, "build", "the owner asked"), "paused")
	r.exec(`UPDATE ao.project_runs SET paused=false, stopped='DEMO-9 blocked twice'`)
	refusedWith(t, r.itself("move", c, "build"), "DEMO-9 blocked twice", "Resume")
	r.exec(`UPDATE ao.project_runs SET stopped=''`)
	r.tick("demo")
	refusedWith(t, r.itself("move", c, "build"), "only the owner starts cards")
}

// Condition 5: a tick taken away since the card started counts at once.
func TestATickTakenAwayHoldsForACardInWork(t *testing.T) {
	r := runRig(t, 5)
	c := r.card("demo", "c")
	r.order(c)
	r.at(c, "n2", "blocked", "build", "build")
	r.tick("demo", [2]string{"backlog", "build"})
	for _, err := range []error{r.itself("rerun", c, ""), r.itself("move", c, "build"), r.deputy("rerun", c, "", "asked")} {
		refusedWith(t, err, "Who may move what")
	}
}

// Condition 6: the answer is a command of its own, with a source, and a marked question is the owner's.
func TestTheDeputyOwnerAnswersFromASourceOnly(t *testing.T) {
	r := runRig(t, 5)
	c, m := r.card("demo", "plain"), r.card("demo", "marked")
	r.order(c, m)
	r.at(c, "n2", "waiting_owner", "build", "")
	r.at(m, "n2", "waiting_owner", "build", "")
	q, mq := r.question(c, ""), r.question(m, "spending")
	answer := func(card, item int64, source string) error {
		return r.send(false, contract.Command{Kind: "answer_for_owner", Card: card, Item: item, Option: "green", Source: source})
	}
	refusedWith(t, answer(c, q, ""), "source")
	refusedWith(t, answer(m, mq, "the goals"), "never-alone", "spending")
	refusedWith(t, r.send(false, contract.Command{Kind: "answer", Card: c, Item: q, Option: "green"}), "deputy-owner")
	_, err := r.cmd(contract.Command{Kind: "answer_for_owner", Card: c, Item: q, Option: "x", Source: "y"})
	refusedWith(t, err, "only the deputy-owner")
	if err := answer(c, q, "the goals: green everywhere"); err != nil {
		t.Fatal(err)
	}
	if n := r.count(`SELECT count(*) FROM ao.inbox_items WHERE id=$1 AND status='resolved' AND answer LIKE '%answered by the deputy-owner%green everywhere%'`, q); n != 1 {
		t.Errorf("the answer does not say who and from what")
	}
	if n := r.count(`SELECT count(*) FROM ao.inbox_items WHERE id=$1 AND status='open'`, mq); n != 1 {
		t.Errorf("the marked question was closed")
	}
}

// Condition 12: Blocked in QA goes back to Build in one transaction, both moves ticked.
func TestBlockedInQAGoesBackToBuildInOneStep(t *testing.T) {
	r := runRig(t, 5)
	c := r.card("demo", "c")
	r.order(c)
	r.tick("demo", [2]string{"blocked", "qa"})
	r.at(c, "n5", "blocked", "qa", "qa")
	refusedWith(t, r.itself("move", c, "build"), "Who may move what")
	r.tick("demo", [2]string{"blocked", "qa"}, [2]string{"qa", "build"}, [2]string{"backlog", "build"})
	r.at(c, "n5", "blocked", "qa", "qa")
	if err := r.itself("move", c, "build"); err != nil {
		t.Fatal(err)
	}
	if v := r.view(c); v.Stage != "build" || v.State == "blocked" {
		t.Errorf("not back in Build: %+v", v)
	}
	if n := r.count(`SELECT count(DISTINCT at) FROM ao.history WHERE card_id=$1 AND action='card.moved'`, c); n != 1 {
		t.Errorf("the two moves are not one transaction: %d times", n)
	}
}

// Condition 8: the one Decision about a card closes when the card moves on another way.
func TestTheDeputysDecisionClosesWhenTheCardMovesOn(t *testing.T) {
	r := runRig(t, 5)
	c := r.card("demo", "c")
	r.at(c, "n2", "blocked", "build", "build")
	r.waiting(c, "choice")
	r.exec(`INSERT INTO ao.inbox_items(idempotency_key,kind,card_id,from_actor,title,body,decision_id) SELECT 'd:'||id,'decision',card_id,raised_by,title,'',id FROM ao.decisions WHERE card_id=$1`, c)
	r.exec(`INSERT INTO ao.deputy_wakes(event,project_id,card_id,kind,decision_id) SELECT 'e1', project_id, card_id, 'block', id FROM ao.decisions WHERE card_id=$1`, c)
	if _, err := r.cmd(contract.Command{Kind: "move", Card: c, ToStage: "backlog", Reason: "later"}); err != nil {
		t.Fatal(err)
	}
	if n := r.count(`SELECT count(*) FROM ao.decisions d JOIN ao.inbox_items i ON i.decision_id=d.id WHERE d.card_id=$1 AND d.status='superseded' AND i.status='resolved'`, c); n != 1 {
		t.Errorf("the Decision still waits")
	}
}
